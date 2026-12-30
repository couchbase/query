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
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/transactions"
)

// newTestTransactionMutations returns transaction mutations with logSize
// values per log, holding one savepoint marker per name.
func newTestTransactionMutations(t *testing.T, logSize int, savepoints ...string) *TransactionMutations {
	t.Helper()
	tm, err := NewTransactionMutations(false, 0)
	if err != nil {
		t.Fatalf("NewTransactionMutations: %v", err)
	}
	tm.logSize = logSize
	for _, s := range savepoints {
		if err = tm.SetSavepoint(s); err != nil {
			t.Fatalf("SetSavepoint(%s): %v", s, err)
		}
	}
	return tm
}

func undoToSavepoint(t *testing.T, tm *TransactionMutations, sname string) {
	t.Helper()
	slog, sindex, undo, err := tm.GetSavepointRange(sname)
	if err != nil || !undo {
		t.Fatalf("GetSavepointRange(%s): undo %v, err %v", sname, undo, err)
	}
	if err = tm.UndoLog(slog, sindex); err != nil {
		t.Fatalf("UndoLog: %v", err)
	}
}

func assertLogValuesCleared(t *testing.T, name string, s TransactionLogValues, from int) {
	t.Helper()
	for i, v := range s[from:] {
		if v != nil {
			t.Fatalf("%s: slot %d still points at a pooled log value", name, from+i)
		}
	}
}

func assertLogsCleared(t *testing.T, logs []*TransactionLog, from int) {
	t.Helper()
	for i, tl := range logs[from:] {
		if tl != nil {
			t.Fatalf("logs: slot %d still points at a dropped log", from+i)
		}
	}
}

// Rolling back to a savepoint pools the undone log values; the log slices must
// not keep pointers to them, whether the slice is kept (the savepoint's log)
// or pooled (later logs), and the list of logs must not keep the later logs.
func TestUndoLogClearsRolledBackLogValues(t *testing.T) {
	// two values per log: s1, s2 in logs[0], s3, s4 in logs[1]
	tm := newTestTransactionMutations(t, 2, "s1", "s2", "s3", "s4")
	if len(tm.logs) != 2 {
		t.Fatalf("expected 2 logs, got %d", len(tm.logs))
	}

	logs := tm.logs[:cap(tm.logs)]
	startLog := tm.logs[0].logValues[:cap(tm.logs[0].logValues)]
	laterLog := tm.logs[1].logValues[:cap(tm.logs[1].logValues)]

	undoToSavepoint(t, tm, "s1")

	// later savepoints were undone, s1 is kept
	if _, ok := tm.savepoints["s1"]; !ok || len(tm.savepoints) != 1 {
		t.Fatalf("expected only savepoint s1 to remain, got %v", tm.savepoints)
	}
	if len(tm.logs) != 1 || tm.logs[0].Len() != 1 {
		t.Fatalf("expected 1 log with 1 value, got %d logs", len(tm.logs))
	}

	assertLogValuesCleared(t, "savepoint log", startLog, 1)
	// already cleared by TransactionLogValuesPool.Put (MB-45898): kept as a regression guard
	assertLogValuesCleared(t, "later log", laterLog, 0)
	assertLogsCleared(t, logs, 1)
}

// Rolling back while a statement is writing to a keyspace drops that
// statement's logs without replaying them; the list of logs must not keep
// pointers to them.
func TestUndoLogClearsDroppedKeyspaceLogs(t *testing.T) {
	// s1, s2 in logs[0], then the statement's keyspace marker and k1 in
	// logs[1], k2, k3 in logs[2] and k4 in logs[3]
	tm := newTestTransactionMutations(t, 2, "s1", "s2")
	for _, k := range []string{"k1", "k2", "k3", "k4"} {
		if _, err := tm.Add(MOP_INSERT, "ks", "b", "s", "c", "", 0, k, nil, 0,
			MV_FLAGS_WRITE, 0, nil, nil, nil, 0); err != nil {
			t.Fatalf("Add(%s): %v", k, err)
		}
	}
	if len(tm.logs) != 4 || tm.curKeyspace != "ks" {
		t.Fatalf("expected 4 logs and current keyspace ks, got %d logs, keyspace %q",
			len(tm.logs), tm.curKeyspace)
	}

	logs := tm.logs[:cap(tm.logs)]

	undoToSavepoint(t, tm, "s1")

	if len(tm.logs) != 1 || tm.logs[0].Len() != 1 {
		t.Fatalf("expected 1 log with 1 value, got %d logs", len(tm.logs))
	}
	assertLogsCleared(t, logs, 1)
}

