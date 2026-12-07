//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package http

import (
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
)

// MB-76041: once getInternal() has returned, the request owns the writer and goes on to
// write the suffix, return the buffer to the pool and recycle the request. The operator
// must not be able to get the writer from then on.
//
// Both handoffs are exercised:
//   - the operator waits in getExternal() for releaseExternal() (first row of a fast query)
//   - the operator takes the writer again right after releaseInternal() woke getInternal()
func TestWriterHandoffMB76041(t *testing.T) {
	iterations := 20000
	if testing.Short() {
		iterations = 2000
	}
	var violations int64
	for i := 0; i < iterations; i++ {
		var w bufferedWriter
		w.cond.L = &w.lock
		var internalDone int32
		var wg sync.WaitGroup

		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if w.getExternal() {
					return
				}
				if atomic.LoadInt32(&internalDone) != 0 {
					atomic.AddInt64(&violations, 1)
				}
				runtime.Gosched()

				// getInternal() may also have returned while we held the writer
				if atomic.LoadInt32(&internalDone) != 0 {
					atomic.AddInt64(&violations, 1)
				}
				w.releaseInternal()
			}
		}()

		// let the operator block waiting for the request to release the writer
		if i%2 == 0 {
			runtime.Gosched()
		}
		w.releaseExternal()
		if i%2 == 1 {
			runtime.Gosched()
		}
		w.getInternal()
		atomic.StoreInt32(&internalDone, 1)
		runtime.Gosched()
		wg.Wait()
	}
	if violations != 0 {
		t.Fatalf("operator got the writer %d times after getInternal() returned", violations)
	}
}
