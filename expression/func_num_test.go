//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"math"
	"testing"

	"github.com/couchbase/query/value"
)

// MB-76520
func TestRoundLargeNumbers(t *testing.T) {
	for _, tc := range []struct{ x, prec, round, even, trunc float64 }{
		{1e307, 2, 1e307, 1e307, 1e307},
		{1e300, 9, 1e300, 1e300, 1e300},
		{-1e300, 9, -1e300, -1e300, -1e300},
		{5, 400, 5, 5, 5},
		{5, -400, 0, 0, 0},
		{0, 309, 0, 0, 0},
		{5, 1e19, 5, 5, 5},
		{5, -1e19, 0, 0, 0},
		{2.5, 0, 3, 2, 2},
		{-2.5, 0, -3, -2, -2},
		{1.256, 2, 1.26, 1.26, 1.25},
		{1250, -2, 1300, 1200, 1200},
	} {
		x, prec := NewConstant(tc.x), NewConstant(tc.prec)
		for _, f := range []struct {
			fn       Function
			expected float64
		}{
			{NewRoundNearest(x, prec), tc.round},
			{NewRound(x, prec), tc.even},
			{NewTrunc(x, prec), tc.trunc},
		} {
			res, err := f.fn.Evaluate(nil, nil)
			if err != nil || !res.Equals(value.NewValue(f.expected)).Truth() {
				t.Errorf("%s: expected %v, got %v (%v)", f.fn, f.expected, res, err)
			}
		}
	}
}

// The rounded number is larger than any float64
func TestRoundNotInfinite(t *testing.T) {
	for _, x := range []float64{math.MaxFloat64, -math.MaxFloat64} {
		for prec := -330; prec <= 330; prec++ {
			for _, res := range []float64{roundFloat(x, prec, true), roundFloat(x, prec, false), truncateFloat(x, prec)} {
				if math.IsInf(res, 0) || math.IsNaN(res) {
					t.Errorf("%v, precision %d: got %v", x, prec, res)
				}
			}
		}
	}
}

// MB-76522: only texts that are numbers in JSON (or nearly so) are converted
func TestToNumberText(t *testing.T) {
	for _, s := range []string{"nan", "NaN", "Nan", "inf", "-Inf", "+infinity", "Infinity", "1_0", "0x1p-2", "1e400", "n/a", "", "e", "+", "1e", " 5"} {
		res, err := NewToNumber(NewConstant(s)).Evaluate(nil, nil)
		if err != nil || res.Type() != value.NULL {
			t.Errorf("TO_NUMBER(%q): expected NULL, got %v (%v)", s, res, err)
		}
	}
	for s, expected := range map[string]float64{"5": 5, "+5": 5, "-5.25": -5.25, ".5": 0.5, "5.": 5, "1e3": 1000, "1.5E-2": 0.015, "1e19": 1e19} {
		res, err := NewToNumber(NewConstant(s)).Evaluate(nil, nil)
		if err != nil || !res.Equals(value.NewValue(expected)).Truth() {
			t.Errorf("TO_NUMBER(%q): expected %v, got %v (%v)", s, expected, res, err)
		}
	}
	res, err := NewToNumber(NewConstant("$1,5"), NewConstant("$")).Evaluate(nil, nil)
	if err != nil || !res.Equals(value.NewValue(1.5)).Truth() {
		t.Errorf("expected 1.5, got %v (%v)", res, err)
	}
	if res, _ = NewToNumber(NewConstant("$inf"), NewConstant("$")).Evaluate(nil, nil); res.Type() != value.NULL {
		t.Errorf("expected NULL, got %v", res)
	}
}
