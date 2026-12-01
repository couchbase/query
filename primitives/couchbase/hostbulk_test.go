//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/couchbase/gomemcached"
	memcached "github.com/couchbase/gomemcached/client"
)

// fakeNode is a KV node on loopback: respond answers a request
type fakeNode struct {
	ln       net.Listener
	respond  func(req *gomemcached.MCRequest) []*gomemcached.MCResponse
	batches  atomic.Int32 // NOOPs received: one per batch
	accepts  atomic.Int32 // connections accepted
	requests atomic.Int32 // keys asked for
	each     bool         // send every response as it is ready, rather than as many as possible together
	mu       sync.Mutex
	vbs      map[string]uint16 // the v-bucket each key was asked for in
}

func newFakeNode(t *testing.T, respond func(req *gomemcached.MCRequest) []*gomemcached.MCResponse) *fakeNode {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	n := &fakeNode{ln: ln, respond: respond, vbs: map[string]uint16{}}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			n.accepts.Add(1)
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer conn.Close()
				n.serve(conn)
			}()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		wg.Wait()
	})
	return n
}

func (n *fakeNode) serve(conn net.Conn) {
	br := bufio.NewReader(conn)
	hdr := make([]byte, gomemcached.HDR_LEN)
	var out bytes.Buffer
	for {
		req := &gomemcached.MCRequest{}
		if _, err := req.Receive(br, hdr); err != nil {
			return
		}
		if req.Opcode == gomemcached.NOOP {
			n.batches.Add(1)
		} else {
			n.requests.Add(1)
			n.mu.Lock()
			n.vbs[string(req.Key)] = req.VBucket
			n.mu.Unlock()
		}
		rs := n.respond(req)
		if rs == nil {
			// drop the connection, after what was answered so far
			conn.Write(out.Bytes())
			return
		}
		for _, res := range rs {
			out.Write(res.Bytes())
		}
		if br.Buffered() > 0 && !n.each {
			continue
		}
		if _, err := conn.Write(out.Bytes()); err != nil {
			return
		}
		out.Reset()
	}
}

func docOf(key string) []byte {
	return []byte(`{"key":"` + key + `"}`)
}

// a node that has every key but those starting "missing"
func nodeHasAll(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
	res := &gomemcached.MCResponse{Opcode: req.Opcode, Opaque: req.Opaque, Key: req.Key}
	if strings.HasPrefix(string(req.Key), "missing") {
		res.Status = gomemcached.KEY_ENOENT
	} else if req.Opcode != gomemcached.NOOP {
		res.Body = docOf(string(req.Key))
	}
	return []*gomemcached.MCResponse{res}
}

// a bucket of 8 v-buckets on nodes: vbMap[vb] is the node of v-bucket vb
func hostBulkBucket(t *testing.T, nodes []*fakeNode, vbMap []int) *Bucket {
	t.Helper()
	servers := make([]string, len(nodes))
	for i, n := range nodes {
		servers[i] = n.ln.Addr().String()
	}
	m := &VBucketServerMap{ServerList: servers}
	for _, n := range vbMap {
		m.VBucketMap = append(m.VBucketMap, []int{n})
	}
	nodeList := make([]Node, len(nodes))
	b := &Bucket{Name: "default", vBucketServerMap: unsafe.Pointer(m), nodeList: unsafe.Pointer(&nodeList)}
	pools := make([]*connectionPool, len(nodes))
	for i, s := range servers {
		cp := newConnectionPool(s, &basicAuth{}, false, 4, 0, nil, "default", false)
		cp.server = s
		cp.mkConn = func(host string, ah AuthHandler, tlsConfig *tls.Config, bucketName string) (*memcached.Client,
			string, error) {
			conn, err := net.Dial("tcp", host)
			if err != nil {
				return nil, "", err
			}
			c, err := memcached.Wrap(conn)
			return c, conn.RemoteAddr().(*net.TCPAddr).IP.String(), err
		}
		pools[i] = cp
	}
	b.replaceConnPools(pools)
	t.Cleanup(func() { b.replaceConnPools(nil) })

	// every bulk get round may refresh, unless a test says otherwise
	old := hostRefreshInterval
	hostRefreshInterval = 0
	t.Cleanup(func() { hostRefreshInterval = old })
	return b
}

func setVBMap(b *Bucket, vbMap []int) {
	old := b.VBServerMap()
	m := &VBucketServerMap{ServerList: old.ServerList}
	for _, n := range vbMap {
		m.VBucketMap = append(m.VBucketMap, []int{n})
	}
	b.Lock()
	atomic.StorePointer(&b.vBucketServerMap, unsafe.Pointer(m))
	b.Version++
	b.refreshes++
	b.Unlock()
}

// keys, at least two in each v-bucket
func hostBulkKeys(b *Bucket, n int) []string {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf("k%04d", i)
	}
	perVB := map[uint32]int{}
	for _, k := range keys {
		perVB[b.VBHash(k)]++
	}
	for vb := uint32(0); vb < 8; vb++ {
		if perVB[vb] < 2 {
			panic(fmt.Sprintf("v-bucket %d has %d keys", vb, perVB[vb]))
		}
	}
	return keys
}

