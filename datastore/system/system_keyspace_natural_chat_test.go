//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package system

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/datastore/mock"
	"github.com/couchbase/query/distributed"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/natural"
	"github.com/couchbase/query/value"
)

// keyRecordingRemote is a fake remote node that records the keys it is sent
// DoRemoteOps reports success on every node it is sent, unless fail is set
type keyRecordingRemote struct {
	distributed.SystemRemoteAccess
	whoAmI string
	keys   []string
	fail   bool
}

func (this *keyRecordingRemote) WhoAmI() string {
	return this.whoAmI
}

func (this *keyRecordingRemote) SplitKey(key string) (string, string) {
	if strings.HasPrefix(key, "[") {
		if i := strings.IndexByte(key, ']'); i > 0 && i < len(key)-1 {
			return key[1:i], key[i+1:]
		}
	}
	return "", key
}

func (this *keyRecordingRemote) GetRemoteDoc(node string, key string, endpoint string, command string,
	docFn func(doc map[string]any), warnFn func(warn errors.Error), creds distributed.Creds, authToken string,
	formData map[string]any) {
	this.keys = append(this.keys, key)
}

func (this *keyRecordingRemote) DoRemoteOps(nodes []string, endpoint string, command string, key string, data string,
	warnFn func(warn errors.Error, node string), creds distributed.Creds, authToken string) []string {
	this.keys = append(this.keys, key)
	if this.fail {
		return nil
	}
	return nodes
}

// MB-75492: a key sent to a remote node must stay inside the path, so that it can't drop or override
// the impersonate parameter that is appended to the endpoint. GetRemoteDoc and DoRemoteOps escape it
// (TestRemoteKeysEscaped in server/http): Fetch, Delete and Update pass it as it is, not escaped twice
func TestNaturalChatsRemoteKeysSentAsGiven(t *testing.T) {
	localKeys := []string{
		"5d1b6c2e-8f0a-4d2b-9c7e-1a2b3c4d5e6f",
		"X#",
		"X?impersonate=&",
		"X/../other",
		"X%23",
	}

	defer distributed.SetRemoteAccess(distributed.RemoteAccess())
	remote := &keyRecordingRemote{whoAmI: "node1:8091"}
	distributed.SetRemoteAccess(remote)

	b := &naturalchatsKeyspace{}
	context := &queryContextImpl{t: t}

	keys := make([]string, len(localKeys))
	pairs := make(value.Pairs, len(localKeys))
	for i, k := range localKeys {
		keys[i] = "[node2:8091]" + k
		pairs[i] = value.Pair{Name: keys[i],
			Value: value.NewValue(map[string]any{"inactivityTimeout": "24h"})}
	}

	check := func(op string) {
		t.Helper()
		if len(remote.keys) != len(localKeys) {
			t.Fatalf("%s: expected %d remote keys, got %d: %v", op, len(localKeys), len(remote.keys), remote.keys)
		}
		for i, k := range localKeys {
			if remote.keys[i] != k {
				t.Errorf("%s: key %q sent as %q", op, k, remote.keys[i])
			}
		}
		remote.keys = nil
	}

	b.Fetch(keys, make(map[string]value.AnnotatedValue), context, nil, nil, false)
	check("fetch")

	b.Delete(pairs, context, false)
	check("delete")

	b.Update(pairs, context, false)
	check("update")
}

// MB-75491: a DELETE on system:natural_chats counts and returns only the remote chats the remote node deleted
func TestNaturalChatsRemoteDeleteCount(t *testing.T) {
	defer distributed.SetRemoteAccess(distributed.RemoteAccess())
	remote := &keyRecordingRemote{whoAmI: "node1:8091"}
	distributed.SetRemoteAccess(remote)

	b := &naturalchatsKeyspace{}
	context := &queryContextImpl{t: t}
	pairs := value.Pairs{{Name: "[node2:8091]chat1"}, {Name: "[node2:8091]chat2"}}

	n, deleted, errs := b.Delete(pairs, context, true)
	if errs != nil || n != 2 || len(deleted) != 2 {
		t.Errorf("deleted remote chats: %v %v %v, expected 2", n, deleted, errs)
	}

	// the remote node did not delete them, or DoRemoteOps skipped it
	remote.fail = true
	n, deleted, errs = b.Delete(pairs, context, true)
	if errs != nil || n != 0 || len(deleted) != 0 {
		t.Errorf("remote chats not deleted: %v %v %v, expected none", n, deleted, errs)
	}
}

