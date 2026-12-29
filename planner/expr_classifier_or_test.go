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
	"github.com/couchbase/query/parser/n1ql"
	base "github.com/couchbase/query/plannerbase"
)

// A single-keyspace OR-predicate is extracted from an OR join predicate (for index spans),
// but without volatile expressions, which would otherwise be evaluated separately.
func TestExtractOrPredicateVolatile(t *testing.T) {
	names := map[string]string{"l": "l", "t": "t"}
	parse := func(s string) expression.Expression {
		expr, err := n1ql.ParseExpression(s)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		return expr
	}
	for _, c := range []struct {
		pred string
		want string // extracted filter on l, "" if none
	}{
		{`(l.a = 1 AND t.b = 1) OR (l.a = 3 AND t.b = 2)`, `((l.a = 1) OR (l.a = 3))`},
		{`(l.a = 1 AND t.b = 1 AND RANDOM() >= 0) OR (l.a = 3 AND t.b = 2 AND RANDOM() >= 0)`, `((l.a = 1) OR (l.a = 3))`},
		{`(l.a = 1 AND l.x * RANDOM() < 0.5 AND t.b = 1) OR (l.a = 3 AND t.b = 2)`, `((l.a = 1) OR (l.a = 3))`},
		{`(l.a = 1 AND UUID() > l.y AND t.b = 1) OR (l.a = 3 AND t.b = 2)`, `((l.a = 1) OR (l.a = 3))`},
		{`(l.a = t.a AND l.x * RANDOM() < 0.5) OR (l.a = t.a + 1 AND l.x * RANDOM() < 0.5)`, ``},
		{`(l.a = 1 AND t.b = 1) OR (l.x * RANDOM() < 0.5 AND t.b = 2)`, ``},
	} {
		l, _ := base.NewBaseKeyspace("l", nil, nil, 1)
		tk, _ := base.NewBaseKeyspace("t", nil, nil, 2)
		_, err := ClassifyExprKeyspace(parse(c.pred), map[string]*base.BaseKeyspace{"l": l, "t": tk}, names, "",
			false, false, false, &PrepareContext{})
		if err != nil {
			t.Fatalf("%s: %v", c.pred, err)
		}
		var got []expression.Expression
		for _, fl := range l.Filters() {
			if fl.FltrExpr().HasNonNowVolatileExpr() ||
				(fl.OrigExpr() != nil && fl.OrigExpr().HasNonNowVolatileExpr()) {
				t.Errorf("%s: extracted filter %v has a volatile expression", c.pred, fl.FltrExpr())
			}
			got = append(got, fl.FltrExpr())
		}
		if c.want == "" {
			if len(got) != 0 {
				t.Errorf("%s: unexpected extracted filters %v", c.pred, got)
			}
		} else if len(got) != 1 || !got[0].EquivalentTo(parse(c.want)) {
			t.Errorf("%s: extracted filters %v, want %s", c.pred, got, c.want)
		}
	}
}
