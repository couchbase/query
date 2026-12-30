//  Copyright 2017-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package cover

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// Basic test on covering indexes
func TestCover(t *testing.T) {
	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" {
		return
	}

	qc := start_cs()

	runStmt(qc, "CREATE PRIMARY INDEX on shellTest")
	runStmt(qc, "CREATE INDEX ixCover on shellTest(f1, f2)")
	runStmt(qc, "CREATE INDEX ixCover2 on shellTest(k0, k1)")
	runStmt(qc, "CREATE INDEX ixCover3 on shellTest(x, id)")
	runStmt(qc, "CREATE INDEX ixCover4 on shellTest(docid, name)")
	runStmt(qc, "CREATE INDEX ixCover5 on shellTest (email,VMs,join_day) WHERE (10 < join_day)")
	runStmt(qc, "CREATE INDEX ixCover6 on shellTest(main.status)")
	runStmt(qc, "CREATE INDEX ixCover7 on shellTest(main.owner)")

	runMatch("case_cover.json", false, false, qc, t)

	runStmt(qc, "DROP PRIMARY INDEX on shellTest")
	runStmt(qc, "DROP INDEX shellTest.ixCover")
	runStmt(qc, "DROP INDEX shellTest.ixCover2")
	runStmt(qc, "DROP INDEX shellTest.ixCover3")
	runStmt(qc, "DROP INDEX shellTest.ixCover4")
	runStmt(qc, "DROP INDEX shellTest.ixCover5")
	runStmt(qc, "DROP INDEX shellTest.ixCover6")
	runStmt(qc, "DROP INDEX shellTest.ixCover7")

	runStmt(qc, "CREATE INDEX ixCover8 on shellTest(ALL ARRAY v.fname FOR v IN Names END) WHERE type=\"doc\" AND owner=\"xyz\"")
	runStmt(qc, "CREATE INDEX ixCover9 on shellTest((DISTINCT (ARRAY (DISTINCT (ARRAY (((v.country) || \".\") || c) FOR c IN "+
		"(v.cities) END)) FOR v IN visited_places END)))")

	runMatch("case_cover2.json", false, true, qc, t)

	runStmt(qc, "DROP INDEX shellTest.ixCover8")
	runStmt(qc, "DROP INDEX shellTest.ixCover9")

	runStmt(qc, "CREATE INDEX ixCover10 on shellTest(ALL items)")
	runStmt(qc, "CREATE INDEX ixCover11 on shellTest(ALL ARRAY [v, zipcode] FOR v IN items2 END)")

	runMatch("case_cover3.json", false, true, qc, t)

	runStmt(qc, "DROP INDEX shellTest.ixCover10")
	runStmt(qc, "DROP INDEX shellTest.ixCover11")

	runStmt(qc, "CREATE INDEX ixCover12 on shellTest(ALL ARRAY v.f1 FOR v IN items END)")

	runMatch("case_cover4.json", false, true, qc, t)

	runStmt(qc, "DROP INDEX shellTest.ixCover12")

	// include entire array as separate index key to provide cover
	runStmt(qc, "CREATE INDEX ixCover13 on shellTest(ALL ARRAY v FOR v IN items END, items)")
	runStmt(qc, "CREATE INDEX ixCover14 on shellTest(ALL ARRAY v.f1 FOR v IN items2 END, items2)")

	runMatch("case_cover5.json", false, true, qc, t)

	runStmt(qc, "DROP INDEX shellTest.ixCover13")
	runStmt(qc, "DROP INDEX shellTest.ixCover14")

	runStmt(qc, "CREATE INDEX ixCover15 on shellTest(DISTINCT ARRAY v.f1 FOR v IN items WHEN a = 10 AND b = 20 END)")

	runMatch("case_cover6.json", false, true, qc, t)

	runStmt(qc, "DROP INDEX shellTest.ixCover15")

	runStmt(qc, "CREATE INDEX ixCover16 on shellTest(DISTINCT arr1, to_number(c1), c1)")
	runStmt(qc, "CREATE INDEX ixCover20 on shellTest(ALL ARRAY item.n FOR item IN items WHEN item.type = \"al\" END) "+
		"WHERE type = \"ll\"")
	runStmt(qc, "CREATE INDEX ixCover21 on shellTest(l , n, v) WHERE type = \"rr\"")
	runStmt(qc, "CREATE INDEX ixCover24 on shellTest(DISTINCT ARRAY v FOR v IN c END, c)")
	// MB-76331
	runStmt(qc, "UPSERT INTO shellTest (KEY, VALUE) VALUES (\"mb76331_1\", {\"c\": [3]}), "+
		"(\"mb76331_2\", {\"c\": [0, 5]})")
	// MB-76687
	runStmt(qc, "CREATE INDEX ixCover25 on shellTest(DISTINCT ARRAY v FOR v WITHIN mb76687 END)")
	runStmt(qc, "CREATE INDEX ixCover26 on shellTest(ALL ARRAY v.x FOR v WITHIN mb76687 END)")
	runStmt(qc, "CREATE INDEX ixCover27 on shellTest(DISTINCT ARRAY v FOR n:v IN mb76687 END)")
	runStmt(qc, "CREATE INDEX ixCover28 on shellTest(DISTINCT ARRAY FLATTEN_KEYS(v.x, v.y) FOR v WITHIN mb76687 END)")
	runStmt(qc, "CREATE INDEX ixCover29 on shellTest(DISTINCT ARRAY FLATTEN_KEYS(v.x, v.y) FOR n:v IN mb76687 END)")
	runStmt(qc, "CREATE INDEX ixCover30 on shellTest(DISTINCT ARRAY (DISTINCT ARRAY FLATTEN_KEYS(w, v.x) "+
		"FOR w WITHIN v.b END) FOR v IN mb76687 END)")
	runStmt(qc, "CREATE INDEX ixCover31 on shellTest(DISTINCT ARRAY v FOR n:v WITHIN mb76687 END)")
	runStmt(qc, "UPSERT INTO shellTest (KEY, VALUE) VALUES (\"mb76687_1\", {\"mb76687\": [1]}), "+
		"(\"mb76687_2\", {\"mb76687\": [[1]]}), (\"mb76687_3\", {\"mb76687\": [{\"x\": 1}]}), "+
		"(\"mb76687_4\", {\"mb76687\": {\"x\": 1}}), (\"mb76687_5\", {\"mb76687\": [2]}), "+
		"(\"mb76687_6\", {\"mb76687\": [[{\"x\": 1}]]}), (\"mb76687_7\", {\"mb76687\": {\"y\": {\"x\": 1}}}), "+
		"(\"mb76687_8\", {\"mb76687\": [{\"b\": [1]}]}), (\"mb76687_9\", {\"mb76687\": [{\"b\": [[1]]}]}), "+
		"(\"mb76687_10\", {\"mb76687\": [{\"b\": {\"z\": 1}}]})")

	runMatch("case_cover_bugs.json", false, true, qc, t)

	runStmt(qc, "DELETE FROM shellTest USE KEYS [\"mb76331_1\", \"mb76331_2\"]")
	runStmt(qc, "DELETE FROM shellTest WHERE META().id LIKE \"mb76687_%\"")
	runStmt(qc, "DROP INDEX shellTest.ixCover25")
	runStmt(qc, "DROP INDEX shellTest.ixCover26")
	runStmt(qc, "DROP INDEX shellTest.ixCover27")
	runStmt(qc, "DROP INDEX shellTest.ixCover28")
	runStmt(qc, "DROP INDEX shellTest.ixCover29")
	runStmt(qc, "DROP INDEX shellTest.ixCover30")
	runStmt(qc, "DROP INDEX shellTest.ixCover31")
	runStmt(qc, "DROP INDEX shellTest.ixCover16")
	runStmt(qc, "DROP INDEX shellTest.ixCover20")
	runStmt(qc, "DROP INDEX shellTest.ixCover21")
	runStmt(qc, "DROP INDEX shellTest.ixCover24")

	runStmt(qc, "CREATE INDEX ixCover17 on shellTest(ALL ARRAY v FOR v IN a2 END)")
	runStmt(qc, "CREATE INDEX ixCover18 on shellTest(ALL ARRAY v FOR v IN self END)")
	runStmt(qc, "CREATE INDEX ixCover19 on shellTest(ALL ARRAY FLATTEN_KEYS(META().id, st) FOR st IN self END)")

	runMatch("case_cover7.json", false, true, qc, t)

	runStmt(qc, "DROP INDEX shellTest.ixCover17")
	runStmt(qc, "DROP INDEX shellTest.ixCover18")
	runStmt(qc, "DROP INDEX shellTest.ixCover19")

	fmt.Println("\n\nInserting values into Bucket \n\n ")
	runMatch("insert.json", false, false, qc, t)

	runStmt(qc, "CREATE INDEX ixCover22 ON customer(id)")
	runStmt(qc, "CREATE PRIMARY INDEX ON customer")
	runStmt(qc, "CREATE INDEX ixCover23 ON shellTest(field1)")

	runMatch("case_cover8.json", false, true, qc, t)

	runStmt(qc, "DROP INDEX customer.ixCover22")
	runStmt(qc, "DROP INDEX shellTest.ixCover23")

	runStmt(qc, "DELETE FROM customer WHERE test_id = \"cover\"")
	runStmt(qc, "DROP PRIMARY INDEX ON customer")
}
