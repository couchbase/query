//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"testing"

	"github.com/couchbase/query/functions"
)

// MB-77075: the name of a called function is escaped too
func TestFunctionNameText(t *testing.T) {
	for name, want := range map[string]string{
		"f":          "p0:f(1)", // as given by the mock
		"CORP\\ravi": "`p0`:`CORP\\\\ravi`(1)",
		"a`b":        "`p0`:`a``b`(1)",
	} {
		udf := NewUserDefinedFunction(functions.MockFunction("p0", name), ONE_EXPR)
		if got := NewStringer().Visit(udf); got != want {
			t.Errorf("%q: got %s, want %s", name, got, want)
		}
	}
}
