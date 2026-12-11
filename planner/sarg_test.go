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

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/expression"
)

// MB-76160: when a predicate is not exact, e.g. a term folded to FALSE beside
// t.b IS NOT NULL (MB-76034), the composed span must not be exact, even when it is a
// single static span (which SetExact does not change). Otherwise an aggregate is pushed
// to the index with no Filter, and counts every valued b.
func TestComposeSargSpanNotExact(t *testing.T) {
	for _, s := range []SargSpans{_EXACT_VALUED_SPANS, _EXACT_FULL_SPANS} {
		spans, exact, err := composeSargSpan([]SargSpans{s}, false, false)
		if err != nil {
			t.Fatal(err)
		}
		if exact || spans.Exact() {
			t.Errorf("%v: got exact %v (spans %v), want not exact", s, exact, spans.Exact())
		}
		if !s.Exact() {
			t.Errorf("%v: the static span was changed", s)
		}
	}
}

// MB-76084: a comparison with NULL or MISSING is never TRUE, so it gives an empty span,
// not e.g. (NULL, ∞), which is the span of IS VALUED. DNF folds such a comparison only
// where it is a condition by itself, not e.g. in the SATISFIES clause of an ANY, so the
// sarg is applied here without DNF.
func TestSargNullOrMissingBound(t *testing.T) {
	a := expression.NewField(expression.NewIdentifier("t"), expression.NewFieldName("a", false))
	zero := expression.NewConstant(0)
	// constants that are not folded when the query is planned, but whose value is NULL
	// (MB-76118): TRUNC("null") and TONUMBER("number")
	truncTypeNull := expression.NewTrunc(expression.NewType(expression.NULL_EXPR))
	toNumberTypeOne := expression.NewToNumber(expression.NewType(expression.NewConstant(1)))

	empty := []struct {
		name string
		pred expression.Expression
	}{
		{"a > NULL", expression.NewLT(expression.NULL_EXPR, a)},
		{"a >= NULL", expression.NewLE(expression.NULL_EXPR, a)},
		{"a < NULL", expression.NewLT(a, expression.NULL_EXPR)},
		{"a <= MISSING", expression.NewLE(a, expression.MISSING_EXPR)},
		{"a = NULL", expression.NewEq(a, expression.NULL_EXPR)},
		{"MISSING = a", expression.NewEq(expression.MISSING_EXPR, a)},
		{"a >= NULL AND a <= 0", expression.NewAnd(expression.NewLE(expression.NULL_EXPR, a),
			expression.NewLE(a, zero))},
		{"a > TRUNC(TYPE(NULL))", expression.NewLT(truncTypeNull, a)},
		{"a >= TRUNC(TYPE(NULL))", expression.NewLE(truncTypeNull, a)},
		{"a = TRUNC(TYPE(NULL))", expression.NewEq(a, truncTypeNull)},
		{"a > TONUMBER(TYPE(1))", expression.NewLT(toNumberTypeOne, a)},
	}
	for _, c := range empty {
		t.Run(c.name, func(t *testing.T) {
			got, _, err := sargFor(c.pred, nil, a, false, false, nil, nil, false, false, false, false, "", false, 0, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got != _EMPTY_SPANS {
				t.Errorf("got %v, want empty spans", got)
			}
		})
	}

	// a bound that is not known when the plan is made is not taken for NULL or MISSING
	for _, pred := range []expression.Expression{
		expression.NewLT(zero, a),
		expression.NewLT(algebra.NewNamedParameter("p"), a),
	} {
		got, _, err := sargFor(pred, nil, a, false, false, nil, nil, false, false, false, false, "", false, 0, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got == nil || got == _EMPTY_SPANS {
			t.Errorf("%v: got %v, want a span", pred, got)
		}
	}
}

// MB-76120: comparing with an array or object compares the elements, and is NULL when they
// compare as NULL before they differ, e.g. [null, 1] < [1, 1], though the index collates NULL
// as the lowest value. So the span of a range with such a bound is not exact; otherwise an
// aggregate is pushed to the index with no Filter, and counts such values.
func TestSargNestedCompareBoundNotExact(t *testing.T) {
	a := expression.NewField(expression.NewIdentifier("t"), expression.NewFieldName("a", false))
	arr := expression.NewArrayConstruct(expression.NewConstant(1), expression.NewConstant(1))
	obj := expression.NewObjectConstruct(map[expression.Expression]expression.Expression{
		expression.NewConstant("x"): expression.NewConstant(1)})
	param := algebra.NewNamedParameter("p")

	cases := []struct {
		name  string
		pred  expression.Expression
		exact bool
	}{
		{"a < [1, 1]", expression.NewLT(a, arr), false},
		{"a > [1, 1]", expression.NewLT(arr, a), false},
		{"a <= {\"x\": 1}", expression.NewLE(a, obj), false},
		{"a >= [1]", expression.NewLE(expression.NewArrayConstruct(expression.NewConstant(1)), a), false},
		{"a >= [1, 1] AND a <= [2]", expression.NewAnd(expression.NewLE(arr, a),
			expression.NewLE(a, expression.NewArrayConstruct(expression.NewConstant(2)))), false},
		{"a < 5", expression.NewLT(a, expression.NewConstant(5)), true},
		// the span of IS ARRAY: an empty array or object has no elements to compare
		{"a >= [] AND a < {}", expression.NewAnd(expression.NewLE(expression.EMPTY_ARRAY_EXPR, a),
			expression.NewLT(a, expression.EMPTY_OBJECT_EXPR)), true},
		{"a >= {}", expression.NewLE(expression.EMPTY_OBJECT_EXPR, a), true},
		{"a < []", expression.NewLT(a, expression.EMPTY_ARRAY_EXPR), true}, // the upper bound of IS STRING
		{"a >= \"x\"", expression.NewLE(expression.NewConstant("x"), a), true},
		{"a > $p", expression.NewLT(param, a), true}, // the type of a parameter is not known
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _, err := sargFor(c.pred, nil, a, false, false, nil, nil, false, false, false, false, "", false, 0, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got == nil || got == _EMPTY_SPANS {
				t.Fatalf("got %v, want a span", got)
			}
			if got.Exact() != c.exact {
				t.Errorf("got exact %v, want %v (spans %v)", got.Exact(), c.exact, got)
			}
		})
	}
}

// MB-76120: an array or object that contains NULL or MISSING at any depth is never equal to
// anything, e.g. [1, null] = [1, null] is NULL, but the index matches it exactly. So =, IN and
// WITHIN leave out its point span.
func TestSargNullInEqualityConstant(t *testing.T) {
	a := expression.NewField(expression.NewIdentifier("t"), expression.NewFieldName("a", false))
	oneNull := expression.NewConstant([]interface{}{1, nil})
	objNull := expression.NewConstant(map[string]interface{}{"x": nil})
	nested := expression.NewConstant([]interface{}{[]interface{}{1}, map[string]interface{}{"y": []interface{}{nil}}})
	oneOne := expression.NewConstant([]interface{}{1, 1})
	two := expression.NewConstant([]interface{}{2})

	cases := []struct {
		name  string
		pred  expression.Expression
		spans int // 0: empty spans
	}{
		{"a = [1, null]", expression.NewEq(a, oneNull), 0},
		{"{\"x\": null} = a", expression.NewEq(objNull, a), 0},
		{"a = [[1], {\"y\": [null]}]", expression.NewEq(a, nested), 0},
		{"a = [1, 1]", expression.NewEq(a, oneOne), 1},
		{"a IN [[1, null], {\"x\": null}]", expression.NewIn(a, expression.NewArrayConstruct(oneNull, objNull)), 0},
		{"a IN [[1, null], [2]]", expression.NewIn(a, expression.NewArrayConstruct(oneNull, two)), 1},
		{"a WITHIN [[null]]", expression.NewWithin(a,
			expression.NewConstant([]interface{}{[]interface{}{nil}})), 0},
		{"a WITHIN [[1, null], [2]]", expression.NewWithin(a, expression.NewArrayConstruct(oneNull, two)), 3}, // 1, 2, [2]
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _, err := sargFor(c.pred, nil, a, false, false, nil, nil, false, false, false, false, "", false, 0, nil, &PrepareContext{})
			if err != nil {
				t.Fatal(err)
			}
			if c.spans == 0 {
				if got != _EMPTY_SPANS {
					t.Errorf("got %v, want empty spans", got)
				}
			} else if got == nil || got == _EMPTY_SPANS || got.Size() != c.spans {
				t.Errorf("got %v, want %d spans", got, c.spans)
			}
		})
	}
}

