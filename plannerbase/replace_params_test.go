//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package plannerbase

import (
	"testing"

	"github.com/couchbase/query/parser/n1ql"
	"github.com/couchbase/query/value"
)

// The values are only for planning: the statement, which can be a prepared one, must keep its parameters
func TestReplaceParametersKeepsStatement(t *testing.T) {
	expr, err := n1ql.ParseExpression("a = $p AND EXISTS (SELECT 1 FROM b AS t WHERE t.x = $p)")
	if err != nil {
		t.Fatal(err)
	}
	before := expr.String()
	replaced, err := ReplaceParameters(expr, map[string]value.Value{"p": value.NewValue(5)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if replaced.String() == before {
		t.Errorf("no parameter replaced in %s", before)
	}
	if after := expr.String(); after != before {
		t.Errorf("statement changed from %s to %s", before, after)
	}
}
