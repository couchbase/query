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
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/expression"
)

// MB-76033: past the span limit, an OR on one index key skips the spans of its remaining
// arms and takes the full span to cover them. The full span starts at NULL, so when an arm
// (kept or skipped) includes MISSING, on an index key with INCLUDE MISSING, the OR must give
// the whole span instead. The limit is lowered to 2 here.
func TestSargOrFanoutMissing(t *testing.T) {
	saved := orSpanFanout
	defer func() { orSpanFanout = saved }()
	orSpanFanout = func(bool) int { return 2 }

	a := expression.NewField(expression.NewIdentifier("t"), expression.NewFieldName("a", false))
	eq := func(n int) expression.Expression { return expression.NewEq(a, expression.NewConstant(n)) }
	// a span that includes MISSING but is not one of the static spans (_MISSING_SPANS)
	missingOr := func() expression.Expression { return expression.NewOr(expression.NewIsMissing(a), eq(1)) }

	whole := _WHOLE_SPANS.Copy()
	whole.SetExact(false)

	cases := []struct {
		name string
		pred expression.Expression
		want SargSpans
	}{
		{"arm with MISSING kept", expression.NewOr(missingOr(), eq(2), eq(3), eq(4)), whole},
		{"arm with MISSING skipped", expression.NewOr(eq(2), eq(3), eq(4), missingOr()), whole},
		{"IS MISSING skipped", expression.NewOr(eq(2), eq(3), eq(4), expression.NewIsMissing(a)), whole},
		{"no MISSING", expression.NewOr(eq(2), eq(3), eq(4)), _FULL_SPANS},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, exact, err := sargFor(c.pred, nil, a, false, false, nil, nil, false, true,
				false, false, "", false, 0, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got.String() != c.want.String() || exact {
				t.Errorf("got %v (exact %v), want %v (not exact)", got, exact, c.want)
			}
		})
	}
}

// MB-76372: an OR arm that ANDs a condition on the index key with a condition that references
// no keyspace, e.g. (IS_STRING(t.a) AND ($1 = $2)) in the ticket, must not give exact spans:
// the second condition is not part of the spans and is not caught by covering checks, so
// LIMIT/OFFSET must not be applied before the filter. The test uses t.a = "x" in place of
// IS_STRING(t.a), which needs a prepare context to give exact spans.
func TestSargOrParamOnlyArm(t *testing.T) {
	a := expression.NewField(expression.NewIdentifier("t"), expression.NewFieldName("a", false))
	b := expression.NewField(expression.NewIdentifier("t"), expression.NewFieldName("b", false))
	// a condition on the index key that gives exact spans
	keyEq := func() expression.Expression { return expression.NewEq(a, expression.NewConstant("x")) }
	orArm := func(cond expression.Expression) expression.Expression {
		return expression.NewOr(expression.NewEq(a, expression.NewConstant(-1)),
			expression.NewAnd(keyEq(), cond))
	}
	keyspaceNames := map[string]string{"t": "t"}
	// an inline UDF parameter, flagged as the formalizer flags it
	udfParam := func() expression.Expression {
		p := expression.NewIdentifier("p")
		p.SetBindingVariable(true)
		p.SetStaticVariable(true)
		p.SetFuncVariable(true)
		return p
	}
	// a keyspace-free ANY whose only binding variable is its own
	ownAny := func() expression.Expression {
		x := expression.NewIdentifier("x")
		x.SetBindingVariable(true)
		return expression.NewAny(expression.Bindings{expression.NewSimpleBinding("x",
			expression.NewArrayConstruct(expression.NewConstant(1), expression.NewConstant(2)))},
			expression.NewEq(x, algebra.NewPositionalParameter(1)))
	}

	cases := []struct {
		name          string
		pred          expression.Expression
		keyspaceNames map[string]string
		exact         bool
	}{
		{"positional parameters", orArm(expression.NewEq(algebra.NewPositionalParameter(1),
			algebra.NewPositionalParameter(2))), keyspaceNames, false},
		{"named parameters", orArm(expression.NewEq(algebra.NewNamedParameter("p"),
			algebra.NewNamedParameter("q"))), keyspaceNames, false},
		{"RANDOM()", orArm(expression.NewGT(expression.NewRandom(), expression.NewConstant(0.5))),
			keyspaceNames, false},
		{"inline UDF parameter", orArm(expression.NewEq(udfParam(), expression.NewConstant(1))),
			keyspaceNames, false},
		{"ANY with its own variable", orArm(ownAny()), keyspaceNames, false},
		{"parameters, no keyspace names", orArm(expression.NewEq(algebra.NewPositionalParameter(1),
			algebra.NewPositionalParameter(2))), nil, false},
		{"constant TRUE", orArm(expression.NewConstant(true)), keyspaceNames, true},
		{"constant TRUE, no keyspace names", orArm(expression.NewConstant(true)), nil, true},
		// a condition on another field is caught by covering checks later on
		{"condition on another field", orArm(expression.NewEq(b, expression.NewConstant(1))),
			keyspaceNames, true},
		{"no parameters", expression.NewOr(expression.NewEq(a, expression.NewConstant(-1)), keyEq()),
			keyspaceNames, true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, exact, err := sargFor(c.pred, nil, a, false, false, nil, c.keyspaceNames, false, false,
				false, false, "", false, 0, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got == nil || got.Size() == 0 {
				t.Fatalf("got no spans")
			}
			if exact != c.exact || got.Exact() != c.exact {
				t.Errorf("got %v (exact %v, spans exact %v), want exact %v", got, exact,
					got.Exact(), c.exact)
			}
		})
	}
}