func checkDocs(t *testing.T, rv map[string]*gomemcached.MCResponse, keys []string) {
	t.Helper()
	if len(rv) != len(keys) {
		t.Errorf("%d documents, expected %d", len(rv), len(keys))
	}
	for _, k := range keys {
		if res, ok := rv[k]; !ok {
			t.Errorf("%v missing", k)
		} else if !bytes.Equal(res.Body, docOf(k)) {
			t.Errorf("%v: %s", k, res.Body)
		}
	}
}

func noRefresh(t *testing.T) {
	old := hostBulkRefresh
	hostBulkRefresh = func(*Bucket) { t.Error("unexpected refresh") }
	t.Cleanup(func() { hostBulkRefresh = old })
}

var twoNodes = []int{0, 0, 0, 0, 1, 1, 1, 1}

// One batch per node, each key in its own v-bucket; missing keys are not found, not to be got again
func TestBulkGetByHost(t *testing.T) {
	noRefresh(t)
	n0, n1 := newFakeNode(t, nodeHasAll), newFakeNode(t, nodeHasAll)
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)

	rv, rest := b.getBulkByHost(append(keys, "missing1", "missing2", "missing3"), func() bool { return true },
		time.Time{}, 0, nil, nil)
	if len(rest) != 0 {
		t.Errorf("left %v", rest)
	}
	checkDocs(t, rv, keys)
	if n0.batches.Load() != 1 || n1.batches.Load() != 1 {
		t.Errorf("%d and %d batches, expected 1 each", n0.batches.Load(), n1.batches.Load())
	}
	for i, n := range []*fakeNode{n0, n1} {
		n.mu.Lock()
		for k, vb := range n.vbs {
			if uint32(vb) != b.VBHash(k) || twoNodes[vb] != i {
				t.Errorf("%v asked for in v-bucket %d of node %d", k, vb, i)
			}
		}
		n.mu.Unlock()
	}
	if b.readCount != uint64(len(keys)) {
		t.Errorf("readCount %d, expected %d", b.readCount, len(keys))
	}

	// and GetBulk by host gets them all without the per v-bucket path
	rv2, err := b.GetBulk(keys, func() bool { return true }, time.Time{}, 0, nil, false, true)
	if err != nil {
		t.Fatalf("GetBulk: %v", err)
	}
	checkDocs(t, rv2, keys)
}

// Keys answered with other statuses are left for the v-bucket path, which also gets a node's only key and the keys of
// a v-bucket with no active copy
func TestBulkGetByHostLeftovers(t *testing.T) {
	noRefresh(t)
	statuses := map[string]gomemcached.Status{
		"k0001": gomemcached.WOULD_THROTTLE,
		"k0002": gomemcached.TMPFAIL,
		"k0003": gomemcached.ENOMEM,
	}
	respond := func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
		rs := nodeHasAll(req)
		if s, ok := statuses[string(req.Key)]; ok {
			rs[0].Status = s
			rs[0].Body = nil
		}
		return rs
	}
	n0, n1 := newFakeNode(t, respond), newFakeNode(t, respond)
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, []int{0, 0, 0, 0, 1, 1, 1, -1})
	keys := hostBulkKeys(b, 100)

	// node 1 gets only one key
	var asked []string
	one := ""
	for _, k := range keys {
		vb := b.VBHash(k)
		switch {
		case vb == 7:
		case vb >= 4:
			if one == "" {
				one = k
				asked = append(asked, k)
			}
		default:
			asked = append(asked, k)
		}
	}
	rv, rest := b.getBulkByHost(asked, func() bool { return true }, time.Time{}, 0, nil, nil)

	var want []string
	for _, k := range asked {
		if _, ok := statuses[k]; !ok && k != one {
			want = append(want, k)
		}
	}
	checkDocs(t, rv, want)

	var wantRest []string
	for _, k := range asked {
		if _, ok := statuses[k]; ok || k == one {
			wantRest = append(wantRest, k)
		}
	}
	sort.Strings(rest)
	sort.Strings(wantRest)
	if fmt.Sprint(rest) != fmt.Sprint(wantRest) {
		t.Errorf("left %v, expected %v", rest, wantRest)
	}
	if n1.batches.Load() != 0 {
		t.Errorf("node 1 got %d batches for one key", n1.batches.Load())
	}

	// v-bucket 7 has no active copy
	var vb7 []string
	for _, k := range keys {
		if b.VBHash(k) == 7 {
			vb7 = append(vb7, k)
		}
	}
	_, rest = b.getBulkByHost(vb7, func() bool { return true }, time.Time{}, 0, nil, nil)
	if len(rest) != len(vb7) {
		t.Errorf("left %d keys of v-bucket 7, expected %d", len(rest), len(vb7))
	}
}

