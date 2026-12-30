//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"testing"

	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/expression/parser"
	"github.com/couchbase/query/parser/n1ql"
	base "github.com/couchbase/query/plannerbase"
	"github.com/couchbase/query/value"
)

// The terms that DNF makes from a term of the ON-clause are part of the ON-clause, not filters to apply after the join.
func TestOnclauseSplitTerms(t *testing.T) {
	names := map[string]string{"l": "l", "r": "r"}
	parse := func(s string) expression.Expression {
		expr, err := n1ql.ParseExpression(s)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		return expr
	}
	context := &PrepareContext{}
	context.SetNamedArgs(map[string]value.Value{"p": value.NewValue(2)})
	for _, on := range []string{
		`l.k = r.k AND NOT (l.x = 1 OR r.y = 2)`,
		`l.k = r.k AND NOT (r.y = 2 OR l.x = 1)`,
		`l.k = r.k AND NOT (l.x = 1 OR r.y LIKE "a%")`,
		`l.k = r.k AND NOT ((l.x = 1 AND r.y = 2) OR r.z = 3)`,
		`l.k = r.k AND r.y BETWEEN l.x AND 5`,
		`NOT (l.x = 1 OR r.y = 2)`,
		`l.k = r.k AND NOT (l.x = 1 OR r.y = 2 OR RANDOM() > 2)`,
		`l.k = r.k AND (r.y = 2 OR $p = 1)`, // $p = 1 is removed, it is FALSE
		`l.k = r.k AND NOT (r.y = 2 OR l.x IN (SELECT RAW s FROM [3, 9] AS s))`,
		`l.k = r.k AND (NOT (l.x = 1 OR r.y = 2) AND FALSE)`,
		`l.k = r.k AND (NOT (l.x = 1 OR r.y = 2) AND NULL)`,
		`l.k = r.k AND NOT (l.x = 1 OR r.y IN (SELECT RAW s FROM [3, 9] AS s))`,
	} {
		left, _ := base.NewBaseKeyspace("l", nil, nil, 1)
		right, _ := base.NewBaseKeyspace("r", nil, nil, 2)
		left.SetPlanDone()
		onclause := parse(on)
		_, err := ClassifyExprKeyspace(onclause, map[string]*base.BaseKeyspace{"l": left, "r": right}, names, "r", true,
			false, false, context)
		if err != nil {
			t.Fatalf("%s: %v", on, err)
		}
		if len(right.Filters()) == 0 {
			t.Errorf("%s: no filters", on)
		}
		for _, fl := range right.Filters() {
			if fl.IsPostjoinFilter(onclause, true) || fl.Copy().IsPostjoinFilter(onclause, true) {
				t.Errorf("%s: %v is applied after the join", on, fl.FltrExpr())
			}
			if !fl.IsPostjoinFilter(parse("l.k = r.k2"), true) {
				t.Errorf("%s: %v is not part of another ON-clause", on, fl.FltrExpr())
			}
		}
	}
}

// The filter of a lookup join is the ON-clause without the condition on the document key.
func TestLookupJoinOnFilter(t *testing.T) {
	names := map[string]string{"l": "l", "r": "r"}
	for _, c := range [][3]string{
		{`META(r).id = l.k AND l.x = 1`, `META(r).id = l.k`, `l.x = 1`},
		{`l.x = 1 AND (META(r).id = l.k AND r.y = 2)`, `META(r).id = l.k`, `l.x = 1 AND r.y = 2`},
		{`META(r).id = l.k`, `META(r).id = l.k`, ``},
		{`META(r).id = l.k || TO_STR(RANDOM())`, `META(r).id = l.k || TO_STR(RANDOM())`, ``},
		{`META(r).id = l.k || UUID() AND l.x = 1`, `META(r).id = l.k || UUID()`, `l.x = 1`},
	} {
		on, err := parser.Parse(c[0])
		if err != nil {
			t.Fatalf("%s: %v", c[0], err)
		}
		key, err := parser.Parse(c[1])
		if err != nil {
			t.Fatalf("%s: %v", c[1], err)
		}
		fltr := base.NewFilter(key, key, names, names, true, true)
		fltr.SetPrimaryJoin()
		filter, err := (&builder{}).getOnclauseFilter(base.Filters{fltr}, on)
		got := ""
		if filter != nil {
			got = filter.String()
		}
		want := ""
		if c[2] != "" {
			w, _ := parser.Parse(c[2])
			want = w.String()
		}
		if err != nil || got != want {
			t.Errorf("%s: %s, expected %s (%v)", c[0], got, want, err)
		}
	}
}
