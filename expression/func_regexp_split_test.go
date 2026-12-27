//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import "testing"

// MB-76524
func TestRegexpMatchesSplit(t *testing.T) {
	for _, c := range []struct {
		s, pattern, matches, split string
	}{
		{"abc", "x", `[]`, `[]`},
		{"", "x", `[]`, `[]`},
		{"", "", ``, `[]`},
		{"abc", "", ``, `["a","b","c"]`},
		{"abc", "x*", ``, `["a","b","c"]`},
		{"a,b", ",", ``, `["a","b"]`},
		{"a,b,", ",", ``, `["a","b",""]`},
		{"a,b,", ",*", ``, `["a","b",""]`},
		{",a", ",", ``, `["","a"]`},
		{",", ",", ``, `["",""]`},
		{",,", ",", ``, `["","",""]`},
		{"🌿,🌿,", ",", ``, `["🌿","🌿",""]`},
	} {
		s, pattern := NewConstant(c.s), NewConstant(c.pattern)
		if rv, err := NewRegexpSplit(s, pattern).Evaluate(nil, nil); err != nil || rv.String() != c.split {
			t.Errorf("split %q %q: expected %s, actual %v %v", c.s, c.pattern, c.split, rv, err)
		}
		rv, err := NewRegexpMatches(s, pattern).Evaluate(nil, nil)
		if err != nil {
			t.Errorf("matches %q %q: %v", c.s, c.pattern, err)
		} else if c.matches == `[]` && rv.String() != c.matches {
			t.Errorf("matches %q %q: expected %s, actual %v", c.s, c.pattern, c.matches, rv)
		}
		// the same as SPLIT() if the separator is not empty and is found
		if c.pattern == "," {
			if split, err := NewSplit(s, pattern).Evaluate(nil, nil); err != nil || split.String() != c.split {
				t.Errorf("SPLIT() %q %q: %v %v", c.s, c.pattern, split, err)
			}
		}
	}
}
