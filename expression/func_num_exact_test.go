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
	"strconv"
	"testing"

	"github.com/couchbase/query/value"
)

// MB-77008: numbers that have no more decimals than asked for are not changed
func TestTruncDecimals(t *testing.T) {
	for _, d := range []struct{ prec, scale int }{{1, 10}, {2, 100}, {3, 1000}, {4, 10000}} {
		for c := -30000; c <= 30000; c++ {
			x := float64(c) / float64(d.scale)
			if res := truncateFloat(x, d.prec); res != x {
				t.Fatalf("trunc(%v, %d): got %v", x, d.prec, res)
			}
			// one more digit is removed
			s := strconv.FormatFloat(x, 'f', d.prec, 64) + "7"
			y, _ := strconv.ParseFloat(s, 64)
			if res := truncateFloat(y, d.prec); res != x {
				t.Fatalf("trunc(%v, %d): expected %v, got %v", y, d.prec, x, res)
			}
		}
	}
	for _, tc := range []struct {
		x        float64
		prec     int
		expected float64
	}{{1.9999999999999998, 0, 1}, {-1.5, 0, -1}, {1999.5, -2, 1900}, {0.1, 17, 0.1}, {1e300, 20, 1e300},
		{4503599627370497.5, 1, 4503599627370497.5}, {-123456789012345.67, 2, -123456789012345.67},
		{50000000000000.01, 2, 50000000000000.01}, {45035996273704.97, 2, 45035996273704.97}} {
		if tc.expected == tc.x && roundFloat(tc.x, tc.prec, false) != tc.x {
			t.Errorf("round(%v, %d): got %v", tc.x, tc.prec, roundFloat(tc.x, tc.prec, false))
		}
		if res := truncateFloat(tc.x, tc.prec); res != tc.expected {
			t.Errorf("trunc(%v, %d): expected %v, got %v", tc.x, tc.prec, tc.expected, res)
		}
	}
}

// Numbers between 2^52 and 2^53 after scaling can have one digit more than the precision
func TestRoundLastDigit(t *testing.T) {
	for _, tc := range []struct {
		x        float64
		prec     int
		expected float64
	}{{45035996273705.016, 2, 45035996273705.02}, {-45035996273705.016, 2, -45035996273705.02},
		{511951458706512.56, 1, 511951458706512.6}, {67858621467.973366, 5, 67858621467.97337},
		{45035996273705.02, 2, 45035996273705.02}, {34757287.00250383, 8, 34757287.00250383},
		{-33604765.93537997, 8, -33604765.93537997}, {4503599627370497, 0, 4503599627370497}, {4.5035996273704977e+20, -5, 4.5035996273704977e+20}} {
		for _, even := range []bool{true, false} {
			if res := roundFloat(tc.x, tc.prec, even); res != tc.expected {
				t.Errorf("round(%v, %d, %v): expected %v, got %v", tc.x, tc.prec, even, tc.expected, res)
			}
		}
	}
}

// MB-77028
func TestLargeIntegers(t *testing.T) {
	eval := func(f Function) value.Value {
		v, err := f.Evaluate(nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	check := func(f Function, expected int64) {
		if v := eval(f); !v.Equals(value.NewValue(expected)).Truth() || v.String() != strconv.FormatInt(expected, 10) {
			t.Errorf("%v: expected %d, got %v", f, expected, v)
		}
	}
	for _, n := range []int64{9007199254740993, -9007199254740993, math.MaxInt64, math.MinInt64 + 1, 7} {
		c := NewConstant(value.NewValue(n))
		two := NewConstant(value.NewValue(2))
		check(NewCeil(c), n)
		check(NewFloor(c), n)
		check(NewRound(c), n)
		check(NewRound(c, two), n)
		check(NewRoundNearest(c), n)
		check(NewTrunc(c), n)
		check(NewTrunc(c, two), n)
		if n < 0 {
			check(NewAbs(c), -n)
		} else {
			check(NewAbs(c), n)
		}
	}
	m1 := NewConstant(value.NewValue(-1))
	check(NewTrunc(NewConstant(value.NewValue(int64(9007199254740993))), m1), 9007199254740990)
	check(NewRound(NewConstant(value.NewValue(int64(9007199254740997))), m1), 9007199254741000)

	// the same as with floats where these are exact
	for prec := -4; prec <= 1; prec++ {
		for n := int64(-20500); n <= 20500; n++ {
			r, _ := roundInt(n, prec, true)
			rn, _ := roundInt(n, prec, false)
			tr, _ := truncateInt(n, prec)
			if float64(r) != roundFloat(float64(n), prec, true) || float64(rn) != roundFloat(float64(n), prec, false) ||
				float64(tr) != truncateFloat(float64(n), prec) {
				t.Fatalf("%d, %d: got %d %d %d, with floats %v %v %v", n, prec, r, rn, tr,
					roundFloat(float64(n), prec, true), roundFloat(float64(n), prec, false), truncateFloat(float64(n), prec))
			}
		}
	}
}
