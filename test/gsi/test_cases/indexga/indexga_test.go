//  Copyright 2017-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package indexga

import (
	"os"
	"strings"
	"testing"

	"github.com/couchbase/query/test/gsi"
)

func TestGroupagg(t *testing.T) {
	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" {
		return
	}

	qc := start_cs()

	// Drop Primary View Index
	runStmt(qc, "DROP PRIMARY INDEX ON orders USING view")

	// Insert the test specific data
	runMatch("insert.json", false, false, qc, t)

	run_test(qc, t, false) // non prepare statements

	run_test(qc, t, true) // prepare statements

	// misc bugs
	runStmt(qc, "CREATE INDEX ixga201 ON orders(c1, a1, c2, c3) WHERE test_id = 'indexga' AND type = 'bugs'")
	runStmt(qc, "CREATE INDEX ixga202 ON orders(c10, DISTINCT a1) WHERE test_id = 'indexga' AND type = 'bugs'")
	runStmt(qc, "CREATE INDEX ixga203 ON orders(c3, abs(c3)) WHERE test_id = 'indexga' AND type = 'bugs'")
	runStmt(qc, "CREATE INDEX ixga204 ON orders(abs(c3)) WHERE test_id = 'indexga' AND type = 'bugs'")

	runMatch("case_indexga_bugs.json", false, true, qc, t)

	runStmt(qc, "DROP INDEX orders.ixga201")
	runStmt(qc, "DROP INDEX orders.ixga202")
	runStmt(qc, "DROP INDEX orders.ixga203")
	runStmt(qc, "DROP INDEX orders.ixga204")

	// GROUP BY on document key (META().id) with index group/aggregate pushdown
	runStmt(qc, "CREATE INDEX ixga205 ON orders(c10) WHERE test_id = 'indexga' AND type = 'bugs'")
	runStmt(qc, "CREATE INDEX ixga206 ON orders(c10, META().id) WHERE test_id = 'indexga' AND type = 'bugs'")

	runMatch("case_indexga_bugs_docid.json", false, true, qc, t)

	runStmt(qc, "DROP INDEX orders.ixga205")
	runStmt(qc, "DROP INDEX orders.ixga206")

	// misc bugs with primary index
	runStmt(qc, "CREATE PRIMARY INDEX oprimary ON orders")

	runMatch("case_indexga_bugs_primary.json", false, true, qc, t)

	runStmt(qc, "DROP INDEX orders.oprimary")

	// Delete the test specific data
	case_delete(qc, t)

}

// LIMIT applies to the groups, it must not stop the index scan when the query does the grouping
func TestGroupaggLimit(t *testing.T) {
	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" {
		return
	}

	qc := start_cs()

	runStmt(qc, "UPSERT INTO orders (KEY k, VALUE v) SELECT 'indexga_limit' || TO_STRING(d[0]) AS k, "+
		"{'test_id':'indexga', 'type':'limit', 'c1':d[1], 'c2':d[2], 'c3':1, 'c4':d[1]} AS v "+
		"FROM [[1,1,1], [2,1,2], [3,1,2], [4,2,2], [5,2,2], [6,3,3]] AS d")

	runMatch("case_indexga_limit_seqscan.json", false, false, qc, t)

	runStmt(qc, "CREATE INDEX ixga301 ON orders(c1) WHERE test_id = 'indexga' AND type = 'limit'")
	runStmt(qc, "CREATE INDEX ixga302 ON orders(c2) WHERE test_id = 'indexga' AND type = 'limit'")
	runStmt(qc, "CREATE INDEX ixga303 ON orders(c4) WHERE test_id = 'indexga' AND type = 'limit'")

	runMatch("case_indexga_limit.json", false, true, qc, t)
	runMatch("case_indexga_limit.json", true, false, qc, t)

	runStmt(qc, "DROP INDEX orders.ixga301")
	runStmt(qc, "DROP INDEX orders.ixga302")
	runStmt(qc, "DROP INDEX orders.ixga303")

	runStmt(qc, "DELETE FROM orders USE KEYS ['indexga_limit1', 'indexga_limit2', 'indexga_limit3', "+
		"'indexga_limit4', 'indexga_limit5', 'indexga_limit6']")
}

