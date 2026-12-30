//  Copyright 2017-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package ansijoin

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// Basic test on ANSI JOIN
func TestAnsiJoin(t *testing.T) {
	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" {
		return
	}

	qc := start_cs()

	fmt.Print("\n\nInserting values into Buckets for ANSI JOIN\n\n")
	runMatch("insert.json", false, false, qc, t)

	fmt.Println("Creating indexes")
	runStmt(qc, "CREATE INDEX cust_lastName_firstName_customerId on customer(lastName, firstName, customerId)")
	runStmt(qc, "CREATE INDEX cust_customerId_lastName_firstName on customer(customerId, lastName, firstName)")
	runStmt(qc, "CREATE INDEX prod_productId on product(productId)")
	runStmt(qc, "CREATE INDEX purch_customerId_purchaseId on purchase(customerId, purchaseId)")
	runStmt(qc, "CREATE INDEX purch_purchaseId on purchase(purchaseId)")
	runStmt(qc, "CREATE INDEX purch_customerId_metaid on purchase(customerId || \"_\" || test_id)")
	runStmt(qc, "CREATE INDEX ord_customerId_ordersId on orders(customerId, orderId)")
	runStmt(qc, "CREATE INDEX purch_arrProduct_customerId on purchase(DISTINCT ARRAY pd.product FOR pd IN lineItems END, "+
		"customerId)")
	runStmt(qc, "CREATE INDEX prod_reviewList_productId on product(DISTINCT reviewList, productId)")
	runStmt(qc, "CREATE INDEX st_ix11 on shellTest(c11, DISTINCT a11) WHERE type = \"left\"")
	runStmt(qc, "CREATE INDEX st_ix12 on shellTest(c11, a11) WHERE type = \"left\"")
	runStmt(qc, "CREATE INDEX st_ix21 on shellTest(c21, DISTINCT a21) WHERE type = \"right\"")
	runStmt(qc, "CREATE INDEX st_ix22 on shellTest(a22) WHERE type = \"right\"")
	runStmt(qc, "CREATE INDEX st_ix23 on shellTest(c22, c21) WHERE type = \"right\"")
	runStmt(qc, "CREATE INDEX st_ix24 on shellTest(c21, c22) WHERE type = \"right\"")

	fmt.Println("Running ANSI JOIN test cases")

	// test ANSI JOIN on meta().id
	runMatch("case_ansijoin_metaid.json", false, false, qc, t)

	// test simple ANSI JOIN
	// this test case has variations of covering vs non-covering
	// index scans on both sides of the ANSI JOIN
	runMatch("case_ansijoin_simple.json", false, false, qc, t)

	// test named parameters and positional parameters
	runMatch("case_ansijoin_parameters.json", true, false, qc, t)

	// test ANSI JOIN with IN and OR clauses
	runMatch("case_ansijoin_or_in.json", false, false, qc, t)

	// test multiple ANSI JOINs
	runMatch("case_ansijoin_multi.json", false, false, qc, t)

	// test ANSI OUTER JOIN
	runMatch("case_ansijoin_outer.json", false, false, qc, t)

	// test ANSI JOIN with index hints
	runMatch("case_ansijoin_hints.json", false, false, qc, t)

	// test ANSI NEST on meta().id
	runMatch("case_ansinest_metaid.json", false, false, qc, t)

	// test ANSI NEST
	runMatch("case_ansinest_simple.json", false, false, qc, t)

	// test ANSI JOIN on arrays
	runMatch("case_ansijoin_array_simple.json", false, false, qc, t)

	// test ANSI JOIN on arrays -- more
	runMatch("case_ansijoin_array_more.json", false, false, qc, t)

	// test ANSI JOIN with ON-clause filters is pushed to left-hand-side
	runMatch("case_ansijoin_push_onclause.json", false, false, qc, t)

	// test ANSI JOIN with derived IS NOT NULL predicate
	runMatch("case_ansijoin_derive.json", false, false, qc, t)

	// test ANSI JOIN with UNNEST scan
	runMatch("case_ansijoin_unnest.json", false, false, qc, t)

	// test ANSI JOIN on expression term and subquery term
	runMatch("case_ansijoin_exprsubq.json", false, false, qc, t)

	// test ANSI OUTER JOIN to ANSI INNER JOIN transformation
	runMatch("case_ansijoin_oj2ij.json", false, true, qc, t)

	// test ANSI JOIN with USE KEYS
	runMatch("case_ansijoin_usekeys.json", false, true, qc, t)

	runStmt(qc, "CREATE INDEX st_ix25 on shellTest(field1, field2) WHERE META().id LIKE \"OFFER:%\"")
	runStmt(qc, "CREATE INDEX st_ix26 on shellTest(META().id) WHERE META().id LIKE \"PRODUCT:%\"")
	runStmt(qc, "CREATE INDEX st_ix27 on shellTest(peroid.startDateTime, peroid.endDateTime)")

	// test ANSI JOIN bug fixes
	runMatch("case_ansijoin_bugs.json", false, true, qc, t)

	runStmt(qc, "DROP INDEX shellTest.st_ix25")
	runStmt(qc, "DROP INDEX shellTest.st_ix26")
	runStmt(qc, "DROP INDEX shellTest.st_ix27")

	// test COMMA form ANSI join syntax
	runMatch("case_comma_form_ansijoin_simple.json", false, false, qc, t)

	// test LATERAL join syntax
	runMatch("case_ansijoin_lateral.json", false, false, qc, t)

	// run UPDATE STATISTICS statements
	// runStmt(qc, "UPDATE STATISTICS FOR purchase INDEX(purch_customerId_purchaseId)")
	// runStmt(qc, "UPDATE STATISTICS FOR customer INDEX(cust_customerId_lastName_firstName)")
	// runStmt(qc, "UPDATE STATISTICS FOR orders INDEX(ord_customerId_ordersId)")
	// runStmt(qc, "UPDATE STATISTICS FOR shellTest INDEX(st_ix11, st_ix21, st_ix23)")
	// runStmt(qc, "UPDATE STATISTICS FOR shellTest(c12)")
	runMatch("case_ansijoin_updstat.json", false, false, qc, t)

	// run with CBO
	runMatch("case_ansijoin_cbo.json", false, true, qc, t)

	// extra index
	runStmt(qc, "CREATE INDEX st_ix29 on shellTest(META().id)")
	runStmt(qc, "CREATE INDEX st_ix30 on shellTest(c10,c11,c12,c13,c14,c15,c16) WHERE c16 != c15 AND c14 != \"XX\"")
	runStmt(qc, "CREATE INDEX st_ix31 on shellTest(c20,c21,c22,c23,c24,c25,c26) WHERE c26 != c25 AND c24 != \"XX\"")
	runStmt(qc, "UPDATE STATISTICS FOR shellTest(c10,c13,c14,c15,c16,c20,c23,c24,c25,c26)")
	runStmt(qc, "CREATE INDEX re_ix01 on review(parentKey, cityKey)")
	runStmt(qc, "UPDATE STATISTICS FOR review(parentKey, cityKey)")

	// run with CBO
	runMatch("case_ansijoin_cbo2.json", false, true, qc, t)

	// drop extra index
	runStmt(qc, "DROP INDEX shellTest.st_ix29")
	runStmt(qc, "DROP INDEX shellTest.st_ix30")
	runStmt(qc, "DROP INDEX shellTest.st_ix31")
	runStmt(qc, "DROP INDEX review.re_ix01")

	// test cover transformation/retention of join filters and UNNEST filters
	// (documents inserted here are removed by the DELETE statements at the end)
	runMatch("insert2.json", false, false, qc, t)
	runStmt(qc, "CREATE INDEX st_cf_ix1 on shellTest(checkin, room_type, hotel_id, booking_id, room_count) "+
		"WHERE type = \"cfbooking\"")
	runStmt(qc, "UPDATE STATISTICS FOR shellTest(type, hotel_id, name, room_type, checkin)")

	runMatch("case_ansijoin_cover_filter.json", false, true, qc, t)

	runStmt(qc, "DROP INDEX shellTest.st_cf_ix1")

	// subquery in FROM clause where the optimizer provides the order (with join enumeration)
	runStmt(qc, "CREATE INDEX ord_so_ix1 ON orders(soa, sox) WHERE test_id = \"subq_order\"")
	runStmt(qc, "CREATE INDEX ord_so_ix2 ON orders(sor, soy) WHERE test_id = \"subq_order\"")
	runStmt(qc, "INSERT INTO orders (KEY k, VALUE v) SELECT \"subq_order_l\" || TO_STR(i) AS k, "+
		"{\"test_id\": \"subq_order\", \"soa\": i, \"sox\": (i * 7) % 1000} AS v FROM ARRAY_RANGE(1, 1000) AS i")
	runStmt(qc, "INSERT INTO orders (KEY k, VALUE v) SELECT \"subq_order_r\" || TO_STR(i) AS k, "+
		"{\"test_id\": \"subq_order\", \"sor\": i, \"soy\": (i * 37) % 1009} AS v FROM ARRAY_RANGE(1, 1000) AS i")
	runStmt(qc, "UPDATE STATISTICS FOR orders(test_id, soa, sox, sor, soy)")

	runMatch("case_ansijoin_subq_order_cbo.json", false, true, qc, t)

	runStmt(qc, "DELETE FROM orders WHERE test_id = \"subq_order\"")
	runStmt(qc, "DROP INDEX orders.ord_so_ix1")
	runStmt(qc, "DROP INDEX orders.ord_so_ix2")

	// MB-76857: an index on a field of the subservient side of an outer join (not on the join
	// key) that is only filtered in the ON-clause of a later inner join, with join enumeration
	runStmt(qc, "CREATE INDEX ord_np_ix1 ON orders(budget) WHERE test_id = \"nonpush\"")
	runStmt(qc, "CREATE INDEX ord_np_ix2 ON orders(type) WHERE test_id = \"nonpush\"")
	runStmt(qc, "INSERT INTO orders (KEY, VALUE) "+
		"VALUES (\"nonpush_e1\", {\"test_id\": \"nonpush\", \"type\": \"emp\", \"dept\": 1, \"loc\": 1}), "+
		"VALUES (\"nonpush_e3\", {\"test_id\": \"nonpush\", \"type\": \"emp\", \"dept\": 3, \"loc\": 1}), "+
		"VALUES (\"nonpush_d1\", {\"test_id\": \"nonpush\", \"type\": \"dept\", \"no\": 1, \"budget\": 2}), "+
		"VALUES (\"nonpush_d3\", {\"test_id\": \"nonpush\", \"type\": \"dept\", \"no\": 3, \"budget\": null}), "+
		"VALUES (\"nonpush_l1\", {\"test_id\": \"nonpush\", \"type\": \"loc\", \"id\": 1})")
	runStmt(qc, "UPDATE STATISTICS FOR orders(test_id, type, dept, loc, `no`, budget, id)")

	runMatch("case_ansijoin_nonpush_cbo.json", false, true, qc, t)

	runStmt(qc, "DELETE FROM orders WHERE test_id = \"nonpush\"")
	runStmt(qc, "DROP INDEX orders.ord_np_ix1")
	runStmt(qc, "DROP INDEX orders.ord_np_ix2")

	// MB-76798: IS NOT NULL derived for an index key from an OR join filter, for a keyspace scanned on
	// its own: first, or with join enumeration (the index on k is not partial, only the documents of
	// this test have k)
	runStmt(qc, "CREATE INDEX ord_dn_ix1 ON orders(k)")
	runStmt(qc, "CREATE INDEX ord_dn_ix2 ON orders(type) WHERE test_id = \"derive_nn\"")
	// to scan the first keyspace when IS NOT NULL is not derived
	runStmt(qc, "CREATE PRIMARY INDEX ord_dn_pix ON orders")
	runStmt(qc, "INSERT INTO orders (KEY, VALUE) "+
		"VALUES (\"dn_l1\", {\"test_id\": \"derive_nn\", \"type\": \"l\", \"k\": 1, \"b\": 3}), "+
		"VALUES (\"dn_r1\", {\"test_id\": \"derive_nn\", \"type\": \"r\", \"k\": 1}), "+
		"VALUES (\"dn_r2\", {\"test_id\": \"derive_nn\", \"type\": \"r\", \"k\": 2}), "+
		"VALUES (\"dn_rn\", {\"test_id\": \"derive_nn\", \"type\": \"r\", \"k\": null}), "+
		"VALUES (\"dn_rm\", {\"test_id\": \"derive_nn\", \"type\": \"r\"})")
	runStmt(qc, "UPDATE STATISTICS FOR orders(test_id, type, k, b)")

	runMatch("case_ansijoin_derive_nn.json", false, true, qc, t)

	runStmt(qc, "DELETE FROM orders WHERE test_id = \"derive_nn\"")
	runStmt(qc, "DROP INDEX orders.ord_dn_ix1")
	runStmt(qc, "DROP INDEX orders.ord_dn_ix2")
	runStmt(qc, "DROP INDEX orders.ord_dn_pix")

	// MB-76912: x NOT IN [] in the ON-clause, which join enumeration builds from the filters of the
	// keyspaces (the right-hand side has no other filter, its documents are selected after the join);
	// and, without CBO, in the WHERE clause with index scans
	runStmt(qc, "CREATE PRIMARY INDEX ord_ne_pix ON orders")
	runStmt(qc, "CREATE INDEX ord_ne_ix1 ON orders(b, k) WHERE test_id = \"notin_empty_s\"")
	runStmt(qc, "CREATE INDEX ord_ne_ix2 ON orders(DISTINCT ARRAY v.x FOR v IN a END) WHERE test_id = \"notin_empty_s\"")
	runStmt(qc, "CREATE INDEX ord_ne_ix3 ON orders(b) WHERE test_id = \"notin_empty_s\" AND k NOT IN []")
	runStmt(qc, "INSERT INTO orders (KEY, VALUE) "+
		"VALUES (\"ne_l3\", {\"test_id\": \"notin_empty\", \"type\": \"l\", \"b\": 3}), "+
		"VALUES (\"ne_l4\", {\"test_id\": \"notin_empty\", \"type\": \"l\", \"b\": 4}), "+
		"VALUES (\"ne_r1\", {\"test_id\": \"notin_empty\", \"type\": \"r\", \"k\": 1}), "+
		"VALUES (\"ne_rn\", {\"test_id\": \"notin_empty\", \"type\": \"r\", \"k\": null}), "+
		"VALUES (\"ne_rm\", {\"test_id\": \"notin_empty\", \"type\": \"r\"})")
	runStmt(qc, "INSERT INTO orders (KEY, VALUE) "+
		"VALUES (\"ne_s1\", {\"test_id\": \"notin_empty_s\", \"b\": 3, \"k\": 1}), "+
		"VALUES (\"ne_sn\", {\"test_id\": \"notin_empty_s\", \"b\": 3, \"k\": null}), "+
		"VALUES (\"ne_sm\", {\"test_id\": \"notin_empty_s\", \"b\": 3}), "+
		"VALUES (\"ne_s4\", {\"test_id\": \"notin_empty_s\", \"b\": 4}), "+
		"VALUES (\"ne_a1\", {\"test_id\": \"notin_empty_s\", \"a\": [{\"x\": 1, \"y\": 1}]}), "+
		"VALUES (\"ne_an\", {\"test_id\": \"notin_empty_s\", \"a\": [{\"x\": 1, \"y\": null}]}), "+
		"VALUES (\"ne_am\", {\"test_id\": \"notin_empty_s\", \"a\": [{\"x\": 1}]}), "+
		"VALUES (\"ne_a2\", {\"test_id\": \"notin_empty_s\", \"a\": [{\"x\": 2}]})")
	runStmt(qc, "UPDATE STATISTICS FOR orders(test_id, k, b)")

	runMatch("case_ansijoin_notin_empty.json", false, true, qc, t)

	runStmt(qc, "DELETE FROM orders WHERE test_id IN [\"notin_empty\", \"notin_empty_s\"]")
	runStmt(qc, "DROP INDEX orders.ord_ne_pix")
	runStmt(qc, "DROP INDEX orders.ord_ne_ix1")
	runStmt(qc, "DROP INDEX orders.ord_ne_ix2")
	runStmt(qc, "DROP INDEX orders.ord_ne_ix3")

	// MB-76826: an ON-clause $confirm OR a join condition, with the value of $confirm sent with
	// the query: the filter left after the parameter is put in is still part of the ON-clause
	runStmt(qc, "CREATE PRIMARY INDEX ord_op_pix ON orders")
	runStmt(qc, "CREATE INDEX ord_op_ix1 ON orders(dept) WHERE test_id = \"onclause_param\"")
	runStmt(qc, "CREATE INDEX ord_op_ix2 ON orders(`no`) WHERE test_id = \"onclause_param\"")
	runStmt(qc, "INSERT INTO orders (KEY, VALUE) "+
		"VALUES (\"op_e1\", {\"test_id\": \"onclause_param\", \"dept\": 1}), "+
		"VALUES (\"op_e2\", {\"test_id\": \"onclause_param\", \"dept\": 2}), "+
		"VALUES (\"op_d1\", {\"test_id\": \"onclause_param\", \"no\": 1})")

	runMatch("case_ansijoin_onclause_param.json", false, true, qc, t)

	runStmt(qc, "DELETE FROM orders WHERE test_id = \"onclause_param\"")
	runStmt(qc, "DROP INDEX orders.ord_op_pix")
	runStmt(qc, "DROP INDEX orders.ord_op_ix1")
	runStmt(qc, "DROP INDEX orders.ord_op_ix2")

	// DELETE optimizer statistics
	runStmt(qc, "UPDATE STATISTICS FOR purchase DELETE ALL")
	runStmt(qc, "UPDATE STATISTICS FOR customer DELETE ALL")
	runStmt(qc, "UPDATE STATISTICS FOR orders DELETE ALL")
	runStmt(qc, "UPDATE STATISTICS FOR shellTest DELETE ALL")
	runStmt(qc, "UPDATE STATISTICS FOR review DELETE ALL")

	fmt.Println("Dropping indexes")
	runStmt(qc, "DROP INDEX customer.cust_lastName_firstName_customerId")
	runStmt(qc, "DROP INDEX customer.cust_customerId_lastName_firstName")
	runStmt(qc, "DROP INDEX product.prod_productId")
	runStmt(qc, "DROP INDEX purchase.purch_customerId_purchaseId")
	runStmt(qc, "DROP INDEX purchase.purch_purchaseId")
	runStmt(qc, "DROP INDEX purchase.purch_customerId_metaid")
	runStmt(qc, "DROP INDEX orders.ord_customerId_ordersId")
	runStmt(qc, "DROP INDEX purchase.purch_arrProduct_customerId")
	runStmt(qc, "DROP INDEX product.prod_reviewList_productId")
	runStmt(qc, "DROP INDEX shellTest.st_ix11")
	runStmt(qc, "DROP INDEX shellTest.st_ix12")
	runStmt(qc, "DROP INDEX shellTest.st_ix21")
	runStmt(qc, "DROP INDEX shellTest.st_ix22")
	runStmt(qc, "DROP INDEX shellTest.st_ix23")
	runStmt(qc, "DROP INDEX shellTest.st_ix24")

	// create primary indexes
	runStmt(qc, "CREATE PRIMARY INDEX ON customer")
	runStmt(qc, "CREATE PRIMARY INDEX ON product")
	runStmt(qc, "CREATE PRIMARY INDEX ON purchase")
	runStmt(qc, "CREATE PRIMARY INDEX ON orders")
	runStmt(qc, "CREATE PRIMARY INDEX ON shellTest")

	// with CBO, on keyspaces with only their primary index
	runStmt(qc, "UPDATE STATISTICS FOR customer(lastName, customerId)")
	runStmt(qc, "UPDATE STATISTICS FOR purchase(customerId, test_id)")
	runMatch("case_ansijoin_primary_cbo.json", false, false, qc, t)
	runStmt(qc, "UPDATE STATISTICS FOR purchase DELETE ALL")
	runStmt(qc, "UPDATE STATISTICS FOR customer DELETE ALL")

	// delete all rows from keyspaces used
	runStmt(qc, "DELETE FROM customer")
	runStmt(qc, "DELETE FROM product")
	runStmt(qc, "DELETE FROM purchase")
	runStmt(qc, "DELETE FROM orders")
	runStmt(qc, "DELETE FROM shellTest")

	// drop primary indexes
	runStmt(qc, "DROP PRIMARY INDEX ON customer")
	runStmt(qc, "DROP PRIMARY INDEX ON product")
	runStmt(qc, "DROP PRIMARY INDEX ON purchase")
	runStmt(qc, "DROP PRIMARY INDEX ON orders")
	runStmt(qc, "DROP PRIMARY INDEX ON shellTest")
}
