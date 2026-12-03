//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func versionBucketJSON(vbMap string) string {
	return `{"name":"default","nodes":[{"hostname":"127.0.0.1:8091"}],` +
		`"vBucketServerMap":{"numReplicas":0,"serverList":["n3:11210","127.0.0.1:11210"],"vBucketMap":` + vbMap + `}}`
}

// A map that comes streamed is a new version when it differs from the bucket's, as one a refresh finds is, so that an
// operation that compares the version it started with sees the map has moved
func TestUpdateBucket2BumpsVersion(t *testing.T) {
	same, moved := versionBucketJSON(`[[0],[1]]`), versionBucketJSON(`[[1],[1]]`)
	var served atomic.Pointer[string] // the map a refresh gets: the one streamed last, once streaming is over
	served.Store(&same)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pools/default/nodeServices":
			w.Write([]byte(`{"rev":1,"nodesExt":[{"hostname":"n3","services":{"kv":11210}},` +
				`{"thisNode":true,"services":{"kv":11210}}]}`))
		case "/pools/default/buckets/default":
			w.Write([]byte(*served.Load()))
		case "/pools/default/bucketsStreaming/default":
			w.Write([]byte(strings.Join([]string{same, moved, moved}, "\n\n\n\n")))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	client := &Client{BaseURL: u, ah: basicAuth{"u", "p"}, Info: Pools{Pools: []RestPool{{Name: "default"}}}}
	b := &Bucket{Name: "default", UUID: "0123456789abcdef", URI: "/pools/default/buckets/default", ah: basicAuth{"u", "p"},
		pool: &Pool{client: client}}
	defer b.Close()

	if err := b.refresh(true); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	start := b.Version

	// the same map, a moved one, the moved one again: one new version
	expected := []int{0, 1, 1}
	updates := 0
	err := b.UpdateBucket2("test", func(_ *Bucket, _ string) bool {
		if v := int(b.Version - start); v != expected[updates] {
			t.Errorf("update %d: version moved by %d, expected %d", updates+1, v, expected[updates])
		}
		updates++
		return updates < len(expected)
	})
	if err != nil {
		t.Fatalf("UpdateBucket2: %v", err)
	}
	if updates != len(expected) {
		t.Fatalf("%d updates, expected %d", updates, len(expected))
	}

	// a refresh of the map streamed last then finds nothing changed
	served.Store(&moved)
	if err := b.refresh(true); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if v := int(b.Version - start); v != 1 {
		t.Errorf("after a refresh: version moved by %d, expected 1", v)
	}
}
