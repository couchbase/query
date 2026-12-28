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

// MB-76685: LIKE with a literal prefix implies a comparison, e.g. in the WHERE of an index, only if every
// string with the prefix is in its range, whatever the last character of the prefix is.
func TestSubsetLikeNonASCII(t *testing.T) {
	for _, c := range []struct {
		prefix, bound string
		want          bool
	}{
		{"ab", "ac", true},
		{"ab", "ab", false},
		{"a\x7f", "a\u0080", true},
		{"a\x7f", "a\x7f", false},
		{"\u00bf", "\u00c0", true},
		{"\u00bf", "\u00bf", false},
		{"\U0001f33f", "\U0001f340", true},
		{"\U0001f33f", "\ufffd", false},
		{"\U0001f33f", "\U0001f33f", false},
	} {
		like := expression.NewLike(field("b"), expression.NewConstant(c.prefix+"%"), expression.DEFAULT_ESCAPE_EXPR)
		lt := expression.NewLT(field("b"), expression.NewConstant(c.bound))
		if got := SubsetOf(like, lt); got != c.want {
			t.Errorf("%s implies %s: got %v, want %v", like, lt, got, c.want)
		}
	}
}
