//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"encoding/json"
	"testing"
)

// the LDAP group mapping returned by ns_server is sent back, or it is removed
func TestGroupParams(t *testing.T) {
	for _, tc := range []struct {
		doc string
		ref any
	}{
		{`{"id":"g","description":"d","roles":[{"role":"ro_admin"}],"ldap_group_ref":"cn=g,dc=example,dc=com"}`,
			"cn=g,dc=example,dc=com"},
		{`{"id":"g","description":"d","roles":[{"role":"ro_admin"}]}`, nil},
	} {
		var g Group
		if err := json.Unmarshal([]byte(tc.doc), &g); err != nil {
			t.Fatal(err)
		}
		params := groupParams(&g)
		if params["ldap_group_ref"] != tc.ref || params["description"] != "d" || params["roles"] != "ro_admin" {
			t.Errorf("%s: got %v", tc.doc, params)
		}
	}
}
