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
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"sync/atomic"
	"testing"
	"unsafe"
)

func TestKVAddress(t *testing.T) {
	for _, c := range []struct {
		node Node
		kv   string
	}{
		{Node{Hostname: "172.31.250.3:8091", Ports: map[string]int{"direct": 11210}}, "172.31.250.3:11210"},
		{Node{Hostname: "[::1]:9003", Ports: map[string]int{"direct": 12006}}, "[::1]:12006"},
		{Node{Hostname: "h.example.com:8091", Ports: map[string]int{"direct": 11210}}, "h.example.com:11210"},
		{Node{Hostname: "172.31.250.3:8091", Ports: map[string]int{}}, ""},
		{Node{Hostname: "172.31.250.3", Ports: map[string]int{"direct": 11210}}, ""},
	} {
		if kv := kvAddress(&c.node); kv != c.kv {
			t.Errorf("%v %v: expected %q, got %q", c.node.Hostname, c.node.Ports, c.kv, kv)
		}
	}
}

func testNode(host, status string) Node {
	return Node{Hostname: host + ":8091", Status: status, Ports: map[string]int{"direct": 11210}}
}

func nodesPointer(nodes []Node) unsafe.Pointer {
	n := append([]Node(nil), nodes...)
	return unsafe.Pointer(&n)
}

func renewed(m map[string]bool) []string {
	var rv []string
	for k, v := range m {
		if v {
			rv = append(rv, k)
		}
	}
	sort.Strings(rv)
	return rv
}

// Only nodes that go into or out of the unhealthy state have their pools renewed.
func TestHealthChanged(t *testing.T) {
	healthy := []Node{testNode("10.0.0.1", "healthy"), testNode("10.0.0.2", "healthy"), testNode("10.0.0.3", "healthy")}
	with2 := func(status string) []Node {
		return []Node{testNode("10.0.0.1", "healthy"), testNode("10.0.0.2", status), testNode("10.0.0.3", "healthy")}
	}

	b := &Bucket{}
	if r := renewed(b.healthChanged(healthy)); r != nil {
		t.Fatalf("no previous node list: renewed %v", r)
	}

	// a node is stopped and comes back, as seen from the cluster map:
	// healthy -> unhealthy -> healthy (ns_server back) -> warmup -> healthy
	steps := []struct {
		old, new []Node
		renewed  []string
	}{
		{healthy, healthy, nil},
		{healthy, with2("unhealthy"), []string{"10.0.0.2:11210"}},
		{with2("unhealthy"), with2("unhealthy"), nil},
		{with2("unhealthy"), with2("healthy"), []string{"10.0.0.2:11210"}},
		{with2("healthy"), with2("warmup"), nil},
		{with2("warmup"), with2("healthy"), nil},
		{with2("unhealthy"), with2("warmup"), []string{"10.0.0.2:11210"}},
		// node order in the cluster map does not matter
		{healthy, []Node{testNode("10.0.0.3", "unhealthy"), testNode("10.0.0.1", "unhealthy"), testNode("10.0.0.2", "healthy")},
			[]string{"10.0.0.1:11210", "10.0.0.3:11210"}},
		// a node that is new to the cluster map
		{healthy[:2], healthy, nil},
	}
	for i, s := range steps {
		b.nodeList = nodesPointer(s.old)
		if r := renewed(b.healthChanged(s.new)); !reflect.DeepEqual(r, s.renewed) {
			t.Errorf("step %v: expected %v renewed, got %v", i, s.renewed, r)
		}
	}
}

// A renewed pool is closed: its idle connections are closed, and a connection that was in use
// when it was replaced is closed when it is returned instead of going back into the pool.
func TestRenewedPoolClosesConnections(t *testing.T) {
	cp := newConnectionPool("h", &basicAuth{}, false, 4, 0, nil, "b", false)
	cp.mkConn = testMkConn
	idle, err := cp.Get()
	if err != nil {
		t.Fatal(err)
	}
	busy, err := cp.Get()
	if err != nil {
		t.Fatal(err)
	}
	cp.Return(idle)

	b := &Bucket{}
	b.replaceConnPools2([]*connectionPool{cp}, false)
	cp.inUse = false // not reused by the refresh
	b.replaceConnPools2([]*connectionPool{newConnectionPool("h", &basicAuth{}, false, 4, 0, nil, "b", false)}, false)

	if !idle.Hijack().(*testT).closed {
		t.Errorf("idle connection of the renewed pool not closed")
	}
	cp.Return(busy)
	if !busy.Hijack().(*testT).closed {
		t.Errorf("connection returned to the renewed pool not closed")
	}
	if _, err := cp.Get(); err != errClosedPool {
		t.Errorf("Get from the renewed pool: expected %v, got %v", errClosedPool, err)
	}
}

