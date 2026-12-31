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

type deniedDatastore struct {
	datastore.Datastore
	privs []auth.PrivilegePair
}

func (this *deniedDatastore) Authorize(privs *auth.Privileges, creds *auth.Credentials) errors.Error {
	this.privs = append(this.privs, privs.List...)
	return errors.NewDatastoreInsufficientCredentials("denied", nil, "", "", "")
}

// MB-76959: a plan prepared without the privilege, e.g. on an older node, must not delete statistics
func TestDictionaryDeleteAtExecution(t *testing.T) {
	old := datastore.GetDatastore()
	defer datastore.SetDatastore(old)
	store := &deniedDatastore{}
	datastore.SetDatastore(store)

	ks := &dictionaryKeyspace{}
	n, _, errs := ks.Delete(value.Pairs{value.Pair{Name: "x"}}, datastore.NULL_QUERY_CONTEXT, false)
	if n != 0 || len(errs) != 1 || errs[0].Code() != errors.E_DATASTORE_INSUFFICIENT_CREDENTIALS {
		t.Errorf("%v deleted, errors %v", n, errs)
	}
	if len(store.privs) != 1 || store.privs[0].Priv != auth.PRIV_SYSTEM_WRITE {
		t.Errorf("checked %v", store.privs)
	}
}