// DeleteAll pools every log's values; the list of logs must not keep the logs.
func TestDeleteAllClearsLogs(t *testing.T) {
	tm := newTestTransactionMutations(t, 2, "s1", "s2", "s3")
	logs := tm.logs[:cap(tm.logs)]

	var memSize int64
	tm.DeleteAll(false, &memSize)

	if len(tm.logs) != 0 {
		t.Fatalf("expected no logs, got %d", len(tm.logs))
	}
	assertLogsCleared(t, logs, 0)
}

// /admin/transactions/{txid} marshals the mutations of a transaction while its statements add to them
// run with -race
func TestTransactionMutationsMarshalWhileAdding(t *testing.T) {
	tm, err := NewTransactionMutations(false, 0)
	if err != nil {
		t.Fatalf("NewTransactionMutations: %v", err)
	}

	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Go(func() {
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
	})

	for i := range 2000 {
		ks := fmt.Sprintf("default:b%d.s.c", i%3)
		_, err := tm.Add(MOP_UPSERT, ks, fmt.Sprintf("b%d", i%3), "s", "c", "", 8, fmt.Sprintf("k%d", i),
			map[string]any{"v": i}, 0, 0, 0, nil, nil, nil, 16)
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
	for i := range n {
		_, err := tm.Add(MOP_UPSERT, "default:b.s.c", "b", "s", "c", "", 8, fmt.Sprintf("k%d", i),
			map[string]any{"v": i}, 0, 0, 0, nil, nil, nil, 16)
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
	for range 200 {
		tm := newTestMutations(t, 50)
		start := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			close(start)
			for range 20 {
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
	for i := range 5000 {
		txContext := transactions.NewTxContext(false, nil, time.Minute, 0, 0, datastore.DL_NONE,
			datastore.IL_READ_COMMITTED, datastore.NOT_SET, "", 0, 0, "")
		tm := newTestMutations(t, n)
		txContext.SetTxMutations(tm)

		start := make(chan struct{})
		done := make(chan struct{})
		var bad any
		go func() {
			defer close(done)
			close(start)
			for range 10 {
				r := map[string]any{}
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
func countMutationValues(m any) int {
	count := 0
	mm, _ := m.(map[string]any)
	dts, _ := mm["deltatables"].(map[string]any)
	for _, dt := range dts {
		dk, _ := dt.(map[string]any)
		values, _ := dk["values"].(map[string]any)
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

func (this *txTester) add(key string, val any) {
	this.Helper()
	_, err := this.tm.Add(MOP_UPDATE, _TEST_KS, "b", "s", "c", "", 8, key, val, 1, MV_FLAGS_WRITE, 0, nil, nil, nil, 8)
	if err != nil {
		this.Fatalf("Add(%v): %v", key, err)
	}
}

// successful statement
func (this *txTester) update(key string, val any) {
	this.Helper()
	this.add(key, val)
	if err := this.tm.MergeDeltaKeyspace(); err != nil {
		this.Fatalf("MergeDeltaKeyspace: %v", err)
	}
}

// statement that fails after mutating the key
func (this *txTester) failedUpdate(key string, val any) {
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
func (this *txTester) expect(key string, val any) {
	this.Helper()
	mvs := make(map[string]*MutationValue, 1)
	if _, _, err := this.tm.Fetch(_TEST_KS, []string{key}, mvs); err != nil {
		this.Fatalf("Fetch(%v): %v", key, err)
	}
	var got any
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
			for range 3 {
				for i := range _TM_DEF_LOGSIZE {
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

func (this *txTester) quotaError(err errors.Error) {
	this.Helper()
	if err == nil || err.Code() != errors.E_TRANSACTION_MEMORY_QUOTA_EXCEEDED {
		this.Fatalf("expected quota error, got %v", err)
	}
}

// allow only given size of additional memory
func (this *txTester) setAvailable(size int64) {
	this.tm.memoryQuota = uint64(this.tm.TransactionUsedMemory() + size)
}

func (this *txTester) addSize(key string, val any, size int64) errors.Error {
	_, err := this.tm.Add(MOP_UPDATE, _TEST_KS, "b", "s", "c", "", 8, key, val, 1, MV_FLAGS_WRITE, 0, nil, nil, nil, size)
	return err
}

// Statement success must not fail once mutations are merged
func TestQuotaMerge(t *testing.T) {
	for _, sp := range []bool{false, true} {
		tx := newTxTester(t)
		if sp {
			tx.savepoint("a")
		}
		tx.add("k1", 1)
		tx.setAvailable(1)
		if err := tx.tm.MergeDeltaKeyspace(); err != nil {
			t.Fatalf("savepoint %v: MergeDeltaKeyspace: %v", sp, err)
		}
		tx.expect("k1", 1)
		tx.quotaError(tx.addSize("k2", 1, 8))
		tx.rollback("")
		if sp {
			tx.rollback("a")
			tx.expect("k1", nil)
		}
	}
}

// Rejected mutation is not accounted
func TestQuotaRejectedMutation(t *testing.T) {
	for _, sp := range []bool{false, true} {
		tx := newTxTester(t)
		if sp {
			tx.savepoint("a")
		}
		tx.update("k1", 1)
		tx.setAvailable(5000)
		for range 3 {
			tx.quotaError(tx.addSize("k2", 1, 10000))
			tx.rollback("")
			tx.expect("k2", nil)
		}
		tx.update("k2", 2)
		tx.expect("k2", 2)
		if sp {
			tx.rollback("a")
			tx.expect("k1", nil)
			tx.expect("k2", nil)
		}
	}
}

// Failed SAVEPOINT must not set or move the savepoint. Markers include start of the new log
func TestQuotaSavepoint(t *testing.T) {
	for _, n := range []int{0, 1, _TM_DEF_LOGSIZE - 2, _TM_DEF_LOGSIZE - 1, _TM_DEF_LOGSIZE} {
		tx := newTxTester(t)
		tx.savepoint("a")
		tx.update("k1", 1)
		for tx.tm.TotalMutations() < uint64(n) {
			tx.savepoint("f")
		}
		pos, total := tx.tm.savepoints["a"], tx.tm.TotalMutations()
		tx.setAvailable(1)
		tx.quotaError(tx.tm.SetSavepoint("a"))
		tx.quotaError(tx.tm.SetSavepoint("b"))
		tx.noSavepoint("b")
		if tx.tm.savepoints["a"] != pos || tx.tm.TotalMutations() != total {
			t.Fatalf("savepoint %d -> %d, log size %d -> %d", pos, tx.tm.savepoints["a"], total, tx.tm.TotalMutations())
		}

		// statement fails adding keyspace marker
		tx.quotaError(tx.addSize("k1", 2, 8))
		tx.rollback("")
		tx.expect("k1", 1)

		tx.rollback("a")
		tx.expect("k1", nil)
	}
}

func TestUndoError(t *testing.T) {
	tx := newTxTester(t)
	tx.savepoint("a")
	tx.update("k1", 1)
	delete(tx.tm.keyspaces, _TEST_KS)
	slog, sindex, _, _ := tx.tm.GetSavepointRange("a")
	if err := tx.tm.UndoLog(slog, sindex); err == nil {
		t.Fatalf("expected undo error")
	}
}

// memory held by the delta keyspaces and transaction log
func (this *txTester) checkMemory(base int64, msg string) {
	this.Helper()
	size := base
	for _, dk := range this.tm.keyspaces {
		size += _DELTAKEYSPACE_SZ + _SZ*_DK_DEF_SIZE
		for k, mv := range dk.values {
			size += _MUTATIONVALUE_SZ + int64(len(k)) + mv.memSize
		}
	}
	for _, tl := range this.tm.logs {
		for _, tlv := range tl.logValues {
			size += _TRANSACTIONLOGVALUE_SZ + int64(len(tlv.key)) + tlv.oldMemSize
		}
	}
	if used := this.tm.TransactionUsedMemory(); used != size {
		this.Fatalf("%s: used memory expected %d, got %d", msg, size, used)
	}
}

func TestTransactionMemoryAccounting(t *testing.T) {
	ops := []MutateOp{MOP_INSERT, MOP_UPSERT, MOP_UPDATE, MOP_DELETE}
	for seed := range int64(200) {
		rnd := rand.New(rand.NewSource(seed))
		tx := newTxTester(t)
		base := tx.tm.TransactionUsedMemory()
		for i := range 200 {
			msg := fmt.Sprintf("seed %d step %d", seed, i)
			// half of the seeds have no savepoints
			if n := rnd.Intn(10); n == 0 && seed%2 == 0 {
				tx.savepoint(fmt.Sprintf("s%d", rnd.Intn(3)))
			} else if n == 1 && len(tx.tm.savepoints) > 0 {
				for s := range tx.tm.savepoints {
					tx.rollback(s)
					break
				}
			} else {
				// statement on distinct keys
				ks := fmt.Sprintf("ks%d", rnd.Intn(2))
				failed := false
				for _, k := range rnd.Perm(4)[:1+rnd.Intn(3)] {
					key := fmt.Sprintf("key%d", k)
					op := ops[rnd.Intn(len(ops))]
					tx.tm.memoryQuota = 0
					if rnd.Intn(5) == 0 {
						tx.setAvailable(int64(rnd.Intn(1500)))
					}
					// INSERT of existing key is an error, nothing is added
					_, err := tx.tm.Add(op, ks, "b", "s", "c", "", 8, key, i, 1, MV_FLAGS_WRITE, 0, []byte("meta"),
						nil, nil, int64(1000+rnd.Intn(1000)))
					if err != nil && err.Code() == errors.E_TRANSACTION_MEMORY_QUOTA_EXCEEDED {
						failed = true // statement stops and is undone
						break
					} else if err != nil && err.Code() != errors.E_DUPLICATE_KEY {
						t.Fatalf("%s: %v", msg, err)
					}
				}
				tx.tm.memoryQuota = 0
				if failed || rnd.Intn(3) == 0 {
					tx.rollback("")
				} else if err := tx.tm.MergeDeltaKeyspace(); err != nil {
					t.Fatalf("%s: %v", msg, err)
				}
			}
			tx.checkMemory(base, msg)
		}
	}
}

func TestTransactionMemoryQuota(t *testing.T) {
	for _, sp := range []bool{false, true} {
		tx := newTxTester(t)
		if sp {
			tx.savepoint("a")
		}
		tx.tm.memoryQuota = 10000
		tx.update("k1", 1)
		for range 100 {
			tx.failedUpdate("k1", 2)
		}
		_, err := tx.tm.Add(MOP_UPDATE, _TEST_KS, "b", "s", "c", "", 8, "k2", 1, 1, MV_FLAGS_WRITE, 0, nil, nil, nil, 10000)
		if err == nil || err.Code() != errors.E_TRANSACTION_MEMORY_QUOTA_EXCEEDED {
			t.Fatalf("savepoint %v: expected quota error, got %v", sp, err)
		}
	}
}

// Updating same documents again needs only additional memory
func TestQuotaReplace(t *testing.T) {
	update := func(tx *txTester, size int64) errors.Error {
		for _, k := range []string{"k1", "k2", "k3"} {
			if err := tx.addSize(k, size, size); err != nil {
				tx.rollback("")
				return err
			}
		}
		return tx.tm.MergeDeltaKeyspace()
	}

	tx := newTxTester(t)
	tx.tm.memoryQuota = 40000
	for i := range 5 {
		if err := update(tx, 10000); err != nil {
			t.Fatalf("update %d: %v", i, err)
		}
		tx.quotaError(update(tx, 14000))
		tx.expect("k1", int64(10000))
	}

	// transaction log retains the replaced values
	tx = newTxTester(t)
	tx.savepoint("a")
	tx.tm.memoryQuota = 40000
	if err := update(tx, 10000); err != nil {
		t.Fatalf("update: %v", err)
	}
	tx.quotaError(update(tx, 10000))
	tx.expect("k1", int64(10000))
}

// MB-76810: a document inserted and deleted by the transaction stays marked, also when a nested statement merges the changes of
// a DELETE that then deletes the document again
func TestTransactionInsertDelete(t *testing.T) {
	tx := newTxTester(t)
	add := func(op MutateOp, cas uint64) {
		if _, err := tx.tm.Add(op, _TEST_KS, "b", "s", "c", "u", 8, "k1", 1, cas, MV_FLAGS_WRITE, 0, nil, nil, nil, 8); err != nil {
			t.Fatalf("Add: %v", err)
		}
		if err := tx.tm.MergeDeltaKeyspace(); err != nil {
			t.Fatalf("Merge: %v", err)
		}
	}
	check := func(op MutateOp, inserted bool) {
		t.Helper()
		mv := tx.tm.keyspaces[_TEST_KS].values["k1"]
		if mv.Op != op || mv.KvCas != 0 || ((mv.Flags&MV_FLAGS_INSERTED) != 0) != inserted {
			t.Errorf("op %v flags %v cas %v", mv.Op, mv.Flags, mv.KvCas)
		}
	}
	add(MOP_INSERT, 0)
	for i := 0; i < 2; i++ {
		add(MOP_DELETE, 777)
		check(MOP_DELETE, true)
	}
	add(MOP_INSERT, 0)
	check(MOP_INSERT, false)

	// a plan can ask for the changes of a keyspace that the transaction hasn't changed
	if keys, err := tx.tm.GetDeltaKeyspaceKeys("default:b.s.other"); len(keys) != 0 || err != nil {
		t.Errorf("keys %v error %v", keys, err)
	}
}
