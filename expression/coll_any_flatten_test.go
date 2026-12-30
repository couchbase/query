//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression_test

import (
	"testing"

	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/parser/n1ql"
)

// MB-76687: an ANY with an IN binding is not covered by a FLATTEN_KEYS index key with a WITHIN
// or a name:value binding, since the index key holds a superset of its values.
func TestAnyCoveredByFlattenKeysBindings(t *testing.T) {
	cases := []struct {
		key     string
		pred    string
		covered bool
	}{
		{"DISTINCT ARRAY FLATTEN_KEYS(v.x, v.y) FOR v IN t.a END", "ANY v IN t.a SATISFIES v.x = 1 END", true},
		{"DISTINCT ARRAY FLATTEN_KEYS(v.x, v.y) FOR v WITHIN t.a END", "ANY v IN t.a SATISFIES v.x = 1 END", false},
		{"DISTINCT ARRAY FLATTEN_KEYS(v.x, v.y) FOR v WITHIN t.a END", "ANY v WITHIN t.a SATISFIES v.x = 1 END", true},
		{"DISTINCT ARRAY FLATTEN_KEYS(v.x, v.y) FOR n:v IN t.a END", "ANY v IN t.a SATISFIES v.x = 1 END", false},
		{"DISTINCT ARRAY FLATTEN_KEYS(v.x, v.y) FOR n:v IN t.a END", "ANY n:v IN t.a SATISFIES v.x = 1 END", true},
		{"DISTINCT ARRAY FLATTEN_KEYS(v.x, v.y) FOR n:v WITHIN t.a END", "ANY v WITHIN t.a SATISFIES v.x = 1 END", true},
		{"DISTINCT ARRAY (DISTINCT ARRAY FLATTEN_KEYS(w, v.x) FOR w IN v.b END) FOR v IN t.a END",
			"ANY v IN t.a SATISFIES (ANY w IN v.b SATISFIES w = 1 END) END", true},
		{"DISTINCT ARRAY (DISTINCT ARRAY FLATTEN_KEYS(w, v.x) FOR w WITHIN v.b END) FOR v IN t.a END",
			"ANY v IN t.a SATISFIES (ANY w IN v.b SATISFIES w = 1 END) END", false},
	}

	for _, c := range cases {
		t.Run(c.pred+" / "+c.key, func(t *testing.T) {
			key := parseArrayKey(t, c.key)
			if !key.Flatten() {
				t.Fatalf("%v has no FLATTEN_KEYS", key)
			}
			pred, err := n1ql.ParseExpression(c.pred)
			if err != nil {
				t.Fatal(err)
			}
			if covered := expression.IsCovered(pred, "t", expression.Expressions{key}, true); covered != c.covered {
				t.Errorf("covered %v, want %v", covered, c.covered)
			}
		})
	}
}
