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
	"math/rand"
	"testing"
	"time"

	"github.com/couchbase/query/value"
)

func dateTime(t *testing.T, s string) time.Time {
	rv, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return rv
}

// MB-76506, MB-76516: formats and dates that end too early
func TestDatePercentFormatTruncated(t *testing.T) {
	for _, format := range []string{"%1", "%4", "%41", "%99", "%:", "%::", "%_4", "%E", "%_", "%4:", "%"} {
		if _, err := strToTimePercentFormat("2020-01-01", format); err == nil {
			t.Errorf("parse with format %q: expected an error", format)
		}
		if _, err := timeToStrPercentFormat(time.Unix(0, 0), format); err == nil && format != "%" {
			t.Errorf("format with %q: expected an error", format)
		}
	}
	for _, format := range []string{"%R", "%T", "%X", "%r", "%#", "%@"} {
		for _, s := range []string{"1", "10", "10:", "10:30", "10:30:", "10:30:15"} {
			strToTimePercentFormat(s, format)
		}
		if _, err := strToTimePercentFormat("10", format); err == nil {
			t.Errorf("parse \"10\" with format %q: expected an error", format)
		}
	}
	tm, err := strToTimePercentFormat("2020-01-02 10:30:15", "%Y-%m-%d %T")
	if err != nil || tm.Format("2006-01-02 15:04:05") != "2020-01-02 10:30:15" {
		t.Errorf("unexpected result: %v %v", tm, err)
	}
}

// No format or date may cause a panic
func TestDateFormatsNoPanic(t *testing.T) {
	const formatChars = "%%%%%:_-0^EO4 .xDFYCymBbdeAafHIklpPMSRXTnNZzsrVGjquwUW@#"
	const dateChars = "0123456789:-+. TZapmAPM%/"
	formats := []string{"YYYY-MM-DD hh:mm:ss.s", "YYYY-MM-DDThh:mm:ssTZD", "HH12:MI pp", "CCYY MONTH DD", "DY DD Mon", "2006-01-02T15:04:05.999Z07:00",
		"Jan _2 2006 03:04 PM MST", "002 06 .000", ""}
	r := rand.New(rand.NewSource(1))
	random := func(chars string, n int) string {
		b := make([]byte, r.Intn(n))
		for i := range b {
			b[i] = chars[r.Intn(len(chars))]
		}
		return string(b)
	}

	var s, format string
	defer func() {
		if e := recover(); e != nil {
			t.Fatalf("panic for date %q, format %q: %v", s, format, e)
		}
	}()
	for i := 0; i < 1000000; i++ {
		s = random(dateChars, 24)
		if i%2 == 0 {
			format = random(formatChars, 8)
		} else {
			format = formats[r.Intn(len(formats))]
			format = format[:r.Intn(len(format)+1)]
		}
		if i%3 == 0 {
			s = "2020-01-15T10:20:30.123+05:30"
			s = s[r.Intn(len(s)):]
			s = s[:r.Intn(len(s)+1)]
		}
		if tm, err, _ := strToTime(s, format); err == nil {
			timeToStr(tm, format)
		}
		strToTimePercentFormat(s, format)
		strToTimeCommonFormat(s, format)
		strToTimeGoFormat(s, format)
		timeToStrPercentFormat(time.Unix(int64(i)*100000, 0), format)
		StrToTimeFormat(s)
	}
}

// MB-76517
func TestDateAddLargeAmounts(t *testing.T) {
	for _, tc := range []struct {
		start    string
		n        int
		part     string
		expected string
	}{
		{"2020-01-01T00:00:00Z", 6000000, "hour", "2704-06-24T00:00:00Z"},
		{"2020-01-01T00:00:00Z", 3000000, "hour", "2362-03-29T00:00:00Z"},
		{"2704-06-24T00:00:00Z", -6000000, "hour", "2020-01-01T00:00:00Z"},
		{"2020-01-01T00:00:00Z", 6000000 * 60, "minute", "2704-06-24T00:00:00Z"},
		{"2020-01-01T00:00:00Z", 6000000 * 3600, "second", "2704-06-24T00:00:00Z"},
		{"2020-01-01T00:00:00Z", 6000000*3600000 + 5, "millisecond", "2704-06-24T00:00:00.005Z"},
		{"2020-01-01T00:00:00.001Z", -2, "millisecond", "2019-12-31T23:59:59.999Z"},
		{"2020-01-01T00:00:00.5+05:30", 25, "hour", "2020-01-02T01:00:00.5+05:30"},
	} {
		res, err := dateAdd(dateTime(t, tc.start), tc.n, tc.part)
		if err != nil || res.Format(time.RFC3339Nano) != tc.expected {
			t.Errorf("%s + %d %s: expected %s, got %s (%v)", tc.start, tc.n, tc.part, tc.expected, res.Format(time.RFC3339Nano), err)
		}
	}

	// too large for any date: must not wrap around into a valid date
	start := dateTime(t, "2020-01-01T00:00:00Z")
	for _, part := range []string{"hour", "minute", "second", "millisecond"} {
		for _, n := range []int{math.MaxInt64, math.MaxInt64 / 2, math.MinInt64, math.MinInt64 / 2} {
			if res, err := dateAdd(start, n, part); err == nil {
				t.Errorf("%d %s: expected an overflow, got %v", n, part, res)
			}
		}
	}

	// the same elapsed time as before across a change of the clock
	if loc, err := time.LoadLocation("America/New_York"); err == nil {
		before := time.Date(2024, 3, 10, 1, 30, 0, 0, loc)
		if res, _ := dateAdd(before, 1, "hour"); !res.Equal(before.Add(time.Hour)) || res.Hour() != 3 {
			t.Errorf("unexpected result: %v", res)
		}
	}
}