// MB-76372: a whole filter that references no keyspace is normally separated as a constant
// filter by the expression classifier, but if one reaches getSargSpans() it must not be
// reported as exact.
func TestSargSpansConstPred(t *testing.T) {
	a := expression.NewField(expression.NewIdentifier("t"), expression.NewFieldName("a", false))
	keys := datastore.IndexKeys{&datastore.IndexKey{Expr: a}}
	keyspaceNames := map[string]string{"t": "t"}

	cases := []struct {
		name  string
		pred  expression.Expression
		exact bool
	}{
		{"parameters", expression.NewEq(algebra.NewPositionalParameter(1),
			algebra.NewPositionalParameter(2)), false},
		{"RANDOM()", expression.NewGT(expression.NewRandom(), expression.NewConstant(0.5)), false},
		{"constant TRUE", expression.NewConstant(true), true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, exact, err := getSargSpans(c.pred, nil, &indexEntry{}, keys, false, nil, false,
				false, false, nil, keyspaceNames, false, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if exact != c.exact {
				t.Errorf("got exact %v, want exact %v", exact, c.exact)
			}
		})
	}
}

// MB-76372: a term on a binding variable references no keyspace, but it is on the array
// index key and must not lose exact spans, e.g. v.x = 2 in
// ANY v IN t.arr SATISFIES v.y = 1 AND v.x = 2 END sarged against the key v.y. A term in
// SATISFIES that references neither a keyspace nor a binding variable still does.
func TestSargBindingVariable(t *testing.T) {
	v := expression.NewIdentifier("v")
	v.SetBindingVariable(true)
	field := func(name string) expression.Expression {
		return expression.NewField(v, expression.NewFieldName(name, false))
	}
	y := field("y")
	keyspaceNames := map[string]string{"t": "t"}
	// ANY x IN [1, 2] SATISFIES x = $1 END: x is its own, no free binding variable
	ownAny := func() expression.Expression {
		x := expression.NewIdentifier("x")
		x.SetBindingVariable(true)
		return expression.NewAny(expression.Bindings{expression.NewSimpleBinding("x",
			expression.NewArrayConstruct(expression.NewConstant(1), expression.NewConstant(2)))},
			expression.NewEq(x, algebra.NewPositionalParameter(1)))
	}
	// ANY w IN v.arr SATISFIES w = 2 END: w is its own, v is free
	nestedAny := func() expression.Expression {
		w := expression.NewIdentifier("w")
		w.SetBindingVariable(true)
		return expression.NewAny(expression.Bindings{expression.NewSimpleBinding("w", field("arr"))},
			expression.NewEq(w, expression.NewConstant(2)))
	}

	cases := []struct {
		name  string
		pred  expression.Expression
		exact bool
	}{
		{"term on binding variable", expression.NewAnd(expression.NewEq(y, expression.NewConstant(1)),
			expression.NewEq(field("x"), expression.NewConstant(2))), true},
		{"nested ANY on binding variable", expression.NewAnd(expression.NewEq(y, expression.NewConstant(1)),
			nestedAny()), true},
		{"nested ANY with its own variable", expression.NewAnd(expression.NewEq(y, expression.NewConstant(1)),
			ownAny()), false},
		{"parameters", expression.NewAnd(expression.NewEq(y, expression.NewConstant(1)),
			expression.NewEq(algebra.NewPositionalParameter(1), algebra.NewPositionalParameter(2))),
			false},
		{"RANDOM()", expression.NewAnd(expression.NewEq(y, expression.NewConstant(1)),
			expression.NewGT(expression.NewRandom(), expression.NewConstant(0.5))), false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, exact, err := sargFor(c.pred, nil, y, false, false, nil, keyspaceNames, false, false,
				true, false, "", false, 0, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got == nil || got.Size() == 0 {
				t.Fatalf("got no spans")
			}
			if exact != c.exact || got.Exact() != c.exact {
				t.Errorf("got %v (exact %v, spans exact %v), want exact %v", got, exact,
					got.Exact(), c.exact)
			}
		})
	}
}

