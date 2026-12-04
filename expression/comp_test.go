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

// oldCmp is the LT/LE logic before compare() existed, kept as the expected result.
func oldCmp(a, b value.Value, f func(float64) bool) value.Value {
	cmp := a.Compare(b)
	if actual, ok := cmp.Actual().(float64); ok {
		return value.NewValue(f(actual))
	}
	return cmp
}

// oldBetween is the BETWEEN logic before compare() existed, kept as the expected result.
func oldBetween(op, low, high value.Value) value.Value {
	lowCmp := op.Compare(low)
	if lowCmp.Type() == value.MISSING {
		return lowCmp
	}
	highCmp := op.Compare(high)
	if highCmp.Type() == value.MISSING {
		return highCmp
	}
	if l, ok := lowCmp.Actual().(float64); ok {
		if h, ok := highCmp.Actual().(float64); ok {
			return value.NewValue(l >= 0 && h <= 0)
		}
	}
	return value.NULL_VALUE
}

func TestComparisonMatchesCompare(t *testing.T) {
	doc := value.NewAnnotatedValue(map[string]any{"x": int64(5), "s": "b"})
	vals := []value.Value{
		value.MISSING_VALUE, value.NULL_VALUE,
		value.FALSE_VALUE, value.TRUE_VALUE,
		value.NewValue(int64(-1)), value.NewValue(int64(5)), value.NewValue(5.0), value.NewValue(7.5),
		value.NewValue("a"), value.NewValue("b"),
		value.NewValue([]byte{0x01}), value.NewBinaryValue([]byte{0x02}),
		value.NewValue([]any{int64(1), int64(2)}), value.NewValue([]any{int64(1), nil}),
		value.NewValue([]any{int64(1), int64(3)}),
		value.NewValue(map[string]any{"a": int64(1)}), value.NewValue(map[string]any{"a": nil}),
		doc, // annotated operand: Collate must unwrap like Compare
		value.NewAnnotatedValue(int64(5)),
		// Lazily parsed containers, as read from KV.
		value.NewValue([]byte(`{"a":1}`)), value.NewValue([]byte(`[1,2]`)),
		value.NewParsedValue([]byte(`{"a":`), true), // invalid: type turns OBJECT -> BINARY once parsed
	}
	if f, ok := doc.Field("x"); ok {
		vals = append(vals, f)
	}
	if f, ok := doc.Field("s"); ok {
		vals = append(vals, f)
	}

	same := func(got, want value.Value) bool {
		return got.Type() == want.Type() && (got.Type() != value.BOOLEAN || got.Truth() == want.Truth())
	}
	for _, a := range vals {
		for _, b := range vals {
			ca, cb := NewConstant(a), NewConstant(b)
			for _, tc := range []struct {
				name string
				e    Expression
				want value.Value
			}{
				{"<", NewLT(ca, cb), oldCmp(a, b, func(c float64) bool { return c < 0 })},
				{"<=", NewLE(ca, cb), oldCmp(a, b, func(c float64) bool { return c <= 0 })},
				{">", NewGT(ca, cb), oldCmp(b, a, func(c float64) bool { return c < 0 })},
				{">=", NewGE(ca, cb), oldCmp(b, a, func(c float64) bool { return c <= 0 })},
			} {
				got, err := tc.e.Evaluate(nil, nil)
				if err != nil || !same(got, tc.want) {
					t.Errorf("%v %s %v: got %v (%v), want %v", a, tc.name, b, got, err, tc.want)
				}
			}
			for _, c := range vals {
				got, err := NewBetween(ca, cb, NewConstant(c)).Evaluate(nil, nil)
				if want := oldBetween(a, b, c); err != nil || !same(got, want) {
					t.Errorf("%v BETWEEN %v AND %v: got %v (%v), want %v", a, b, c, got, err, want)
				}
			}
		}
	}
}

// A MISSING result must be the plain operand: it keeps the field name, and a pooled
// annotated value must not escape as the result.
func TestComparisonMissingOperand(t *testing.T) {
	missingX, _ := value.NewValue(map[string]any{}).Field("x")
	wrapped := value.NewAnnotatedValue(missingX)
	one, two := NewConstant(int64(1)), NewConstant(int64(2))
	for _, m := range []value.Value{missingX, wrapped} {
		cm := NewConstant(m)
		for _, e := range []Expression{
			NewLT(cm, one), NewLT(one, cm), NewLE(cm, one), NewGT(cm, one), NewGE(one, cm),
			NewLT(NewConstant(value.NULL_VALUE), cm),
			NewBetween(cm, one, two), NewBetween(one, cm, two), NewBetween(one, one, cm),
		} {
			got, err := e.Evaluate(nil, nil)
			if err != nil || got.Type() != value.MISSING {
				t.Errorf("%v: got %v (%v), want MISSING", e, got, err)
				continue
			}
			if _, ok := got.(value.AnnotatedValue); ok {
				t.Errorf("%v: result is still an annotated value", e)
			}
			if err, ok := got.(error); !ok || err.Error() != "Missing field or index x." {
				t.Errorf("%v: lost field name, got %#v", e, got)
			}
		}
	}

	if n := testing.AllocsPerRun(100, func() { compare(missingX, value.NewValue(int64(1))) }); n != 0 {
		t.Errorf("plain MISSING operand: %v allocs, want 0", n)
	}
}
