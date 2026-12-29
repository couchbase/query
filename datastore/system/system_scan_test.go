//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package system

import (
	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/datastore/mock"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/value"
	"testing"
)

// Store that authorizes a list of privileges on paths only
type authStore struct {
	datastore.Datastore
	allowed     map[string]auth.Privilege
	userBuckets []string
	bucketCalls int
}

func (this *authStore) GetUserBuckets(*auth.Credentials) []string {
	this.bucketCalls++
	return this.userBuckets
}

type authNamespace struct {
	datastore.Namespace
	store datastore.Datastore
}

func (this *authNamespace) Datastore() datastore.Datastore {
	return this.store
}

func (this *authStore) NamespaceById(id string) (datastore.Namespace, errors.Error) {
	namespace, err := this.Datastore.NamespaceById(id)
	if err != nil {
		return nil, err
	}
	return &authNamespace{namespace, this}, nil
}

func (this *authStore) AuthorizeInternal(privs *auth.Privileges, creds *auth.Credentials) errors.Error {
	for _, p := range privs.List {
		if priv, ok := this.allowed[p.Target]; !ok || priv != p.Priv {
			return errors.NewDatastoreAuthorizationError(nil)
		}
	}
	return nil
}

// Sequences of scopes the user has no access to are not shown, wherever their keys come from
func TestSequenceAccess(t *testing.T) {
	m, err := mock.NewDatastore("mock:namespaces=2,keyspaces=5,items=5000")
	if err != nil {
		t.Fatalf("failed to create mock store: %v", err)
	}
	old := datastore.GetDatastore()
	defer datastore.SetDatastore(old)

	context := &queryContextImpl{t: t}
	check := func(allowed map[string]auth.Privilege, expected map[string]bool) {
		store := &authStore{Datastore: m, allowed: allowed}
		datastore.SetDatastore(store)
		canAccess := sequenceAccess(context, store)
		for key, exp := range expected {
			if res := canAccess(algebra.ParsePath(key)); res != exp {
				t.Errorf("%v: %v: expected %v, got %v", allowed, key, exp, res)
			}
		}
	}
	check(map[string]auth.Privilege{
		"p0:b1.s1": auth.PRIV_QUERY_SELECT,
		"p0:b1.s2": auth.PRIV_QUERY_USE_SEQUENCES,
		"p0:b1.s3": auth.PRIV_QUERY_MANAGE_SEQUENCES,
	}, map[string]bool{
		"p0:b1.s1.seq": true,
		"p0:b1.s2.seq": true,
		"p0:b1.s3.seq": true,
		"p0:b1.s4.seq": false,
		"p0:b2.s1.seq": false,
		"p9:b1.s1.seq": false,
	})
	check(map[string]auth.Privilege{"": auth.PRIV_SYSTEM_READ}, map[string]bool{"p0:b2.s1.seq": true})
}

