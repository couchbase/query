//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package system

import (
	"slices"
	"testing"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/distributed"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/functions"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/prepareds"
	"github.com/couchbase/query/server"
	"github.com/couchbase/query/value"
)

// a local entry that has gone since the scan (evicted, or removed by another routine) is skipped: the DELETE
// goes on with the pairs after it, and counts and returns only the pairs deleted
func TestDeleteSkipsMissingEntries(t *testing.T) {
	defer distributed.SetRemoteAccess(distributed.RemoteAccess())
	distributed.SetRemoteAccess(&keyRecordingRemote{whoAmI: "node1:8091"})
	server.RequestsInit(0, 10, 0)
	prepareds.PreparedsInit(10)

	deletes := value.Pairs{{Name: "[node2:8091]r1"}, {Name: "[node2:8091]r2"}, {Name: "missing"},
		{Name: "[node2:8091]r3"}}
	expected := []string{"[node2:8091]r1", "[node2:8091]r2", "[node2:8091]r3"}

	for name, ks := range map[string]datastore.Keyspace{
		"completed_requests": &requestLogKeyspace{},
		"prepareds":          &preparedsKeyspace{},
		"tasks_cache":        &tasksCacheKeyspace{},
	} {
		n, pairs, errs := ks.Delete(deletes, &queryContextImpl{t: t}, true)
		var names []string
		for _, p := range pairs {
			names = append(names, p.Name)
		}
		if n != len(expected) || !slices.Equal(names, expected) || len(errs) != 0 {
			t.Errorf("%v: %v %v %v, expected %v %v and no error", name, n, names, errs, len(expected), expected)
		}

		// without RETURNING, the count is the same
		n, _, errs = ks.Delete(deletes, &queryContextImpl{t: t}, false)
		if n != len(expected) || len(errs) != 0 {
			t.Errorf("%v: %v %v, expected %v and no error", name, n, errs, len(expected))
		}
	}
}

// a remote entry counts as a mutation, and is returned, only if the remote node confirmed it
func TestRemoteMutationNotConfirmed(t *testing.T) {
	defer distributed.SetRemoteAccess(distributed.RemoteAccess())
	remote := &keyRecordingRemote{whoAmI: "node1:8091"}
	distributed.SetRemoteAccess(remote)

	pairs := value.Pairs{{Name: "[node2:8091]k1"}, {Name: "[node2:8091]k2"}}
	keyspaces := map[string]datastore.Keyspace{
		"completed_requests": &requestLogKeyspace{},
		"prepareds":          &preparedsKeyspace{},
		"tasks_cache":        &tasksCacheKeyspace{},
		"functions_cache":    &functionsCacheKeyspace{},
		"dictionary_cache":   &dictionaryCacheKeyspace{},
	}

	for _, fail := range []bool{false, true} {
		remote.fail = fail
		expected := len(pairs)
		if fail {
			expected = 0
		}
		for name, ks := range keyspaces {
			n, deleted, errs := ks.Delete(pairs, &queryContextImpl{t: t}, true)
			if n != expected || len(deleted) != expected || len(errs) != 0 {
				t.Errorf("%v delete, remote failed %v: %v %v %v, expected %v", name, fail, n, deleted, errs, expected)
			}
		}

		n, updated, errs := (&preparedsKeyspace{}).Update(pairs, &queryContextImpl{t: t}, true)
		if n != expected || len(updated) != expected || len(errs) != 0 {
			t.Errorf("prepareds update, remote failed %v: %v %v %v, expected %v", fail, n, updated, errs, expected)
		}
	}
}

// renamingRemote is a remote access whose local node takes the name of the node it is sent an operation for,
// as when the local node name changes in flight: DoRemoteOps skips it as the local node
type renamingRemote struct {
	keyRecordingRemote
}

func (this *renamingRemote) DoRemoteOps(nodes []string, endpoint string, command string, key string, data string,
	warnFn func(warn errors.Error, node string), creds distributed.Creds, authToken string) []string {

	// a broadcast to all nodes (no nodes), e.g. a prepared statement distributed when it is added, is not
	// an operation for a node
	if len(nodes) == 0 {
		return nil
	}
	this.keys = append(this.keys, key)
	this.whoAmI = nodes[0]
	return nil
}

// an entry on a node that has become the local node after the DELETE started is deleted locally
func TestRemoteMutationNodeBecameLocal(t *testing.T) {
	defer distributed.SetRemoteAccess(distributed.RemoteAccess())
	distributed.SetRemoteAccess(&renamingRemote{keyRecordingRemote{whoAmI: "node1:8091"}})
	prepareds.PreparedsInit(10)

	prepared := plan.NewPrepared(nil, nil, nil, nil, nil)
	prepared.SetName("p-became-local")
	prepared.SetText("SELECT 1")
	if err := prepareds.AddPrepared(prepared, false); err != nil {
		t.Fatalf("adding prepared: %v", err)
	}

	n, deleted, errs := (&preparedsKeyspace{}).Delete(value.Pairs{{Name: "[node2:8091]p-became-local"}},
		&queryContextImpl{t: t}, true)
	if n != 1 || len(deleted) != 1 || len(errs) != 0 {
		t.Errorf("prepareds: %v %v %v, expected the entry deleted locally", n, deleted, errs)
	}
	prepareds.PreparedDo("p-became-local", func(*prepareds.CacheEntry) {
		t.Errorf("prepareds: the entry is still cached")
	})
}

// a local functions_cache entry that is no longer cached (evicted or cleared since the scan) is not counted
// or returned: FunctionClear reports whether it found it
func TestFunctionsCacheDeleteUncached(t *testing.T) {
	defer distributed.SetRemoteAccess(distributed.RemoteAccess())
	distributed.SetRemoteAccess(&keyRecordingRemote{whoAmI: "node1:8091"})
	functions.FunctionsInit(10, nil)

	n, deleted, errs := (&functionsCacheKeyspace{}).Delete(value.Pairs{{Name: "f1"}, {Name: "[node1:8091]f2"}},
		&queryContextImpl{t: t}, true)
	if n != 0 || len(deleted) != 0 || len(errs) != 0 {
		t.Errorf("functions_cache: %v %v %v, expected nothing deleted", n, deleted, errs)
	}
}

// a local UPDATE on system:prepareds counts and returns only the entries it updated: not one removed since the scan
func TestPreparedsLocalUpdateCount(t *testing.T) {
	defer distributed.SetRemoteAccess(distributed.RemoteAccess())
	distributed.SetRemoteAccess(&keyRecordingRemote{whoAmI: "node1:8091"})
	prepareds.PreparedsInit(10)

	prepared := plan.NewPrepared(nil, nil, nil, nil, nil)
	prepared.SetName("p1")
	prepared.SetText("SELECT 1")
	if err := prepareds.AddPrepared(prepared, false); err != nil {
		t.Fatalf("adding prepared: %v", err)
	}

	pairs := value.Pairs{{Name: "p1"}, {Name: "missing"}, {Name: "[node1:8091]p1"}}
	n, updated, errs := (&preparedsKeyspace{}).Update(pairs, &queryContextImpl{t: t}, true)
	var names []string
	for _, p := range updated {
		names = append(names, p.Name)
	}
	if expected := []string{"p1", "[node1:8091]p1"}; n != 2 || !slices.Equal(names, expected) || len(errs) != 0 {
		t.Errorf("update: %v %v %v, expected %v", n, names, errs, expected)
	}
}