// MB-76036, MB-76095: NOT IN a subquery or a WITH variable can be TRUE for a NULL index key,
// since NULL IN [] is FALSE and a subquery may return no rows. Such a NOT IN must not get the
// span of IS VALUED, i.e. "k > null", which leaves out the NULL keys.
func TestSargNotInMayBeEmpty(t *testing.T) {
	cases := []struct {
		pred   string
		valued bool
	}{
		{"l.k NOT IN (SELECT RAW r.k FROM r)", false},
		{"NOT (l.k IN (SELECT RAW r.k FROM r))", false},
		{"l.k NOT IN (SELECT RAW r.k FROM r WHERE r.k = l.k)", false},
		{"l.k NOT IN []", false},
		{"l.k NOT IN $p", false},
		{"l.k NOT IN [1, 2]", true}, // NULL NOT IN [1, 2] is NULL
	}
	for _, c := range cases {
		t.Run(c.pred, func(t *testing.T) {
			pred, key := parseWhereAndKey(t, c.pred)
			got, _, err := sargFor(pred, nil, key, false, false, nil, nil, false, false, false, false, "", false, 0, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if (got == _VALUED_SPANS) != c.valued {
				t.Errorf("got %v, want valued spans %v", got, c.valued)
			}
		})
	}

	// a WITH variable, e.g. "WITH c AS (subquery) ... WHERE NOT l.k IN c"
	_, key := parseWhereAndKey(t, "TRUE")
	pred := expression.NewNot(expression.NewIn(key, expression.NewIdentifier("c")))
	got, _, err := sargFor(pred, nil, key, false, false, nil, nil, false, false, false, false, "", false, 0, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got == _VALUED_SPANS {
		t.Errorf("%v: got valued spans", pred)
	}
}
