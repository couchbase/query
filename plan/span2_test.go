//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package plan

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/expression"
)

type rangeKeyIndex struct {
	datastore.Index
	keys expression.Expressions
}

func (this *rangeKeyIndex) RangeKey() expression.Expressions {
	return this.keys
}

// MB-76160: marshalling an index scan sets the information-only IndexKey on copies of its
// spans, and does not change the scan's own spans: a static span is shared by the
// planner, and replacing it with a non-static copy defeats the planner's HasStatic()
// checks before it changes a span.
func TestRangeIndexKeySpans(t *testing.T) {
	b := expression.NewField(expression.NewIdentifier("t"), expression.NewFieldName("b", false))
	index := &rangeKeyIndex{keys: expression.Expressions{b}}

	static := NewStaticSpan2(nil, Ranges2{NewRange2(expression.NULL_EXPR, nil, datastore.NEITHER,
		-1, -1, 0)}, true)
	dynamic := NewSpan2(nil, Ranges2{NewRange2(expression.NewConstant(1), expression.NewConstant(5),
		datastore.BOTH, -1, -1, 0)}, false)
	spans := Spans2{static, dynamic}

	for i := 0; i < 2; i++ {
		out := rangeIndexKeySpans(spans, index)
		if len(out) != len(spans) {
			t.Fatalf("got %d spans, want %d", len(out), len(spans))
		}
		for n, s := range out {
			if s == spans[n] || s.Ranges[0] == spans[n].Ranges[0] {
				t.Errorf("span %d: not a copy", n)
			}
			if s.Ranges[0].IndexKey != b.String() {
				t.Errorf("span %d: got index key %q, want %q", n, s.Ranges[0].IndexKey, b.String())
			}
		}
		bytes, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(bytes), `"index_key":"`) {
			t.Errorf("index_key not marshalled: %s", bytes)
		}
	}

	if spans[0] != static || spans[1] != dynamic {
		t.Errorf("the scan's spans were replaced")
	}
	if !static.Static || static.Ranges[0].IndexKey != "" || dynamic.Ranges[0].IndexKey != "" {
		t.Errorf("the scan's spans were changed: static %v, index keys %q %q", static.Static,
			static.Ranges[0].IndexKey, dynamic.Ranges[0].IndexKey)
	}
}

// MB-76160: include spans are marshalled the same way, with include_key: the scan's own
// include spans, which can be the planner's shared static spans, are not changed.
func TestIncludeKeySpans(t *testing.T) {
	c := expression.NewField(expression.NewIdentifier("t"), expression.NewFieldName("c", false))

	static := NewStaticSpan2(nil, Ranges2{NewRange2(expression.NULL_EXPR, nil, datastore.NEITHER,
		-1, -1, 0)}, true)
	spans := Spans2{static}

	for i := 0; i < 2; i++ {
		out := includeKeySpans(spans, expression.Expressions{c})
		if out[0] == static || out[0].Ranges[0] == static.Ranges[0] {
			t.Errorf("not a copy")
		}
		bytes, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(bytes), `"include_key":"`) || strings.Contains(string(bytes), `"index_key"`) {
			t.Errorf("include_key not marshalled: %s", bytes)
		}
	}

	rg := static.Ranges[0]
	if spans[0] != static || !static.Static || rg.IndexKey != "" || rg.HasFlag(RANGE_IS_INCLUDE_KEY) {
		t.Errorf("the scan's include spans were changed: static %v, index key %q, include flag %v",
			static.Static, rg.IndexKey, rg.HasFlag(RANGE_IS_INCLUDE_KEY))
	}
}