// Amounts outside of the int64 range, and too large for a part: the date must overflow, and a range must end
func TestDateAmountsOutOfRange(t *testing.T) {
	d1, d2 := "2020-01-01T00:00:00Z", "2021-01-01T00:00:00Z"
	m1, m2 := timeToMillis(dateTime(t, d1)), timeToMillis(dateTime(t, d2))
	for _, part := range []string{"millennium", "century", "decade", "year", "quarter", "month", "calendar_month", "week", "day",
		"hour", "minute", "second", "millisecond"} {

		for _, n := range []float64{1e14, 1e15, 3e16, 1e18, 1e19, 1e300, math.Inf(1)} {
			for _, sign := range []float64{1, -1} {
				amount, p := NewConstant(value.NewValue(n*sign)), NewConstant(part)
				res, err := NewDateAddMillis(NewConstant(m1), amount, p).Evaluate(nil, nil)
				expected := value.NULL
				if n == 1e14 && part == "millisecond" { // about 3170 years
					expected = value.NUMBER
				}
				if err != nil || res.Type() != expected {
					t.Errorf("%v %s: expected %v, got %v (%v)", n*sign, part, expected, res, err)
					continue // the range might not end
				}
				s, e, ms, me := d1, d2, m1, m2
				if sign < 0 {
					s, e, ms, me = d2, d1, m2, m1
				}
				for _, f := range []Function{
					NewDateRangeStr(NewConstant(s), NewConstant(e), p, amount),
					NewDateRangeMillis(NewConstant(ms), NewConstant(me), p, amount),
				} {
					if n < 1e15 && part == "millisecond" {
						continue
					}
					res, err := f.Evaluate(nil, nil)
					if a, ok := res.Actual().([]interface{}); err != nil || !ok || len(a) != 1 {
						t.Errorf("%s: expected one date, got %v (%v)", f, res, err)
					}
				}
			}
		}
	}
}

// MB-76591
func TestDateTruncZoneOffset(t *testing.T) {
	for _, tc := range [][3]string{
		{"2024-05-17T10:20:30+05:30", "hour", "2024-05-17T10:00:00+05:30"},
		{"2024-05-17T10:50:30+05:30", "hour", "2024-05-17T10:00:00+05:30"},
		{"2024-05-17T10:20:30+05:45", "hour", "2024-05-17T10:00:00+05:45"},
		{"2024-05-17T00:00:00+05:30", "hour", "2024-05-17T00:00:00+05:30"},
		{"2024-05-17T10:20:30-03:30", "hour", "2024-05-17T10:00:00-03:30"},
		{"2024-05-17T10:20:30+01:00", "hour", "2024-05-17T10:00:00+01:00"},
		{"1960-05-17T10:20:30+05:30", "hour", "1960-05-17T10:00:00+05:30"},
		{"2024-05-17T10:20:30+05:30", "minute", "2024-05-17T10:20:00+05:30"},
		{"2024-05-17T10:20:30+05:30", "day", "2024-05-17T00:00:00+05:30"},
	} {
		res, err := dateTrunc(dateTime(t, tc[0]), tc[1])
		if err != nil || res.Format(time.RFC3339Nano) != tc[2] {
			t.Errorf("%s %s: expected %s, got %s (%v)", tc[0], tc[1], tc[2], res.Format(time.RFC3339Nano), err)
		}
	}
}

// Truncating to a day or more when the clock changes between the date and the result
func TestDateTruncClockChange(t *testing.T) {
	for _, tc := range []struct{ zone, date, part, expected string }{
		{"America/New_York", "2024-03-10T12:00:00-04:00", "day", "2024-03-10T00:00:00-05:00"},
		{"America/New_York", "2024-03-10T12:00:00-04:00", "month", "2024-03-01T00:00:00-05:00"},
		{"America/New_York", "2024-03-10T12:00:00-04:00", "week", "2024-03-10T00:00:00-05:00"},
		{"America/New_York", "2024-03-10T12:00:00-04:00", "iso_week", "2024-03-04T00:00:00-05:00"},
		{"America/New_York", "2024-11-03T12:00:00-05:00", "day", "2024-11-03T00:00:00-04:00"},
		{"America/New_York", "2024-11-03T12:00:00-05:00", "quarter", "2024-10-01T00:00:00-04:00"},
		{"America/New_York", "2024-07-01T12:00:00-04:00", "year", "2024-01-01T00:00:00-05:00"},
		{"America/New_York", "2024-07-01T12:00:00-04:00", "decade", "2020-01-01T00:00:00-05:00"},
		{"America/New_York", "2024-07-01T12:00:00-04:00", "century", "2000-01-01T00:00:00-05:00"},
		// no midnight
		{"America/Sao_Paulo", "2018-11-04T12:00:00-02:00", "day", "2018-11-04T01:00:00-02:00"},
		{"America/Asuncion", "2017-10-15T12:00:00-03:00", "month", "2017-10-01T01:00:00-03:00"},
		// two midnights
		{"America/Havana", "2024-11-03T12:00:00-05:00", "day", "2024-11-03T00:00:00-04:00"},
	} {
		loc, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Skipf("no time zones: %v", err)
		}
		d, _ := time.Parse(time.RFC3339, tc.date)
		res, err := dateTrunc(d.In(loc), tc.part)
		if err != nil || res.Format(time.RFC3339) != tc.expected {
			t.Errorf("%s %s to %s: expected %s, got %s (%v)", tc.zone, tc.date, tc.part, tc.expected, res.Format(time.RFC3339), err)
		}
	}
}