func run_test(qc *gsi.MockServer, t *testing.T, prepare bool) {
	cases := []string{"case_indexga_regular.json",
		"case_indexga_regular_noncoverd.json",
		"case_indexga_regular_or.json",
		"case_indexga_primary.json",
		"case_indexga_unionscan.json",
		"case_indexga_intersectscan.json",
	}
	indexes := []string{
		"CREATE PRIMARY INDEX oprimary ON orders",
		"DROP INDEX orders.oprimary",
		"CREATE INDEX ixgar100 ON orders(c0,c1,c2,c3,c4) WHERE test_id = 'indexga' AND type = 'numeric'",
		"DROP INDEX orders.ixgar100",
		"CREATE INDEX ixgap100 ON orders(c0,c1,c2,c3,c4) PARTITION BY HASH(c0) WHERE test_id = 'indexga' AND type = 'numeric'",
		"DROP INDEX orders.ixgap100",
		"CREATE INDEX ixgatp ON orders(c0,c1,c2,c3,c4) PARTITION BY HASH(c4) WHERE test_id = 'indexga' AND type = 'numeric'",
		"DROP INDEX orders.ixgatp",
		"CREATE INDEX ixgar101 ON orders(c1,c0) WHERE test_id = 'indexga' AND type = 'numeric'",
		"DROP INDEX orders.ixgar101",
		"CREATE INDEX ixgar102 ON orders(c10) WHERE test_id = 'indexga' AND type = 'numeric'",
		"DROP INDEX orders.ixgar102",
	}

	var primary int
	var testcases []string

	// Run positive pushdowns on regular index
	primary, testcases = buildtestcase(cases, indexes, 0, 0, 7)
	run_testcase(primary, prepare, qc, t, testcases)

	// Run negative non covered queries on regular index
	primary, testcases = buildtestcase(cases, indexes, 1, 0, 7)
	run_testcase(primary, prepare, qc, t, testcases)

	// Run positive pushdowns on regular index with OR
	primary, testcases = buildtestcase(cases, indexes, 2, 0, 7)
	run_testcase(primary, prepare, qc, t, testcases)

	// Run positive pushdowns on primary index
	// for this test only (since it only uses primary index), allow explain on primary index
	_, testcases = buildtestcase(cases, indexes, 3, 0, 1)
	run_testcase(0, prepare, qc, t, testcases)

	// Run negative pushdowns on Union Scan
	runStmt(qc, indexes[8])
	primary, testcases = buildtestcase(cases, indexes, 4, 2, 7)
	run_testcase(primary, prepare, qc, t, testcases)
	runStmt(qc, indexes[9])

	// Run negative pushdowns on Intersect Scan
	runStmt(qc, indexes[10])
	primary, testcases = buildtestcase(cases, indexes, 5, 2, 7)
	run_testcase(primary, prepare, qc, t, testcases)
	runStmt(qc, indexes[11])
}

func case_delete(qc *gsi.MockServer, t *testing.T) {
	runStmt(qc, "CREATE PRIMARY INDEX oprimary ON orders")
	runStmt(qc, "DELETE FROM orders WHERE test_id = 'indexga'")
	runStmt(qc, "DROP INDEX orders.oprimary")
}

func buildtestcase(cases, indexes []string, cid, istart, iend int) (primary int, testcases []string) {
	testcases = make([]string, 0, 10)
	testcases = append(testcases, cases[cid])
	for i := istart; i <= iend; i++ {
		testcases = append(testcases, indexes[i])
		if strings.Contains(indexes[i], "CREATE PRIMARY INDEX") {
			primary = i - istart + 1
		}
	}
	return
}

func run_testcase(primarycase int, prepared bool, qc *gsi.MockServer, t *testing.T, testcases []string) {
	var i int

	// Repeat for
	//      1) Using Primary Index non covered scan
	//      2) Secondary Index with coered scan
	//      3) Leading Hash Partion key of Secondary Index with coered scan
	//      4) Trailing Hash Partion key of Secondary Index with coered scan

	for i = 1; i+1 < len(testcases); i += 2 {
		t.Logf("Testing : %v For Index %v \n", testcases[0], testcases[i])
		runStmt(qc, testcases[i]) // CREATE INDEX
		explainCheck := !prepared && (i != primarycase)
		runMatch(testcases[0], prepared, explainCheck, qc, t) // Run the test,disable explain check for primary index
		runStmt(qc, testcases[i+1])                           // Drop the index
	}

}
