//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package algebra_test

import (
	"fmt"
	"testing"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/expression/parser"
	_ "github.com/couchbase/query/parser/n1ql"
)

// MB-77061: a subquery with CORRELATED in its text, as in an encoded plan, stays correlated (its result is not cached)
func TestCorrelatedText(t *testing.T) {
	for text, want := range map[string]bool{
		"correlated (select e.id from (team) join ks as e on e.boss = team.id)":           true,
		"correlated (select team.id from (team))":                                         true,
		"correlated (select e.id from ks as e where e.a = o.b)":                           true,
		"correlated (select 1 from (team) union all select 2 from ks as e where e.a = 1)": true,
		"(select e.id from ks as e)":                                                      false,
	} {
		expr, err := parser.Parse(text)
		if err != nil {
			t.Errorf("%s: %v", text, err)
			continue
		}
		sel := expr.(*algebra.Subquery).Select()
		if sel.IsCorrelated() != want || (len(sel.GetCorrelation()) > 0) != want {
			t.Errorf("%s: correlated %v, %v", text, sel.IsCorrelated(), sel.GetCorrelation())
		}

		// and still in the text of the text
		if expr, err = parser.Parse(expr.String()); err != nil {
			t.Errorf("%s: %v", text, err)
		} else if got := expr.(*algebra.Subquery).Select().IsCorrelated(); got != want {
			t.Errorf("%s: correlated %v when parsed again", text, got)
		}
	}
}

// MB-77061: the recursive part of a WITH in the text of an expression, as in an encoded plan
func TestRecursivePartCorrelated(t *testing.T) {
	const with = "with recursive r as (select 1 as n union all select r.n + 1 as n from %s where r.n < 5) select raw q.n from r as q"
	for _, from := range []string{"r", "(r)", "(r) join ks as s on s.a = r.n"} {
		for _, format := range []string{"(%s)", "correlated (%s)", "array_length((%s))"} {
			text := fmt.Sprintf(format, fmt.Sprintf(with, from))
			expr, err := parser.Parse(text)
			if err != nil {
				t.Errorf("%s: %v", text, err)
				continue
			}
			subq, ok := expr.(*algebra.Subquery)
			if !ok {
				subq = expr.Children()[0].(*algebra.Subquery)
			}
			rsubq, ok := subq.Select().With().Bindings()[0].RecursiveExpression().(*algebra.Subquery)
			if !ok || !rsubq.Select().IsCorrelated() || rsubq.Select().GetCorrelation()["r"] == 0 {
				t.Errorf("%s: recursive part not correlated", text)
				continue
			}
			if term := rsubq.Select().Subselects()[0].From().PrimaryTerm(); from[0] == '(' && !term.IsCorrelated() {
				t.Errorf("%s: FROM term not correlated", text)
			}
		}
	}
}
