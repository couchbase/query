//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package javascript

import (
	"time"
)

// Runner pool sizing (MB-75903)
//
// A runner is one V8 isolate in js-evaluator, and every javascript UDF call needs a free one. Each
// engine sizes its pool the same way, whatever the kernel's overcommit setting:
//   - Start lazily: no runners until the engine's first UDF call.
//   - Grow on demand: when only a few runners are free, the request that notices it adds a batch.
//   - Shrink when idle: periodically, the pool is cut down towards twice the most runners busy at
//     once since the last check, never below its start size. Keeping twice the peak stops the pool from
//     growing straight back.
//
// How costly a runner is depends on the kernel's vm.overcommit_memory setting (see
// runner_capacity.go), so the pool is sized differently for each:
//   - 0 or 1 (the default): runners are cheap, because the kernel does not count their reserved
//     memory against any limit. The pool starts with 32 runners and grows by 32 at a time. When
//     the load drops, it removes at most 32 runners per check, so if the load comes back soon,
//     most runners are still there.
//   - 2 (strict): runners are expensive. The kernel counts each runner's reserved memory (512 MiB
//     on x64) against a node-wide limit, and once that limit is hit, every process on the node
//     fails to allocate memory. So the pool starts with just 6 runners, and each time it grows it
//     adds no more runners than fit in half of the memory still free under the limit. When the
//     load drops, it removes all extra runners at once, so other services can use that memory.
//
// vm.overcommit_memory is read each time a pool starts, grows or shrinks, and is never
// cached. So if it is changed while the server is running, the pools follow the new setting from
// their next growth or shrink, without a restart.
//
// This sizing works around MB-75903. The real fix is MB-75902: js-evaluator setting a much smaller
// code range for each runner, so that a runner costs far less memory. Once MB-75902 is fixed,
// revisit the handling for strict overcommit mode i.e vm.overcommit_memory = 2 and adjust these limits if needed.

const _START_RUNNERS = 32               // start and floor of the pool when not in strict overcommit mode
const _START_RUNNERS_COMMIT_LIMITED = 6 // start and floor of the pool when in strict overcommit mode
const _MAX_THREAD_COUNT = 4096
const _GROW_STEP = 32
const _GROW_THRESHOLD = 4
const _SHRINK_INTERVAL = time.Minute
const _SHRINK_STEP = 32
const _START_BACKOFF = time.Minute    // after an engine fails to start, how long start() fails at once without trying again
const _GROW_BACKOFF = 5 * time.Second // after a growth adds no runners, how long grow() fails at once without trying again
const _OVERCOMMIT_HEURISTIC = 0       // default overcommit mode i.e vm.overcommit_memory = 0
const _OVERCOMMIT_NEVER = 2           // strict overcommit mode i.e vm.overcommit_memory = 2

// Returns how few free runners there must be before the pool should be grown. The pool is grown
// a little before it runs out, so that new UDF calls do not have to wait for a runner. The margin
// is about an eighth of the pool, but at least 1 and at most 4 runners. The cap matters for large
// pools: an eighth of a large pool is a lot of free runners, and growing while that many are still
// free would add runners that aren't needed yet.
func growThreshold(threads int32) int32 {
	return min(max(threads/8, 1), _GROW_THRESHOLD)
}

// Returns how many runners to add when the pool grows. A small pool doubles, so that it quickly
// reaches a useful size. A larger pool grows by at most 32 runners at a time.
// The pool never grows past its maximum allowable size. Under strict overcommit,
// the runner pool implementation's memory check may then allow fewer runners than this.
func growStep(threads int32) int32 {
	return min(threads, _GROW_STEP, _MAX_THREAD_COUNT-threads)
}

// Returns the size the pool shrinks towards: twice the most runners that were busy at the same time
// since the last check, but never less than the pool's minimum size. Keeping twice the busiest
// moment gives headroom: as many runners stay free as were in use, so if the same load comes back,
// the pool can handle it without growing again.
func shrinkTarget(threads, minAvailable, floor int32) int32 {
	return max(floor, 2*(threads-minAvailable))
}
