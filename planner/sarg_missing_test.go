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

// IS NOT MISSING on an expression that is MISSING without the index key can use the index
func TestSargIsNotMissing(t *testing.T) {
	key := parseWhere(t, "l.x")
	for _, c := range []struct {
		pred  string
		spans SargSpans
	}{
		{"l.x IS NOT MISSING", _EXACT_FULL_SPANS},
		{"LOWER(l.x) IS NOT MISSING", _FULL_SPANS},
		{"l.x + 1 IS NOT MISSING", _FULL_SPANS},
		{"1 - l.x IS NOT MISSING", _FULL_SPANS},
		{"l.x.y IS NOT MISSING", _FULL_SPANS},
		{"l.x[0] IS NOT MISSING", _FULL_SPANS},
		{"TOSTRING(ABS(l.x)) IS NOT MISSING", _FULL_SPANS},
		{"l.y IS NOT MISSING", nil},
		{"IFMISSING(l.x, 1) IS NOT MISSING", nil},
		{"ENCODED_SIZE(l.x) IS NOT MISSING", nil},
		{"JSON_ENCODE(l.x) IS NOT MISSING", nil},
		{"TO_NUMBER(l.y, l.x) IS NOT MISSING", nil},
		{"[l.x] IS NOT MISSING", nil},
	} {
		pred := parseWhere(t, c.pred)
		ok, err := pred.Accept(&sargable{key: key})
		if err != nil {
			t.Fatalf("%s: %v", c.pred, err)
		}
		if ok.(bool) != (c.spans != nil) {
			t.Errorf("%s: sargable is %v", c.pred, ok)
		}
		r, err := pred.Accept(&sarg{key: key})
		if err != nil {
			t.Fatalf("%s: %v", c.pred, err)
		}
		spans, _ := r.(SargSpans)
		if spans != c.spans {
			t.Errorf("%s: got spans %v, expected %v", c.pred, spans, c.spans)
		}
	}
}
