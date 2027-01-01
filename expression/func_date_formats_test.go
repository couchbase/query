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

func TestDateFormatRead(t *testing.T) {
	for _, tc := range []struct{ date, format, expected string }{
		// MB-77009
		{"1624578902", "%s", "2021-06-24T23:55:02Z"},
		{"1624578902123456789", "%^s", "2021-06-24T23:55:02.123456789Z"},
		{"5", "%s", "1970-01-01T00:00:05Z"},
		{"-5", "%s", "1969-12-31T23:59:55Z"},
		// MB-77010
		{"2021-06-24 07:22:59 PM +0000", "%Y-%m-%d %r %z", "2021-06-24T19:22:59Z"},
		{"2021-06-24 12:22:59 AM +0000", "%Y-%m-%d %r %z", "2021-06-24T00:22:59Z"},
		{"2021-06-24 12:22:59 PM +0000", "%Y-%m-%d %r %z", "2021-06-24T12:22:59Z"},
		{"2021-06-24 07:22:59pm +0000", "%Y-%m-%d %r %z", "2021-06-24T19:22:59Z"},
		// MB-77026
		{"2021 175 +0000", "%Y %j %z", "2021-06-24T00:00:00Z"},
		{"2020 060 +0000", "%Y %j %z", "2020-02-29T00:00:00Z"},
		{"2021 5 +0000", "%Y %j %z", "2021-01-05T00:00:00Z"},
		{"2021-06-24 175 +0000", "%Y-%m-%d %j %z", "2021-06-24T00:00:00Z"},
		{"2021-06-24 176 +0000", "%Y-%m-%d %j %z", ""},
		{"2021 366 +0000", "%Y %j %z", ""},
		// MB-77027
		{"100% 2021 +0000", "100%% %Y %z", "2021-01-01T00:00:00Z"},
		{"2021% +0000", "%Y%% %z", "2021-01-01T00:00:00Z"},
		// MB-77013
		{"2021-06-28T10:11:12,345Z", "2006-01-02T15:04:05,000Z07:00", "2021-06-28T10:11:12.345Z"},
		{"2021-06-28T10:11:12,345Z", "2006-01-02T15:04:05,999Z07:00", "2021-06-28T10:11:12.345Z"},
		{"2021-06-28T10:11:12.345Z", "2006-01-02T15:04:05,000Z07:00", ""},
		{"2021-06-28 Z", "2006 01 02 Z07:00", "2021-06-28T00:00:00Z"},
		{"2021/06/28 Z", "2006 01 02 Z07:00", "2021-06-28T00:00:00Z"},
		{"2021.06.28 Z", "2006 01 02 Z07:00", "2021-06-28T00:00:00Z"},
		{"28.06.2021 Z", "02.01.2006 Z07:00", "2021-06-28T00:00:00Z"},
		// MB-77036
		{"24 of June 2021 Z", "DD of Month YYYY TZD", "2021-06-24T00:00:00Z"},
		{"24.06.2021 at 19:22 Z", "DD.MM.YYYY at hh:mm TZD", "2021-06-24T19:22:00Z"},
		{"Date: 24/06/2021 Z", "Date: DD/MM/YYYY TZD", "2021-06-24T00:00:00Z"},
		{"2021年06月24日 Z", "YYYY年MM月DD日 TZD", "2021-06-24T00:00:00Z"},
		{"2021-06-24 07:22 PM Z", "YYYY-MM-DD HH:MI PP TZD", "2021-06-24T19:22:00Z"},
		// written without a leading zero
		{"2021-06-24 4 4 2 +0000", "%Y-%m-%d %u %w %q %z", "2021-06-24T00:00:00Z"},
		{"2021-06-24 04 02 +0000", "%Y-%m-%d %u %q %z", "2021-06-24T00:00:00Z"},
		{"2021-01-04 1 1 +0000", "%Y-%m-%d %V %U %z", "2021-01-04T00:00:00Z"},
		{"2021-06-24 12:22 PM +0000", "%Y-%m-%d %l:%M %p %z", "2021-06-24T12:22:00Z"},
		{"06-24 175 2021 +0000", "%m-%d %j %Y %z", "2021-06-24T00:00:00Z"},
		// an epoch is an instant
		{"1624578902 +0530", "%s %z", "2021-06-24T23:55:02Z"},
		{"+0530 1624578902", "%z %s", "2021-06-24T23:55:02Z"},
	} {
		res, err, _ := strToTime(tc.date, tc.format)
		if tc.expected == "" {
			if err == nil {
				t.Errorf("%q %q: expected an error, got %v", tc.date, tc.format, res)
			}
		} else if err != nil || res.UTC().Format(time.RFC3339Nano) != tc.expected {
			t.Errorf("%q %q: expected %s, got %v (%v)", tc.date, tc.format, tc.expected, res.UTC().Format(time.RFC3339Nano), err)
		}
	}
}

func TestDateFormatWrite(t *testing.T) {
	tm := dateTime(t, "2021-06-24T19:22:59Z")
	noon := dateTime(t, "2021-06-24T12:22:59Z")
	midnight := dateTime(t, "2021-06-24T00:22:59Z")
	for _, tc := range []struct {
		tm               time.Time
		format, expected string
	}{
		{tm, "%r", "07:22:59 PM"},
		{noon, "%r", "12:22:59 PM"},
		{midnight, "%r", "12:22:59 AM"},
		{tm, "%Y年%m月%d日", "2021年06月24日"}, // MB-77011
		{tm, "YYYY年MM月DD日", "2021年06月24日"},
		{tm, "DD of MONTH YYYY", "24 of JUNE 2021"}, // MB-77036
		{tm, "Date: DD/MM/YYYY", "Date: 24/06/2021"},
		{tm, "DD.MM.YYYY at hh:mm", "24.06.2021 at 19:22"},
		{tm, "Jan 2, 2006 3:04pm", "Jun 24, 2021 7:22pm"},
		{tm, "02.01.2006", "24.06.2021"},
		{tm, "Monday 02-Jan-06", "Thursday 24-Jun-21"},
		{tm, "Mon Jan _2 15:04:05 2006", "Thu Jun 24 19:22:59 2021"},
		{tm, "YYYY-MM-DDThh:mm:ssTZD", "2021-06-24T19:22:59Z"},
	} {
		if res, err, _ := timeToStr(tc.tm, tc.format); err != nil || res != tc.expected {
			t.Errorf("%q: expected %q, got %q", tc.format, tc.expected, res)
		}
	}

	// not a format: the default format and a warning (MB-65884)
	for _, format := range []string{"Jan 2, 2006 at 3:04pm", "on Monday", "DD MMM YYYY", "Today", "Start: DD/MM/YYYY", "Sent on DD/MM/YYYY",
		"YYYY-MM-DD HH:mm MSK", "yyyy-MM-dd", "DD/MM/YYYY hh:mm UTC"} {

		if res, err, warning := timeToStr(tm, format); err != nil || warning == nil || res != "2021-06-24T19:22:59Z" {
			t.Errorf("%q: got %q, %v, warning %v", format, res, err, warning)
		}
	}
}
