//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package javascript

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
)

var overcommitMemoryFilePath = "/proc/sys/vm/overcommit_memory"
var meminfoFilePath = "/proc/meminfo"

// 'runnerCommit' is the memory commit one javascript runner takes.
//
// A runner is a V8 isolate created by js-evaluator. When V8 creates an isolate, it reserves a
// block of memory for compiled code (the code range) and makes the whole block writable straight
// away, although almost none of it is ever used. js-evaluator doesn't set the block's size, so V8
// uses its maximum. js-evaluator's V8 is built without pointer compression, so every isolate gets
// its own block. How much this costs depends on vm.overcommit_memory:
//   - 0 or 1: mapped with MAP_NORESERVE, so it costs address space only.
//   - 2: the whole range counts against CommitLimit. When CommitLimit is reached, every
//     process on the node fails to allocate memory.
var runnerCommit int64 = codeRangeSize(runtime.GOARCH)

// Returns V8's maximum code range size for builds without pointer compression:
// kMaximalCodeRangeSize in src/common/globals.h of the V8 version used in the build.
func codeRangeSize(arch string) int64 {
	arch = strings.ToLower(arch)
	// These are all the architectures Couchbase has supported builds for
	switch arch {
	case "arm64":
		return 256 << 20
	case "s390x":
		return 128 << 20
	default: // amd64
		return 512 << 20
	}
}

// Returns how many of 'want' runners can be added without the node running out of memory commit, given the
// vm.overcommit_memory mode the caller read. It only limits anything on Linux with strict overcommit
// i.e vm.overcommit_memory = 2; otherwise it returns 'want'.
//
// Under mode 2, the kernel adds each new runner's code range (runnerCommit) to Committed_AS, and
// refuses the memory (ENOMEM) if that would take Committed_AS past CommitLimit. Both values are
// read from /proc/meminfo, which shows the counters the kernel actually checks:
//   - Bare metal or VM: the machine's own (a VM runs its own kernel).
//   - Container: the host's, as containers share the host's kernel. This holds even with a
//     virtualized /proc/meminfo (e.g. LXCFS), which passes these two values through unchanged.
//
// A container's own memory limit is not checked.
func runnersThatFit(mode int, want int32) int32 {
	if want <= 0 || runtime.GOOS != "linux" {
		return want
	}

	if mode != _OVERCOMMIT_NEVER {
		return want
	}

	meminfo, err := os.ReadFile(meminfoFilePath)
	if err != nil {
		return want
	}

	return fitRunners(want, meminfo)
}

// Returns the kernel's vm.overcommit_memory setting. It is read every time, never cached, so that a change made
// while the server is running takes effect. It returns the kernel's default mode when not on Linux or when the setting
// cannot be read.
func overcommitMode() int {
	if runtime.GOOS != "linux" {
		return _OVERCOMMIT_HEURISTIC
	}
	data, err := os.ReadFile(overcommitMemoryFilePath)
	if err != nil {
		return _OVERCOMMIT_HEURISTIC
	}
	return parseOvercommitMode(data)
}

// Parses the contents of /proc/sys/vm/overcommit_memory
func parseOvercommitMode(data []byte) int {
	mode, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return _OVERCOMMIT_HEURISTIC
	}

	return mode
}

// Returns how many of 'want' runners to add, given the contents of /proc/meminfo. It uses at most
// half of the free commit (CommitLimit - Committed_AS), so each growth leaves at least as much free
// as it takes. Growth stops once less than 2*runnerCommit is free.
func fitRunners(want int32, meminfo []byte) int32 {
	limit, committed, ok := parseCommit(meminfo)
	if !ok {
		return want
	}

	fit := (limit - committed) / (2 * runnerCommit)
	if fit <= 0 {
		return 0
	}

	if fit < int64(want) {
		return int32(fit)
	}

	return want
}

// Returns CommitLimit and Committed_AS from /proc/meminfo, in bytes
func parseCommit(meminfo []byte) (limit int64, committed int64, ok bool) {
	var haveLimit, haveCommitted bool

	scanner := bufio.NewScanner(bytes.NewReader(meminfo))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}

		var err error
		switch fields[0] {
		case "CommitLimit:":
			limit, err = meminfoBytes(fields)
			if err != nil {
				return 0, 0, false
			}
			haveLimit = true
		case "Committed_AS:":
			committed, err = meminfoBytes(fields)
			if err != nil {
				return 0, 0, false
			}
			haveCommitted = true
		}
	}

	return limit, committed, haveLimit && haveCommitted
}

func meminfoBytes(fields []string) (int64, error) {
	if len(fields) < 2 {
		return 0, fmt.Errorf("meminfo line %q has no value", strings.Join(fields, " "))
	}

	n, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("meminfo line %q has a bad value: %w", strings.Join(fields, " "), err)
	}

	if len(fields) > 2 && fields[2] == "kB" {
		n <<= 10
	}

	return n, nil
}
