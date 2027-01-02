//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"testing"

	cb "github.com/couchbase/query/primitives/couchbase"
)

// MB-77040: a refresh keeps the maxTTL of the collections
func TestRefreshMaxTTL(t *testing.T) {
	mani := &cb.Manifest{Scopes: map[string]*cb.Scope{
		"_default": {Name: "_default", Collections: map[string]*cb.Collection{"_default": {Name: "_default", MaxTTL: 5}}},
		"s":        {Name: "s", Uid: 8, Collections: map[string]*cb.Collection{"c": {Name: "c", Uid: 8, MaxTTL: 3600}}},
	}}
	bucket := &keyspace{name: "b", namespace: &namespace{name: "default"}, scopes: map[string]*scope{}}
	scopes, def := refreshScopesAndCollections(mani, nil, bucket)
	if ttl := scopes["s"].keyspaces["c"].MaxTTL(); ttl != 3600 {
		t.Errorf("s.c: maxTTL %v", ttl)
	}
	if ttl := scopes["_default"].keyspaces["_default"].MaxTTL(); ttl != 5 {
		t.Errorf("_default._default: maxTTL %v", ttl)
	}
	if ttl := def.MaxTTL(); ttl != 5 {
		t.Errorf("bucket: maxTTL %v", ttl)
	}
}
