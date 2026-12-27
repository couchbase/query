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

// REGEXP_LIKE() and CONTAINS_TOKEN_REGEXP() match all of the string or token (MB-76588)
func TestRegexpLikeFull(t *testing.T) {
	for _, c := range []struct {
		s, pattern string
		expected   bool
	}{
		{"order1", "draft|1", false}, {"1order", "draft|1", false}, {"order1", "(draft|1)", false}, {"1", "draft|1", true},
		{"draft", "draft|1", true}, {"ab", "ab|cd", true}, {"cd", "ab|cd", true}, {"abx", "ab|cd", false}, {"xcd", "ab|cd", false},
		{"abcd", "ab|abcd", true}, {"ab", "^ab$", true}, {"ab", "^ab$|x", true}, {"ab", "\\Qab", true}, {"ab", "x|\\Qab", true},
		{"aB", "(?i)ab|cd", true}, {"CD", "(?i)ab|cd", true}, {"", "|a", true}, {"b", "|a", false}, {"abc", "ab.*", true},
	} {
		for _, constant := range []bool{true, false} {
			first, pattern := Expression(NewIdentifier("s")), Expression(NewIdentifier("p"))
			if constant {
				pattern = NewConstant(c.pattern)
			}
			item := value.NewValue(map[string]any{"s": c.s, "p": c.pattern})
			for _, f := range []Function{NewRegexpLike(first, pattern), NewContainsTokenRegexp(first, pattern)} {
				if _, ok := f.(*ContainsTokenRegexp); ok && c.s == "" {
					continue // no tokens
				}
				rv, err := f.Evaluate(item, nil)
				if err != nil || rv.Truth() != c.expected {
					t.Errorf("%s: %v: expected %v, actual %v %v", f, item, c.expected, rv, err)
				}
			}
		}
	}
	if _, err := NewRegexpLike(NewConstant("a"), NewConstant("a)|(b")).Evaluate(nil, nil); err == nil {
		t.Errorf("invalid pattern is accepted")
	}
}
