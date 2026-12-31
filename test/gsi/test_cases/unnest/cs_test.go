//  Copyright 2013-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package unnest

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestUnnestFunc(t *testing.T) {
	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" {
		return
	}

	qc := start_cs()

	fmt.Println("\n\nInserting values into Bucket \n\n ")
	runMatch("insert.json", false, false, qc, t)

	runStmt(qc, "CREATE PRIMARY INDEX ON purchase")

	runMatch("case_unnest.json", false, false, qc, t)
	runMatch("case_unnest2.json", false, false, qc, t)

	runStmt(qc, "CREATE INDEX ixa10 ON purchase(ALL ARRAY l.product FOR l IN lineItems END, customerId, purchaseId) "+
		"WHERE test_id = 'unnest'")

	runMatch("case_unnest_filter.json", false, true, qc, t)
	runMatch("case_unnest_filter2.json", false, true, qc, t)

	runStmt(qc, "DROP INDEX purchase.ixa10")

	runStmt(qc, "CREATE INDEX idx2 ON shellTest (DISTINCT ARRAY [op.name, META().id] FOR op IN OBJECT_PAIRS(META().id) END)")
	runStmt(qc, "CREATE INDEX iax1 ON shellTest(DISTINCT ARRAY v.x FOR v IN a1 END)")
	runStmt(qc, "CREATE INDEX iax2 ON shellTest(DISTINCT ARRAY v.y FOR v IN a1 END)")
	runStmt(qc, "CREATE INDEX ix22 ON shellTest((ALL ARRAY (ALL ARRAY [op.name, op.val,x] FOR op IN x END) FOR x IN a1 END))")
	runStmt(qc, "CREATE INDEX idx11 ON shellTest(c1)")
	runStmt(qc, "CREATE INDEX ix11 ON shellTest(type)")
	runStmt(qc, "CREATE INDEX ix12 ON shellTest(DISTINCT arr) WHERE type = \"doc\"")
	runStmt(qc, "CREATE INDEX ix101 ON shellTest(ALL ARRAY u.x FOR u IN arr10 END)")
	runStmt(qc, "CREATE INDEX ix102 ON shellTest(ARRAY_CONCAT(a, b))")
	runStmt(qc, "CREATE INDEX ix111 ON shellTest(ALL f1)")
	runStmt(qc, "CREATE INDEX ix112 ON shellTest(ALL ARRAY (ALL v2.arr) FOR v2 IN f2 END)")
	runStmt(qc, "CREATE INDEX ix113 ON shellTest(ALL ARRAY v.id FOR v IN f3 END)")

	runMatch("case_unnest_scan_bugs.json", false, true, qc, t)
	runMatch("case_unnest_scan_bugs2.json", false, true, qc, t)

	runStmt(qc, "DROP INDEX shellTest.idx2")
	runStmt(qc, "DROP INDEX shellTest.iax1")
	runStmt(qc, "DROP INDEX shellTest.iax2")
	runStmt(qc, "DROP INDEX shellTest.ix22")
	runStmt(qc, "DROP INDEX shellTest.idx11")
	runStmt(qc, "DROP INDEX shellTest.ix11")
	runStmt(qc, "DROP INDEX shellTest.ix12")
	runStmt(qc, "DROP INDEX shellTest.ix101")
	runStmt(qc, "DROP INDEX shellTest.ix102")
	runStmt(qc, "DROP INDEX shellTest.ix111")
	runStmt(qc, "DROP INDEX shellTest.ix112")
	runStmt(qc, "DROP INDEX shellTest.ix113")

	// MB-77087, MB-77088, MB-77089, MB-77090, MB-77091
	runStmt(qc, `INSERT INTO shellTest (KEY, VALUE) `+
		`VALUES ("arrkey_1", {"test_id":"arrkey","name":"Asha","customer":"Asha","marks":{"maths":91,"art":64},"marks2":{"maths":91,"art":64},"boxes":[{"items":[{"name":"pen"},{"name":"cup"}]},{"items":[{"name":"pen"}]}],`+
		`"items1":[{"name":"pen","qty":20},{"name":"cup","qty":1}],`+
		`"items2":[{"name":"pen","qty":20},{"name":"cup","qty":1}],`+
		`"items3":[{"name":"pen","qty":20},{"name":"cup","qty":1}],`+
		`"items4":[{"name":"pen","qty":20},{"name":"cup","qty":1}],"gifts":[{"name":"bag","qty":3}]}), `+
		`VALUES ("arrkey_2", {"test_id":"arrkey","name":"Ravi","customer":"Ravi","marks":{"maths":48,"art":85},"marks2":{"maths":48,"art":85},"boxes":[{"items":[{"name":"cup"}]}],`+
		`"items1":[{"name":"pen","qty":5}],`+
		`"items2":[{"name":"pen","qty":5}],`+
		`"items3":[{"name":"pen","qty":5}],`+
		`"items4":[{"name":"pen","qty":5}],"gifts":[{"name":"cup","qty":12}]}), `+
		`VALUES ("arrkey_3", {"test_id":"arrkey","name":"Meera","customer":"Meera","marks":{"maths":55,"art":60},"marks2":{"maths":55,"art":60},`+
		`"items1":[{"name":"lamp","qty":12},{"name":"pen","qty":30},{"name":"cup","qty":2}],`+
		`"items2":[{"name":"lamp","qty":12},{"name":"pen","qty":30},{"name":"cup","qty":2}],`+
		`"items3":[{"name":"lamp","qty":12},{"name":"pen","qty":30},{"name":"cup","qty":2}],`+
		`"items4":[{"name":"lamp","qty":12},{"name":"pen","qty":30},{"name":"cup","qty":2}],"gifts":[]}), `+
		`VALUES ("arrkey_4", {"test_id":"arrkey","name":"Dev","marks2":[90,70]})`)
	runStmt(qc, "CREATE INDEX ixak1 ON shellTest(DISTINCT marks)")
	runStmt(qc, "CREATE INDEX ixak2 ON shellTest(ALL ARRAY mark FOR subject:mark IN marks2 END, name)")
	runStmt(qc, "CREATE INDEX ixak3 ON shellTest(ALL ARRAY i.qty FOR i IN items1 WHEN i.qty > 10 END, customer, items1)")
	runStmt(qc, "CREATE INDEX ixak4 ON shellTest(ALL ARRAY i.qty FOR i IN items2 WHEN i.name = 'pen' END, customer, items2)")
	runStmt(qc, "CREATE INDEX ixak5 ON shellTest(ALL ARRAY i.name FOR i IN items3 END, customer)")
	runStmt(qc, "CREATE INDEX ixak6 ON shellTest(DISTINCT ARRAY FLATTEN_KEYS(i.name, i.qty) FOR i IN items4 END, customer, gifts)")
	runStmt(qc, "CREATE INDEX ixak7 ON shellTest(ALL ARRAY (ALL ARRAY i.name FOR i IN x.items END) FOR x IN boxes END, customer)")

	runStmt(qc, `INSERT INTO shellTest (KEY, VALUE) `+
		`VALUES ("arrkey_5", {"test_id":"arrkey",`+
		`"ob1":{"items":[{"name":"a","qty":1},{"name":"b","qty":5},{"name":"c","qty":0}],"tags":[1]},`+
		`"ob2":{"items":[{"name":"a","qty":1},{"name":"b","qty":5},{"name":"c","qty":0}],"tags":[1]},`+
		`"ob4":{"items":[{"name":"a","qty":1},{"name":"b","qty":5},{"name":"c","qty":0}],"tags":[1]},`+
		`"ob5":{"items":[{"name":"a","qty":1},{"name":"b","qty":5},{"name":"c","qty":0}],"tags":[1]},`+
		`"ob3":{"items":[1,6]}})`)
	runStmt(qc, "CREATE INDEX ixob1 ON shellTest(ALL ARRAY i.name FOR n:i IN ob1.items END, ob1)")
	runStmt(qc, "CREATE INDEX ixob2 ON shellTest(ALL ARRAY i.name FOR i IN ob2.items WHEN i.qty > 0 END, ob2)")
	runStmt(qc, "CREATE INDEX ixob3 ON shellTest(DISTINCT ARRAY i FOR i IN ob3.items END, ob3)")
	runStmt(qc, "CREATE INDEX ixob4 ON shellTest(ALL ARRAY i.name FOR i WITHIN ob4.items END, ob4)")
	runStmt(qc, "CREATE INDEX ixob5 ON shellTest(ALL ARRAY i.name FOR i IN ob5.items END, ob5)")
	runStmt(qc, `INSERT INTO shellTest (KEY, VALUE) `+
		`VALUES ("old1", {"test_id":"arrkey","pobj":{"a":1},"pobj2":[1],"pobj3":[1,2],"sitems":[{"name":"a","qty":2}]}), `+
		`VALUES ("old2", {"test_id":"arrkey","pc":1,"pa":[1,2],"sx":2}), `+
		`VALUES ("old3", {"test_id":"arrkey","pc":2,"pa":[]})`)
	runStmt(qc, "CREATE INDEX ixold1 ON shellTest(DISTINCT PAIRS({pobj, pobj2}))")
	runStmt(qc, "CREATE INDEX ixold2 ON shellTest(pc) WHERE ANY AND EVERY v IN pa SATISFIES v = 1 END")
	runStmt(qc, "CREATE INDEX ixold3 ON shellTest(DISTINCT ARRAY i.name FOR i IN sitems END)")

	runStmt(qc, `INSERT INTO shellTest (KEY, VALUE) `+
		`VALUES ("old4", {"test_id":"arrkey","zt":1,"zi":[{"name":"a","tags":[2]}],"zf":[{"name":"a","tags":[2],"qty":1}],"zn":[{"tags":[1,"a"]}],"zm":{"b":3},"zu":1,"zl":[1],`+
		`"zg":[{"name":"a","qty":3}],"zh":[{"name":"a","qty":1}]}), `+
		`VALUES ("old5", {"test_id":"arrkey","zt":1,"zi":[{"name":"a","tags":[1]}],"zf":[{"name":"a","tags":[1],"qty":1}],"zn":[{"tags":[1]}],"zm":{"c":3},"zu":1,"zl":[9],"zg":[{"name":"b"},{"name":"a","qty":8}],`+
		`"zw":[{"qty":1,"tags":[{"qty":5}]}]})`)
	runStmt(qc, "CREATE INDEX ixold5 ON shellTest(DISTINCT ARRAY i.name FOR i IN zi END, zt)")
	runStmt(qc, "CREATE INDEX ixold6 ON shellTest(DISTINCT ARRAY FLATTEN_KEYS(i.name, i.qty) FOR i IN zf END, zt)")
	runStmt(qc, "CREATE INDEX ixold7 ON shellTest(DISTINCT ARRAY (DISTINCT ARRAY t FOR t IN x.tags END) FOR x IN zn END)")
	runStmt(qc, "CREATE INDEX ixold8 ON shellTest(DISTINCT ARRAY v FOR n:v IN zm END)")
	runStmt(qc, "CREATE INDEX ixold9 ON shellTest(zu)")
	runStmt(qc, "CREATE INDEX ixold10 ON shellTest(zu, DISTINCT ARRAY FLATTEN_KEYS(i.name, i.qty) FOR i IN zg END)")
	runStmt(qc, "CREATE INDEX ixold11 ON shellTest(DISTINCT ARRAY i.name FOR i IN zh WHEN i.qty = 1 END)")
	runStmt(qc, "CREATE INDEX ixold12 ON shellTest(ALL ARRAY FLATTEN_KEYS(i.name, i.qty) FOR i IN zg END)")
	runStmt(qc, "CREATE INDEX ixold13 ON shellTest(DISTINCT ARRAY i.qty FOR i IN zw WHEN EVERY t IN i.tags SATISFIES t.qty = 1 END END)")
	runStmt(qc, "CREATE PRIMARY INDEX ixold14 ON shellTest")
	runStmt(qc, "CREATE INDEX ixold4 ON shellTest(DISTINCT PAIRS({pobj3}), pobj3)")
	runStmt(qc, `INSERT INTO shellTest (KEY, VALUE) VALUES ("arrkey_6", {"test_id":"arrkey","fr":3,"fk":5,"fcol":"blue",`+
		`"ft":{"items":[{"name":"pen","qty":5},{"name":"cup","qty":1},{"name":"bag","qty":2}]},`+
		`"fi":[{"name":"pen","qty":5}],"fj":[{"name":"pen","qty":5,"color":"red"}],`+
		`"fb":[{"items":[{"name":"pen","qty":5}]}],"fg":[{"name":"x","qty":7,"items":[7,8]}]})`)
	runStmt(qc, "CREATE INDEX ixft1 ON shellTest(DISTINCT ARRAY FLATTEN_KEYS(i.name, i.qty) FOR i IN ft.items END, ft)")
	runStmt(qc, "CREATE INDEX ixft2 ON shellTest(DISTINCT ARRAY FLATTEN_KEYS(i.name, i.qty * fr) FOR i IN fi END, fr, fg)")
	runStmt(qc, "CREATE INDEX ixft3 ON shellTest(DISTINCT ARRAY (DISTINCT ARRAY FLATTEN_KEYS(i.name, i.qty) "+
		"FOR i IN x.items END) FOR x IN fb END, fg)")
	runStmt(qc, "CREATE INDEX ixft4 ON shellTest(DISTINCT ARRAY FLATTEN_KEYS(i.name, i.qty) FOR i IN fj END, fk)")

	runMatch("case_array_key_bugs.json", false, true, qc, t)
	runMatch("case_array_key_bugs.json", true, true, qc, t)

	for i := 1; i <= 7; i++ {
		runStmt(qc, fmt.Sprintf("DROP INDEX shellTest.ixak%d", i))
	}
	for i := 1; i <= 5; i++ {
		runStmt(qc, fmt.Sprintf("DROP INDEX shellTest.ixob%d", i))
	}
	for i := 1; i <= 14; i++ {
		runStmt(qc, fmt.Sprintf("DROP INDEX shellTest.ixold%d", i))
	}
	for i := 1; i <= 4; i++ {
		runStmt(qc, fmt.Sprintf("DROP INDEX shellTest.ixft%d", i))
	}
	runStmt(qc, `DELETE FROM shellTest USE KEYS ["arrkey_1", "arrkey_2", "arrkey_3", "arrkey_4", "arrkey_5", "arrkey_6", "old1", "old2", "old3", "old4", "old5"]`)

	runStmt(qc, "CREATE PRIMARY INDEX ON shellTest")

	rr := runStmt(qc, "delete from purchase where test_id = \"unnest\"")
	if rr.Err != nil {
		t.Errorf("did not expect err %s", rr.Err.Error())
	}
	rr = runStmt(qc, "delete from shellTest where test_id = \"unnest\"")
	if rr.Err != nil {
		t.Errorf("did not expect err %s", rr.Err.Error())
	}

	runStmt(qc, "DROP PRIMARY INDEX ON purchase")
	runStmt(qc, "DROP PRIMARY INDEX ON shellTest")
}