// Not my v-bucket: the keys are retried by node, after a refresh, until they are got. V-bucket 3 moves from node 0 to
// node 1; v-bucket 5 is still moving to node 1 at the first refresh, and has gone to node 0 by the second
func TestBulkGetByHostMoved(t *testing.T) {
	var refreshes atomic.Int32
	notMine := func(n int) func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
		return func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
			rs := nodeHasAll(req)
			if req.Opcode != gomemcached.NOOP && ((n == 0 && req.VBucket == 3) ||
				(n == 1 && req.VBucket == 3 && refreshes.Load() == 0) || (n == 1 && req.VBucket == 5)) {
				rs[0].Status = gomemcached.NOT_MY_VBUCKET
				rs[0].Body = nil
			}
			return rs
		}
	}
	n0, n1 := newFakeNode(t, notMine(0)), newFakeNode(t, notMine(1))
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)

	old := hostBulkRefresh
	hostBulkRefresh = func(b *Bucket) {
		switch refreshes.Add(1) {
		case 1:
			setVBMap(b, []int{0, 0, 0, 1, 1, 1, 1, 1})
		case 2:
			setVBMap(b, []int{0, 0, 0, 1, 1, 0, 1, 1})
		}
	}
	defer func() { hostBulkRefresh = old }()

	rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Time{}, 0, nil, nil)
	checkDocs(t, rv, keys)
	if len(rest) != 0 {
		t.Errorf("left %v", rest)
	}
	if refreshes.Load() != 2 || b.retryCount != 2 {
		t.Errorf("%d refreshes and retryCount %d, expected 2 and 2", refreshes.Load(), b.retryCount)
	}
	if n0.batches.Load() != 2 || n1.batches.Load() != 2 {
		t.Errorf("%d and %d batches, expected 2 and 2", n0.batches.Load(), n1.batches.Load())
	}

	// only the moved keys are asked for again
	perVB := map[uint32]int32{}
	for _, k := range keys {
		perVB[b.VBHash(k)]++
	}
	exp0 := perVB[0] + perVB[1] + perVB[2] + perVB[3] + perVB[5]
	exp1 := perVB[4] + perVB[5] + perVB[6] + perVB[7] + perVB[3] + perVB[5]
	if n0.requests.Load() != exp0 || n1.requests.Load() != exp1 {
		t.Errorf("%d and %d keys asked for, expected %d and %d", n0.requests.Load(), n1.requests.Load(), exp0, exp1)
	}
}

// A v-bucket that doesn't settle is retried with backoff until the request deadline, and then left for the v-bucket
// path; so it is when the request is no longer active
func TestBulkGetByHostMovedUnsettled(t *testing.T) {
	respond := func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
		rs := nodeHasAll(req)
		if req.Opcode != gomemcached.NOOP && req.VBucket == 5 {
			rs[0].Status = gomemcached.NOT_MY_VBUCKET
			rs[0].Body = nil
		}
		return rs
	}
	n0, n1 := newFakeNode(t, respond), newFakeNode(t, respond)
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)
	var vb5 []string
	for _, k := range keys {
		if b.VBHash(k) == 5 {
			vb5 = append(vb5, k)
		}
	}

	var refreshes atomic.Int32
	old := hostBulkRefresh
	hostBulkRefresh = func(*Bucket) { refreshes.Add(1) }
	defer func() { hostBulkRefresh = old }()

	start := time.Now()
	rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Now().Add(400*time.Millisecond), 0, nil, nil)
	if el := time.Since(start); el > 1500*time.Millisecond {
		t.Errorf("took %v", el)
	}
	if len(rv) != len(keys)-len(vb5) || len(rest) != len(vb5) {
		t.Errorf("%d got and %d left, expected %d and %d", len(rv), len(rest), len(keys)-len(vb5), len(vb5))
	}
	if r := refreshes.Load(); r < 2 || r > 4 {
		t.Errorf("%d refreshes, expected 2 to 4 (backoff 0, 100, 200 ms within 400 ms)", r)
	}

	// no longer active once both nodes have answered: not retried
	refreshes.Store(0)
	sent := n0.batches.Load() + n1.batches.Load()
	answered := func() bool { return n0.batches.Load()+n1.batches.Load() >= sent+2 }
	_, rest = b.getBulkByHost(keys, func() bool { return !answered() }, time.Time{}, 0, nil, nil)
	if len(rest) != len(vb5) || refreshes.Load() != 0 {
		t.Errorf("inactive: %d left and %d refreshes, expected %d and 0", len(rest), refreshes.Load(), len(vb5))
	}
}

// A bulk get that is no longer active sends no batch: neither at the start, nor when its node batch starts (it can
// have waited for a worker)
func TestBulkGetByHostInactive(t *testing.T) {
	noRefresh(t)
	n0, n1 := newFakeNode(t, nodeHasAll), newFakeNode(t, nodeHasAll)
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)

	rv, rest := b.getBulkByHost(keys, func() bool { return false }, time.Time{}, 0, nil, nil)
	if len(rv) != 0 || len(rest) != len(keys) || n0.requests.Load()+n1.requests.Load() != 0 {
		t.Errorf("inactive: %d got, %d left, %d keys asked for; expected 0, %d, 0", len(rv), len(rest),
			n0.requests.Load()+n1.requests.Load(), len(keys))
	}

	// active at the start, but not when the node batches start
	var calls atomic.Int32
	rv, rest = b.getBulkByHost(keys, func() bool { return calls.Add(1) == 1 }, time.Time{}, 0, nil, nil)
	if len(rv) != 0 || len(rest) != len(keys) || n0.requests.Load()+n1.requests.Load() != 0 {
		t.Errorf("inactive at batch start: %d got, %d left, %d keys asked for; expected 0, %d, 0", len(rv), len(rest),
			n0.requests.Load()+n1.requests.Load(), len(keys))
	}

	// and GetBulk gets none of them the v-bucket way
	rv2, err := b.GetBulk(keys, func() bool { return false }, time.Time{}, 0, nil, false, true)
	if err != nil || len(rv2) != 0 || n0.requests.Load()+n1.requests.Load() != 0 {
		t.Errorf("GetBulk inactive: %d got, err %v, %d keys asked for", len(rv2), err,
			n0.requests.Load()+n1.requests.Load())
	}
}

