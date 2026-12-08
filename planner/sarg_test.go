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
