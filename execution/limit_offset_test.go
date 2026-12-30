//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package execution

import (
	"math"
	"testing"

	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/value"
)

func TestExactInt64(t *testing.T) {
	for _, c := range []struct {
		v  interface{}
		n  int64
		ok bool
	}{
		{int64(5), 5, true},
		{5.0, 5, true},
		{-1.0, -1, true},
		{int64(math.MaxInt64), math.MaxInt64, true},
		{float64(math.MaxInt64), math.MaxInt64, true}, // MB-76720 limit + offset
		{1e300, math.MaxInt64, true},
		{-1e300, math.MinInt64, true},
		{1.5, 0, false},
		{"5", 0, false},
		{nil, 0, false},
	} {
		if n, ok := exactInt64(value.NewValue(c.v)); n != c.n || ok != c.ok {
			t.Errorf("%v: expected %v %v, got %v %v", c.v, c.n, c.ok, n, ok)
		}
	}
}

func TestScanLimitOffset(t *testing.T) {
	for _, c := range []struct {
		v             interface{}
		limit, offset int64
	}{
		{3, 3, 3},
		{0, 0, 0},
		{-3, math.MaxInt64, 0},
		{int64(math.MaxInt64), math.MaxInt64, math.MaxInt64},
		{1e19, math.MaxInt64, math.MaxInt64}, // bigger than int64
		{-1e19, math.MaxInt64, 0},
		{2.5, 2, 2}, // Limit, Offset operators raise the error
	} {
		expr := expression.NewConstant(value.NewValue(c.v))
		if n := evalScanLimit(expr, nil, math.MaxInt64, false, nil); n != c.limit {
			t.Errorf("limit %v: expected %v, got %v", c.v, c.limit, n)
		}
		if n := evalScanOffset(expr, nil, false, nil); n != c.offset {
			t.Errorf("offset %v: expected %v, got %v", c.v, c.offset, n)
		}
	}
}
