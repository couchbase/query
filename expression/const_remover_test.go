//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"testing"
)

// MB-76029: RemoveConstants folds a NULL or MISSING term as FALSE only where it is a
// condition, i.e. a term of an AND or OR that is itself a condition. It must not fold
// below any other expression, such as NOT or IS NULL, where NULL is not FALSE.
// MB-76062: a BETWEEN that is a condition is FALSE if either of its comparisons is a
// constant other than TRUE.
func TestRemoveConstantsCondition(t *testing.T) {
	field := func(name string) Expression {
		return NewField(NewIdentifier("t"), NewFieldName(name, false))
	}
	aEQ2 := func() Expression { return NewEq(field("a"), NewConstant(2)) }
	bNull := func() Expression { return NewEq(field("b"), NULL_EXPR) }
	cEQ1 := func() Expression { return NewEq(field("c"), NewConstant(1)) }
	zero := func() Expression { return NewConstant(0) }

	cases := []struct {
		name string
		expr Expression
		want string // "" means unchanged
	}{
		{"NOT of AND with NULL", NewAnd(cEQ1(), NewNot(NewAnd(aEQ2(), bNull()))), ""},
		{"IS NULL of AND with NULL", NewAnd(cEQ1(), NewIsNull(NewAnd(aEQ2(), bNull()))), ""},
		{"NOT of OR with NULL", NewAnd(cEQ1(), NewNot(NewOr(aEQ2(), NULL_EXPR))), ""},
		{"NOT of OR of AND with NULL", NewAnd(cEQ1(), NewNot(NewOr(NewAnd(aEQ2(), NULL_EXPR), cEQ1()))), ""},
		{"AND with NULL", NewAnd(aEQ2(), bNull()), "false"},
		{"OR with NULL", NewOr(aEQ2(), bNull()), "((`t`.`a`) = 2)"},
		{"AND with NULL in OR", NewAnd(cEQ1(), NewOr(aEQ2(), NewAnd(bNull(), cEQ1()))),
			"(((`t`.`c`) = 1) and ((`t`.`a`) = 2))"},

		// MB-76062: a BETWEEN with a comparison that is a constant other than TRUE
		{"BETWEEN with false upper comparison", NewBetween(zero(), field("a"), NewConstant(-3)), "false"},
		{"BETWEEN with false lower comparison", NewBetween(zero(), NewConstant(3), field("a")), "false"},
		{"BETWEEN with NULL operand", NewBetween(NULL_EXPR, field("a"), NewConstant(3)), "false"},
		{"BETWEEN with false comparison in AND", NewAnd(cEQ1(), NewBetween(zero(), field("a"), NewConstant(-3))), "false"},
		{"BETWEEN with false comparison in OR", NewOr(cEQ1(), NewBetween(zero(), field("a"), NewConstant(-3))),
			"((`t`.`c`) = 1)"},
		{"BETWEEN with true comparison", NewBetween(zero(), field("a"), NewConstant(3)), ""},
		{"BETWEEN with no constant comparison", NewBetween(field("c"), field("a"), NewConstant(3)), ""},
		{"NOT of BETWEEN with false comparison", NewAnd(cEQ1(), NewNot(NewBetween(zero(), field("a"), NewConstant(-3)))), ""},
		{"IS NULL of BETWEEN with NULL operand", NewAnd(cEQ1(), NewIsNull(NewBetween(NULL_EXPR, field("a"), NewConstant(3)))), ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want := c.want
			if want == "" {
				want = c.expr.String()
			}
			got, err := RemoveConstants(c.expr.Copy())
			if err != nil {
				t.Fatalf("%v", err)
			}
			if s := got.String(); s != want {
				t.Errorf("\n got %s\nwant %s", s, want)
			}
		})
	}
}
