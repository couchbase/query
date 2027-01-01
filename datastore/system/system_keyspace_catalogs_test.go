//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package system

import (
	"testing"

	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/value"
)

// a store with two external catalogs, for a user that has only the given privileges
type catalogsStore struct {
	datastore.CouchbaseDatastore
	allowed auth.PrivilegePair
}

func (this *catalogsStore) GetCatalogs(datastore.QueryContext, string, uint64) (value.Value, errors.Error) {
	return value.NewValue([]any{map[string]any{"name": "c1"}, map[string]any{"name": "c2"}}), nil
}

func (this *catalogsStore) AuthorizeInternal(privs *auth.Privileges, creds *auth.Credentials) errors.Error {
	for _, p := range privs.List {
		if p.Priv != this.allowed.Priv || p.Target != this.allowed.Target {
			return errors.NewDatastoreInsufficientCredentials("denied", nil, "", "", "")
		}
	}
	return nil
}

func (this *catalogsStore) Authorize(privs *auth.Privileges, creds *auth.Credentials) errors.Error {
	return this.AuthorizeInternal(privs, creds)
}

// MB-77102: system:catalogs follows the privileges on the catalogs, not system read
func TestCatalogsPrivileges(t *testing.T) {
	old := datastore.GetDatastore()
	defer datastore.SetDatastore(old)

	for _, c := range []struct {
		name    string
		allowed auth.PrivilegePair
		keys    []string
	}{
		{"catalogs read", auth.PrivilegePair{Priv: auth.PRIV_CATALOGS_READ}, []string{"c1", "c2"}},
		{"system read", auth.PrivilegePair{Priv: auth.PRIV_SYSTEM_READ}, nil},
		{"select on one catalog", auth.PrivilegePair{Target: "c2", Priv: auth.PRIV_CATALOG_SELECT}, []string{"c2"}},
	} {
		s := &catalogsStore{allowed: c.allowed}
		datastore.SetDatastore(s)
		ks, err := newCatalogsKeyspace(&namespace{store: &store{actualStore: s}})
		if err != nil {
			t.Fatalf("%v: %v", c.name, err)
		}

		if n, err := ks.Count(datastore.NULL_QUERY_CONTEXT); err != nil || n != int64(len(c.keys)) {
			t.Errorf("%v: count %v, error %v, expected %v", c.name, n, err, len(c.keys))
		}

		docs := make(map[string]value.AnnotatedValue)
		if errs := ks.Fetch([]string{"c1", "c2"}, docs, datastore.NULL_QUERY_CONTEXT, nil, nil, false); len(errs) > 0 {
			t.Errorf("%v: fetch errors %v", c.name, errs)
		}
		if len(docs) != len(c.keys) {
			t.Errorf("%v: fetched %v, expected %v", c.name, docs, c.keys)
		}
		for _, k := range c.keys {
			if docs[k] == nil {
				t.Errorf("%v: %v not fetched", c.name, k)
			}
		}

		conn, err := datastore.NewSizedIndexConnection(8, &queryContextImpl{t: t})
		if err != nil {
			t.Fatalf("%v: %v", c.name, err)
		}
		index, _ := ks.indexer.PrimaryIndexes()
		index[0].ScanEntries("", 0, datastore.UNBOUNDED, nil, conn)
		n := 0
		for e, ok := conn.Sender().GetEntry(); ok && e != nil; e, ok = conn.Sender().GetEntry() {
			n++
		}
		if n != len(c.keys) {
			t.Errorf("%v: %v keys from the scan, expected %v", c.name, n, len(c.keys))
		}
	}
}