// A refresh someone else has done in the meantime isn't done again
func TestBulkGetByHostMovedAlreadyRefreshed(t *testing.T) {
	n0 := newFakeNode(t, func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
		rs := nodeHasAll(req)
		if req.Opcode != gomemcached.NOOP && req.VBucket == 3 {
			rs[0].Status = gomemcached.NOT_MY_VBUCKET
			rs[0].Body = nil
		}
		return rs
	})
	n1 := newFakeNode(t, nodeHasAll)
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	noRefresh(t)

	// a new map while the first batch is out: set as its NOOP is received, which is before GetMulti returns
	var once sync.Once
	memcached.ReceiveHook = func(res *gomemcached.MCResponse, n int, err error) {
		if res != nil && res.Opcode == gomemcached.NOOP {
			once.Do(func() { setVBMap(b, []int{0, 0, 0, 1, 1, 1, 1, 1}) })
		}
	}
	defer func() { memcached.ReceiveHook = nil }()

	var keys []string
	for _, k := range hostBulkKeys(b, 100) {
		if b.VBHash(k) < 4 {
			keys = append(keys, k)
		}
	}
	rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Time{}, 0, nil, nil)
	if len(rest) != 0 {
		t.Errorf("left %v", rest)
	}
	checkDocs(t, rv, keys)
}

// refreshes that don't change the map, counted
func countRefreshes(t *testing.T) *atomic.Int32 {
	var n atomic.Int32
	old := hostBulkRefresh
	hostBulkRefresh = func(*Bucket) { n.Add(1) }
	t.Cleanup(func() { hostBulkRefresh = old })
	return &n
}

// A node that drops the connection: what it sent is kept, the rest of its keys are retried by node (in case the node
// is failed over), and left for the v-bucket path at the request deadline; the other node isn't affected
func TestBulkGetByHostNodeFails(t *testing.T) {
	countRefreshes(t)
	var sent atomic.Int32
	n0 := newFakeNode(t, func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
		if sent.Add(1) > 5 {
			return nil
		}
		return nodeHasAll(req)
	})
	n1 := newFakeNode(t, nodeHasAll)
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)

	rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Now().Add(300*time.Millisecond), 0, nil, nil)
	var on0 int
	for _, k := range keys {
		if b.VBHash(k) < 4 {
			on0++
		}
	}
	if len(rv)+len(rest) != len(keys) {
		t.Errorf("%d got and %d left of %d keys", len(rv), len(rest), len(keys))
	}
	if len(rv) != len(keys)-on0+5 {
		t.Errorf("%d got, expected %d", len(rv), len(keys)-on0+5)
	}
	for _, k := range rest {
		if b.VBHash(k) >= 4 {
			t.Errorf("%v of node 1 left", k)
		}
		if _, ok := rv[k]; ok {
			t.Errorf("%v both got and left", k)
		}
	}

	// a node that can't be connected to
	dead := newFakeNode(t, nodeHasAll)
	dead.ln.Close()
	b = hostBulkBucket(t, []*fakeNode{dead, n1}, twoNodes)
	rv, rest = b.getBulkByHost(keys, func() bool { return true }, time.Now().Add(300*time.Millisecond), 0, nil, nil)
	if len(rv) != len(keys)-on0 || len(rest) != on0 {
		t.Errorf("%d got and %d left, expected %d and %d", len(rv), len(rest), len(keys)-on0, on0)
	}
}

// A node that stops responding times out after the KV timeout without progress, doesn't hold up the other, and is
// retried until the request deadline
func TestBulkGetByHostTimeout(t *testing.T) {
	countRefreshes(t)
	n0 := newFakeNode(t, func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
		if req.Opcode == gomemcached.NOOP {
			time.Sleep(2 * time.Second)
		}
		return nodeHasAll(req)
	})
	n1 := newFakeNode(t, nodeHasAll)
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)

	start := time.Now()
	rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Now().Add(600*time.Millisecond),
		200*time.Millisecond, nil, nil)
	if el := time.Since(start); el > 1500*time.Millisecond {
		t.Errorf("took %v", el)
	}
	if len(rv)+len(rest) != len(keys) || len(rest) == 0 {
		t.Errorf("%d got and %d left of %d keys", len(rv), len(rest), len(keys))
	}
	for _, k := range rest {
		if b.VBHash(k) >= 4 {
			t.Errorf("%v of node 1 left", k)
		}
	}
}

