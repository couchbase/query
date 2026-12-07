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
	"testing"
	"unsafe"

	"github.com/couchbase/gomemcached"
)

// A not my v-bucket response from a node addressed as localhost names nodes as $HOST: they are the nodes of the
// bucket's map on that host, not unknown nodes to be connected to
func TestHandleNMVBLocalHost(t *testing.T) {
	servers := []string{"127.0.0.1:12010", "127.0.0.1:12012"}

	// a pool, so that a temporary connection pool for a node taken as unknown can be made (without connecting), and
	// the test fails rather than panics
	b := &Bucket{Name: "default", pool: &Pool{client: &Client{}}, vBucketServerMap: unsafe.Pointer(&VBucketServerMap{
		ServerList: servers,
		VBucketMap: [][]int{{0}, {0}},
	})}
	pools := []*connectionPool{
		newConnectionPool(servers[0], &basicAuth{}, false, 1, 0, nil, "default", false),
		newConnectionPool(servers[1], &basicAuth{}, false, 1, 0, nil, "default", false),
	}
	b.replaceConnPools(pools)
	defer b.replaceConnPools(nil)

	for _, c := range []struct {
		name    string
		current [][]int
		forward [][]int
	}{
		// v-bucket 1 has moved to the second node
		{"moved", [][]int{{0}, {1}}, nil},

		// the sender's map still has v-bucket 1 on the sender, and its forward map has it on the second node
		{"forward", [][]int{{0}, {0}}, [][]int{{0}, {1}}},
	} {
		body, _ := json.Marshal(refreshVB{VBSMJson: kVBucketServerMap{
			ServerList:        []string{"$HOST:12010", "$HOST:12012"},
			VBucketMap:        c.current,
			VBucketMapForward: c.forward,
		}})
		pool, node := b.handleNMVB(1, servers[0], &gomemcached.MCResponse{Status: gomemcached.NOT_MY_VBUCKET, Body: body})
		if pool != pools[1] || node != servers[1] {
			t.Errorf("%s: got pool %p node %q, expected the second node's pool %p and %q", c.name, pool, node, pools[1],
				servers[1])
		}
	}
}

// A temporary pool that couldn't be made (e.g. GetPoolServices failed with TLS) is kept as nil for its node, so that it
// isn't tried again; a refresh that brings the node into the map makes a pool for it rather than taking the nil one
func TestRefreshFailedTempConnPool(t *testing.T) {
	servers := []string{"127.0.0.1:12010", "127.0.0.1:12012"}
	resp, err := json.Marshal(map[string]interface{}{"name": "default", "uri": "/pools/default/buckets/default",
		"vBucketServerMap": map[string]interface{}{"serverList": servers, "vBucketMap": [][]int{{0}, {1}}}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(resp) }))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	// the second node is being rebalanced in: the map doesn't have it yet, and a not my v-bucket response named it
	b := &Bucket{Name: "default", UUID: "0123456789abcdef", URI: "/pools/default/buckets/default",
		pool: &Pool{client: &Client{BaseURL: u}}, vBucketServerMap: unsafe.Pointer(&VBucketServerMap{ServerList: servers[:1], VBucketMap: [][]int{{0}, {0}}})}
	b.replaceConnPools([]*connectionPool{newConnectionPool(servers[0], &basicAuth{}, false, 1, 0, nil, "default", false)})
	b.tempServers = []string{"", servers[1]}
	b.tempConnPools = []*connectionPool{nil, nil}

	// no deferred clean up: it would wait for the bucket lock, which a panic in refresh() leaves held
	if err := b.refresh(true); err != nil {
		t.Fatal(err)
	}
	if pools := b.getConnPools(false); len(pools) != 2 || pools[1] == nil || pools[1].host != servers[1] {
		t.Errorf("expected a pool for %v after the refresh, got %v", servers[1], pools)
	}
	b.replaceConnPools(nil)
}

func TestResolveLocalHost(t *testing.T) {
	for _, c := range []struct {
		from string
		in   []string
		exp  []string
	}{
		{"10.1.2.3:11210", []string{"$HOST:11210", "10.1.2.4:11210"}, []string{"10.1.2.3:11210", "10.1.2.4:11210"}},
		{"[fd00::1]:11210", []string{"$HOST:11210"}, []string{"[fd00::1]:11210"}},
		{"not a host", []string{"$HOST:11210"}, []string{"$HOST:11210"}},
	} {
		got := append([]string(nil), c.in...)
		resolveLocalHost(got, c.from)
		for i := range got {
			if got[i] != c.exp[i] {
				t.Errorf("from %v: %v, expected %v", c.from, got, c.exp)
				break
			}
		}
	}
}
