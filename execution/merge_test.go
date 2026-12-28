//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package execution

import (
	"testing"
	"time"
)

// The times of the parallel copies are added to the same action, whichever actions the MERGE has.
func TestMergeAccrueTimes(t *testing.T) {
	action := func(d time.Duration) *Noop {
		rv := &Noop{}
		rv.execTime = d
		return rv
	}
	for i := 1; i < 8; i++ {
		merge, other := &Merge{}, &Merge{}
		if i&1 != 0 {
			merge.update, other.update = action(1), action(10)
		}
		if i&2 != 0 {
			merge.delete, other.delete = action(2), action(20)
		}
		if i&4 != 0 {
			merge.insert, other.insert = action(4), action(40)
		}
		merge.accrueTimes(other)
		for j, op := range []Operator{merge.update, merge.delete, merge.insert} {
			if op != nil && op.(*Noop).execTime != time.Duration(11<<j) {
				t.Errorf("actions %d: action %d has time %d", i, j, op.(*Noop).execTime)
			}
		}
	}
}

// Only with parallel copies is the input read to the end when LIMIT is reached, so all of them must know that there are others.
func TestMergeCopies(t *testing.T) {
	merge := &Merge{actions: new(int64), copies: new(int64)}
	*merge.copies = 1
	other := merge.Copy().(*Merge)
	if merge.copies != other.copies || *merge.copies != 2 {
		t.Errorf("expected 2 copies, got %d and %d", *merge.copies, *other.copies)
	}
}
