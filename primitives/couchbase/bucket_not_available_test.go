//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/couchbase/gomemcached"
	memcached "github.com/couchbase/gomemcached/client"
	qerrors "github.com/couchbase/query/errors"
)

// MB-75752: SELECT_BUCKET fails with KEY_ENOENT while a restarted memcached loads the bucket

func selectBucketNoEnt() *gomemcached.MCResponse {
	return &gomemcached.MCResponse{Opcode: gomemcached.SELECT_BUCKET, Status: gomemcached.KEY_ENOENT}
}

// the text checks that callers apply to errors, possibly wrapped: none may take the converted error for a key not
// found (datastore/couchbase isNotFoundError matches "KEY_ENOENT") or for a dropped bucket
func checkNotAvailable(t *testing.T, what string, err error) {
	t.Helper()
	if !IsBucketNotAvailable(err) {
		t.Errorf("%s: %v is not a bucket not available error", what, err)
	}
	if IsKeyNoEntError(err) || strings.Contains(err.Error(), "KEY_ENOENT") {
		t.Errorf("%s: %v reads as a key not found", what, err)
	}
	if IsBucketNotFound(err) {
		t.Errorf("%s: %v reads as a bucket not found", what, err)
	}
}

func TestSelectBucketError(t *testing.T) {
	err := selectBucketError(selectBucketNoEnt(), "default", "127.0.0.1:11210")
	checkNotAvailable(t, "SELECT_BUCKET KEY_ENOENT", err)
	if exp := "Bucket not available on KV node 127.0.0.1:11210: default"; err.Error() != exp {
		t.Errorf("message %q, expected %q", err.Error(), exp)
	}
	if exp := "Bucket not available on KV node: default"; selectBucketError(selectBucketNoEnt(), "default", "").Error() != exp {
		t.Errorf("message without a node, expected %q", exp)
	}

	// as bulk get and do3 report it
	checkNotAvailable(t, "wrapped", fmt.Errorf("Connection Error %v : %v", "default", err))
	checkNotAvailable(t, "multiError", multiError{err, err})

	// anything else is left as it is
	get := &gomemcached.MCResponse{Opcode: gomemcached.GET, Status: gomemcached.KEY_ENOENT}
	if res := selectBucketError(get, "default", "n"); res != error(get) || !IsKeyNoEntError(res) || IsBucketNotAvailable(res) {
		t.Errorf("GET KEY_ENOENT changed to %v", res)
	}
	access := &gomemcached.MCResponse{Opcode: gomemcached.SELECT_BUCKET, Status: gomemcached.EACCESS}
	if res := selectBucketError(access, "default", "n"); res != error(access) || IsBucketNotAvailable(res) {
		t.Errorf("SELECT_BUCKET EACCESS changed to %v", res)
	}
	other := errors.New("connection reset by peer")
	if res := selectBucketError(other, "default", "n"); res != other {
		t.Errorf("non KV error changed to %v", res)
	}
	if res := selectBucketError(nil, "default", "n"); res != nil {
		t.Errorf("nil changed to %v", res)
	}
	if IsBucketNotAvailable(nil) {
		t.Errorf("nil is a bucket not available error")
	}
}

// the connection pool returns the converted error, and releases the create slot each time
func TestConnPoolSelectBucketNotAvailable(t *testing.T) {
	cp := newConnectionPool("kv:11210", &basicAuth{}, false, 3, 6, nil, "default", false)
	cp.mkConn = func(h string, ah AuthHandler, tlsConfig *tls.Config, bucketName string) (*memcached.Client, string, error) {
		return nil, "", selectBucketNoEnt()
	}
	defer cp.Close()

	// more attempts than create slots: a leaked slot would time out
	for i := 0; i < 2*cap(cp.createsem); i++ {
		conn, err := cp.GetWithTimeout(100 * time.Millisecond)
		if conn != nil || err == nil {
			t.Fatalf("attempt %d: expected an error, got %v, %v", i, conn, err)
		}
		checkNotAvailable(t, fmt.Sprintf("attempt %d", i), err)
		if !strings.Contains(err.Error(), "kv:11210: default") {
			t.Errorf("attempt %d: %v doesn't name the node and bucket", i, err)
		}
	}
}

// a chain entry of notAvailableTestBucket without a node
const noNode = math.MinInt32

