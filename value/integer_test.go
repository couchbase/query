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

// MB-76682: -2^63 is a valid int64, 2^63 is not
func TestMinInt64(t *testing.T) {
	min := intValue(math.MinInt64)
	max := floatValue(0x1p63)

	for _, c := range []struct {
		name     string
		result   Value
		expected Value
	}{
		{"-(2^63)", max.Neg(), min},
		{"-(-2^63)", min.Neg(), max},
		{"-1 * -2^63", intValue(-1).Mult(min), max},
		{"-2^63 * -1", min.Mult(intValue(-1)), max},
		{"1 * -2^63", intValue(1).Mult(min), min},
		{"-1 * 5", intValue(-1).Mult(intValue(5)), intValue(-5)},
		{"-2^63 div -1", min.IDiv(intValue(-1)), max},
		{"7 div -1", intValue(7).IDiv(intValue(-1)), intValue(-7)},
		{"-2^63 div 1", min.IDiv(intValue(1)), min},
	} {
		if c.result != c.expected {
			t.Errorf("%v: expected %T %v, got %T %v", c.name, c.expected, c.expected, c.result, c.result)
		}
	}
}
