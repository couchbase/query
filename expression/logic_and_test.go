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

	"github.com/couchbase/query/value"
)

// MB-76029: AND does not propagate NULL or MISSING (FALSE AND NULL is FALSE), so the
// value of an AND with a NULL or MISSING operand is not known unless all of its operands
// are constants. An AND with a FALSE operand is FALSE whatever its other operands are.
func TestAndValue(t *testing.T) {
	field := func(name string) Expression {
		return NewField(NewIdentifier("t"), NewFieldName(name, false))
	}
	aEQ2 := func() Expression { return NewEq(field("a"), NewConstant(2)) }

	cases := []struct {
		name string
		expr Expression
		want value.Value // nil: not known
		flag uint64      // EXPR_VALUE_NULL or EXPR_VALUE_MISSING, or 0
	}{
		{"comparison with NULL", NewAnd(aEQ2(), NewEq(field("b"), NULL_EXPR)), nil, 0},
		{"NULL operand", NewAnd(aEQ2(), NULL_EXPR), nil, 0},
		{"comparison with MISSING", NewAnd(aEQ2(), NewEq(field("b"), MISSING_EXPR)), nil, 0},
		{"NOT of AND with NULL operand", NewNot(NewAnd(aEQ2(), NewEq(field("b"), NULL_EXPR))), nil, 0},
		{"IS NULL of AND with NULL operand", NewIsNull(NewAnd(aEQ2(), NULL_EXPR)), nil, 0},
		{"NULL AND FALSE", NewAnd(NULL_EXPR, FALSE_EXPR), value.FALSE_VALUE, 0},
		{"NOT (NULL AND FALSE)", NewNot(NewAnd(NULL_EXPR, FALSE_EXPR)), value.TRUE_VALUE, 0},
		{"NULL AND TRUE", NewAnd(NULL_EXPR, TRUE_EXPR), value.NULL_VALUE, EXPR_VALUE_NULL},
		{"MISSING AND NULL", NewAnd(MISSING_EXPR, NULL_EXPR), value.MISSING_VALUE, EXPR_VALUE_MISSING},
		{"TRUE AND TRUE", NewAnd(TRUE_EXPR, TRUE_EXPR), value.TRUE_VALUE, 0},
		{"FALSE operand", NewAnd(aEQ2(), FALSE_EXPR), value.FALSE_VALUE, 0},
		{"TRUE operand", NewAnd(aEQ2(), TRUE_EXPR), nil, 0},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := c.expr.Value()
			if c.want == nil {
				if got != nil {
					t.Errorf("got %v, want not known", got)
				}
				return
			}
			if got == nil || got.Type() != c.want.Type() ||
				(got.Type() == value.BOOLEAN && got.Truth() != c.want.Truth()) {
				t.Errorf("got %v, want %v", got, c.want)
			}
			if c.flag != 0 && !c.expr.HasExprFlag(c.flag) {
				t.Errorf("expression flag %d not set", c.flag)
			}
		})
	}
}

// MB-76032: AND and OR do not propagate NULL or MISSING (MISSING AND FALSE is FALSE,
// MISSING OR NULL is NULL), and neither does an expression on them such as IS NULL: the
// planner must not take ((t.a = 1) OR (t.b = 1)) IS NULL to need t.a to be valued.
func TestAndOrPropagation(t *testing.T) {
	field := func(name string) Expression {
		return NewField(NewIdentifier("t"), NewFieldName(name, false))
	}
	aEQ1 := func() Expression { return NewEq(field("a"), NewConstant(1)) }
	bEQ2 := func() Expression { return NewEq(field("b"), NewConstant(2)) }

	for _, expr := range []Expression{
		NewAnd(aEQ1(), bEQ2()),
		NewOr(aEQ1(), bEQ2()),
		NewIsNull(NewOr(aEQ1(), bEQ2())),
		NewIsNotNull(NewAnd(aEQ1(), bEQ2())),
		NewIsValued(NewAnd(aEQ1(), bEQ2())),
	} {
		if expr.PropagatesMissing() || expr.PropagatesNull() {
			t.Errorf("%s: propagates MISSING (%v) or NULL (%v)", expr, expr.PropagatesMissing(),
				expr.PropagatesNull())
		}
	}

	// on documents where a is MISSING or NULL, the AND or OR can still be FALSE, TRUE or NULL
	cases := []struct {
		expr Expression
		doc  map[string]interface{}
		want value.Value
	}{
		{NewAnd(aEQ1(), bEQ2()), map[string]interface{}{"b": 3}, value.FALSE_VALUE},
		{NewAnd(aEQ1(), bEQ2()), map[string]interface{}{"a": nil, "b": 3}, value.FALSE_VALUE},
		{NewOr(aEQ1(), bEQ2()), map[string]interface{}{"b": 2}, value.TRUE_VALUE},
		{NewOr(aEQ1(), bEQ2()), map[string]interface{}{"b": nil}, value.NULL_VALUE},
	}
	for _, c := range cases {
		item := value.NewValue(map[string]interface{}{"t": c.doc})
		got, err := c.expr.Evaluate(item, nil)
		if err != nil || got.Type() != c.want.Type() || got.Truth() != c.want.Truth() {
			t.Errorf("%s on %v: got %v (%v), want %v", c.expr, item, got, err, c.want)
		}
	}
}
