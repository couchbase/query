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
	"time"
)

// MB-76518
func TestDateDiffZones(t *testing.T) {
	saved := time.Local
	defer func() { time.Local = saved }()

	tests := []struct {
		zone     string // of the server
		d1, d2   string
		part     string
		expected int64
	}{
		// the same moment
		{"UTC", "2020-01-01T05:30:00+05:30", "2020-01-01T00:00:00Z", "minute", 0},
		{"UTC", "2020-01-01T05:30:00+05:30", "2020-01-01T00:00:00Z", "day", 0},
		{"UTC", "2020-01-01T01:00:00+05:30", "2019-12-31T19:30:00Z", "year", 0},
		{"UTC", "2020-01-01T09:00:00+05:30", "2020-01-01T08:00:00Z", "minute", -270},
		{"UTC", "2020-01-01T08:00:00Z", "2020-01-01T09:00:00+05:30", "minute", 270},
		{"UTC", "2020-01-01T00:00:00-08:00", "2020-01-01T00:00:00+01:00", "hour", 9},

		// the same offset: calendar days as written
		{"UTC", "2020-01-02T00:30:00+05:30", "2020-01-01T23:30:00+05:30", "day", 1},
		{"UTC", "2018-09-10 23:59:59", "2018-09-11 00:00:01", "day", -1},
		{"UTC", "2024-03-01", "2024-02-01", "day", 29},

		// daylight saving: local days and months, elapsed hours
		{"Europe/London", "2024-07-01", "2024-01-01", "month", 6},
		{"Europe/London", "2024-01-01", "2024-07-01", "quarter", -2},
		{"Europe/London", "2024-07-01", "2024-01-01", "day", 182},
		{"Europe/London", "2024-07-01", "2024-01-01", "week", 26},
		{"Europe/London", "2024-07-01", "2024-01-01", "hour", 182*24 - 1},
		{"America/New_York", "2024-01-01", "2024-07-01", "month", -6},
		{"America/New_York", "2024-03-10 03:30:00", "2024-03-10 01:30:00", "minute", 60},
	}
	for _, tc := range tests {
		loc, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Skipf("no time zones: %v", err)
		}
		time.Local = loc
		t1, err1, _ := strToTime(tc.d1, "")
		t2, err2, _ := strToTime(tc.d2, "")
		if err1 != nil || err2 != nil {
			t.Fatalf("%s %s: %v %v", tc.d1, tc.d2, err1, err2)
		}
		if res, err := dateDiff(t1, t2, tc.part); err != nil || res != tc.expected {
			t.Errorf("%s: %s - %s in %ss: expected %d, got %d (%v)", tc.zone, tc.d1, tc.d2, tc.part, tc.expected, res, err)
		}
		if res, err := dateDiff(t2, t1, tc.part); err != nil || res != -tc.expected {
			t.Errorf("%s: %s - %s in %ss: expected %d, got %d (%v)", tc.zone, tc.d2, tc.d1, tc.part, -tc.expected, res, err)
		}
	}

	// DATE_DIFF_MILLIS uses the zone of the server: it was not at a whole minute from UTC in India in 1900
	loc, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Skipf("no time zones: %v", err)
	}
	time.Local = loc
	if res, err := dateDiff(millisToTime(0), millisToTime(-2208945600000), "millisecond"); err != nil || res != 2208945600000 {
		t.Errorf("expected 2208945600000, got %d (%v)", res, err)
	}
}