// an UPDATE on system:natural_chats counts and returns only the remote chats the remote node updated
func TestNaturalChatsRemoteUpdateCount(t *testing.T) {
	defer distributed.SetRemoteAccess(distributed.RemoteAccess())
	remote := &keyRecordingRemote{whoAmI: "node1:8091"}
	distributed.SetRemoteAccess(remote)

	b := &naturalchatsKeyspace{}
	context := &queryContextImpl{t: t}
	timeout := value.NewValue(map[string]any{"inactivityTimeout": "24h"})
	pairs := value.Pairs{{Name: "[node2:8091]chat1", Value: timeout}, {Name: "[node2:8091]chat2", Value: timeout}}

	n, updated, errs := b.Update(pairs, context, true)
	if errs != nil || n != 2 || len(updated) != 2 {
		t.Errorf("updated remote chats: %v %v %v, expected 2", n, updated, errs)
	}

	// the remote node did not update them, or DoRemoteOps skipped it
	remote.fail = true
	n, updated, errs = b.Update(pairs, context, true)
	if errs != nil || n != 0 || len(updated) != 0 {
		t.Errorf("remote chats not updated: %v %v %v, expected none", n, updated, errs)
	}
}

// a key without a node is a local chat, as in system:active_requests: it is not sent to a remote node
func TestNaturalChatsBareKeyIsLocal(t *testing.T) {
	defer distributed.SetRemoteAccess(distributed.RemoteAccess())
	remote := &keyRecordingRemote{whoAmI: "node1:8091"}
	distributed.SetRemoteAccess(remote)

	b := &naturalchatsKeyspace{}
	context := &queryContextImpl{t: t}
	key := "no-such-chat"

	vals := make(map[string]value.AnnotatedValue)
	b.Fetch([]string{key}, vals, context, nil, nil, false)
	if len(remote.keys) != 0 || len(vals) != 0 {
		t.Errorf("fetch: sent %v to a remote node, fetched %v", remote.keys, vals)
	}

	// a local chat that is not in the cache (expired or paused since the scan) is skipped, not an error
	n, _, errs := b.Delete(value.Pairs{{Name: key}}, context, false)
	if len(remote.keys) != 0 || n != 0 || len(errs) != 0 {
		t.Errorf("delete: sent %v to a remote node, %v %v, expected nothing deleted", remote.keys, n, errs)
	}

	timeout := value.NewValue(map[string]any{"inactivityTimeout": "24h"})
	n, _, errs = b.Update(value.Pairs{{Name: key, Value: timeout}}, context, false)
	if len(remote.keys) != 0 || n != 0 || len(errs) != 0 {
		t.Errorf("update: sent %v to a remote node, %v %v, expected nothing updated", remote.keys, n, errs)
	}
}

// metadataStore is a datastore whose QUERY_METADATA collection deletes every pair it is sent, and fetches
// the paused chat documents in docs
type metadataStore struct {
	datastore.Datastore
	metadata *deletingKeyspace
}

func (this *metadataStore) GetQueryMetadata() (datastore.Keyspace, errors.Error) {
	return this.metadata, nil
}

type deletingKeyspace struct {
	datastore.Keyspace
	deleted []string
	docs    map[string]value.AnnotatedValue
}

func (this *deletingKeyspace) Fetch(keys []string, keysMap map[string]value.AnnotatedValue,
	context datastore.QueryContext, subPath []string, projection []string, useSubDoc bool) errors.Errors {

	for _, k := range keys {
		if doc, ok := this.docs[k]; ok {
			keysMap[k] = doc
		}
	}
	return nil
}

// pausedChatDoc is the QUERY_METADATA document of a paused chat of users
func pausedChatDoc(t *testing.T, users ...string) value.AnnotatedValue {
	chat, err := json.Marshal(map[string]any{"users": users})
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	return value.NewAnnotatedValue(map[string]any{"chat": base64.StdEncoding.EncodeToString(chat)})
}

func (this *deletingKeyspace) Delete(deletes value.Pairs, context datastore.QueryContext, preserveMutations bool) (
	int, value.Pairs, errors.Errors) {

	for _, p := range deletes {
		this.deleted = append(this.deleted, p.Name)
	}
	if preserveMutations {
		return len(deletes), deletes, nil
	}
	return len(deletes), nil, nil
}

type metadataContext struct {
	queryContextImpl
	store *metadataStore
}

func (this *metadataContext) Datastore() datastore.Datastore {
	return this.store
}

// a DELETE of paused (on-disk) chats counts them whether or not it has a RETURNING clause
func TestNaturalChatsPausedDeleteCount(t *testing.T) {
	b := &naturalchatsKeyspace{}
	for _, preserve := range []bool{true, false} {
		metadata := &deletingKeyspace{}
		context := &metadataContext{queryContextImpl: queryContextImpl{t: t}, store: &metadataStore{metadata: metadata}}
		pairs := value.Pairs{
			{Name: natural.CHAT_DOC_PREFIX + "chat1", Value: value.NewAnnotatedValue(map[string]any{})},
			{Name: natural.CHAT_DOC_PREFIX + "chat2", Value: value.NewAnnotatedValue(map[string]any{})},
		}

		n, deleted, errs := b.Delete(pairs, context, preserve)
		if errs != nil || n != 2 || len(metadata.deleted) != 2 {
			t.Errorf("preserveMutations %v: deleted paused chats: %v %v %v, expected 2", preserve, n, metadata.deleted, errs)
		}
		if expected := map[bool]int{true: 2, false: 0}[preserve]; len(deleted) != expected {
			t.Errorf("preserveMutations %v: returned %v, expected %v pairs", preserve, deleted, expected)
		}
	}
}

