//  Copyright 2013-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package subqexp

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestSubqexp(t *testing.T) {
	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" {
		return
	}

	qc := start_cs()

	fmt.Println("\n\nInserting values into Bucket \n\n ")
	runMatch("insert.json", false, false, qc, t)

	runStmt(qc, "CREATE PRIMARY INDEX ON orders")
	runStmt(qc, "CREATE PRIMARY INDEX ON shellTest")
	runStmt(qc, "CREATE INDEX ix1 ON shellTest(`from`)")

	runMatch("case_select.json", false, false, qc, t)
	runMatch("case_keyspace.json", false, false, qc, t)
	runMatch("case_keyspace.json", true, false, qc, t)
	runMatch("case_bugs.json", false, false, qc, t)
	runMatch("case_allow_primary_seqscan_for_corr_subq.json", false, false, qc, t)
	runMatch("case_corr_exists.json", false, true, qc, t)

	// NOT IN a subquery or WITH variable that may return no rows (MB-76036, MB-76095)
	runMatch("case_notin_subq.json", false, true, qc, t)

	// early order in a correlated subquery
	runStmt(qc, "CREATE INDEX ix_early_order ON shellTest(c1, c2, id) WHERE test_id = \"subqexp\" AND type = \"early_order\"")
	runMatch("case_early_order.json", false, false, qc, t)
	runStmt(qc, "DROP INDEX shellTest.ix_early_order")

	runStmt(qc, "DROP INDEX shellTest.ix1")

	// MB-76694: a subquery in KEY, VALUE or OPTIONS of INSERT or UPSERT ... SELECT
	runMatch("case_insert_select.json", false, false, qc, t)
	runMatch("case_insert_select.json", true, false, qc, t)
	runStmt(qc, "DELETE FROM shellTest WHERE test_id = \"insert_select\"")

	// LIMIT, OFFSET: scalar aggregates, largest and negative values, correlated (MB-76719, MB-76720, MB-76721, MB-76786)
	runStmt(qc, "UPSERT INTO shellTest VALUES ('subqlo1', {'test_id': 'subqlo', 'la': 10, 'lb': 5, 'lc': [1, 2], 'skip': 1})")
	runStmt(qc, "UPSERT INTO shellTest VALUES ('subqlo2', {'test_id': 'subqlo', 'la': 20, 'lb': 4, 'lc': [2, 3], 'skip': 2})")
	runStmt(qc, "UPSERT INTO shellTest VALUES ('subqlo3', {'test_id': 'subqlo', 'la': 30, 'lb': 3, 'lc': [3, 4], 'skip': 0})")
	runStmt(qc, "UPSERT INTO shellTest VALUES ('subqlo4', {'test_id': 'subqlo', 'la': 40, 'lb': 2, 'lc': [4, 5], 'skip': 1})")
	runStmt(qc, "UPSERT INTO shellTest VALUES ('subqlo5', {'test_id': 'subqlo', 'la': 50, 'lb': 1, 'lc': [5, 6], 'skip': 2})")
	runStmt(qc, "CREATE INDEX sqlo1 ON shellTest(la) WHERE test_id = 'subqlo'")
	runStmt(qc, "CREATE INDEX sqlo2 ON shellTest(DISTINCT lc) WHERE test_id = 'subqlo'")

	runMatch("case_limit_offset.json", false, true, qc, t)
	runMatch("case_limit_offset.json", true, false, qc, t)

	runStmt(qc, "DROP INDEX shellTest.sqlo1")
	runStmt(qc, "DROP INDEX shellTest.sqlo2")

	rr := runStmt(qc, "delete from orders where test_id = \"subqexp\"")
	if rr.Err != nil {
		t.Errorf("did not expect err %s", rr.Err.Error())
	}
	rr = runStmt(qc, "delete from shellTest where test_id = \"subqexp\"")
	if rr.Err != nil {
		t.Errorf("did not expect err %s", rr.Err.Error())
	}
	rr = runStmt(qc, "delete from shellTest where test_id = \"subqlo\"")
	if rr.Err != nil {
		t.Errorf("did not expect err %s", rr.Err.Error())
	}
	rr = runStmt(qc, "delete from shellTest where test_id = \"notinsubq\"")
	if rr.Err != nil {
		t.Errorf("did not expect err %s", rr.Err.Error())
	}
	rr = runStmt(qc, "delete from customer")
	if rr.Err != nil {
		t.Errorf("did not expect err %s", rr.Err.Error())
	}
	runStmt(qc, "DROP PRIMARY INDEX ON orders")
	runStmt(qc, "DROP PRIMARY INDEX ON shellTest")
}