// A node that keeps answering, but slowly, is cut off at the batch timeout: the KV timeout per key, at most the
// default timeout
func TestBulkGetByHostBatchTimeout(t *testing.T) {
	countRefreshes(t)
	old := DefaultTimeout
	DefaultTimeout = 300 * time.Millisecond
	defer func() { DefaultTimeout = old }()

	// a response every 60 ms: never 100 ms without one, but about 3 s for 50 keys
	n0 := newFakeNode(t, func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
		time.Sleep(60 * time.Millisecond)
		return nodeHasAll(req)
	})
	n0.each = true
	n1 := newFakeNode(t, nodeHasAll)
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)

	// the first batch is cut off at 300 ms, the retry by the request deadline
	start := time.Now()
	rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Now().Add(700*time.Millisecond),
		100*time.Millisecond, nil, nil)
	if el := time.Since(start); el > 1500*time.Millisecond {
		t.Errorf("took %v, expected about 700ms", el)
	}
	if len(rv)+len(rest) != len(keys) || len(rest) == 0 {
		t.Errorf("%d got and %d left of %d keys", len(rv), len(rest), len(keys))
	}
	for _, k := range rest {
		if b.VBHash(k) >= 4 {
			t.Errorf("%v of node 1 left", k)
		}
	}
}

// A hung node's keys are got from where a failover has moved its v-buckets, as the map refreshed when its batch times
// out shows, without waiting for the node
func TestBulkGetByHostFailover(t *testing.T) {
	release := make(chan struct{})
	n0 := newFakeNode(t, func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
		<-release
		return nodeHasAll(req)
	})
	n1 := newFakeNode(t, nodeHasAll)
	t.Cleanup(func() { close(release) })
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)

	// node 0 has been failed over: its replicas on node 1 have taken over, which the refresh finds
	var refreshes atomic.Int32
	old := hostBulkRefresh
	hostBulkRefresh = func(b *Bucket) {
		refreshes.Add(1)
		setVBMap(b, []int{1, 1, 1, 1, 1, 1, 1, 1})
	}
	t.Cleanup(func() { hostBulkRefresh = old })

	start := time.Now()
	rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Time{}, 200*time.Millisecond, nil, nil)
	if el := time.Since(start); el > 1500*time.Millisecond {
		t.Errorf("took %v", el)
	}
	checkDocs(t, rv, keys)
	if len(rest) != 0 {
		t.Errorf("left %v", rest)
	}
	if r := refreshes.Load(); r != 1 {
		t.Errorf("%d refreshes, expected 1", r)
	}
}

// A node that refuses connections (e.g. failed over with its KV stopped): the map is refreshed at once, as for a node
// that times out, and the keys it has moved are got from their new node rather than retried on the old map
func TestBulkGetByHostRefusedRefreshes(t *testing.T) {
	dead := newFakeNode(t, nodeHasAll)
	dead.ln.Close()
	n1 := newFakeNode(t, nodeHasAll)
	b := hostBulkBucket(t, []*fakeNode{dead, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)

	var refreshes atomic.Int32
	old := hostBulkRefresh
	hostBulkRefresh = func(b *Bucket) {
		refreshes.Add(1)
		setVBMap(b, []int{1, 1, 1, 1, 1, 1, 1, 1})
	}
	t.Cleanup(func() { hostBulkRefresh = old })

	rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Time{}, 200*time.Millisecond, nil, nil)
	checkDocs(t, rv, keys)
	if len(rest) != 0 {
		t.Errorf("left %v", rest)
	}
	if r := refreshes.Load(); r != 1 {
		t.Errorf("%d refreshes, expected 1", r)
	}
}

// A node that keeps refusing connections, not failed over (e.g. its KV restarting): its keys are retried in every
// round, but bulk gets refresh the map at most once every hostRefreshInterval between them, as a refresh replaces the
// map even when nothing has changed
func TestBulkGetByHostRefreshInterval(t *testing.T) {
	dead := newFakeNode(t, nodeHasAll)
	dead.ln.Close()
	n1 := newFakeNode(t, nodeHasAll)
	b := hostBulkBucket(t, []*fakeNode{dead, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)
	hostRefreshInterval = time.Hour

	var refreshes atomic.Int32
	old := hostBulkRefresh
	hostBulkRefresh = func(b *Bucket) {
		refreshes.Add(1)
		setVBMap(b, twoNodes) // nothing has changed, but the map is replaced
	}
	t.Cleanup(func() { hostBulkRefresh = old })

	for i := 0; i < 2; i++ {
		_, rest := b.getBulkByHost(keys, func() bool { return true }, time.Now().Add(400*time.Millisecond), 0, nil,
			nil)
		if len(rest) == 0 {
			t.Fatalf("bulk get %d: no keys left of the node refusing connections", i)
		}
		if r := refreshes.Load(); r != 1 {
			t.Fatalf("bulk get %d: %d refreshes, expected 1", i, r)
		}
	}

	// once the interval has passed, a bulk get refreshes again
	hostRefreshInterval = 0
	b.getBulkByHost(keys, func() bool { return true }, time.Now().Add(150*time.Millisecond), 0, nil, nil)
	if r := refreshes.Load(); r < 2 {
		t.Errorf("%d refreshes, expected more than 1", r)
	}
}

// A retry counts one for each batch retried, as the v-bucket way does
func TestBulkGetByHostRetryCount(t *testing.T) {
	dead := newFakeNode(t, nodeHasAll)
	dead.ln.Close()
	n1 := newFakeNode(t, nodeHasAll)
	n2 := newFakeNode(t, nodeHasAll)
	b := hostBulkBucket(t, []*fakeNode{dead, n1, n2}, []int{0, 0, 0, 0, 1, 1, 2, 2})
	keys := hostBulkKeys(b, 100)

	// node 0's v-buckets move to both the others
	old := hostBulkRefresh
	hostBulkRefresh = func(b *Bucket) { setVBMap(b, []int{1, 1, 2, 2, 1, 1, 2, 2}) }
	t.Cleanup(func() { hostBulkRefresh = old })

	rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Time{}, 200*time.Millisecond, nil, nil)
	checkDocs(t, rv, keys)
	if len(rest) != 0 {
		t.Errorf("left %v", rest)
	}
	if r := atomic.LoadUint64(&b.retryCount); r != 2 {
		t.Errorf("retry count %d, expected 2 (a batch to each node)", r)
	}
}