// renewBucket is a bucket on two KV nodes, kv0 and kv1, both healthy, with a pool per node, whose
// cluster map, for both Refresh() and the streaming updater, is served from the returned server
func renewBucket(t *testing.T, handler http.HandlerFunc) *Bucket {
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	serverList := []string{"kv0:11210", "kv1:11210"}
	b := &Bucket{Name: "default", UUID: "0123456789abcdef", URI: "/pools/default/buckets/default",
		pool: &Pool{client: &Client{BaseURL: u}}}
	vbsm := VBucketServerMap{ServerList: serverList, VBucketMap: [][]int{{0}, {1}}}
	b.vBucketServerMap = unsafe.Pointer(&vbsm)
	b.nodeList = nodesPointer(clusterNodes("healthy", "healthy"))
	pools := []*connectionPool{
		newConnectionPool(serverList[0], &basicAuth{}, false, 2, 0, nil, "default", false),
		newConnectionPool(serverList[1], &basicAuth{}, false, 2, 0, nil, "default", false),
	}
	for i := range pools {
		pools[i].server = serverList[i]
	}
	b.connPools = unsafe.Pointer(&pools)
	t.Cleanup(func() {
		for _, p := range b.getConnPools(false) {
			p.Close()
		}
	})
	return b
}

func clusterNodes(status0, status1 string) []Node {
	return []Node{testNode("kv0", status0), testNode("kv1", status1)}
}

func clusterMap(t *testing.T, status0, status1 string) []byte {
	m, err := json.Marshal(map[string]interface{}{"name": "default", "uri": "/pools/default/buckets/default",
		"nodes": clusterNodes(status0, status1),
		"vBucketServerMap": map[string]interface{}{"serverList": []string{"kv0:11210", "kv1:11210"},
			"vBucketMap": [][]int{{0}, {1}}}})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// checkRenewed checks which of the bucket's pools were replaced since before, and that replaced
// pools are closed
func checkRenewed(t *testing.T, step string, before, after []*connectionPool, renewed ...int) {
	if len(after) != len(before) {
		t.Fatalf("%s: %v pools, expected %v", step, len(after), len(before))
	}
	for i := range after {
		want := false
		for _, r := range renewed {
			want = want || r == i
		}
		if got := after[i] != before[i]; got != want {
			t.Errorf("%s: pool %v renewed %v, expected %v", step, i, got, want)
		}
		if after[i] != before[i] {
			if _, err := before[i].Get(); err != errClosedPool {
				t.Errorf("%s: replaced pool %v not closed: Get returned %v", step, i, err)
			}
		}
	}
}

// Refresh() replaces the pool of a node that went into or out of the unhealthy state, and keeps the others.
func TestRefreshRenewsPool(t *testing.T) {
	var resp atomic.Value
	resp.Store(clusterMap(t, "healthy", "healthy"))
	b := renewBucket(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write(resp.Load().([]byte))
	})

	for _, s := range []struct {
		status0, status1 string
		renewed          []int
	}{
		{"healthy", "healthy", nil},
		{"healthy", "unhealthy", []int{1}},
		{"healthy", "unhealthy", nil},
		{"healthy", "warmup", []int{1}},
		{"healthy", "healthy", nil},
	} {
		resp.Store(clusterMap(t, s.status0, s.status1))
		before := b.getConnPools(false)
		if err := b.Refresh(); err != nil {
			t.Fatal(err)
		}
		checkRenewed(t, s.status0+","+s.status1, before, b.getConnPools(false), s.renewed...)
	}
}

// So does the streaming updater, on each message of the bucket's stream.
func TestStreamingRenewsPool(t *testing.T) {
	steps := []struct {
		status0, status1 string
		renewed          []int
	}{
		{"healthy", "healthy", nil},
		{"healthy", "unhealthy", []int{1}},
		{"unhealthy", "unhealthy", []int{0}},
		{"unhealthy", "healthy", []int{1}},
		{"healthy", "healthy", []int{0}},
	}
	b := renewBucket(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/pools/default/bucketsStreaming/default" {
			http.NotFound(w, r)
			return
		}
		for _, s := range steps {
			w.Write(clusterMap(t, s.status0, s.status1))
			w.Write([]byte("\n\n\n\n"))
		}
		w.(http.Flusher).Flush()
	})

	step := 0
	before := b.getConnPools(false)
	err := b.UpdateBucket2("test", func(nb *Bucket, msgPrefix string) bool {
		s := steps[step]
		after := b.getConnPools(false)
		checkRenewed(t, s.status0+","+s.status1, before, after, s.renewed...)
		before = after
		step++
		return step < len(steps)
	})
	if err != nil {
		t.Fatal(err)
	}
	if step != len(steps) {
		t.Fatalf("streaming updater stopped after %v of %v messages", step, len(steps))
	}
}
