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
