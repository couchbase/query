//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package system

import (
	"strings"
	"testing"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/datastore/mock"
)

// a datastore whose URL carries credentials, as a standalone -datastore http://user:pass@host can
type credURLStore struct {
	datastore.Datastore
}

const _CRED_URL = "http://user:dummypw@127.0.0.1:8091"

func (credURLStore) URL() string { return _CRED_URL }
func (credURLStore) Id() string  { return "http://127.0.0.1:8091" }

func TestDatastoresHidesURLUserInfo(t *testing.T) {
	m, err := mock.NewDatastore("mock:namespaces=1,keyspaces=1,items=1")
	if err != nil {
		t.Fatalf("failed to create mock store: %v", err)
	}
	s, err := NewDatastore(credURLStore{m}, nil, true)
	if err != nil {
		t.Fatalf("failed to create system store: %v", err)
	}
	ns, err := s.NamespaceById(datastore.SYSTEM_NAMESPACE)
	if err != nil {
		t.Fatalf("no #system namespace: %v", err)
	}
	ks, err := ns.KeyspaceByName(KEYSPACE_NAME_DATASTORES)
	if err != nil {
		t.Fatalf("no datastores keyspace: %v", err)
	}
	doc, err := ks.(*storeKeyspace).fetchOne("http://127.0.0.1:8091")
	if err != nil {
		t.Fatalf("fetch failed: %v", err)
	}
	b, _ := doc.MarshalJSON()
	if strings.Contains(string(b), "dummypw") {
		t.Fatalf("system:datastores exposes the datastore password: %s", b)
	}
	if !strings.Contains(string(b), "127.0.0.1:8091") {
		t.Fatalf("system:datastores lost the url: %s", b)
	}
}
