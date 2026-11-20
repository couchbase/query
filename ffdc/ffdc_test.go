//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package ffdc

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// Two events that share both actions: each action must run once, and both occurrences must return to idle.
func TestCaptureMultipleRunsSharedActionsOnce(t *testing.T) {
	const syncAction, asyncAction = "tsyn", "tasy"
	var syncRuns, asyncRuns atomic.Int32

	savedPath, savedOperations, savedReasons := cbLogDir, operations, reasons
	t.Cleanup(func() { cbLogDir, operations, reasons = savedPath, savedOperations, savedReasons })

	cbLogDir = t.TempDir()
	operations = map[string]operationConfig{
		syncAction:  {op: func(io.Writer) error { syncRuns.Add(1); return nil }},
		asyncAction: {op: func(io.Writer) error { asyncRuns.Add(1); return nil }, async: true},
	}
	first := &reason{event: "TA", actions: []string{syncAction, asyncAction}}
	second := &reason{event: "TB", actions: []string{asyncAction, syncAction}}
	reasons = map[string]*reason{first.event: first, second.event: second}

	CaptureMultiple([]string{first.event, second.event})

	// the async action completes in its own goroutine
	deadline := time.Now().Add(5 * time.Second)
	for !isIdle(first) || !isIdle(second) {
		if time.Now().After(deadline) {
			t.Fatalf("occurrences not idle: first %v, second %v", stateOf(first), stateOf(second))
		}
		time.Sleep(10 * time.Millisecond)
	}

	if syncRuns.Load() != 1 || asyncRuns.Load() != 1 {
		t.Errorf("action runs: sync %d, async %d; want 1 each", syncRuns.Load(), asyncRuns.Load())
	}
	files, err := os.ReadDir(cbLogDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Errorf("got %d files, want 2", len(files))
	}
}

// A CPU capture skips without a file when FFDC already holds the profile.
func TestCPUCaptureSkipsWhenFFDCProfiling(t *testing.T) {
	var runs atomic.Int32
	setupCPUOperation(t, func(io.Writer) error { runs.Add(1); return nil })
	holder := "TX [0x1]"
	cpuProfileOwner.Store(&holder)

	occ := newTestOccurrence()
	// "TC" is not a valid reason but it doesn't matter because occ.capture only writes it in ffdc file
	if occ.capture("TC", CPU) {
		t.Error("capture reported a file, want none")
	}
	if runs.Load() != 0 {
		t.Errorf("CPU op ran %d times, want 0", runs.Load())
	}
	if cpuProfileOwner.Load() != &holder {
		t.Errorf("owner %v, want %q (unchanged)", cpuProfileOwner.Load(), holder)
	}
	assertNoFiles(t, occ)
}

// A CPU capture deletes its file when a profile outside FFDC holds the profiler.
func TestCPUCaptureRemovesFileWhenProfilerInUse(t *testing.T) {
	setupCPUOperation(t, func(io.Writer) error { return errCPUProfileInUse })

	occ := newTestOccurrence()
	occ.capture("TC", CPU)

	waitIdle(t, occ)

	if cpuProfileOwner.Load() != nil {
		t.Errorf("owner %q, want nil (released)", *cpuProfileOwner.Load())
	}
	assertNoFiles(t, occ)
}

// A CPU capture names its event and occurrence as owner while it runs, then keeps its file and frees the profiler.
func TestCPUCaptureReleasesOwnerWhenDone(t *testing.T) {
	var ownerWhileRunning atomic.Pointer[string]
	setupCPUOperation(t, func(io.Writer) error { ownerWhileRunning.Store(cpuProfileOwner.Load()); return nil })

	occ := newTestOccurrence()
	if !occ.capture("TC", CPU) {
		t.Error("capture reported no file, want one")
	}

	waitIdle(t, occ)
	if got := ownerWhileRunning.Load(); got == nil || *got != "TC [0x2]" {
		t.Errorf("owner while running %v, want \"TC [0x2]\"", got)
	}
	if cpuProfileOwner.Load() != nil {
		t.Errorf("owner %q, want nil (released)", *cpuProfileOwner.Load())
	}
	if len(occ.files) != 1 {
		t.Errorf("got %d tracked files, want 1", len(occ.files))
	}
}