// A node that drops a connection once: its keys are got from it again
func TestBulkGetByHostDropOnce(t *testing.T) {
	countRefreshes(t)
	var dropped atomic.Bool
	n0 := newFakeNode(t, func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
		if dropped.CompareAndSwap(false, true) {
			return nil
		}
		return nodeHasAll(req)
	})
	n1 := newFakeNode(t, nodeHasAll)
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)

	rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Time{}, 0, nil, nil)
	checkDocs(t, rv, keys)
	if len(rest) != 0 {
		t.Errorf("left %v", rest)
	}
}

// Bulk gets that find their keys moved at the same time share one refresh
func TestBulkGetByHostRefreshShared(t *testing.T) {
	var refreshes atomic.Int32
	respond := func(n int) func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
		return func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
			rs := nodeHasAll(req)
			if req.Opcode != gomemcached.NOOP && req.VBucket == 3 && (n == 0 || refreshes.Load() == 0) {
				rs[0].Status = gomemcached.NOT_MY_VBUCKET
				rs[0].Body = nil
			}
			return rs
		}
	}
	n0, n1 := newFakeNode(t, respond(0)), newFakeNode(t, respond(1))
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)

	old := hostBulkRefresh
	hostBulkRefresh = func(b *Bucket) {
		refreshes.Add(1)
		time.Sleep(50 * time.Millisecond)
		setVBMap(b, []int{0, 0, 0, 1, 1, 1, 1, 1})
	}
	defer func() { hostBulkRefresh = old }()

	// a first connection to each node (connection pools record the first one's address unlocked)
	var warm []string
	for _, k := range keys {
		if b.VBHash(k) != 3 {
			warm = append(warm, k)
		}
	}
	if _, rest := b.getBulkByHost(warm, func() bool { return true }, time.Time{}, 0, nil, nil); len(rest) != 0 {
		t.Fatalf("warm up left %v", rest)
	}

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Time{}, 0, nil, nil)
			if len(rv) != len(keys) || len(rest) != 0 {
				t.Errorf("%d got and %d left of %d", len(rv), len(rest), len(keys))
			}
		}()
	}
	wg.Wait()
	if r := refreshes.Load(); r != 1 {
		t.Errorf("%d refreshes, expected 1", r)
	}
}

// A refresh that finds the map unchanged is shared too: those waiting for it don't each refresh again
func TestBulkGetByHostRefreshSharedUnchanged(t *testing.T) {
	b := &Bucket{Name: "default"}
	var calls atomic.Int32
	old := hostBulkRefresh
	hostBulkRefresh = func(b *Bucket) {
		calls.Add(1)
		time.Sleep(50 * time.Millisecond)
		b.Lock()
		b.refreshes++ // no new map
		b.Unlock()
	}
	defer func() { hostBulkRefresh = old }()

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.refreshIfUnchanged(nil)
		}()
	}
	wg.Wait()
	if c := calls.Load(); c > 2 {
		t.Errorf("%d refreshes, expected 1 (2 if one started before the first finished counting)", c)
	}
}

// A map that has been replaced since the keys were grouped, as by a streamed update (which changes neither the version
// nor the refresh count), isn't refreshed again
func TestBulkGetByHostStreamedMap(t *testing.T) {
	n0, n1 := newFakeNode(t, nodeHasAll), newFakeNode(t, nodeHasAll)
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	noRefresh(t)

	old := b.VBServerMap()
	m := &VBucketServerMap{ServerList: old.ServerList, VBucketMap: old.VBucketMap}
	b.Lock()
	b.vBucketServerMap = unsafe.Pointer(m)
	b.Unlock()
	if got := b.refreshIfUnchanged(old); got != m {
		t.Errorf("got map %p, expected the streamed one %p", got, m)
	}
}

// the body of a not my v-bucket response: a map of 8 v-buckets on servers
func nmvbBody(servers []string, vbMap []int, forward []int) []byte {
	m := kVBucketServerMap{ServerList: servers}
	for _, n := range vbMap {
		m.VBucketMap = append(m.VBucketMap, []int{n})
	}
	for _, n := range forward {
		m.VBucketMapForward = append(m.VBucketMapForward, []int{n})
	}
	body, _ := json.Marshal(refreshVB{VBSMJson: m})
	return body
}

