//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"github.com/couchbase/query/value"
)

/*
This represents the LESS THAN comparison
operation.
*/
type LT struct {
	BinaryFunctionBase
}

func NewLT(first, second Expression) Function {
	rv := &LT{}
	rv.Init("lt", first, second)

	rv.expr = rv
	return rv
}

/*
Visitor pattern.
*/
func (this *LT) Accept(visitor Visitor) (any, error) {
	return visitor.VisitLT(this)
}

func (this *LT) Type() value.Type { return value.BOOLEAN }

func (this *LT) Evaluate(item value.Value, context Context) (value.Value, error) {
	first, err := this.operands[0].Evaluate(item, context)
	if err != nil {
		return nil, err
	}
	second, err := this.operands[1].Evaluate(item, context)
	if err != nil {
		return nil, err
	}

	cmp, missingOrNull := compare(first, second)
	if missingOrNull != nil {
		return missingOrNull, nil
	}
	return boolValue(cmp < 0), nil
}

// compare returns the collation order of first and second, or a non-nil MISSING or NULL
// result if they have none. Scalars use Collate() because Compare() boxes the order twice.
func compare(first, second value.Value) (int, value.Value) {
	ft, st := first.Type(), second.Type()
	switch {
	case ft == value.MISSING:
		switch first.(type) {
		case value.AnnotatedValue, *value.ScopeValue:
			return 0, first.Compare(second)
		}
		return 0, first
	case st == value.MISSING:
		switch second.(type) {
		case value.AnnotatedValue, *value.ScopeValue:
			return 0, first.Compare(second)
		}
		return 0, second
	case ft == value.NULL || st == value.NULL:
		return 0, value.NULL_VALUE
	case ft == value.BOOLEAN || ft == value.NUMBER || ft == value.STRING || ft == value.BINARY:
		return first.Collate(second), nil
	}

	// Arrays and objects compare element-wise and can yield MISSING / NULL.
	cmp := first.Compare(second)
	if actual, ok := cmp.Actual().(float64); ok {
		return int(actual), nil
	}
	return 0, cmp
}

// boolValue returns the shared TRUE / FALSE values, avoiding NewValue's type switch.
func boolValue(b bool) value.Value {
	if b {
		return value.TRUE_VALUE
	}
	return value.FALSE_VALUE
}

/*
If this expression is in the WHERE clause of a partial index, lists
the Expressions that are implicitly covered.

For LT, simply list this expression.
*/
func (this *LT) FilterCovers(covers map[string]value.Value) map[string]value.Value {
	covers[this.String()] = value.TRUE_VALUE
	return covers
}

func (this *LT) FilterExpressionCovers(covers map[Expression]value.Value) map[Expression]value.Value {
	covers[this] = value.TRUE_VALUE
	return covers
}

/*
Factory method pattern.
*/
func (this *LT) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewLT(operands[0], operands[1])
	}
}
