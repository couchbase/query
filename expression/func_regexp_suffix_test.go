//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"testing"

	"github.com/couchbase/query/value"
)

// REGEXP_LIKE() is TRUE for a string only if it is TRUE for one of its suffixes with REGEXP_SUFFIX() of the pattern.
func TestRegexpSuffix(t *testing.T) {
	elements := []string{"a", "b", ".", "\\.", "*", "?", "(", ")", "[ab]", "|", "\\w+", "^", "$", "\\b", "(?i)", "🌿"}
	strs := []string{""}
	for start, n := 0, 0; n < 4; n++ {
		end := len(strs)
		for ; start < end; start++ {
			for _, e := range []string{"a", "b", ".", "\n", "🌿"} {
				strs = append(strs, strs[start]+e)
			}
		}
	}
	patterns := []string{".*abc", "[xyz]abc", "\\d+abc", "🌿*abc", "(?s).*ab", "(a|b)c", "a|bc"}
	first := len(patterns)
	for _, e1 := range elements {
		for _, e2 := range elements {
			for _, e3 := range elements {
				patterns = append(patterns, e1+e2+e3)
			}
		}
	}
	for i, p := range patterns {
		pattern := NewConstant(p)
		if _, err := NewRegexpLike(EMPTY_STRING_EXPR, pattern).Evaluate(nil, nil); err != nil {
			continue
		}
		suffix, err := NewRegexpSuffix(pattern).Evaluate(nil, nil)
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		if i >= first && i%3 != 0 {
			continue // enough
		}
		full, part := NewRegexpLike(NewIdentifier("s"), pattern), NewRegexpLike(NewIdentifier("s"), NewConstant(suffix))
		like := func(e Expression, s string) bool {
			rv, err := e.Evaluate(value.NewValue(map[string]any{"s": s}), nil)
			if err != nil {
				t.Fatalf("%s: %s: %v", p, e, err)
			}
			return rv.Truth()
		}
		for _, s := range strs[1:] {
			if !like(full, s) {
				continue
			}
			found := false
			for i := range s {
				if found = like(part, s[i:]); found {
					break
				}
			}
			if !found {
				t.Errorf("pattern %q, suffix %v: %q is not found", p, suffix, s)
				break
			}
		}
	}
	for p, want := range map[string]string{"abc.*": "abc.*", ".*abc": "abc", "[xyz]abc": "abc", "🌿*abc": "abc",
		"abc|abd": "abc|abd", ".*(?:abc|abd)": "ab[cd]", "abc|xyz": "(?s:.*)", "\\Qab": "(?s:.*)"} {
		if rv, err := NewRegexpSuffix(NewConstant(p)).Evaluate(nil, nil); err != nil || rv.ToString() != want {
			t.Errorf("%s: expected %s, actual %v %v", p, want, rv, err)
		}
	}
}