// Moved keys go to the node the map in their not my v-bucket response has them on, without a refresh: whether that
// map names nodes by address or (as for nodes addressed as localhost) as $HOST, and whether it has the new node in its
// current map or, while the move is in progress, in its future map
func TestBulkGetByHostNMVBMap(t *testing.T) {
	for _, c := range []struct {
		name    string
		names   func(servers []string) []string
		current []int
		forward []int
	}{
		{"current map", func(s []string) []string { return s }, []int{0, 0, 0, 1, 1, 1, 1, 1}, nil},
		{"$HOST", func(s []string) []string {
			var o []string
			for _, a := range s {
				_, port, _ := net.SplitHostPort(a)
				o = append(o, "$HOST:"+port)
			}
			return o
		}, []int{0, 0, 0, 1, 1, 1, 1, 1}, nil},
		{"future map", func(s []string) []string { return s }, twoNodes, []int{0, 0, 0, 1, 1, 1, 1, 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			noRefresh(t)
			var servers []string
			respond := func(n int) func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
				return func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
					rs := nodeHasAll(req)
					// v-bucket 3 has moved to node 1, which node 0 knows
					if req.Opcode != gomemcached.NOOP && n == 0 && req.VBucket == 3 {
						rs[0].Status = gomemcached.NOT_MY_VBUCKET
						rs[0].Body = nmvbBody(c.names(servers), c.current, c.forward)
					}
					return rs
				}
			}
			n0, n1 := newFakeNode(t, respond(0)), newFakeNode(t, respond(1))
			servers = []string{n0.ln.Addr().String(), n1.ln.Addr().String()}
			b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
			keys := hostBulkKeys(b, 100)

			rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Time{}, 0, nil, nil)
			checkDocs(t, rv, keys)
			if len(rest) != 0 {
				t.Errorf("left %v", rest)
			}
			if n0.batches.Load() != 1 || n1.batches.Load() != 2 {
				t.Errorf("%d and %d batches, expected 1 and 2", n0.batches.Load(), n1.batches.Load())
			}
		})
	}
}

// A response map that names the node that sent it, or none, doesn't place the key: the map is refreshed for it
func TestBulkGetByHostNMVBMapUnplaced(t *testing.T) {
	var refreshes atomic.Int32
	var servers []string
	respond := func(n int) func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
		return func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
			rs := nodeHasAll(req)
			if req.Opcode != gomemcached.NOOP && n == 0 && req.VBucket == 3 {
				rs[0].Status = gomemcached.NOT_MY_VBUCKET
				rs[0].Body = nmvbBody(servers, twoNodes, nil) // still on node 0
			}
			return rs
		}
	}
	n0, n1 := newFakeNode(t, respond(0)), newFakeNode(t, respond(1))
	servers = []string{n0.ln.Addr().String(), n1.ln.Addr().String()}
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)

	old := hostBulkRefresh
	hostBulkRefresh = func(b *Bucket) {
		refreshes.Add(1)
		setVBMap(b, []int{0, 0, 0, 1, 1, 1, 1, 1})
	}
	defer func() { hostBulkRefresh = old }()

	rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Time{}, 0, nil, nil)
	checkDocs(t, rv, keys)
	if len(rest) != 0 || refreshes.Load() != 1 {
		t.Errorf("left %v, %d refreshes, expected none and 1", rest, refreshes.Load())
	}
}

// A node that has stopped answering, or only been slow, isn't sent its keys again by node (with a new connection,
// which would wait for the connect timeout): when the map, refreshed, still has them there, they go the v-bucket way at
// once, rather than wait for the map to move them
func TestBulkGetByHostTimedOutNodeToVBuckets(t *testing.T) {
	release := make(chan struct{})
	n0 := newFakeNode(t, func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
		<-release
		return nodeHasAll(req)
	})
	n1 := newFakeNode(t, nodeHasAll)
	t.Cleanup(func() { close(release) })
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)
	refreshes := countRefreshes(t)

	start := time.Now()
	rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Time{}, 200*time.Millisecond, nil, nil)
	el := time.Since(start)
	if len(rv)+len(rest) != len(keys) || len(rest) == 0 {
		t.Errorf("%d got and %d left of %d keys", len(rv), len(rest), len(keys))
	}
	for _, k := range rest {
		if b.VBHash(k) >= 4 {
			t.Errorf("%v of node 1 left", k)
		}
	}
	if a := n0.accepts.Load(); a != 1 {
		t.Errorf("%d connections to the timed out node, expected 1", a)
	}
	if r := refreshes.Load(); r != 1 {
		t.Errorf("%d refreshes, expected 1", r)
	}
	// the batch timeout (200 ms) and a refresh, with no backoff
	if el > 500*time.Millisecond {
		t.Errorf("took %v, expected about 200ms", el)
	}
}

// Only a network operation that hit its deadline counts as timed out
func TestTimedOut(t *testing.T) {
	for _, c := range []struct {
		err error
		exp bool
	}{
		{&net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}, true},
		{&net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}, false},
		{&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}, false},
		{io.EOF, false},
		{fmt.Errorf("{2 errors, starting with read tcp 127.0.0.1:1->127.0.0.1:2: i/o timeout}"), true},
	} {
		if got := timedOut(c.err); got != c.exp {
			t.Errorf("%v: timed out %v, expected %v", c.err, got, c.exp)
		}
	}
}

