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

// MB-76160: covering the spans of the inner index scan of a nested-loop join does not
// change them: a static span is shared by the planner, and so is its range when appended
// to a composite span. A span or range whose expressions change is copied.
func TestCoverJoinSpans(t *testing.T) {
	x := expression.NewField(expression.NewIdentifier("l"), expression.NewFieldName("x", false))
	y := expression.NewField(expression.NewIdentifier("l"), expression.NewFieldName("y", false))
	coverer := expression.NewCoverer(expression.Covers{expression.NewCover(x),
		expression.NewCover(y)}, nil)

	// e.g. IS NOT NULL on the key
	valued := NewRange2(expression.NULL_EXPR, nil, datastore.NEITHER, -1, -1, 0)
	static := NewStaticSpan2(nil, Ranges2{valued}, true)
	// e.g. r.c1 = l.x AND r.c2 IS NOT NULL on an index (c1, c2)
	eqX := NewRange2(x, x, datastore.BOTH, -1, -1, 0)
	composite := NewSpan2(nil, Ranges2{eqX, valued}, true)
	seek := NewSpan2(expression.Expressions{y}, nil, false)
	// an expression on l.x: the mappers cover l.x in place in the same Add
	xPlus1 := expression.NewAdd(x, expression.NewConstant(1))
	inPlace := NewSpan2(nil, Ranges2{NewRange2(xPlus1, xPlus1, datastore.BOTH, -1, -1, 0)}, true)
	inPlaceRange := inPlace.Ranges[0]
	spans := Spans2{static, composite, seek, inPlace}

	out, err := coverJoinSpans(coverer, nil, spans)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(spans) {
		t.Fatalf("got %d spans, want %d", len(out), len(spans))
	}

	// constants only: not copied
	if out[0] != static {
		t.Errorf("static span copied")
	}

	cs := out[1]
	if cs == composite || cs.Static {
		t.Errorf("composite span not copied")
	} else {
		if cs.Ranges[0] == eqX || !isCover(cs.Ranges[0].Low, x) || !isCover(cs.Ranges[0].High, x) {
			t.Errorf("range not covered: %v %v", cs.Ranges[0].Low, cs.Ranges[0].High)
		}
		if cs.Ranges[1] != valued {
			t.Errorf("static range copied")
		}
	}

	ss := out[2]
	if ss == seek || !isCover(ss.Seek[0], y) {
		t.Errorf("seek not covered: %v", ss.Seek)
	}

	// l.x is covered, whether in place or in a copy
	for _, expr := range []expression.Expression{out[3].Ranges[0].Low, out[3].Ranges[0].High} {
		if add, ok := expr.(*expression.Add); !ok || !isCover(add.Operands()[0], x) {
			t.Errorf("l.x not covered: %v", expr)
		}
	}

	// the originals are not changed
	if spans[0] != static || spans[1] != composite || spans[2] != seek || spans[3] != inPlace {
		t.Errorf("the scan's spans were replaced")
	}
	if !static.Static || static.Ranges[0] != valued || valued.Low != expression.NULL_EXPR ||
		valued.High != nil {
		t.Errorf("static span changed")
	}
	if composite.Ranges[0] != eqX || composite.Ranges[1] != valued || eqX.Low != x || eqX.High != x {
		t.Errorf("composite span changed")
	}
	if seek.Seek[0] != y {
		t.Errorf("seek changed")
	}
	if inPlace.Ranges[0] != inPlaceRange || inPlaceRange.Low != xPlus1 || inPlaceRange.High != xPlus1 {
		t.Errorf("span on l.x + 1 changed")
	}

	// nothing to change: the same spans
	if out, err = coverJoinSpans(coverer, nil, Spans2{static}); err != nil || out[0] != static {
		t.Errorf("static spans: got %v (%v)", out, err)
	}
}

func isCover(expr, covered expression.Expression) bool {
	c, ok := expr.(*expression.Cover)
	return ok && c.Covered().EquivalentTo(covered)
}

// MB-76160: the include spans of the inner index scan of a nested-loop join are covered the
// same way: a static include span, e.g. from IS NOT NULL on an include key, is not changed.
func TestCoverJoinIncludeSpans(t *testing.T) {
	x := expression.NewField(expression.NewIdentifier("l"), expression.NewFieldName("x", false))
	coverer := expression.NewCoverer(expression.Covers{expression.NewCover(x)}, nil)

	valued := NewRange2(expression.NULL_EXPR, nil, datastore.NEITHER, -1, -1, 0)
	static := NewStaticSpan2(nil, Ranges2{valued}, true)
	eqX := NewRange2(x, x, datastore.BOTH, -1, -1, 0)
	composite := NewSpan2(nil, Ranges2{eqX, valued}, true)
	includeSpans := Spans2{static, composite}

	scan := &IndexScan3{spans: Spans2{static}, includeSpans: includeSpans}
	if err := scan.CoverJoinSpanExpressions(coverer, nil); err != nil {
		t.Fatal(err)
	}

	out := scan.IncludeSpans()
	if out[0] != static {
		t.Errorf("static include span copied")
	}
	if out[1] == composite || !isCover(out[1].Ranges[0].Low, x) || out[1].Ranges[1] != valued {
		t.Errorf("include span not covered: %v", out[1].Ranges)
	}
	if includeSpans[1] != composite || composite.Ranges[0] != eqX || eqX.Low != x || eqX.High != x ||
		!static.Static || valued.Low != expression.NULL_EXPR {
		t.Errorf("the planner's include spans were changed")
	}
}
