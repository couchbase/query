//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"fmt"
	"testing"

	"github.com/couchbase/query/errors"
)

const _TEST_KS = "default:b.s.c"

type txTester struct {
	*testing.T
	tm *TransactionMutations
}

func newTxTester(t *testing.T) *txTester {
	tm, err := NewTransactionMutations(false, 0)
	if err != nil {
		t.Fatalf("NewTransactionMutations: %v", err)
	}
	return &txTester{t, tm}
}

func (this *txTester) add(key string, val interface{}) {
	this.Helper()
	_, err := this.tm.Add(MOP_UPDATE, _TEST_KS, "b", "s", "c", "", 8, key, val, 1, MV_FLAGS_WRITE, 0, nil, nil, nil, 8)
	if err != nil {
		this.Fatalf("Add(%v): %v", key, err)
	}
}

// successful statement
func (this *txTester) update(key string, val interface{}) {
	this.Helper()
	this.add(key, val)
	if err := this.tm.MergeDeltaKeyspace(); err != nil {
		this.Fatalf("MergeDeltaKeyspace: %v", err)
	}
}

// statement that fails after mutating the key
func (this *txTester) failedUpdate(key string, val interface{}) {
	this.Helper()
	this.add(key, val)
	this.rollback("")
}

func (this *txTester) savepoint(name string) {
	this.Helper()
	if err := this.tm.SetSavepoint(name); err != nil {
		this.Fatalf("SetSavepoint(%v): %v", name, err)
	}
}

func (this *txTester) rollback(name string) {
	this.Helper()
	slog, sindex, undo, err := this.tm.GetSavepointRange(name)
	if err == nil && undo {
		err = this.tm.UndoLog(slog, sindex)
	}
	if err != nil {
		this.Fatalf("rollback(%q): %v", name, err)
	}
}

func (this *txTester) noSavepoint(name string) {
	this.Helper()
	if _, _, _, err := this.tm.GetSavepointRange(name); err == nil || err.Code() != errors.E_NO_SAVEPOINT {
		this.Fatalf("savepoint %q: expected %v, got %v", name, errors.E_NO_SAVEPOINT, err)
	}
}

// nil val means key must not be in the delta keyspace
func (this *txTester) expect(key string, val interface{}) {
	this.Helper()
	mvs := make(map[string]*MutationValue, 1)
	if _, _, err := this.tm.Fetch(_TEST_KS, []string{key}, mvs); err != nil {
		this.Fatalf("Fetch(%v): %v", key, err)
	}
	var got interface{}
	if mv := mvs[key]; mv != nil {
		got = mv.Val
	}
	if got != val {
		this.Fatalf("key %v: expected %v, got %v", key, val, got)
	}
}

func TestSavepointRollbackRepeat(t *testing.T) {
	tx := newTxTester(t)
	tx.update("k1", 1)
	tx.savepoint("a")
	for i := 2; i < 5; i++ {
		tx.update("k1", i)
		tx.update("k2", i)
		tx.expect("k1", i)
		tx.rollback("a")
		tx.expect("k1", 1)
		tx.expect("k2", nil)
	}
	tx.rollback("a") // nothing to undo
	tx.expect("k1", 1)
}

func TestSavepointRollbackRemovesLater(t *testing.T) {
	tx := newTxTester(t)
	tx.savepoint("a")
	tx.savepoint("b") // adjacent marker
	tx.update("k1", 1)
	tx.savepoint("c")
	tx.update("k1", 2)

	tx.rollback("b")
	tx.expect("k1", nil)
	tx.noSavepoint("c")

	tx.update("k1", 3)
	tx.rollback("a")
	tx.expect("k1", nil)
	tx.noSavepoint("b")
	tx.rollback("a")
}

func TestSavepointReusedName(t *testing.T) {
	tx := newTxTester(t)
	tx.savepoint("a")
	tx.update("k1", 1)
	tx.savepoint("a")
	for i := 2; i < 4; i++ {
		tx.update("k1", i)
		tx.rollback("a")
		tx.expect("k1", 1)
	}
}

// savepoint marker at every position around the transaction log boundary
func TestSavepointLogBoundary(t *testing.T) {
	for n := _TM_DEF_LOGSIZE - 4; n <= _TM_DEF_LOGSIZE+4; n++ {
		t.Run(fmt.Sprintf("marker%d", n), func(t *testing.T) {
			tx := newTxTester(t)
			for i := 0; i < n; i++ {
				tx.savepoint(fmt.Sprintf("f%d", i))
			}
			tx.savepoint("a")
			if pos := tx.tm.savepoints["a"]; pos != uint64(n) {
				t.Fatalf("marker expected at %d, got %d", n, pos)
			}
			tx.rollback("a") // marker is the last entry
			for r := 0; r < 3; r++ {
				for i := 0; i < _TM_DEF_LOGSIZE; i++ {
					tx.update("k1", i)
				}
				tx.failedUpdate("k1", -1)
				tx.expect("k1", _TM_DEF_LOGSIZE-1)
				tx.rollback("a")
				tx.expect("k1", nil)
				if tm := tx.tm.TotalMutations(); tm != uint64(n+1) {
					t.Fatalf("log size expected %d, got %d", n+1, tm)
				}
			}
		})
	}
}

func TestSavepointFailedStatement(t *testing.T) {
	// statement fails before any savepoint
	tx := newTxTester(t)
	tx.update("k1", 1)
	tx.failedUpdate("k1", 2)
	tx.expect("k1", 1)
	tx.savepoint("a")
	tx.rollback("a")
	if lv := tx.tm.logs[0].logValues; len(lv) != 1 || lv[0] == nil || lv[0].logType != TL_SAVEPOINT {
		t.Fatalf("savepoint marker is not in the transaction log: %v", lv)
	}
	tx.failedUpdate("k1", 3)
	tx.expect("k1", 1)
	for i := 4; i < 6; i++ {
		tx.update("k1", i)
		tx.failedUpdate("k1", 100)
		tx.expect("k1", i)
		tx.rollback("a")
		tx.expect("k1", 1)
	}
}
