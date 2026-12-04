//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/transactions"
)

// /admin/transactions/{txid} marshals the mutations of a transaction while its statements add to them
// run with -race
func TestTransactionMutationsMarshalWhileAdding(t *testing.T) {
	tm, err := NewTransactionMutations(false, 0)
	if err != nil {
		t.Fatalf("NewTransactionMutations: %v", err)
	}

	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			if _, err := json.Marshal(tm); err != nil {
				t.Errorf("Marshal: %v", err)
				return
			}
		}
	}()

	for i := 0; i < 2000; i++ {
		ks := fmt.Sprintf("default:b%d.s.c", i%3)
		_, err := tm.Add(MOP_UPSERT, ks, fmt.Sprintf("b%d", i%3), "s", "c", "", 8, fmt.Sprintf("k%d", i),
			map[string]interface{}{"v": i}, 0, 0, 0, nil, nil, nil, 16)
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		if i%10 == 9 {
			if err := tm.MergeDeltaKeyspace(); err != nil {
				t.Fatalf("MergeDeltaKeyspace: %v", err)
			}
		}
	}
	close(done)
	wg.Wait()
}

func newTestMutations(t *testing.T, n int) *TransactionMutations {
	tm, err := NewTransactionMutations(false, 0)
	if err != nil {
		t.Fatalf("NewTransactionMutations: %v", err)
	}
	for i := 0; i < n; i++ {
		_, err := tm.Add(MOP_UPSERT, "default:b.s.c", "b", "s", "c", "", 8, fmt.Sprintf("k%d", i),
			map[string]interface{}{"v": i}, 0, 0, 0, nil, nil, nil, 16)
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
	}
	if err := tm.MergeDeltaKeyspace(); err != nil {
		t.Fatalf("MergeDeltaKeyspace: %v", err)
	}
	return tm
}

// a reader holding the mutations while they are recycled must not find its mutex zeroed
// (fatal error: sync: RUnlock of unlocked RWMutex)
func TestTransactionMutationsMarshalWhileRecycling(t *testing.T) {
	if raceDetector {
		t.Skip("the transaction pools are lock free (FastPool), which the race detector reports; " +
			"this test finds the crash or hang without it")
	}
	for i := 0; i < 200; i++ {
		tm := newTestMutations(t, 50)
		start := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			close(start)
			for j := 0; j < 20; j++ {
				json.Marshal(tm)
			}
		}()
		<-start
		released := make(chan struct{})
		go func() {
			defer close(released)
			var memSize int64
			tm.DeleteAll(true, &memSize)
			tm.Recycle()
		}()
		waitFor(t, done, released)
	}
}

// GET /admin/transactions/{txid} while the transaction commits or rolls back: Content() must see
// the mutations whole or not at all, never emptied or recycled by releaseTxMutations()
func TestTranContextContentWhileReleasing(t *testing.T) {
	if raceDetector {
		t.Skip("the transaction pools are lock free (FastPool), which the race detector reports; " +
			"this test finds the crash or hang without it")
	}
	const n = 10
	for i := 0; i < 5000; i++ {
		txContext := transactions.NewTxContext(false, nil, time.Minute, 0, 0, datastore.DL_NONE,
			datastore.IL_READ_COMMITTED, datastore.NOT_SET, "", 0, 0, "")
		tm := newTestMutations(t, n)
		txContext.SetTxMutations(tm)

		start := make(chan struct{})
		done := make(chan struct{})
		var bad interface{}
		go func() {
			defer close(done)
			close(start)
			for j := 0; j < 10; j++ {
				r := map[string]interface{}{}
				txContext.Content(r, true)
				m, ok := r["mutations"]
				if !ok {
					continue
				}
				if values := countMutationValues(m); values != n {
					bad = m
					return
				}
			}
		}()
		<-start
		released := make(chan struct{})
		go func() {
			defer close(released)
			releaseTxMutations(txContext, tm)
		}()
		waitFor(t, done, released)
		if bad != nil {
			t.Fatalf("iteration %d: Content() saw released mutations: %v", i, bad)
		}
	}
}

// the number of staged values in the mutations Content() returns
func countMutationValues(m interface{}) int {
	count := 0
	mm, _ := m.(map[string]interface{})
	dts, _ := mm["deltatables"].(map[string]interface{})
	for _, dt := range dts {
		dk, _ := dt.(map[string]interface{})
		values, _ := dk["values"].(map[string]interface{})
		count += len(values)
	}
	return count
}

// a zeroed mutex can also leave the reader and the release hanging
func waitFor(t *testing.T, chans ...chan struct{}) {
	timeout := time.After(10 * time.Second)
	for _, c := range chans {
		select {
		case <-c:
		case <-timeout:
			t.Fatalf("reader or release did not finish")
		}
	}
}
