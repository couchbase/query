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
	"testing"
	"unsafe"

	"github.com/couchbase/gomemcached"
)

// mkConnPool keeps the node's server list name for every pool, whether the pool is on the node's TLS port (a remote
// node with TLS, or the local node when non-SSL ports are disabled) or on the port the server list has
func TestMkConnPoolServer(t *testing.T) {
	ps := &PoolServices{NodesExt: []NodeServices{
		{Hostname: "127.0.0.1", ThisNode: true, Services: map[string]int{"kv": 11210, "kvSSL": 11207}},
		{Hostname: "127.0.0.2", Services: map[string]int{"kv": 11210, "kvSSL": 11207}},
	}}
	b := &Bucket{Name: "default", ah: &basicAuth{}}
	tlsConfig := &tls.Config{}
	tests := []struct {
		node               string
		tlsConfig          *tls.Config
		disableNonSSLPorts bool
		host               string
	}{
		{"127.0.0.2:11210", tlsConfig, false, "127.0.0.2:11207"},
		{"127.0.0.1:11210", tlsConfig, false, "127.0.0.1:11210"},
		{"127.0.0.1:11210", tlsConfig, true, "127.0.0.1:11207"},
		{"127.0.0.2:11210", nil, false, "127.0.0.2:11210"},
	}
	for _, tt := range tests {
		pool, err := b.mkConnPool(tt.node, &kvPoolConfig{tlsConfig: tt.tlsConfig, disableNonSSLPorts: tt.disableNonSSLPorts,
			poolServices: *ps})
		if err != nil {
			t.Fatalf("node %v (tls %v, non-SSL ports disabled %v): %v", tt.node, tt.tlsConfig != nil,
				tt.disableNonSSLPorts, err)
		}
		if pool.Node() != tt.host || pool.server != tt.node {
			t.Errorf("node %v (tls %v, non-SSL ports disabled %v): pool on %v named %v, expected on %v named %v",
				tt.node, tt.tlsConfig != nil, tt.disableNonSSLPorts, pool.Node(), pool.server, tt.host, tt.node)
		}
		pool.Close()
	}
}

// a bucket of two nodes, with TLS pools: on the nodes' TLS port, and named by the plain port the server list has
func nmvbTLSBucket(t *testing.T) (*Bucket, []*connectionPool, []string) {
	servers := []string{"127.0.0.1:11210", "127.0.0.2:11210"}
	b := &Bucket{Name: "default", vBucketServerMap: unsafe.Pointer(&VBucketServerMap{
		ServerList: servers,
		VBucketMap: [][]int{{0}, {1}},
	})}
	pools := []*connectionPool{
		newConnectionPool("127.0.0.1:11207", &basicAuth{}, false, 1, 0, nil, "default", true),
		newConnectionPool("127.0.0.2:11207", &basicAuth{}, false, 1, 0, nil, "default", true),
	}
	pools[0].server, pools[1].server = servers[0], servers[1]
	b.replaceConnPools(pools)
	t.Cleanup(func() { b.replaceConnPools(nil) })
	return b, pools, servers
}

// a not my v-bucket response, with KV's map
func nmvbResponse(t *testing.T, servers []string, current, forward [][]int) *gomemcached.MCResponse {
	body, err := json.Marshal(refreshVB{VBSMJson: kVBucketServerMap{
		ServerList:        servers,
		VBucketMap:        current,
		VBucketMapForward: forward,
	}})
	if err != nil {
		t.Fatal(err)
	}
	return &gomemcached.MCResponse{Status: gomemcached.NOT_MY_VBUCKET, Body: body}
}

// With TLS a pool's host can be the TLS port, but KV's maps (and ours) name nodes by the plain port: a not my v-bucket
// whose map still has the v-bucket on the node that sent it goes to the new node if the future map moves it there, and
// is retried after a back off otherwise; either way, the node's connection isn't discarded as if it had left the map
func TestProcessOpErrorNMVBTLS(t *testing.T) {
	tests := []struct {
		name     string
		forward  [][]int
		newPool  int // the pool to retry on, -1 for none (back off and retry by the map)
		backOffs int
	}{
		{"moving in the future map", [][]int{{1}, {1}}, 1, 0},
		{"no future map", nil, -1, 1},
	}
	for _, tt := range tests {
		b, pools, servers := nmvbTLSBucket(t)

		// v-bucket 0 is still node 0's in the current map
		resp := nmvbResponse(t, servers, [][]int{{0}, {1}}, tt.forward)

		// a newer version than the bucket's: no refresh
		desc := &doDescriptor{maxTries: 3, version: b.Version + 1}
		b.processOpError(0, resp, pools[0].Node(), desc, pools[0])
		var newPool *connectionPool
		if tt.newPool >= 0 {
			newPool = pools[tt.newPool]
		}
		if !desc.retry || desc.pool != newPool || desc.backOffAttempts != tt.backOffs {
			t.Errorf("%s: retry %v with pool %p after %d back offs, expected pool %p after %d", tt.name, desc.retry,
				desc.pool, desc.backOffAttempts, newPool, tt.backOffs)
		}
		if desc.discard {
			t.Errorf("%s: connection to a node in the map discarded", tt.name)
		}
	}
}

// an entry in a not my v-bucket response's map can be empty, or have -1 (or a node not in the server list) when the
// v-bucket has no active copy: it is skipped, and the other map, if any, used
func TestHandleNMVBInvalidEntries(t *testing.T) {
	tests := []struct {
		name             string
		current, forward [][]int
		newPool          int // -1 for none
	}{
		{"no active in the current map", [][]int{{-1}, {1}}, [][]int{{1}, {1}}, 1},
		{"empty current map entry", [][]int{{}, {1}}, [][]int{{1}, {1}}, 1},
		{"current map node not in the server list", [][]int{{2}, {1}}, nil, -1},
		{"no active anywhere", [][]int{{-1}, {1}}, nil, -1},
		{"no active in the future map", [][]int{{0}, {1}}, [][]int{{-1}, {1}}, -1},
		{"empty future map entry", [][]int{{0}, {1}}, [][]int{{}, {1}}, -1},
		{"future map node not in the server list", [][]int{{0}, {1}}, [][]int{{5}, {1}}, -1},
	}
	for _, tt := range tests {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: panic %v", tt.name, r)
				}
			}()
			b, pools, servers := nmvbTLSBucket(t)
			pool, node := b.handleNMVB(0, servers[0], nmvbResponse(t, servers, tt.current, tt.forward))
			if tt.newPool < 0 {
				if pool != nil {
					t.Errorf("%s: pool for %v, expected none", tt.name, node)
				}
			} else if pool != pools[tt.newPool] || node != servers[tt.newPool] {
				t.Errorf("%s: pool %p for %v, expected %p for %v", tt.name, pool, node, pools[tt.newPool],
					servers[tt.newPool])
			}
		}()
	}
}
