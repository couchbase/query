//  Copyright 2027-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"testing"

	"github.com/couchbase/gomemcached"
)

// MB-77040: in the manifest, maxTTL 0 is never expire and no maxTTL is that of the bucket
func TestManifestMaxTTL(t *testing.T) {
	prev := EnableCollections
	EnableCollections = true
	defer func() { EnableCollections = prev }()

	mani, err := parseCollectionsManifest(&gomemcached.MCResponse{Body: []byte(`{"uid":"a","scopes":[{"name":"s","uid":"8","collections":[
		{"name":"bucket","uid":"8"},{"name":"never","uid":"9","maxTTL":0},{"name":"hour","uid":"a","maxTTL":3600}]}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	for name, expected := range map[string]int64{"bucket": 0, "never": -1, "hour": 3600} {
		if c := mani.Scopes["s"].Collections[name]; c == nil || c.MaxTTL != expected {
			t.Errorf("%s: got %+v, expected maxTTL %v", name, c, expected)
		}
	}
}
