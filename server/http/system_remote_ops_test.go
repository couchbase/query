//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

//go:build enterprise

package http

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/couchbase/cbauth"
	"github.com/couchbase/query/clustering"
	"github.com/couchbase/query/distributed"
	"github.com/couchbase/query/errors"
)

type fakeAuthenticator struct {
	cbauth.Authenticator
}

func (this *fakeAuthenticator) GetHTTPServiceAuth(hostport string) (string, string, error) {
	return "", "", nil
}

type fakeQueryNode struct {
	clustering.QueryNode
	name     string
	endpoint string
}

func (this *fakeQueryNode) Name() string {
	return this.name
}

func (this *fakeQueryNode) ClusterEndpoint() string {
	return this.endpoint
}

type fakeCluster struct {
	clustering.Cluster
	nodes map[string]*fakeQueryNode
}

func (this *fakeCluster) QueryNodeByName(name string) (clustering.QueryNode, errors.Error) {
	if n, ok := this.nodes[name]; ok {
		return n, nil
	}
	return nil, errors.NewSystemRemoteNodeNotFoundWarning(name)
}

func (this *fakeCluster) QueryNodeNames() ([]string, errors.Error) {
	names := make([]string, 0, len(this.nodes))
	for n := range this.nodes {
		names = append(names, n)
	}
	slices.Sort(names)
	return names, nil
}

type fakeConfigStore struct {
	clustering.ConfigurationStore
	whoAmI  string
	cluster *fakeCluster
}

func (this *fakeConfigStore) State() (clustering.Mode, errors.Error) {
	return clustering.CLUSTERED, nil
}

func (this *fakeConfigStore) WhoAmI() (string, errors.Error) {
	return this.whoAmI, nil
}

func (this *fakeConfigStore) ClusterNames() ([]string, errors.Error) {
	return []string{"default"}, nil
}

func (this *fakeConfigStore) ClusterByName(name string) (clustering.Cluster, errors.Error) {
	return this.cluster, nil
}

// the body for a path whose handler fails with E_SYSTEM_STMT_NOT_FOUND, as written by the admin endpoints
const _STMT_NOT_FOUND = "\x00stmt not found"

