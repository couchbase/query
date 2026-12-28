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
	"unicode"
	"unicode/utf8"

	"github.com/couchbase/query/value"
)

// MB-76685: LIKE_STOP and REGEXP_STOP, the high bound of the index span of a LIKE or
// REGEXP_LIKE with a parameter, must be the next character, not the last byte plus one.
func TestLikeStop(t *testing.T) {
	last := "\U0010ffff"
	for _, c := range []struct {
		prefix string
		want   value.Value
	}{
		{"", value.EMPTY_ARRAY_VALUE},
		{"abc", value.NewValue("abd")},
		{"a\x7f", value.NewValue("a\u0080")},
		{"\u00bf", value.NewValue("\u00c0")},
		{"\U0001f33f", value.NewValue("\U0001f340")},
		{"a" + last, value.NewValue("b")},
		{last, value.EMPTY_ARRAY_VALUE},
	} {
		for _, f := range []Expression{
			NewLikeStop(NewConstant(c.prefix + "%")),
			NewRegexpStop(NewConstant(c.prefix + ".*")),
		} {
			got, err := f.Evaluate(nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !got.EquivalentTo(c.want) {
				t.Errorf("%s: got %v, want %v", f, got, c.want)
			}
		}
	}
}

// MB-76685: the end of the range for a prefix must be valid UTF-8, and must be the lowest
// string that sorts after every string starting with the prefix.
func TestLikePrefixEnd(t *testing.T) {
	last := string(unicode.MaxRune)
	for _, c := range []struct {
		prefix, end string
		ok          bool
	}{
		{"", "", false},
		{"abc", "abd", true},
		{"a\x7f", "a\u0080", true},
		{"\u00bf", "\u00c0", true},
		{"\u07ff", "\u0800", true},
		{"\ud7ff", "\ue000", true},
		{"\uffff", "\U00010000", true},
		{"\U0001f33f", "\U0001f340", true},
		{"a" + last, "b", true},
		{"a" + last + last, "b", true},
		{last, "", false},
		{last + last, "", false},
	} {
		if end, ok := LikePrefixEnd(c.prefix); end != c.end || ok != c.ok {
			t.Errorf("%q: got %q, %v, want %q, %v", c.prefix, end, ok, c.end, c.ok)
		}
	}

	// every character but the last one: the end is the next character
	prev := ""
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		s := string(r)
		if r > 0 {
			end, ok := LikePrefixEnd("x" + prev)
			if !ok || end != "x"+s || end <= "x"+prev+last {
				t.Fatalf("%q: got %q, %v, want %q", "x"+prev, end, ok, "x"+s)
			}
		}
		prev = s
	}
}
