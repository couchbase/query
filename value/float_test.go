//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package value

import (
	"math"
	"testing"
)

// MB-76505: a divisor between -1 and 1 becomes 0 as an integer
func TestFloatIntegerDivision(t *testing.T) {
	for _, tc := range []struct {
		first, second float64
		div, mod      Value
	}{
		{5.5, 0.5, NULL_VALUE, NULL_VALUE},
		{-0.5, 0.5, NULL_VALUE, NULL_VALUE},
		{0.5, -0.5, NULL_VALUE, NULL_VALUE},
		{-2.5, 0.5, NULL_VALUE, NULL_VALUE},
		{5.5, 2.5, intValue(2), intValue(1)},
		{-5.5, 2.5, intValue(-2), intValue(-1)},
	} {
		first, second := floatValue(tc.first), floatValue(tc.second)
		if res := first.IDiv(second); res != tc.div {
			t.Errorf("IDIV(%v, %v): expected %v, got %v", tc.first, tc.second, tc.div, res)
		}
		if res := first.IMod(second); res != tc.mod {
			t.Errorf("IMOD(%v, %v): expected %v, got %v", tc.first, tc.second, tc.mod, res)
		}
	}
}

// MB-76547: numbers outside the int64 range
func TestLargeIntegerDivision(t *testing.T) {
	maxInt, minInt := intValue(math.MaxInt64), intValue(math.MinInt64)
	for _, tc := range []struct {
		first, second NumberValue
		div, mod      Value
	}{
		{floatValue(2e19), floatValue(1e19), intValue(2), intValue(0)},
		{floatValue(1e19), intValue(7), intValue(1428571428571428571), intValue(3)},
		{floatValue(-1e19), intValue(7), intValue(-1428571428571428571), intValue(-3)},
		{floatValue(1e300), floatValue(1e299), intValue(10), intValue(0)},
		{floatValue(1e300), intValue(1), floatValue(1e300), intValue(0)},
		{maxInt, floatValue(1e19), intValue(0), maxInt},
		{minInt, floatValue(0x1p63), intValue(-1), intValue(0)},
		{minInt, intValue(-1), floatValue(0x1p63), intValue(0)},
		{floatValue(-0x1p63), floatValue(-1.5), floatValue(0x1p63), intValue(0)},
		{floatValue(1e19), floatValue(0.5), NULL_VALUE, NULL_VALUE},
		{floatValue(1e19), intValue(0), NULL_VALUE, NULL_VALUE},
		{intValue(7), floatValue(2.9), intValue(3), intValue(1)},
		{intValue(7), intValue(0), NULL_VALUE, NULL_VALUE},
		{floatValue(math.Inf(1)), intValue(7), NULL_VALUE, NULL_VALUE},
		{intValue(7), floatValue(math.NaN()), NULL_VALUE, NULL_VALUE},
	} {
		if res := tc.first.IDiv(tc.second); res != tc.div {
			t.Errorf("IDIV(%v, %v): expected %v, got %v", tc.first, tc.second, tc.div, res)
		}
		if res := tc.first.IMod(tc.second); res != tc.mod {
			t.Errorf("IMOD(%v, %v): expected %v, got %v", tc.first, tc.second, tc.mod, res)
		}
	}
}
