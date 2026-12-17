//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package javascript

import (
	"testing"
)

func TestGrowThreshold(t *testing.T) {
	for threads, expected := range map[int32]int32{6: 1, 15: 1, 16: 2, 31: 3, 32: 4, 1024: 4} {
		if got := growThreshold(threads); got != expected {
			t.Errorf("growThreshold(%v): got %v, expected %v", threads, got, expected)
		}
	}
}

func TestGrowStep(t *testing.T) {
	for threads, expected := range map[int32]int32{6: 6, 12: 12, 24: 24, 32: 32, 48: 32, 4080: 16, 4096: 0} {
		if got := growStep(threads); got != expected {
			t.Errorf("growStep(%v): got %v, expected %v", threads, got, expected)
		}
	}
}

func TestShrinkTarget(t *testing.T) {
	cases := []struct {
		name                         string
		threads, minAvailable, floor int32
		expected                     int32
		shrinks                      bool
	}{
		// steady 56 busy at 128: shrink to 112, not 64; then 56 are free, so no regrowth
		{"steady 56 busy at 128", 128, 72, _START_RUNNERS, 112, true},
		// load between 48 and 60 at 96: peak 60 busy keeps 120 >= 96
		{"load 48-60 at 96", 96, 36, _START_RUNNERS, 120, false},
		{"idle, mode 0/1", 256, 256, _START_RUNNERS, _START_RUNNERS, true},
		{"idle, mode 2", 256, 256, _START_RUNNERS_COMMIT_LIMITED, _START_RUNNERS_COMMIT_LIMITED, true},
		// calls were waiting for a runner
		{"negative minAvailable", 64, -3, _START_RUNNERS, 134, false},
		{"at the floor", 32, 32, _START_RUNNERS, _START_RUNNERS, false},
	}
	for _, c := range cases {
		got := shrinkTarget(c.threads, c.minAvailable, c.floor)
		if got != c.expected {
			t.Errorf("%v: shrinkTarget(%v, %v, %v): got %v, expected %v", c.name, c.threads, c.minAvailable,
				c.floor, got, c.expected)
		}
		if shrinks := c.threads > got; shrinks != c.shrinks {
			t.Errorf("%v: shrinks %v, expected %v", c.name, shrinks, c.shrinks)
		}
	}
}