// Fetch applies the access check at each level of the path, from the bucket down
func TestFetchAccess(t *testing.T) {
	m, err := mock.NewDatastore("mock:namespaces=2,keyspaces=5,items=5000")
	if err != nil {
		t.Fatalf("failed to create mock store: %v", err)
	}
	old := datastore.GetDatastore()
	defer datastore.SetDatastore(old)

	context := &queryContextImpl{t: t}
	for _, c := range []struct {
		target   string
		priv     auth.Privilege
		elems    []string
		expected bool
	}{
		{"p0:b1", auth.PRIV_QUERY_SELECT, []string{"p0", "b1"}, true},
		{"p0:b1", auth.PRIV_QUERY_SELECT, []string{"p0", "b1", "s1", "c1"}, true},
		{"p0:b1", auth.PRIV_QUERY_SELECT, []string{"p0", "b2"}, false},
		{"p0:b1", auth.PRIV_QUERY_SELECT, []string{"p0", "b2", "s1", "c1"}, false},
		{"p0:b1", auth.PRIV_QUERY_SELECT, []string{"p9", "b1"}, false},
		{"p0:b1.s1", auth.PRIV_QUERY_SELECT, []string{"p0", "b1"}, false},
		{"p0:b1.s1", auth.PRIV_QUERY_SELECT, []string{"p0", "b1", "s1"}, true},
		{"p0:b1.s1.c1", auth.PRIV_QUERY_SELECT, []string{"p0", "b1", "s1"}, false},
		{"p0:b1.s1.c1", auth.PRIV_QUERY_SELECT, []string{"p0", "b1", "s1", "c1"}, true},
		{"p0:b1.s1.c1", auth.PRIV_QUERY_SELECT, []string{"p0", "b1", "s1", "c2"}, false},
		{"", auth.PRIV_SYSTEM_READ, []string{"p0", "b2", "s1", "c1"}, true},
	} {
		store := &authStore{Datastore: m, allowed: map[string]auth.Privilege{c.target: c.priv}}
		datastore.SetDatastore(store)
		canAccess := fetchAccess(context, store, canRead)
		for i := 0; i < 2; i++ {
			if res := canAccess(c.elems...); res != c.expected {
				t.Errorf("%v on %v: %v: expected %v, got %v", c.priv, c.target, c.elems, c.expected, res)
			}
		}
	}

	// keys that do not come from a scan
	store := &authStore{Datastore: m, allowed: map[string]auth.Privilege{"p0:b1": auth.PRIV_QUERY_SELECT}}
	datastore.SetDatastore(store)
	s, err := NewDatastore(store, nil, true)
	if err != nil {
		t.Fatalf("failed to create system store: %v", err)
	}
	p, err := s.NamespaceById(datastore.SYSTEM_NAMESPACE)
	if err != nil {
		t.Fatalf("failed to get system namespace: %v", err)
	}
	for name, key := range map[string]string{
		KEYSPACE_NAME_BUCKETS:       "p0/b2",
		KEYSPACE_NAME_ALL_SCOPES:    "p0/b2/s1",
		KEYSPACE_NAME_KEYSPACES:     "p0/b0",
		KEYSPACE_NAME_ALL_KEYSPACES: "p0/b2/s1/c1",
		KEYSPACE_NAME_INDEXES:       "p0/b0/#primary",
		KEYSPACE_NAME_SEQUENCES:     "p0:b2.s1.seq",
		KEYSPACE_NAME_ALL_SEQUENCES: "p0:b2.s1.seq",
	} {
		ks, err := p.KeyspaceByName(name)
		if err != nil {
			t.Errorf("%v: %v", name, err)
			continue
		}
		docs := make(map[string]value.AnnotatedValue)
		errs := ks.Fetch([]string{key}, docs, context, nil, nil, false)
		if len(errs) > 0 || len(docs) > 0 {
			t.Errorf("%v: expected no document and no error for %v, got %v %v", name, key, docs, errs)
		}
	}
}

// Buckets listed for the user are shown, the list is only retrieved for users that need it
func TestFetchUserBuckets(t *testing.T) {
	m, err := mock.NewDatastore("mock:namespaces=2,keyspaces=5,items=5000")
	if err != nil {
		t.Fatalf("failed to create mock store: %v", err)
	}
	old := datastore.GetDatastore()
	defer datastore.SetDatastore(old)

	for _, c := range []struct {
		allowed map[string]auth.Privilege
		buckets []string
		calls   int
		skipped int
	}{
		{map[string]auth.Privilege{}, []string{"b1"}, 1, 2},
		{map[string]auth.Privilege{}, nil, 1, 3},
		{map[string]auth.Privilege{"": auth.PRIV_SYSTEM_READ}, nil, 0, 0},
	} {
		store := &authStore{Datastore: m, allowed: c.allowed, userBuckets: c.buckets}
		datastore.SetDatastore(store)
		s, err := NewDatastore(store, nil, true)
		if err != nil {
			t.Fatalf("failed to create system store: %v", err)
		}
		p, err := s.NamespaceById(datastore.SYSTEM_NAMESPACE)
		if err != nil {
			t.Fatalf("failed to get system namespace: %v", err)
		}
		ks, err := p.KeyspaceByName(KEYSPACE_NAME_BUCKETS)
		if err != nil {
			t.Fatalf("failed to get keyspace: %v", err)
		}
		store.bucketCalls = 0

		// the mock store has no buckets: keys that are not skipped return an error
		keys := []string{"p0/b1", "p0/b2", "p0/b3"}
		errs := ks.Fetch(keys, make(map[string]value.AnnotatedValue), &queryContextImpl{t: t}, nil, nil, false)
		if store.bucketCalls != c.calls || len(keys)-len(errs) != c.skipped {
			t.Errorf("%v: expected %v calls and %v skipped keys, got %v calls and errors %v", c.allowed, c.calls, c.skipped,
				store.bucketCalls, errs)
		}
	}
}
