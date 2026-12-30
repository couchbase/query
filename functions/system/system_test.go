//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package systemStorage

import (
	"testing"
)

// MB-76835: a function in a scope with a one-character name was skipped
func TestKey2Parts(t *testing.T) {
	for _, c := range [][2]string{{"s", "g"}, {"0", "f"}, {"s1", "g"}, {"my-scope", "g"}, {"s", "a.b"}} {
		key := parts2key("0000000a", "default", "b", c[0], c[1])
		if scope, name := key2parts(key); scope != c[0] || name != c[1] {
			t.Errorf("%v: expected %v, have [%v %v]", key, c, scope, name)
		}
	}

	// not the key of a function
	for _, key := range []string{"seq::0000000a::s.g", "udf::0000000a::.g", "udf::0000000a::sg"} {
		if scope, name := key2parts(key); scope != "" || name != "" {
			t.Errorf("%v: expected nothing, have [%v %v]", key, scope, name)
		}
	}
}
