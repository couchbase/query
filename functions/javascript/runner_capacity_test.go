//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package javascript

import (
	"fmt"
	"testing"
)

func meminfo(limitKB, committedKB int64) []byte {
	return fmt.Appendf(nil, "MemTotal:       65000000 kB\n"+
		"CommitLimit:    %d kB\n"+
		"Committed_AS:   %d kB\n"+
		"VmallocTotal:   34359738367 kB\n", limitKB, committedKB)
}

func TestParseCommit(t *testing.T) {
	limit, committed, ok := parseCommit(meminfo(32783480, 9839916))
	if !ok || limit != 32783480<<10 || committed != 9839916<<10 {
		t.Fatalf("got %v %v %v", limit, committed, ok)
	}
	if _, _, ok := parseCommit([]byte("MemTotal: 1 kB\nCommitLimit: 2 kB\n")); ok {
		t.Fatalf("missing Committed_AS should not parse")
	}
	if _, _, ok := parseCommit([]byte("CommitLimit: x kB\nCommitted_AS: 1 kB\n")); ok {
		t.Fatalf("bad number should not parse")
	}
}

func TestCodeRangeSize(t *testing.T) {
	for arch, mib := range map[string]int64{"amd64": 512, "arm64": 256, "s390x": 128, "unknown": 512} {
		if got := codeRangeSize(arch) >> 20; got != mib {
			t.Errorf("%v: got %v MiB, expected %v MiB", arch, got, mib)
		}
	}
}

func TestFitRunners(t *testing.T) {
	saved := runnerCommit
	runnerCommit = 512 << 20
	defer func() { runnerCommit = saved }()

	const gib = 1 << 20 // in kB
	cases := []struct {
		limit, committed int64
		want, fit        int32
	}{
		{32 * gib, 9 * gib, 6, 6},   // 23 GiB free: room for 23 runners with margin
		{32 * gib, 9 * gib, 64, 23}, // capped by what fits
		{32 * gib, 30 * gib, 6, 2},  // 2 GiB free: 2 runners keep 1 GiB free
		{32 * gib, 31 * gib, 6, 1},
		{32 * gib, 32 * gib, 6, 0}, // nothing free
		{32 * gib, 40 * gib, 6, 0}, // already over the limit
	}
	for _, c := range cases {
		if got := fitRunners(c.want, meminfo(c.limit, c.committed)); got != c.fit {
			t.Errorf("limit %v GiB committed %v GiB want %v: got %v, expected %v",
				c.limit/gib, c.committed/gib, c.want, got, c.fit)
		}
	}

	// unreadable meminfo never limits
	if got := fitRunners(6, []byte("garbage")); got != 6 {
		t.Errorf("unparsable meminfo: got %v, expected 6", got)
	}
}

func TestParseOvercommitMode(t *testing.T) {
	for data, expected := range map[string]int{"2\n": 2, "0": 0, "1\n": 1, "": 0, "garbage": 0} {
		if got := parseOvercommitMode([]byte(data)); got != expected {
			t.Errorf("%q: got %v, expected %v", data, got, expected)
		}
	}
}