// a restricted user's DELETE of paused chats checks the users of each chat: a DELETE ... USE KEYS that needs
// nothing from the documents doesn't fetch them and has empty documents, so the chats are fetched to check
// them, and the chats that aren't the user's are reported, whether checked from the document deleted or from
// one fetched
func TestNaturalChatsPausedDeleteUser(t *testing.T) {
	m, err := mock.NewDatastore("mock:")
	if err != nil {
		t.Fatalf("mock datastore: %v", err)
	}
	prevDs := datastore.GetDatastore()
	datastore.SetDatastore(&mock.AuthStore{Datastore: m})
	t.Cleanup(func() { datastore.SetDatastore(prevDs) })

	own, other, otherFetched := natural.CHAT_DOC_PREFIX+"alice1", natural.CHAT_DOC_PREFIX+"bob1",
		natural.CHAT_DOC_PREFIX+"bob2"
	metadata := &deletingKeyspace{docs: map[string]value.AnnotatedValue{
		own:          pausedChatDoc(t, "local:alice"),
		other:        pausedChatDoc(t, "local:bob"),
		otherFetched: pausedChatDoc(t, "local:bob"),
	}}
	context := &metadataContext{queryContextImpl: queryContextImpl{t: t, creds: auth.NewCredentials("alice", "pw")},
		store: &metadataStore{metadata: metadata}}

	// other comes with its chat document, as from a DELETE that fetched it; own and otherFetched come with the
	// empty document of a DELETE ... USE KEYS that didn't (dummy fetch)
	empty := func() value.AnnotatedValue {
		return value.NewAnnotatedValue(value.NewScopeValue(map[string]any{}, nil))
	}
	pairs := value.Pairs{
		{Name: other, Value: value.NewAnnotatedValue(map[string]any{"users": []any{"local:bob"}})},
		{Name: own, Value: empty()},
		{Name: otherFetched, Value: empty()},
	}
	n, deleted, errs := (&naturalchatsKeyspace{}).Delete(pairs, context, true)
	if n != 1 || len(deleted) != 1 || deleted[0].Name != own || !slices.Equal(metadata.deleted, []string{own}) {
		t.Errorf("deleted %v %v %v, expected only %v", n, deleted, metadata.deleted, own)
	}
	if len(errs) != 2 {
		t.Fatalf("errors %v, expected E_NL_CHAT_WRONG_USER for %v and %v", errs, other, otherFetched)
	}
	for _, e := range errs {
		if e.Code() != errors.E_NL_CHAT_WRONG_USER {
			t.Errorf("error %v, expected E_NL_CHAT_WRONG_USER", e)
		}
	}
}

// a chat on a node that has become the local node after the DELETE or UPDATE started is processed locally:
// DoRemoteOps skips it as the local node
func TestNaturalChatsNodeBecameLocal(t *testing.T) {
	defer distributed.SetRemoteAccess(distributed.RemoteAccess())

	// an admin may alter and delete any chat: the chat needs no owner
	m, err := mock.NewDatastore("mock:")
	if err != nil {
		t.Fatalf("mock datastore: %v", err)
	}
	prevDs := datastore.GetDatastore()
	datastore.SetDatastore(&mock.AuthStore{Datastore: m})
	t.Cleanup(func() { datastore.SetDatastore(prevDs) })

	b := &naturalchatsKeyspace{}
	context := &queryContextImpl{t: t, creds: auth.NewCredentials("admin", "pw")}

	id := "chat-node-became-local"
	natural.AddConversation(&natural.ChatEntry{Id: id}, id)
	t.Cleanup(func() { natural.DeleteConversation(id) })

	distributed.SetRemoteAccess(&renamingRemote{keyRecordingRemote{whoAmI: "node1:8091"}})
	timeout := value.NewValue(map[string]any{"inactivityTimeout": "24h"})
	n, updated, errs := b.Update(value.Pairs{{Name: "[node2:8091]" + id, Value: timeout}}, context, true)
	if n != 1 || len(updated) != 1 || len(errs) != 0 {
		t.Errorf("update: %v %v %v, expected the chat updated locally", n, updated, errs)
	}

	distributed.SetRemoteAccess(&renamingRemote{keyRecordingRemote{whoAmI: "node1:8091"}})
	n, deleted, errs := b.Delete(value.Pairs{{Name: "[node2:8091]" + id}}, context, true)
	if n != 1 || len(deleted) != 1 || len(errs) != 0 {
		t.Errorf("delete: %v %v %v, expected the chat deleted locally", n, deleted, errs)
	}
	if natural.GetConversation(id) != nil {
		t.Errorf("delete: chat still in the cache")
	}
}
