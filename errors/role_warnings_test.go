//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package errors

import (
	"reflect"
	"testing"
)

// W_ROLE_HELD_THROUGH_GROUP gives the source type and path of the role as W_ROLE_NOT_PRESENT does.
func TestRoleHeldThroughGroupSourceType(t *testing.T) {
	cases := []struct {
		target, sourceType string
		expSource          string
		expPath            interface{}
	}{
		{"b:s", "", "keyspace", []string{"default", "b", "s"}},
		{"cat1", "catalog", "catalog", "cat1"},
		{"cred1", "credentialstore", "credentialstore", "cred1"},
	}
	for _, c := range cases {
		held := NewRoleHeldThroughGroup("local:u1", "r", c.target, c.sourceType, []string{"g1"}).Cause().(map[string]interface{})
		notPresent := NewRoleNotPresent("User", "local:u1", "r", c.target, c.sourceType).Cause().(map[string]interface{})
		if held["sourceType"] != c.expSource || !reflect.DeepEqual(held["path"], c.expPath) {
			t.Errorf("%q %q: sourceType %v path %v, want %v %v", c.target, c.sourceType, held["sourceType"], held["path"],
				c.expSource, c.expPath)
		}
		if held["sourceType"] != notPresent["sourceType"] || !reflect.DeepEqual(held["path"], notPresent["path"]) {
			t.Errorf("%q %q: differs from W_ROLE_NOT_PRESENT: %v %v", c.target, c.sourceType, held, notPresent)
		}
	}
}
