//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

//go:build !enterprise

package planner

import (
	"testing"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/expression"
	base "github.com/couchbase/query/plannerbase"
	"github.com/couchbase/query/settings"
	"github.com/couchbase/query/value"
)

// MB-76392: when an element of an IN-list has no selectivity of its own (in the ticket, a
// field of an UNNEST variable), its span gets an equal share of the IN filter's selectivity.
// With an IN-list parameter, the filter is found by the predicate as written, since the
// predicate with its parameter replaced is not equivalent to it. Community Edition only:
// there an element never has a selectivity of its own, while in Enterprise Edition it gets
// a default one without optimizer statistics.
func TestSargInFilterSelec(t *testing.T) {
	const filterSelec = 0.2

	a := expression.NewField(expression.NewIdentifier("t"), expression.NewFieldName("a", false))
	keyspaceNames := map[string]string{"t": "t"}
	list := func(vals ...interface{}) expression.Expression {
		exprs := make(expression.Expressions, len(vals))
		for i, v := range vals {
			exprs[i] = expression.NewConstant(v)
		}
		return expression.NewArrayConstruct(exprs...)
	}

	cases := []struct {
		name string
		pred expression.Expression
		args map[string]value.Value
		n    int
	}{
		{"one-element parameter", expression.NewIn(a, algebra.NewNamedParameter("p")),
			map[string]value.Value{"p": value.NewValue([]interface{}{"x"})}, 1},
		{"two-element parameter", expression.NewIn(a, algebra.NewNamedParameter("p")),
			map[string]value.Value{"p": value.NewValue([]interface{}{"x", "y"})}, 2},
		{"constant list", expression.NewIn(a, list("x", "y")), nil, 2},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			baseKeyspace, _ := base.NewBaseKeyspace("t", nil, nil, 1)
			filter := base.NewFilter(c.pred, c.pred, keyspaceNames, keyspaceNames, false, false)
			filter.SetSelec(filterSelec)
			baseKeyspace.AddFilter(filter)

			var context PrepareContext
			NewPrepareContext(&context, "", "", c.args, nil, 0, 0, false, true, nil, nil, nil, false,
				settings.PS_MODE_DEFAULT, settings.PS_ERROR_DEFAULT, datastore.UNBOUNDED)

			got, _, err := sargFor(c.pred, nil, a, false, true, baseKeyspace, keyspaceNames, false,
				false, false, false, "", false, 0, nil, &context)
			if err != nil {
				t.Fatal(err)
			}
			tspans, ok := got.(*TermSpans)
			if !ok || len(tspans.Spans()) != c.n {
				t.Fatalf("got %v, want %d spans", got, c.n)
			}
			want := filterSelec / float64(c.n)
			for _, span := range tspans.Spans() {
				if selec := span.Ranges[0].Selec1; selec != want {
					t.Errorf("got span selectivity %v, want %v", selec, want)
				}
			}
		})
	}
}