// A panic getting a node's batch discards its connection: the pool doesn't lose it
func TestBulkGetByHostPanicDiscards(t *testing.T) {
	n0, n1 := newFakeNode(t, nodeHasAll), newFakeNode(t, nodeHasAll)
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)

	// more panics than the pool (4 connections, no overflow) has connections, then a get: a leaked connection would
	// leave it waiting for one
	done := make(chan int, 1)
	go func() {
		memcached.TransmitHook = func(*gomemcached.MCRequest, int, error) { panic("transmit hook") }
		for i := 0; i < 6; i++ {
			if _, rest := b.getBulkByHost(keys, func() bool { return true }, time.Time{}, 0, nil, nil); len(rest) != len(keys) {
				t.Errorf("after a panic %d keys left, expected all %d", len(rest), len(keys))
			}
		}
		memcached.TransmitHook = nil
		rv, _ := b.getBulkByHost(keys, func() bool { return true }, time.Time{}, 0, nil, nil)
		done <- len(rv)
	}()
	select {
	case n := <-done:
		if n != len(keys) {
			t.Errorf("%d got, expected %d", n, len(keys))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no connection left in the pool")
	}
}

// A bulk get doesn't wait for a refresh that someone else is doing (ns_server can be slow): it goes on with the map
func TestRefreshIfUnchangedDoesntWait(t *testing.T) {
	b := &Bucket{Name: "default"}
	started := make(chan struct{})
	old := hostBulkRefresh
	hostBulkRefresh = func(*Bucket) {
		close(started)
		time.Sleep(500 * time.Millisecond)
	}
	defer func() { hostBulkRefresh = old }()

	go b.refreshIfUnchanged(nil)
	<-started
	start := time.Now()
	b.refreshIfUnchanged(nil)
	if el := time.Since(start); el > 100*time.Millisecond {
		t.Errorf("waited %v for another refresh", el)
	}
}

// A node whose pool has no connection free isn't waited for past the request deadline: its keys go the v-bucket way
func TestBulkGetByHostPoolBusy(t *testing.T) {
	noRefresh(t)
	n0, n1 := newFakeNode(t, nodeHasAll), newFakeNode(t, nodeHasAll)
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)

	// node 0's pool (4 connections, no overflow) is all taken
	var held []*memcached.Client
	for i := 0; i < 4; i++ {
		c, err := b.getConnPool(0).Get()
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		held = append(held, c)
	}
	defer func() {
		for _, c := range held {
			b.getConnPool(0).Return(c)
		}
	}()

	start := time.Now()
	rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Now().Add(300*time.Millisecond), 0, nil, nil)
	if el := time.Since(start); el > 1500*time.Millisecond {
		t.Errorf("took %v, expected about 300ms", el)
	}
	var on0 int
	for _, k := range keys {
		if b.VBHash(k) < 4 {
			on0++
		}
	}
	if len(rv) != len(keys)-on0 || len(rest) != on0 {
		t.Errorf("%d got and %d left, expected %d and %d", len(rv), len(rest), len(keys)-on0, on0)
	}
}

var initBulkGetOnce sync.Once

// a key in v-bucket 1 (node 0), throttled once
const throttledKey = "k0001"

// The keys the first round leaves for the v-bucket way (here a throttled one) are got at once, not after the retries
// by node of the others (here a v-bucket that keeps moving)
func TestGetBulkByHostEarlyFallback(t *testing.T) {
	initBulkGetOnce.Do(InitBulkGet)
	countRefreshes(t)
	start := time.Now()
	var throttled atomic.Bool
	var again atomic.Int64
	respond := func(req *gomemcached.MCRequest) []*gomemcached.MCResponse {
		rs := nodeHasAll(req)
		switch {
		case req.Opcode == gomemcached.NOOP:
		case req.VBucket == 5:
			rs[0].Status = gomemcached.NOT_MY_VBUCKET
			rs[0].Body = nil
		case string(req.Key) == throttledKey:
			if throttled.CompareAndSwap(false, true) {
				rs[0].Status = gomemcached.WOULD_THROTTLE
				rs[0].Body = []byte(`{"next_tick_us":1000}`)
			} else if again.Load() == 0 {
				again.Store(int64(time.Since(start)))
			}
		}
		return rs
	}
	n0, n1 := newFakeNode(t, respond), newFakeNode(t, respond)
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)

	b.GetBulk(keys, func() bool { return true }, time.Now().Add(2*time.Second), 0, nil, false, true)
	if a := time.Duration(again.Load()); a == 0 || a > 500*time.Millisecond {
		t.Errorf("throttled key got again after %v, expected at once", a)
	}
}

// Node batches run on the bulk get workers: many bulk gets at once all complete
func TestBulkGetByHostOnWorkers(t *testing.T) {
	initBulkGetOnce.Do(InitBulkGet)
	noRefresh(t)
	n0, n1 := newFakeNode(t, nodeHasAll), newFakeNode(t, nodeHasAll)
	b := hostBulkBucket(t, []*fakeNode{n0, n1}, twoNodes)
	keys := hostBulkKeys(b, 100)

	// a first connection to each node (connection pools record the first one's address unlocked)
	if rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Time{}, 0, nil, nil); len(rv) != len(keys) ||
		len(rest) != 0 {
		t.Fatalf("warm up: %d got, %d left", len(rv), len(rest))
	}

	var wg sync.WaitGroup
	var bad atomic.Int32
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rv, rest := b.getBulkByHost(keys, func() bool { return true }, time.Time{}, 0, nil, nil)
			if len(rv) != len(keys) || len(rest) != 0 {
				bad.Add(1)
			}
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("bulk gets by node didn't complete")
	}
	if bad.Load() != 0 {
		t.Errorf("%d bulk gets incomplete", bad.Load())
	}
}
