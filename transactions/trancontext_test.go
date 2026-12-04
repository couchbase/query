//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package transactions

import (
	"testing"
	"time"

	"github.com/couchbase/cbauth"
	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/util"
)

// authenticated returns credentials that are already authenticated as users, so UsersKey does not
// need a datastore (it authenticates only when the cbauth list is empty).
func authenticated(users ...string) *auth.Credentials {
	return &auth.Credentials{
		AuthenticatedUsers:    users,
		CbauthCredentialsList: make([]cbauth.Creds, len(users)+1),
	}
}

func TestUsersKey(t *testing.T) {
	if k := UsersKey(nil); k != "" {
		t.Errorf("nil credentials: got %q, want empty", k)
	}

	creds := authenticated("local:b", "local:a")
	if k := UsersKey(creds); k != "local:a\x00local:b" {
		t.Errorf("got %q, want %q", k, "local:a\x00local:b")
	}
	if creds.AuthenticatedUsers[0] != "local:b" {
		t.Errorf("UsersKey reordered the credentials' users: %v", creds.AuthenticatedUsers)
	}

	// a user name with a comma must not give the same key as two users (a comma join would)
	if UsersKey(authenticated("external:x,external:y")) == UsersKey(authenticated("external:x", "external:y")) {
		t.Errorf("one user with a comma has the same key as two users")
	}
}

func TestGetUserTransContext(t *testing.T) {
	tranContextCache.cache = util.NewGenCache(-1)

	const txId = "mb75923-tx"
	owner := UsersKey(authenticated("local:alice", "local:svc"))
	tc := NewTxContext(false, nil, time.Minute, 0, 0, 0, 0, datastore.SCAN_PLUS, "", 0, 0, owner)
	tc.SetTxId(txId, time.Minute)
	if err := AddTransContext(tc); err != nil {
		t.Fatalf("AddTransContext: %v", err)
	}
	defer DeleteTransContext(txId, false)

	uses := tc.uses
	lastUse := tc.lastUse

	// another user, no user, and a subset or superset of the owners are refused, without tracking
	for _, creds := range []*auth.Credentials{
		authenticated("local:bob"),
		authenticated(),
		nil,
		authenticated("local:alice"),
		authenticated("local:alice", "local:svc", "local:bob"),
	} {
		if got := GetUserTransContext(txId, UsersKey(creds)); got != nil {
			t.Errorf("users %v got the transaction of %q", creds, owner)
		}
	}
	if tc.uses != uses || !tc.lastUse.Equal(lastUse) {
		t.Errorf("refused lookups were tracked: uses %d -> %d", uses, tc.uses)
	}

	// the owners, in any order, get it, and the lookup is tracked
	if got := GetUserTransContext(txId, UsersKey(authenticated("local:svc", "local:alice"))); got != tc {
		t.Errorf("owners did not get their transaction")
	}
	if tc.uses != uses+1 {
		t.Errorf("owner lookup not tracked: uses %d -> %d", uses, tc.uses)
	}

	if got := GetUserTransContext("no-such-tx", owner); got != nil {
		t.Errorf("unknown txid returned a transaction")
	}
}
