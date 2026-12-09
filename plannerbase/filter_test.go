//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package plannerbase

import (
	"testing"

	"github.com/couchbase/query/expression"
)

// MB-76112: a term of the ON-clause of an outer join is not a postjoin filter, even when it
// is never TRUE. Applied after the join, it would drop every outer document without a match.
func TestIsPostjoinFilterNeverTrue(t *testing.T) {
	field := func(ks, name string) expression.Expression {
		return expression.NewField(expression.NewIdentifier(ks), expression.NewFieldName(name, false))
	}
	rx := func() expression.Expression { return field("r", "x") }
	join := func() expression.Expression { return expression.NewEq(field("r", "k"), field("l", "k")) }
	ks := map[string]string{"r": "r"}

	// a filter as the classifier makes it from a term of the ON-clause: DNF applied
	onclauseFilter := func(term expression.Expression) *Filter {
		fltr := term.Copy()
		dnf := NewDNF(fltr, true, false)
		fltr, err := dnf.Map(fltr)
		if err != nil {
			t.Fatal(err)
		}
		return NewFilter(fltr, term, ks, ks, true, false)
	}

	for _, term := range []expression.Expression{
		expression.NewNot(expression.NewEq(rx(), expression.NULL_EXPR)),
		expression.NewEq(rx(), expression.NULL_EXPR),
		expression.NewEq(rx(), expression.MISSING_EXPR),
		expression.NewNot(expression.NewLike(rx(), expression.NULL_EXPR)),
		expression.NewLT(expression.NewConstant(5), rx()),
	} {
		onclause := expression.NewAnd(join(), term)
		if onclauseFilter(term).IsPostjoinFilter(onclause, true) {
			t.Errorf("%v: postjoin filter of ON %v", term, onclause)
		}
	}

	// r.x BETWEEN NULL AND 0 gives r.x >= NULL (with the BETWEEN as its original
	// expression) and the derived r.x <= 0
	between := expression.NewBetween(rx(), expression.NULL_EXPR, expression.NewConstant(0))
	ge := expression.NewGE(rx(), expression.NULL_EXPR)
	ge.SetExprFlag(expression.EXPR_DERIVED_RANGE1)
	le := expression.NewLE(rx(), expression.NewConstant(0))
	le.SetExprFlag(expression.EXPR_DERIVED_RANGE2)
	onclause := expression.NewAnd(join(), between)
	for _, fl := range []*Filter{
		NewFilter(ge, between, ks, ks, true, false),
		NewFilter(le, nil, ks, ks, true, false),
	} {
		if fl.IsPostjoinFilter(onclause, true) {
			t.Errorf("%v: postjoin filter of ON %v", fl.FltrExpr(), onclause)
		}
	}

	// a filter from the ON-clause of a later join is still a postjoin filter, also when
	// both it and a term of the current ON-clause are NULL
	onclause = expression.NewAnd(join(), expression.NewNot(expression.NewEq(rx(), expression.NULL_EXPR)))
	for _, later := range []expression.Expression{
		expression.NewEq(field("r", "z"), expression.NewConstant(1)),
		expression.NewEq(field("r", "z"), expression.NULL_EXPR),
	} {
		if !onclauseFilter(later).IsPostjoinFilter(onclause, true) {
			t.Errorf("%v: not a postjoin filter of ON %v", later, onclause)
		}
	}
}
