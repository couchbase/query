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
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// the bucket config the stub ns_server serves: a remote node n3, and the local node
const tlsPoolBucketJSON = `{"name":"default","nodes":[{"hostname":"127.0.0.1:8091"}],` +
	`"vBucketServerMap":{"numReplicas":0,"serverList":["n3:11210","127.0.0.1:11210"],"vBucketMap":[[0],[1]]}}`

// a bucket with TLS on (tls1) against a stub ns_server whose node services give both nodes a kvSSL port; the bucket
// streaming endpoint sends the bucket config streamed times
func tlsPoolBucket(t *testing.T, streamed int) (*Bucket, *Client, *tls.Config) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pools/default/nodeServices":
			w.Write([]byte(`{"rev":1,"nodesExt":[{"hostname":"n3","services":{"kv":11210,"kvSSL":11207}},` +
				`{"thisNode":true,"services":{"kv":11210,"kvSSL":11207}}]}`))
		case "/pools/default/buckets/default":
			w.Write([]byte(tlsPoolBucketJSON))
		case "/pools/default/bucketsStreaming/default":
			w.Write([]byte(strings.Repeat(tlsPoolBucketJSON+"\n\n\n\n", streamed)))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	tls1 := &tls.Config{}
	client := &Client{BaseURL: u, ah: basicAuth{"u", "p"}, tlsConfig: tls1,
		Info: Pools{Pools: []RestPool{{Name: "default"}}}}
	b := &Bucket{Name: "default", UUID: "0123456789abcdef", URI: "/pools/default/buckets/default", ah: basicAuth{"u", "p"},
		pool: &Pool{client: client}}
	t.Cleanup(func() { b.Close() })
	return b, client, tls1
}

func poolClosed(p *connectionPool) bool {
	select {
	case _, ok := <-p.connections:
		return !ok
	default:
		return false
	}
}

// pools built under tls: n3's encrypted on its kvSSL port, with the tls config, and the local node's unencrypted;
// both named as the server list names them
func checkTLSPools(t *testing.T, what string, pools []*connectionPool, tls *tls.Config) {
	if len(pools) != 2 || pools[0].host != "n3:11207" || pools[0].server != "n3:11210" || !pools[0].encrypted ||
		pools[0].tlsConfig != tls || pools[1].host != "127.0.0.1:11210" || pools[1].server != "127.0.0.1:11210" ||
		pools[1].encrypted {
		t.Fatalf("%s: unexpected pools %+v", what, pools)
	}
}

// n3's encrypted pool after an update with the same security config is the one before it, still open (the local
// node's unencrypted pool keeps no tls config, so it doesn't match the client's, and is rebuilt on every update)
func checkPoolReused(t *testing.T, what string, before, after []*connectionPool) {
	if after[0] != before[0] {
		t.Errorf("%s: pool %s rebuilt with the same config", what, before[0].host)
	}
	if poolClosed(before[0]) {
		t.Errorf("%s: reused pool %s closed", what, before[0].host)
	}
}

// pools after an update with a new security config are new, and the old ones are closed
func checkPoolsRebuilt(t *testing.T, what string, before, after []*connectionPool) {
	for i, p := range after {
		if p == before[i] || !poolClosed(before[i]) {
			t.Errorf("%s: pool %d (%s) not rebuilt with the new security config", what, i, before[i].host)
		}
	}
}

// refresh keeps a remote node's pool while the connection security config is unchanged, under TLS too (where the
// pool's host is the node's TLS port, and the server list has its plain port), and rebuilds it when it changes
func TestRefreshReusesTLSPools(t *testing.T) {
	b, client, tls1 := tlsPoolBucket(t, 0)

	if err := b.refresh(true); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	first := append([]*connectionPool{}, b.getConnPools(false)...)
	checkTLSPools(t, "first refresh", first, tls1)

	if err := b.refresh(true); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	checkPoolReused(t, "second refresh", first, b.getConnPools(false))

	tls2 := &tls.Config{}
	client.tlsConfig = tls2
	if err := b.refresh(true); err != nil {
		t.Fatalf("third refresh: %v", err)
	}
	pools := b.getConnPools(false)
	checkTLSPools(t, "third refresh", pools, tls2)
	checkPoolsRebuilt(t, "third refresh", first, pools)
}

// the bucket streaming updater (UpdateBucket2) keeps a remote node's pool the same way: reused across vbmap updates
// while the connection security config is unchanged, rebuilt when it changes
func TestUpdateBucket2ReusesTLSPools(t *testing.T) {
	b, client, tls1 := tlsPoolBucket(t, 3)

	// the updater needs the bucket's node list and pools
	if err := b.refresh(true); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	first := append([]*connectionPool{}, b.getConnPools(false)...)
	checkTLSPools(t, "refresh", first, tls1)

	// each update runs the callback before the next one is decoded, so a config change in it applies to the next
	tls2 := &tls.Config{}
	updates := 0
	err := b.UpdateBucket2("test", func(_ *Bucket, _ string) bool {
		updates++
		pools := b.getConnPools(false)
		switch updates {
		case 1, 2:
			checkTLSPools(t, "update", pools, tls1)
			checkPoolReused(t, "update", first, pools)
			if updates == 2 {
				client.tlsConfig = tls2
			}
		case 3:
			checkTLSPools(t, "update after the config change", pools, tls2)
			checkPoolsRebuilt(t, "update after the config change", first, pools)
		}
		return updates < 3
	})
	if err != nil {
		t.Fatalf("UpdateBucket2: %v", err)
	}
	if updates != 3 {
		t.Fatalf("%d updates, expected 3", updates)
	}
}
