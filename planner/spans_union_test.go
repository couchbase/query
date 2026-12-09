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

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/plan"
)

// MB-76033: a full span (IS NOT MISSING on the leading key) starts at NULL, so in an OR it
// covers every other span except one that includes MISSING on the leading key, which an
// index key with INCLUDE MISSING has, e.g. (t.b = "") on an index (a INCLUDE MISSING, b).
func TestUnionSpansFullAndMissing(t *testing.T) {
	rng := func(low, high expression.Expression, incl datastore.Inclusion) *plan.Range2 {
		return plan.NewRange2(low, high, incl, OPT_SELEC_NOT_AVAIL, OPT_SELEC_NOT_AVAIL, 0)
	}
	empty := expression.NewConstant("")
	// a: whole range (MISSING included), b = ""
	missingSpan := func() *TermSpans {
		return NewTermSpans(plan.NewSpan2(nil, plan.Ranges2{rng(nil, nil, datastore.NEITHER),
			rng(empty, empty, datastore.BOTH)}, true))
	}
	// a IS MISSING
	isMissingSpan := func() *TermSpans {
		return NewTermSpans(plan.NewSpan2(nil, plan.Ranges2{rng(nil, expression.NULL_EXPR, datastore.NEITHER)}, true))
	}
	// a >= 1
	valueSpan := func() *TermSpans {
		return NewTermSpans(plan.NewSpan2(nil, plan.Ranges2{rng(expression.NewConstant(1), nil, datastore.LOW)}, true))
	}

	cases := []struct {
		name  string
		spans SargSpans
		full  SargSpans // the full span, if it is expected alone
		size  int       // otherwise the number of spans, the full span and those including MISSING
	}{
		{"exact full and span including MISSING", NewUnionSpans(missingSpan(), _EXACT_FULL_SPANS), nil, 2},
		{"span including MISSING and full", NewUnionSpans(_FULL_SPANS, missingSpan()), nil, 2},
		{"exact full, span including MISSING and other", NewUnionSpans(valueSpan(), _EXACT_FULL_SPANS, missingSpan()), nil, 2},
		{"exact full and IS MISSING", NewUnionSpans(_EXACT_FULL_SPANS, isMissingSpan()), nil, 2},
		{"exact full and value span", NewUnionSpans(valueSpan(), _EXACT_FULL_SPANS), _EXACT_FULL_SPANS, 1},
		{"full and value span", NewUnionSpans(valueSpan(), _FULL_SPANS), _FULL_SPANS, 1},
		{"term spans: full and span including MISSING",
			NewTermSpans(_EXACT_FULL_SPAN.Copy(), missingSpan().spans[0]), nil, 2},
		{"term spans: full and value span", NewTermSpans(valueSpan().spans[0], _EXACT_FULL_SPAN.Copy()),
			_EXACT_FULL_SPANS, 0},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rv := c.spans.Streamline()
			if c.full != nil {
				if rv.String() != c.full.String() {
					t.Errorf("got %v, want %v", rv, c.full)
				}
				return
			}
			if rv.Size() != c.size {
				t.Fatalf("got %v, want %d spans", rv, c.size)
			}
			if !spansIncludeMissing(rv) {
				t.Errorf("got %v: the span including MISSING is lost", rv)
			}
		})
	}
}
