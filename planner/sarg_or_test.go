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
