//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package subqexp

import (
	"os"
	"strings"
	"testing"
)

// An index must not cover the keyspace of a subquery when a subquery in it needs other fields of that keyspace. This was
// not detected for a prepared statement, the plan is made again after it is decoded.
func TestNestedSubqCover(t *testing.T) {
	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" {
		return
	}

	qc := start_cs()

	runStmt(qc, "UPSERT INTO orders VALUES ('subqcover1', {'test_id': 'subqcover', 'c1': 3, 'c2': 5})")
	runStmt(qc, "CREATE INDEX ixsqcover ON orders(c1) WHERE test_id = 'subqcover'")

	runMatch("case_nested_cover.json", false, false, qc, t)
	runMatch("case_nested_cover.json", true, false, qc, t)

	runStmt(qc, "DROP INDEX orders.ixsqcover")
	runStmt(qc, "DELETE FROM orders USE KEYS ['subqcover1']")
}