// A CPU capture that cannot make its file frees the profiler before it returns.
func TestCPUCaptureReleasesOwnerWhenFileFails(t *testing.T) {
	var runs atomic.Int32
	setupCPUOperation(t, func(io.Writer) error { runs.Add(1); return nil })
	cbLogDir = filepath.Join(cbLogDir, "missing")

	occ := newTestOccurrence()
	if occ.capture("TC", CPU) {
		t.Error("capture reported a file, want none")
	}
	if runs.Load() != 0 {
		t.Errorf("CPU op ran %d times, want 0", runs.Load())
	}
	if cpuProfileOwner.Load() != nil {
		t.Errorf("owner %q, want nil (released)", *cpuProfileOwner.Load())
	}
	if occ.state.Load() != int32(_IDLE) {
		t.Errorf("state %d, want idle", occ.state.Load())
	}
}

// An action that made no file stays out of done, so the next event captures it and is named in done.
func TestCaptureRetriesActionWithNoFile(t *testing.T) {
	var runs atomic.Int32
	setupCPUOperation(t, func(io.Writer) error { runs.Add(1); return nil })
	first := &reason{event: "TA", actions: []string{CPU}}
	second := &reason{event: "TB", actions: []string{CPU}}
	done := make(map[string]string)

	// as if another FFDC occurrence holds the profiler
	holder := "TX [0x1]"
	cpuProfileOwner.Store(&holder)
	first.capture(done)

	if _, ok := done[CPU]; ok {
		t.Fatalf("done[%v] = %q after a skipped capture, want unset", CPU, done[CPU])
	}

	// the profiler is free now, so the second event retries the action the first one skipped
	cpuProfileOwner.Store(nil)
	second.capture(done)
	waitIdle(t, second.occurrences[0])

	if want := fmt.Sprintf("TB [%#x]", second.occurrences[0].id); done[CPU] != want {
		t.Errorf("done[%v] = %q, want %q", CPU, done[CPU], want)
	}

	if runs.Load() != 1 {
		t.Errorf("CPU op ran %d times, want 1", runs.Load())
	}
}

// A sync action whose write fails stays out of done, so the next event captures it.
func TestCaptureRetriesFailedSyncAction(t *testing.T) {
	const syncAction = "tsyn"
	var runs atomic.Int32

	savedPath, savedOperations := cbLogDir, operations
	t.Cleanup(func() { cbLogDir, operations = savedPath, savedOperations })
	cbLogDir = t.TempDir()
	operations = map[string]operationConfig{
		syncAction: {op: func(io.Writer) error {
			if runs.Add(1) == 1 {
				return io.ErrShortWrite
			}
			return nil
		}},
	}
	first := &reason{event: "TA", actions: []string{syncAction}}
	second := &reason{event: "TB", actions: []string{syncAction}}
	done := make(map[string]string)

	first.capture(done)
	if _, ok := done[syncAction]; ok {
		t.Fatalf("done[%v] = %q after a failed capture, want unset", syncAction, done[syncAction])
	}

	second.capture(done)
	if want := fmt.Sprintf("TB [%#x]", second.occurrences[0].id); done[syncAction] != want {
		t.Errorf("done[%v] = %q, want %q", syncAction, done[syncAction], want)
	}
	if runs.Load() != 2 {
		t.Errorf("action ran %d times, want 2", runs.Load())
	}
}

// The fake CPU op returns at once; the 5 s limit only stops a broken test from hanging.
func waitIdle(t *testing.T, occ *occurrence) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for occ.state.Load() != int32(_IDLE) {
		if time.Now().After(deadline) {
			t.Fatal("occurrence not idle")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A fake op, so tests neither profile for 10 s nor clash with go test -cpuprofile.
// The cleanup frees the CPU flag, so a test that fails while holding it cannot break later tests.
func setupCPUOperation(t *testing.T, op func(io.Writer) error) {
	savedPath, savedOperations := cbLogDir, operations
	t.Cleanup(func() {
		cbLogDir, operations = savedPath, savedOperations
		cpuProfileOwner.Store(nil)
	})
	cbLogDir = t.TempDir()
	operations = map[string]operationConfig{CPU: {op: op, async: true}}
}

// pendingCaptures is 1 because each test captures one action, which returns the occurrence to idle.
func newTestOccurrence() *occurrence {
	occ := &occurrence{id: 2, ts: "ts"}
	occ.state.Store(int32(_CAPTURING))
	occ.pendingCaptures.Store(1)
	return occ
}

func assertNoFiles(t *testing.T, occ *occurrence) {
	t.Helper()
	files, err := os.ReadDir(cbLogDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 || len(occ.files) != 0 {
		t.Errorf("got %d files on disk, %d tracked; want 0", len(files), len(occ.files))
	}
}

func isIdle(r *reason) bool {
	return len(r.occurrences) == 1 && r.occurrences[0].state.Load() == int32(_IDLE)
}

func stateOf(r *reason) []int32 {
	var states []int32
	for _, occ := range r.occurrences {
		states = append(states, occ.state.Load())
	}
	return states
}