// a bucket with vbucket 0, whose chain (active, then replicas) has a node for each of failures, but noNode: the
// node's connections fail to select the bucket the first failures times (all of them if negative). And an ns_server
// that returns the vbmap unchanged, or 404 if dropped
func notAvailableTestBucket(t *testing.T, dropped bool, failures ...int32) (b *Bucket, refreshes *int32) {
	refreshes = new(int32)

	vbsm := VBucketServerMap{NumReplicas: len(failures) - 1, VBucketMap: [][]int{{}}}
	var nodeFailures []int32
	for _, n := range failures {
		if n == noNode {
			vbsm.VBucketMap[0] = append(vbsm.VBucketMap[0], -1)
			continue
		}
		vbsm.VBucketMap[0] = append(vbsm.VBucketMap[0], len(vbsm.ServerList))
		vbsm.ServerList = append(vbsm.ServerList, fmt.Sprintf("kv%d:11210", len(vbsm.ServerList)))
		nodeFailures = append(nodeFailures, n)
	}
	resp, err := json.Marshal(map[string]interface{}{"name": "default", "uri": "/pools/default/buckets/default",
		"vBucketServerMap": map[string]interface{}{"numReplicas": vbsm.NumReplicas, "serverList": vbsm.ServerList,
			"vBucketMap": vbsm.VBucketMap}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(refreshes, 1)
		if dropped {
			http.NotFound(w, r)
			return
		}
		w.Write(resp)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	b = &Bucket{Name: "default", UUID: "0123456789abcdef", URI: "/pools/default/buckets/default",
		pool: &Pool{client: &Client{BaseURL: u}}}
	b.vBucketServerMap = unsafe.Pointer(&vbsm)
	b.nodeList = unsafe.Pointer(&[]Node{{Hostname: "kv0:8091"}})
	var pools []*connectionPool
	for i, n := range nodeFailures {
		left, always := n, n < 0
		cp := newConnectionPool(vbsm.ServerList[i], &basicAuth{}, false, 3, 6, nil, "default", false)
		cp.server = vbsm.ServerList[i] // as mkConnPool sets it: a refresh keeps the pool of a node it finds by it
		cp.mkConn = func(h string, ah AuthHandler, tlsConfig *tls.Config, bucketName string) (*memcached.Client, string, error) {
			if always || atomic.AddInt32(&left, -1) >= 0 {
				return nil, "", selectBucketNoEnt()
			}
			return testMkConn(h, ah, tlsConfig, bucketName)
		}
		pools = append(pools, cp)
		t.Cleanup(func() { cp.Close() })
	}
	b.connPools = unsafe.Pointer(&pools)
	return b, refreshes
}

func setNotAvailRefreshInterval(t *testing.T, d time.Duration) {
	old := notAvailRefreshInterval
	notAvailRefreshInterval = d
	t.Cleanup(func() { notAvailRefreshInterval = old })
}

// the operation rides through the load window: getVbConnection retries until the node has the bucket
func TestGetVbConnectionBucketNotAvailableRetried(t *testing.T) {
	// with the refreshes limited to one per interval, and not
	for _, c := range []struct {
		interval  time.Duration
		refreshes int32
	}{{time.Hour, 1}, {0, 3}} {
		setNotAvailRefreshInterval(t, c.interval)
		b, refreshes := notAvailableTestBucket(t, false, 3)
		calls := 0
		err := b.do3(0, func(mc *memcached.Client, vb uint16) error {
			calls++
			if mc.Replica() {
				t.Errorf("replica read without use_replica")
			}
			return nil
		}, false, false, false, minBackOffRetriesLimit)
		if err != nil || calls != 1 {
			t.Fatalf("expected the operation to run once after the retries, got %v after %d calls", err, calls)
		}
		if n := atomic.LoadInt32(refreshes); n != c.refreshes {
			t.Errorf("interval %v: expected %d refreshes for 3 retries, got %d", c.interval, c.refreshes, n)
		}

		// once the node has the bucket, connections keep succeeding
		for i := 0; i < 3; i++ {
			conn, err := b.getConnPool(0).GetWithTimeout(100 * time.Millisecond)
			if err != nil {
				t.Fatalf("connection %d after the load: %v", i, err)
			}
			defer b.getConnPool(0).Return(conn)
		}
	}
}

// many operations waiting for the same node make one refresh per interval between them, not one each
func TestGetVbConnectionBucketNotAvailableConcurrent(t *testing.T) {
	setNotAvailRefreshInterval(t, time.Hour)
	const ops = 16
	b, refreshes := notAvailableTestBucket(t, false, 2*ops)
	errs := make(chan error, ops)
	for i := 0; i < ops; i++ {
		go func() {
			errs <- b.do3(0, func(mc *memcached.Client, vb uint16) error { return nil }, false, false, false,
				minBackOffRetriesLimit)
		}()
	}
	for i := 0; i < ops; i++ {
		if err := <-errs; err != nil {
			t.Errorf("operation failed: %v", err)
		}
	}
	if n := atomic.LoadInt32(refreshes); n != 1 {
		t.Errorf("expected one refresh for %d operations, got %d", ops, n)
	}
}

// a SELECT_BUCKET inside the operation that finds no bucket (GetCollectionCID, GetCollectionsManifest) is retried
// on a new connection
func TestProcessOpErrorBucketNotAvailableRetried(t *testing.T) {
	b, _ := notAvailableTestBucket(t, false, 0)
	var conns []*memcached.Client
	err := b.do3(0, func(mc *memcached.Client, vb uint16) error {
		conns = append(conns, mc)
		if len(conns) == 1 {
			return selectBucketError(selectBucketNoEnt(), b.Name, "")
		}
		return nil
	}, false, false, false, minBackOffRetriesLimit)
	if err != nil || len(conns) != 2 {
		t.Fatalf("expected the operation to succeed on its second try, got %v after %d", err, len(conns))
	}
	if conns[0] == conns[1] {
		t.Errorf("retried on the connection that failed instead of a new one")
	}
}

// with use_replica, the read goes to a replica instead of waiting for the active node, as for a connection error
func TestGetVbConnectionBucketNotAvailableReplica(t *testing.T) {
	b, _ := notAvailableTestBucket(t, false, -1, 0)
	var replica bool
	err := b.do3(0, func(mc *memcached.Client, vb uint16) error {
		replica = mc.Replica()
		return nil
	}, false, true, false, minBackOffRetriesLimit)
	if err != nil || !replica {
		t.Fatalf("expected a replica read, got %v, replica %v", err, replica)
	}
	if !b.VBServerMap().IsDown(0) {
		t.Errorf("the active node isn't marked down after the replica read")
	}
}

// with use_replica but no node for the vbucket's replica (chain [0,-1]: one node, or a failover before a
// rebalance), the read waits for the active node instead of failing with no master, for a node loading the bucket
// and for a connection error alike
func TestGetVbConnectionUnassignedReplica(t *testing.T) {
	setNotAvailRefreshInterval(t, 0)
	for _, connErr := range []bool{false, true} {
		b, _ := notAvailableTestBucket(t, false, 2, noNode)
		if connErr {
			left := int32(2)
			b.getConnPool(0).mkConn = func(h string, ah AuthHandler, tlsConfig *tls.Config,
				bucketName string) (*memcached.Client, string, error) {
				if atomic.AddInt32(&left, -1) >= 0 {
					return nil, "", errors.New("dial tcp 127.0.0.1:11210: connect: connection refused")
				}
				return testMkConn(h, ah, tlsConfig, bucketName)
			}
		}
		replica := true
		err := b.do3(0, func(mc *memcached.Client, vb uint16) error {
			replica = mc.Replica()
			return nil
		}, false, true, false, minBackOffRetriesLimit)
		if err != nil || replica {
			t.Errorf("connection error %v: expected a read from the active node, got %v, replica %v", connErr, err,
				replica)
		}
	}
}

// whether err, or for a qerrors.Error its causes, contains text
func errContains(err error, text string) bool {
	if qe, ok := err.(qerrors.Error); ok {
		return qe.ContainsText(text)
	}
	return strings.Contains(err.Error(), text)
}

// a use_replica read that times out, connecting (getVbConnection) or reading (processOpError), moves to the
// vbucket's replica if it has a node, and otherwise fails with the timeout rather than "No master for vbucket"
func TestTimeoutReplicaStep(t *testing.T) {
	dialTimeout := errors.New("dial tcp 127.0.0.1:11210: i/o timeout")
	readTimeout := errors.New("read tcp 127.0.0.1:50000->127.0.0.1:11210: i/o timeout")
	for _, c := range []struct {
		dial        bool
		replicaNode bool
	}{{true, true}, {true, false}, {false, true}, {false, false}} {
		chain := []int32{0, noNode}
		if c.replicaNode {
			chain = []int32{0, 0}
		}
		b, _ := notAvailableTestBucket(t, false, chain...)
		if c.dial {
			b.getConnPool(0).mkConn = func(h string, ah AuthHandler, tlsConfig *tls.Config,
				bucketName string) (*memcached.Client, string, error) {
				return nil, "", dialTimeout
			}
		}
		replica := false
		err := b.do3(0, func(mc *memcached.Client, vb uint16) error {
			replica = mc.Replica()
			if !c.dial && !replica {
				return readTimeout
			}
			return nil
		}, false, true, false, minBackOffRetriesLimit)
		switch {
		case c.replicaNode && (err != nil || !replica):
			t.Errorf("dial %v: expected a replica read, got %v, replica %v", c.dial, err, replica)
		case !c.replicaNode && (err == nil || !errContains(err, "i/o timeout") || errContains(err, "No master")):
			t.Errorf("dial %v, no replica node: expected the timeout, got %v", c.dial, err)
		}
	}
}

// out of retries, the error is reported, and never as a key not found
func TestGetVbConnectionBucketNotAvailableOutOfRetries(t *testing.T) {
	b, _ := notAvailableTestBucket(t, false, -1)
	desc := &doDescriptor{version: b.Version, maxTries: 3}
	var err error
	for desc.attempts = 0; desc.attempts < 10; desc.attempts++ {
		_, _, err = b.getVbConnection(0, desc, false)
		if err == nil || !desc.retry {
			break
		}
	}
	if err == nil || desc.retry || desc.attempts != desc.maxTries {
		t.Fatalf("expected to stop with an error after %d retries, got %v, retry %v after %d", desc.maxTries, err,
			desc.retry, desc.attempts)
	}
	if desc.errorString == "" {
		t.Fatalf("no error string for %v", err)
	}
	checkNotAvailable(t, "out of retries", fmt.Errorf(desc.errorString, b.Name, err))

	// as do3 returns it, e.g. to a single key fetch or a delete: a qerrors.Error with the last error as its cause,
	// which datastore/couchbase isNotFoundError searches for "KEY_ENOENT"
	err = b.do3(0, func(mc *memcached.Client, vb uint16) error {
		t.Errorf("operation run without a connection")
		return nil
	}, false, false, false, 2)
	qe, ok := err.(qerrors.Error)
	if !ok {
		t.Fatalf("do3: expected a qerrors.Error, got %v", err)
	}
	if !qe.ContainsText(BUCKET_NOT_AVAILABLE) || qe.ContainsText("KEY_ENOENT") || IsBucketNotFound(err) {
		t.Errorf("do3: %v with cause %v isn't a bucket not available error", err, qe.Object()["cause"])
	}
}

// a dropped bucket isn't waited for: the refresh's 404 stops the retries
func TestGetVbConnectionBucketNotAvailableDropped(t *testing.T) {
	b, refreshes := notAvailableTestBucket(t, true, -1)
	desc := &doDescriptor{version: b.Version, maxTries: minBackOffRetriesLimit}
	_, _, err := b.getVbConnection(0, desc, false)
	if err == nil || desc.retry {
		t.Fatalf("expected no retry, got %v, retry %v", err, desc.retry)
	}
	if n := atomic.LoadInt32(refreshes); n != 1 {
		t.Errorf("expected one refresh, got %d", n)
	}
	if err = fmt.Errorf(desc.errorString, b.Name, err); !IsBucketNotFound(err) {
		t.Errorf("%v is not a bucket not found error", err)
	}
}

// all the operations waiting for a dropped bucket stop on the one refresh made between them, not only the one that
// made it
func TestGetVbConnectionBucketNotAvailableDroppedConcurrent(t *testing.T) {
	setNotAvailRefreshInterval(t, time.Hour)
	const ops = 16
	b, refreshes := notAvailableTestBucket(t, true, -1)
	errs := make(chan error, ops)
	for i := 0; i < ops; i++ {
		go func() {
			errs <- b.do3(0, func(mc *memcached.Client, vb uint16) error { return nil }, false, false, false,
				minBackOffRetriesLimit)
		}()
	}
	for i := 0; i < ops; i++ {
		select {
		case err := <-errs:
			if !IsBucketNotFound(err) {
				t.Errorf("operation: %v is not a bucket not found error", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("operations still waiting after the refresh found the bucket dropped")
		}
	}
	if n := atomic.LoadInt32(refreshes); n != 1 {
		t.Errorf("expected one refresh for %d operations, got %d", ops, n)
	}
}

// an operation acts on a refresh that ends during its first backoff: it is waiting from before it
func TestGetVbConnectionBucketNotAvailableOutcomeDuringBackOff(t *testing.T) {
	setNotAvailRefreshInterval(t, time.Hour)
	b, refreshes := notAvailableTestBucket(t, false, -1)
	atomic.StoreInt64(&b.notAvailRefresh, time.Now().UnixNano()) // another operation refreshes
	desc := &doDescriptor{version: b.Version, maxTries: minBackOffRetriesLimit, backOffAttempts: 3}
	go func() {
		time.Sleep(100 * time.Millisecond) // during the 0.3s backoff
		b.setNotAvailOutcome(&notAvailOutcome{at: time.Now().UnixNano(), errorString: BUCKET_NOT_FOUND + " %v : %v"})
	}()
	_, _, err := b.getVbConnection(0, desc, false)
	if desc.retry {
		t.Fatalf("expected no retry after the refresh found the bucket dropped, got %v", err)
	}
	if err = fmt.Errorf(desc.errorString, b.Name, err); !IsBucketNotFound(err) {
		t.Errorf("%v is not a bucket not found error", err)
	}
	if n := atomic.LoadInt32(refreshes); n != 0 {
		t.Errorf("expected no refresh of its own, got %d", n)
	}
}

// an operation out of retries reports a dropped bucket that a refresh found, not that the node lacks it
func TestGetVbConnectionBucketNotAvailableOutOfRetriesDropped(t *testing.T) {
	b, refreshes := notAvailableTestBucket(t, false, -1)
	desc := &doDescriptor{version: b.Version, maxTries: 3, backOffAttempts: 3, notAvailSince: 1}
	b.setNotAvailOutcome(&notAvailOutcome{at: time.Now().UnixNano(), errorString: BUCKET_NOT_FOUND + " %v : %v"})
	_, _, err := b.getVbConnection(0, desc, false)
	if desc.retry {
		t.Fatalf("expected no retry, got %v", err)
	}
	if err = fmt.Errorf(desc.errorString, b.Name, err); !IsBucketNotFound(err) {
		t.Errorf("%v is not a bucket not found error", err)
	}
	if n := atomic.LoadInt32(refreshes); n != 0 {
		t.Errorf("expected no refresh, got %d", n)
	}
}

// an outcome is acted on only by the operations that were waiting when the refresh ended
func TestNotAvailOutcome(t *testing.T) {
	b := &Bucket{}
	if s := b.notAvailGone(0); s != "" {
		t.Errorf("no refresh yet, got %q", s)
	}
	b.setNotAvailOutcome(&notAvailOutcome{at: 10, errorString: BUCKET_NOT_FOUND})
	if s := b.notAvailGone(10); s != BUCKET_NOT_FOUND {
		t.Errorf("waiting since the refresh ended, got %q", s)
	}
	if s := b.notAvailGone(11); s != "" {
		t.Errorf("waiting since after the refresh ended, got %q", s)
	}
	// an earlier refresh that ends late doesn't replace a later one; a later one does
	b.setNotAvailOutcome(&notAvailOutcome{at: 5})
	if s := b.notAvailGone(10); s != BUCKET_NOT_FOUND {
		t.Errorf("after an older outcome, got %q", s)
	}
	b.setNotAvailOutcome(&notAvailOutcome{at: 20})
	if s := b.notAvailGone(10); s != "" {
		t.Errorf("after the bucket was found again, got %q", s)
	}
}

// GetRandomDoc's connection is retried too
func TestRandomConnectionBucketNotAvailableRetried(t *testing.T) {
	b, _ := notAvailableTestBucket(t, false, 2)
	conn, pool, err := b.getRandomConnectionWithRetry()
	if err != nil || conn == nil || pool == nil {
		t.Fatalf("expected a connection after the retries, got %v", err)
	}
	pool.Return(conn)

	// a dropped bucket ends it, with an error that isn't taken for no document (getRandomEntry ignores not found)
	b, _ = notAvailableTestBucket(t, true, -1)
	if _, _, err = b.getRandomConnectionWithRetry(); err == nil || !IsBucketNotFound(err) ||
		strings.Contains(err.Error(), "KEY_ENOENT") {
		t.Fatalf("expected a bucket not found error, got %v", err)
	}
}
