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