// a stand-in for a subquery: only its correlated references are looked at
type correlatedSubquery struct {
	expression.Subquery
	correlation map[string]uint32
}

func (this *correlatedSubquery) GetCorrelation() map[string]uint32 {
	return this.correlation
}

// MB-76372: a subquery's own variables (e.g. of an ANY inside it) are not in its correlation,
// and do not exempt a keyspace-free predicate; a correlated reference to a (non-static) binding
// variable that is free in the predicate does.
func TestFreeBindingVariableSubquery(t *testing.T) {
	sub := func(correlation map[string]uint32) expression.Expression {
		return &correlatedSubquery{correlation: correlation}
	}
	variable := uint32(expression.IDENT_IS_VARIABLE)
	static := uint32(expression.IDENT_IS_VARIABLE | expression.IDENT_IS_STATIC_VAR |
		expression.IDENT_IS_FUNC_VAR)

	cases := []struct {
		name  string
		expr  expression.Expression
		bound map[string]bool
		want  bool
	}{
		{"not correlated", sub(nil), nil, false},
		{"correlated to a keyspace", sub(map[string]uint32{"t": uint32(expression.IDENT_IS_KEYSPACE)}),
			nil, false},
		{"correlated to an inline UDF parameter", sub(map[string]uint32{"p": static}), nil, false},
		{"correlated to a free binding variable", sub(map[string]uint32{"v": variable}), nil, true},
		{"correlated to a bound binding variable", sub(map[string]uint32{"v": variable}),
			map[string]bool{"v": true}, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := hasFreeBindingVariable(c.expr, c.bound); got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// MB-76372: for a non-array index key, a free binding variable comes from an enclosing scope,
// e.g. ANY v IN t.arr SATISFIES EXISTS (SELECT ... FROM s WHERE s.a = 0 OR (s.a = 1 AND v = 2))
// END while planning the subquery: v is a fixed value for the scan of s, like a parameter, so
// the OR arm does not give exact spans. For an array index key, a term on the binding variable
// of the ANY being sarged keeps exact spans (see TestSargBindingVariable).
func TestSargOuterBindingVariable(t *testing.T) {
	a := expression.NewField(expression.NewIdentifier("s"), expression.NewFieldName("a", false))
	v := expression.NewIdentifier("v")
	v.SetBindingVariable(true)
	pred := expression.NewOr(expression.NewEq(a, expression.NewConstant(0)),
		expression.NewAnd(expression.NewEq(a, expression.NewConstant(1)),
			expression.NewEq(v, expression.NewConstant(2))))

	got, exact, err := sargFor(pred, nil, a, false, false, nil, map[string]string{"s": "s"}, false,
		false, false, false, "", false, 0, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Size() == 0 {
		t.Fatalf("got no spans")
	}
	if exact || got.Exact() {
		t.Errorf("got %v (exact %v, spans exact %v), want not exact", got, exact, got.Exact())
	}
}
