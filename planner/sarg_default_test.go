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

// getDependsSpans() must return spans whenever sargable.defaultSargable() considers a
// predicate sargable, otherwise planning fails with "Sargable index not sarged" (MB-76096)
func TestGetDependsSpans(t *testing.T) {
	cases := []struct {
		pred  string
		spans SargSpans
	}{
		{"l.k = l.x + 1", _VALUED_SPANS},
		{"l.k = (l.x IS NULL)", _FULL_SPANS},     // propagates MISSING only
		{"(l.x IS NULL) = false", _FULL_SPANS},   // propagates MISSING only
		{"l.k < (l.x IS NOT NULL)", _FULL_SPANS}, // propagates MISSING only
		{"l.k = (l.x IS VALUED)", nil},           // propagates neither
		{"l.k = IFMISSINGORNULL(l.x, 1)", nil},   // propagates neither
		// a subquery not depending on the key does not prevent it (keyPropagates())
		{"l.k = l.x + ARRAY_LENGTH((SELECT RAW r.k FROM r))", _VALUED_SPANS},
		// a correlated subquery is not MISSING or NULL for a MISSING or NULL key (MB-76095)
		{"l.k = ARRAY_LENGTH((SELECT RAW r.k FROM r WHERE r.k = l.x))", nil},
	}

	key := parseWhere(t, "l.x")
	for _, c := range cases {
		pred := parseWhere(t, c.pred)
		s := &sargable{key: key}
		r, err := pred.Accept(s)
		if err != nil {
			t.Fatalf("sargable(%s): %v", c.pred, err)
		}
		spans, err := getDependsSpans(pred, key)
		if err != nil {
			t.Fatalf("getDependsSpans(%s): %v", c.pred, err)
		}
		if spans != c.spans {
			t.Errorf("getDependsSpans(%s): got %v, expected %v", c.pred, spans, c.spans)
		}
		if r.(bool) != (spans != nil) {
			t.Errorf("%s: sargable %v but getDependsSpans() returned %v", c.pred, r, spans)
		}
	}
}