// a cluster of node1 (local) and node2, whose admin endpoint answers with the body set for each path
func newTestRemote(t *testing.T, bodies map[string]string) (*systemRemoteHttp, *fakeConfigStore) {
	return newTestRemoteHandler(t, func(w http.ResponseWriter, r *http.Request) {
		body, ok := bodies[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if body == _STMT_NOT_FOUND {
			writeError(w, errors.NewSystemStmtNotFoundError(nil, r.URL.Path))
			return
		}
		w.Write([]byte(body))
	})
}

// a cluster of node1 (local) and node2, whose admin endpoint is served by handler
func newTestRemoteHandler(t *testing.T, handler http.HandlerFunc) (*systemRemoteHttp, *fakeConfigStore) {
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	auth := cbauth.Default
	cbauth.Default = &fakeAuthenticator{}
	t.Cleanup(func() { cbauth.Default = auth })

	endpoint := srv.URL + "/admin"
	store := &fakeConfigStore{whoAmI: "node1", cluster: &fakeCluster{nodes: map[string]*fakeQueryNode{
		"node1": &fakeQueryNode{name: "node1", endpoint: endpoint},
		"node2": &fakeQueryNode{name: "node2", endpoint: endpoint},
	}}}
	remote := &systemRemoteHttp{configStore: store}
	remote.setCommParams(&commParameters{client: srv.Client()})
	return remote, store
}

// MB-75655: DoRemoteOps reports the nodes it succeeded on, so that a node it skips without a warning
// is not taken as a success
func TestDoRemoteOpsSucceeded(t *testing.T) {
	remote, store := newTestRemote(t, map[string]string{
		"/admin/active_requests/r1": "true\n",
	})

	for _, c := range []struct {
		name   string
		whoAmI string
		nodes  []string
		key    string
		done   []string
		warned bool
	}{
		{"success", "node1", []string{"node2"}, "r1", []string{"node2"}, false},
		{"remote failure", "node1", []string{"node2"}, "r2", nil, true},
		{"unknown node", "node1", []string{"node3"}, "r1", nil, true},
		{"target is now the local node", "node2", []string{"node2"}, "r1", nil, false},
		{"all nodes", "node1", nil, "r1", []string{"node2"}, false},
	} {
		store.whoAmI = c.whoAmI
		var warns []errors.Error

		done := remote.DoRemoteOps(c.nodes, "active_requests", "DELETE", c.key, "",
			func(w errors.Error, node string) { warns = append(warns, w) }, "", "")

		if !slices.Equal(done, c.done) {
			t.Errorf("%v: expected success on %v, got %v", c.name, c.done, done)
		}
		if (len(warns) != 0) != c.warned {
			t.Errorf("%v: expected a warning %v, got %v", c.name, c.warned, warns)
		}
	}

	// not part of a cluster: nothing is sent
	remote = &systemRemoteHttp{state: clustering.STANDALONE}
	if done := remote.DoRemoteOps([]string{"node2"}, "active_requests", "DELETE", "r1", "", nil, "", ""); done != nil {
		t.Errorf("standalone: expected no success, got %v", done)
	}
}

// the code of an error returned by the remote node survives in the warning, so that callers can filter it:
// a remote DELETE on system:active_requests skips a request that has finished, as a local one does
func TestDoRemoteOpsRemoteErrorCode(t *testing.T) {
	remote, _ := newTestRemote(t, map[string]string{
		"/admin/active_requests/finished": _STMT_NOT_FOUND,
	})

	var warns []errors.Error
	done := remote.DoRemoteOps([]string{"node2"}, "active_requests", "DELETE", "finished", "",
		func(w errors.Error, node string) { warns = append(warns, w) }, "", "")
	if len(done) != 0 || len(warns) != 1 {
		t.Fatalf("expected one warning and no success, got %v %v", done, warns)
	}
	if !warns[0].HasCause(errors.E_SYSTEM_STMT_NOT_FOUND) {
		t.Errorf("the remote error code is lost: %v", warns[0])
	}
	if warns[0].HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) {
		t.Errorf("the remote error is taken for a missing node: %v", warns[0])
	}
}

// GetRemoteDoc and DoRemoteOps escape the key that goes into the path, so that a key that would end the path
// ('?', '#') can't drop or override the impersonate parameter that restricts the remote node to the user's
// own entries, and a '%' is taken literally: the remote node sees the key as it was given, and impersonate
func TestRemoteKeysEscaped(t *testing.T) {
	type request struct {
		path        string
		impersonate []string
	}
	var got []request
	remote, _ := newTestRemoteHandler(t, func(w http.ResponseWriter, r *http.Request) {
		got = append(got, request{path: r.URL.Path, impersonate: r.URL.Query()["impersonate"]})
		w.Write([]byte("{}"))
	})

	keys := []string{
		"5d1b6c2e-8f0a-4d2b-9c7e-1a2b3c4d5e6f",
		"X#",
		"X?impersonate=&",
		"X?impersonate=local:bob",
		"X/../other",
		"X%23",
		"p1(default:b.s)",
	}
	creds := distributed.Creds("local:alice")
	for _, key := range keys {
		for _, op := range []string{"GetRemoteDoc", "DoRemoteOps"} {
			got = nil
			if op == "GetRemoteDoc" {
				remote.GetRemoteDoc("node2", key, "natural_chats", "GET", func(map[string]any) {},
					func(w errors.Error) { t.Errorf("%v %q: %v", op, key, w) }, creds, "", nil)
			} else {
				remote.DoRemoteOps([]string{"node2"}, "natural_chats", "DELETE", key, "",
					func(w errors.Error, node string) { t.Errorf("%v %q: %v", op, key, w) }, creds, "")
			}
			if len(got) != 1 {
				t.Errorf("%v %q: %d requests", op, key, len(got))
				continue
			}
			if got[0].path != "/admin/natural_chats/"+key ||
				!slices.Equal(got[0].impersonate, []string{"local:alice"}) {
				t.Errorf("%v %q: path %q, impersonate %q", op, key, got[0].path, got[0].impersonate)
			}
		}
	}
}
