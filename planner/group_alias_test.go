//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"strings"
	"testing"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/parser/n1ql"
)

// MB-76609: a GROUP BY alias is printed as such (not as a LETTING binding), such that a
// subquery that is printed and parsed again (as in an encoded plan) still has the GROUP BY alias
func TestGroupByAliasString(t *testing.T) {
	tests := []struct {
		subq    string
		letting bool
	}{
		{"(SELECT g, COUNT(*) AS n FROM [1, 2, 3, 4] AS v GROUP BY (SELECT RAW COUNT(*) FROM [1, 2, 2, 3, 4, 4] AS w WHERE w = v)[0] AS g)", false},
		{"(SELECT g, h, COUNT(*) AS n FROM [1, 2] AS v GROUP BY v, v + 1 AS g LETTING h = g * 10 HAVING h > 0)", true},
		{"(SELECT g, grp FROM [1, 2] AS v GROUP BY (SELECT RAW COUNT(*) FROM [1, 2, 2] AS w WHERE w = v)[0] AS g GROUP AS grp)", false},
	}

	for _, test := range tests {
		text := "SELECT " + test.subq + " AS s"
		stmt, err := n1ql.ParseStatement2(text, "default", "")
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		sel := stmt.(*algebra.Select)
		if err = sel.Formalize(); err != nil {
			t.Fatalf("%s: %v", text, err)
		}

		// the subquery as it is written out in a plan
		expr := sel.Subresult().(*algebra.Subselect).Projection().Terms()[0].Expression()
		text1 := expr.String()
		if !strings.Contains(text1, " as `g`") {
			t.Errorf("%s: GROUP BY alias not printed: %s", test.subq, text1)
		}
		if strings.Contains(text1, " letting ") != test.letting {
			t.Errorf("%s: unexpected LETTING clause: %s", test.subq, text1)
		}

		// parsed again, as when the plan is decoded
		expr2, err := n1ql.ParseExpression(text1)
		if err != nil {
			t.Fatalf("%s: %v", text1, err)
		}
		subq, ok := expr2.(*algebra.Subquery)
		if !ok {
			t.Fatalf("%s: not a subquery: %T", text1, expr2)
		}
		group := subq.Select().Subresult().(*algebra.Subselect).Group()
		if group == nil || !group.IsByAlias(0) {
			t.Errorf("%s: GROUP BY alias lost when parsed again", text1)
		}
		if text2 := expr2.String(); text2 != text1 {
			t.Errorf("%s: printed subquery changes when parsed again:\n%s\n%s", test.subq, text1, text2)
		}
	}
}
