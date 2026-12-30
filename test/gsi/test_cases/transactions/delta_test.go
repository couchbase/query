//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package ttl

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/test/gsi"
)

// Statements must see the documents that their own transaction has changed

const _PARENT = "orders._default.durability"
const _CHILD = "orders._default.transactions"

type txTest struct {
	*testing.T
	qc     *gsi.MockServer
	params map[string]interface{}
}

func newTxTest(t *testing.T, qc *gsi.MockServer) *txTest {
	return &txTest{t, qc, map[string]interface{}{"txgroup": float64(1), "durability_level": "none", "txtimeout": "2m"}}
}

func (this *txTest) run(cbo bool, q string) *gsi.RunResult {
	params := map[string]interface{}{"use_cbo": cbo}
	for k, v := range this.params {
		params[k] = v
	}
	return gsi.Run(this.qc, params, q, gsi.Namespace_CBS, nil, nil, nil)
}

func (this *txTest) must(q string) *gsi.RunResult {
	this.Helper()
	rr := this.run(false, q)
	if rr.Err != nil {
		this.Fatalf("%s: %v", q, rr.Err)
	}
	return rr
}

// results in any order
func (this *txTest) check(q string, expected ...string) {
	this.Helper()
	for _, cbo := range []bool{false, true} {
		rr := this.run(cbo, q)
		if rr.Err != nil {
			this.Errorf("%s (use_cbo %v): %v", q, cbo, rr.Err)
			continue
		}
		res := make([]string, len(rr.Results))
		for i, r := range rr.Results {
			b, _ := json.Marshal(r)
			res[i] = string(b)
		}
		sort.Strings(res)
		if strings.Join(res, " ") != strings.Join(expected, " ") {
			this.Errorf("%s (use_cbo %v): results %v, expected %v", q, cbo, res, expected)
		}
	}
}

func (this *txTest) reset() {
	this.Helper()
	this.must("DELETE FROM " + _PARENT)
	this.must("DELETE FROM " + _CHILD)
	this.must("INSERT INTO " + _PARENT + " VALUES ('p1', {'n': 1}), ('p2', {'n': 2}), ('p3', {'n': 3})")
	this.must("INSERT INTO " + _CHILD + " VALUES ('c1', {'pid': 'p1', 'qty': 5, 's': 'x'}), ('c2', {'pid': 'p2', 'qty': 7, 's': 'x'})")
}

func TestDeltaKeyspaces(t *testing.T) {
	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" {
		return
	}

	qc := start_cs()
	time.Sleep(5 * time.Second)
	tx := newTxTest(t, qc)

	clean := func() {
		// only what this test creates
		runStmt(qc, "DELETE FROM "+_PARENT+" USE KEYS ['p1', 'p2', 'p3', 'p4', 'p5', 'p6']")
		runStmt(qc, "DELETE FROM "+_CHILD+" USE KEYS ['c1', 'c2', 'c3']")
		runStmt(qc, "DROP INDEX tx_primary IF EXISTS ON "+_PARENT)
		runStmt(qc, "DROP INDEX tx_primary IF EXISTS ON "+_CHILD)
		runStmt(qc, "DROP INDEX tx_child_pid IF EXISTS ON "+_CHILD)
		runStmt(qc, "DROP INDEX tx_child_s IF EXISTS ON "+_CHILD)
	}
	clean() // of a run that was stopped
	defer clean()

	tx.must("CREATE PRIMARY INDEX tx_primary ON " + _PARENT)
	tx.must("CREATE PRIMARY INDEX tx_primary ON " + _CHILD)
	tx.must("CREATE INDEX tx_child_pid ON " + _CHILD + "(pid)")
	tx.must("CREATE INDEX tx_child_s ON " + _CHILD + "(s, pid)")
	for _, ks := range []string{_PARENT, _CHILD} {
		if rr := tx.must("SELECT RAW META(d).id FROM " + ks + " AS d LIMIT 1"); len(rr.Results) > 0 {
			t.Fatalf("%s isn't empty: left by another test?", ks)
		}
	}

	for _, test := range []struct {
		name string
		f    func(*txTest)
	}{
		{"IndexJoin", txIndexJoin},
		{"OuterChanged", txOuterChanged},
		{"LeftJoinOrder", txLeftJoinOrder},
		{"PreparedSubquery", txPreparedSubquery},
		{"CountSubquery", txCountSubquery},
		{"InsertDelete", txInsertDelete},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx := newTxTest(t, qc)
			tx.reset()
			defer gsi.Run(qc, tx.params, "ROLLBACK", gsi.Namespace_CBS, nil, nil, nil)
			test.f(tx)
		})
	}
}

// MB-76799
func txIndexJoin(tx *txTest) {
	const join = " AS p JOIN " + _CHILD + " AS c ON KEY c.pid FOR p"
	covered := "SELECT RAW [META(p).id, META(c).id, c.pid] FROM " + _PARENT + join
	fetched := "SELECT RAW [META(p).id, META(c).id, c.qty] FROM " + _PARENT + join
	left := "SELECT RAW [META(p).id, c.qty] FROM " + _PARENT + " AS p LEFT JOIN " + _CHILD + " AS c ON KEY c.pid FOR p"
	nest := "SELECT RAW [META(p).id, ARRAY_SORT(ARRAY v.qty FOR v IN c END)] FROM " + _PARENT +
		" AS p LEFT NEST " + _CHILD + " AS c ON KEY c.pid FOR p"

	tx.must("PREPARE tx_covered FROM " + covered)
	tx.must("PREPARE tx_nest FROM " + nest)
	tx.must("BEGIN WORK")
	tx.check(covered, `["p1","c1","p1"]`, `["p2","c2","p2"]`)
	tx.must("INSERT INTO " + _CHILD + " VALUES ('c3', {'pid': 'p1', 'qty': 9})")
	tx.must("UPDATE " + _CHILD + " USE KEYS 'c2' SET pid = 'p1'")
	for _, q := range []string{covered, "EXECUTE tx_covered"} {
		tx.check(q, `["p1","c1","p1"]`, `["p1","c2","p1"]`, `["p1","c3","p1"]`)
	}
	tx.check(fetched, `["p1","c1",5]`, `["p1","c2",7]`, `["p1","c3",9]`)
	tx.check(left, `["p1",5]`, `["p1",7]`, `["p1",9]`, `["p2",null]`, `["p3",null]`)
	for _, q := range []string{nest, "EXECUTE tx_nest"} {
		tx.check(q, `["p1",[5,7,9]]`, `["p2",null]`, `["p3",null]`)
	}
	tx.must("DELETE FROM " + _CHILD + " USE KEYS 'c1'")
	tx.check(covered, `["p1","c2","p1"]`, `["p1","c3","p1"]`)
	tx.check(nest, `["p1",[7,9]]`, `["p2",null]`, `["p3",null]`)
	tx.must("ROLLBACK")
	tx.check("EXECUTE tx_covered", `["p1","c1","p1"]`, `["p2","c2","p2"]`)
}

// MB-76799: only the document key of the changed keyspace is used: the primary index covers it
func txOuterChanged(tx *txTest) {
	const key = " ON KEY c.pid FOR p"
	stmts := []struct {
		name, text string
		expected   []string
	}{
		{"tx_o_join", "SELECT RAW [META(p).id, c.qty] FROM " + _PARENT + " AS p JOIN " + _CHILD + " AS c" + key,
			[]string{`["p1",5]`, `["p4",9]`}},
		{"tx_o_left", "SELECT RAW [META(p).id, c.qty] FROM " + _PARENT + " AS p LEFT JOIN " + _CHILD + " AS c" + key,
			[]string{`["p1",5]`, `["p3",null]`, `["p4",9]`, `["p5",null]`}},
		{"tx_o_nest", "SELECT RAW [META(p).id, ARRAY v.qty FOR v IN c END] FROM " + _PARENT + " AS p NEST " + _CHILD + " AS c" + key,
			[]string{`["p1",[5]]`, `["p4",[9]]`}},
		{"tx_o_key", "SELECT RAW [META(p).id, c.qty] FROM " + _PARENT + " AS p JOIN " + _CHILD + " AS c" + key +
			" WHERE META(p).id = 'p4'", []string{`["p4",9]`}},
		// the filter is only evaluated by the index scan
		{"tx_o_ansi", "SELECT RAW [META(p).id, META(c).id] FROM " + _PARENT + " AS p JOIN " + _CHILD +
			" AS c ON c.s = 'x' WHERE META(p).id = 'p1'", []string{`["p1","c1"]`, `["p1","c2"]`, `["p1","c3"]`}},
		{"tx_o_like", "SELECT RAW [META(p).id, META(c).id] FROM " + _PARENT + " AS p LEFT JOIN " + _CHILD +
			" AS c ON c.s = 'x' AND c.qty = 9 WHERE META(p).id LIKE '%4'", []string{`["p4","c3"]`}},
		{"tx_o_in", "SELECT RAW [META(p).id, META(c).id] FROM " + _PARENT + " AS p JOIN " + _CHILD +
			" AS c ON c.s = 'x' AND c.qty = 5 WHERE META(p).id IN ['p2', 'p3', 'p5']", []string{`["p3","c1"]`, `["p5","c1"]`}},
		// the filter needs the document
		{"tx_o_fetch", "SELECT RAW [META(p).id, META(c).id] FROM " + _PARENT + " AS p JOIN " + _CHILD +
			" AS c ON c.s = 'x' AND c.qty = 5 WHERE p.n >= 4 AND META(p).id > 'p'", []string{`["p1","c1"]`, `["p4","c1"]`, `["p5","c1"]`}},
		// the memory of the changed documents is tracked
		{"tx_o_only", "SELECT RAW META(p).id FROM " + _PARENT + " AS p", []string{`"p1"`, `"p3"`, `"p4"`, `"p5"`}},
		{"tx_o_distinct", "SELECT DISTINCT RAW SUBSTR(META(p).id, 0, 1) FROM " + _PARENT + " AS p", []string{`"p"`}},
		{"tx_o_group", "SELECT RAW [SUBSTR(META(p).id, 0, 1), COUNT(1)] FROM " + _PARENT + " AS p GROUP BY SUBSTR(META(p).id, 0, 1)",
			[]string{`["p",4]`}},
		{"tx_o_order", "SELECT RAW META(p).id FROM " + _PARENT + " AS p ORDER BY META(p).id DESC LIMIT 2", []string{`"p4"`, `"p5"`}},
		{"tx_o_union", "SELECT RAW META(p).id FROM " + _PARENT + " AS p WHERE META(p).id < 'p2' OR META(p).id LIKE '%5'",
			[]string{`"p1"`, `"p5"`}},
		{"tx_o_setop", "SELECT RAW META(p).id FROM " + _PARENT + " AS p EXCEPT SELECT RAW c.pid FROM " + _CHILD + " AS c",
			[]string{`"p3"`, `"p5"`}},
		// the changed documents are also in the bit filter of the hash join
		{"tx_o_hash", "SELECT /*+ USE_HASH(p/BUILD) JOIN_FILTER(c) */ RAW [META(p).id, c.qty] FROM " + _CHILD + " AS c JOIN " +
			_PARENT + " AS p ON c.pid = META(p).id WHERE c.s = 'x'", []string{`["p1",5]`, `["p4",9]`}},
	}
	tx.must("INSERT INTO " + _CHILD + " VALUES ('c3', {'pid': 'p4', 'qty': 9, 's': 'x'})")
	for _, s := range stmts {
		tx.must("PREPARE " + s.name + " FROM " + s.text)
	}
	tx.must("BEGIN WORK")
	tx.must("UPDATE " + _PARENT + " USE KEYS 'p1' SET n = 10")
	tx.must("DELETE FROM " + _PARENT + " USE KEYS 'p2'")
	tx.must("INSERT INTO " + _PARENT + " VALUES ('p4', {'n': 4}), ('p5', {'n': 5})")
	for _, s := range stmts {
		tx.check(s.text, s.expected...)
		tx.check("EXECUTE "+s.name, s.expected...)
	}
	b, _ := json.Marshal(tx.must("EXPLAIN " + stmts[len(stmts)-1].text).Results)
	if !strings.Contains(string(b), "build_bit_filters") || !strings.Contains(string(b), "probe_bit_filters") {
		tx.Errorf("no bit filters in the plan of the hash join: %s", b)
	}
	tx.must("ROLLBACK")
	tx.check(stmts[0].text, `["p1",5]`, `["p2",7]`)
}

// MB-76800: with the optimizer
func txLeftJoinOrder(tx *txTest) {
	const from = " FROM " + _PARENT + " AS p LEFT JOIN " + _CHILD + " AS c ON c.pid = META(p).id"
	byParent := "SELECT RAW [META(p).id, META(c).id]" + from + " ORDER BY META(p).id"
	byChild := "SELECT RAW [META(p).id, META(c).id]" + from + " WHERE c.pid IS NOT MISSING ORDER BY c.pid"

	// the optimizer only considers the order of a join if it has statistics
	tx.must("UPDATE STATISTICS FOR " + _PARENT + "(META().id, n)")
	defer runStmt(tx.qc, "UPDATE STATISTICS FOR "+_PARENT+" DELETE ALL")
	tx.must("UPDATE STATISTICS FOR " + _CHILD + "(pid, META().id)")
	defer runStmt(tx.qc, "UPDATE STATISTICS FOR "+_CHILD+" DELETE ALL")

	tx.params["use_cbo"] = true
	tx.must("PREPARE tx_left FROM " + byParent)
	delete(tx.params, "use_cbo")
	tx.must("BEGIN WORK")
	tx.must("UPDATE " + _PARENT + " USE KEYS 'p1' SET n = 10")
	for _, q := range []string{byParent, byChild, "EXECUTE tx_left"} {
		if q == byChild {
			tx.must("UPDATE " + _CHILD + " USE KEYS 'c1' SET qty = 6")
			tx.check(q, `["p1","c1"]`, `["p2","c2"]`)
		} else {
			tx.check(q, `["p1","c1"]`, `["p2","c2"]`, `["p3",null]`)
		}
	}
}

// MB-76801: the plans of subqueries of prepared statements
func txPreparedSubquery(tx *txTest) {
	const sub = "(SELECT RAW c.pid FROM " + _CHILD + " AS c WHERE c.s = 'x')"
	stmts := []struct {
		name, text, before, after string
	}{
		{"tx_sel", "SELECT RAW ARRAY_SORT" + strings.Replace(sub, "(", "((", 1) + ")", `["p1","p2"]`, `["p1","p2","p3"]`},
		{"tx_max", "SELECT RAW (SELECT RAW MAX(c.pid) FROM " + _CHILD + " AS c WHERE c.s = 'x')", `["p2"]`, `["p3"]`},
		{"tx_nested", "SELECT RAW (SELECT RAW (SELECT RAW MAX(c.pid) FROM " + _CHILD + " AS c WHERE c.s = 'x')[0])",
			`["p2"]`, `["p3"]`},
		{"tx_from", "SELECT RAW (SELECT RAW MAX(d.pid) FROM (SELECT c.pid FROM " + _CHILD + " AS c WHERE c.s = 'x') AS d)",
			`["p2"]`, `["p3"]`},
		{"tx_with", "WITH w AS (SELECT RAW MAX(c.pid) FROM " + _CHILD + " AS c WHERE c.s = 'x') SELECT RAW w", `["p2"]`, `["p3"]`},
		{"tx_corr", "SELECT RAW ARRAY_AGG((SELECT RAW c.pid FROM " + _CHILD +
			" AS c WHERE c.s = 'x' AND c.pid = META(p).id)) FROM " + _PARENT + " AS p WHERE META(p).id = 'p3'",
			`[[]]`, `[["p3"]]`},
	}
	for _, s := range stmts {
		tx.must("PREPARE " + s.name + " FROM " + s.text)
	}
	tx.must("PREPARE tx_purge FROM DELETE FROM " + _PARENT + " AS p WHERE META(p).id NOT IN " + sub + " RETURNING RAW META(p).id")

	// before: cached subquery plans, or none
	for _, executed := range []bool{false, true} {
		if executed {
			for _, s := range stmts {
				tx.check("EXECUTE "+s.name, s.before)
			}
		}
		tx.must("BEGIN WORK")
		for _, s := range stmts {
			tx.check("EXECUTE "+s.name, s.before)
		}
		tx.must("UPDATE " + _CHILD + " USE KEYS 'c1' SET qty = 0")
		tx.must("INSERT INTO " + _CHILD + " VALUES ('c3', {'pid': 'p3', 'qty': 9, 's': 'x'})")
		for i := 0; i < 2; i++ {
			for _, s := range stmts {
				tx.check("EXECUTE "+s.name, s.after)
			}
		}
		tx.must("UPDATE " + _CHILD + " USE KEYS 'c2' SET s = 'y'")
		rr := tx.must("EXECUTE tx_purge")
		if len(rr.Results) != 1 || rr.Results[0] != "p2" {
			tx.Errorf("EXECUTE tx_purge: results %v, expected [p2]", rr.Results)
		}
		tx.must("ROLLBACK")
	}
	for _, s := range stmts {
		tx.check("EXECUTE "+s.name, s.before)
	}

	// only executed in transactions that have changed the keyspace: the index of the transaction plan is dropped
	tx.must("PREPARE tx_drop FROM " + stmts[1].text)
	for i := 0; i < 2; i++ {
		tx.must("BEGIN WORK")
		tx.must("INSERT INTO " + _CHILD + " VALUES ('c3', {'pid': 'p3', 'qty': 9, 's': 'x'})")
		tx.check("EXECUTE tx_drop", stmts[1].after)
		tx.must("ROLLBACK")
		if i == 0 {
			tx.must("DROP INDEX tx_child_s ON " + _CHILD)
		}
	}
	tx.must("CREATE INDEX tx_child_s ON " + _CHILD + "(s, pid)")
}

// MB-76802: plans that count without reading the index
func txCountSubquery(tx *txTest) {
	const count = "(SELECT RAW COUNT(*) FROM " + _CHILD + ")[0]"
	tx.must("CREATE OR REPLACE FUNCTION tx_count() {" + count + "}")
	defer runStmt(tx.qc, "DROP FUNCTION tx_count")
	tx.must("PREPARE tx_cnt FROM SELECT RAW " + count)
	tx.must("PREPARE tx_cnt_top FROM SELECT RAW COUNT(*) FROM " + _CHILD)

	stmts := []string{"SELECT RAW tx_count()", "EXECUTE tx_cnt", "EXECUTE tx_cnt_top"}
	for _, q := range stmts {
		tx.check(q, "2")
	}
	tx.must("BEGIN WORK")
	tx.must("INSERT INTO " + _CHILD + " VALUES ('c3', {'pid': 'p3', 'qty': 9})")
	for _, q := range stmts {
		tx.check(q, "3")
	}
	tx.must("ROLLBACK")
	for _, q := range stmts {
		tx.check(q, "2")
	}

	// the index is only in the plan for the transaction
	tx.must("DROP INDEX tx_primary ON " + _CHILD)
	tx.must("BEGIN WORK")
	tx.must("INSERT INTO " + _CHILD + " VALUES ('c3', {'pid': 'p3', 'qty': 9})")
	for _, q := range stmts {
		tx.check(q, "3")
	}
	tx.must("ROLLBACK")
	tx.must("CREATE PRIMARY INDEX tx_primary ON " + _CHILD)
}

// MB-76810: an INSERT of a key that exists fails in COMMIT, also when the document is deleted later in the transaction
func txInsertDelete(tx *txTest) {
	all := "SELECT RAW [META(p).id, p.n] FROM " + _PARENT + " AS p"
	insert := func(key, n string) {
		tx.must("INSERT INTO " + _PARENT + " VALUES ('" + key + "', {'n': " + n + "})")
	}
	del := func(key string) {
		rr := tx.must("DELETE FROM " + _PARENT + " USE KEYS '" + key + "' RETURNING META().id")
		if len(rr.Results) != 1 {
			tx.Errorf("DELETE of %s: %v", key, rr.Results)
		}
	}
	commit := func(ok bool) {
		tx.Helper()
		rr := tx.run(false, "COMMIT")
		if ok && rr.Err != nil {
			tx.Errorf("COMMIT: %v", rr.Err)
		} else if !ok && (rr.Err == nil || rr.Err.Code() != errors.E_COMMIT_TRANSACTION ||
			!strings.Contains(rr.Err.Error(), "Duplicate Key")) {
			tx.Errorf("COMMIT: %v, expected a duplicate key error", rr.Err)
		}
	}
	for _, savepoint := range []bool{false, true} {
		begin := func() {
			tx.must("BEGIN WORK")
			if savepoint {
				tx.must("SAVEPOINT s0")
			}
		}

		// the key exists
		begin()
		insert("p1", "100")
		del("p1")
		tx.check(all, `["p2",2]`, `["p3",3]`)
		commit(false)
		tx.check(all, `["p1",1]`, `["p2",2]`, `["p3",3]`)

		begin()
		insert("p1", "100")
		del("p1")
		insert("p1", "101")
		commit(false)
		tx.check(all, `["p1",1]`, `["p2",2]`, `["p3",3]`)

		// the key doesn't exist
		begin()
		insert("p4", "4")
		del("p4")
		tx.check(all, `["p1",1]`, `["p2",2]`, `["p3",3]`)
		insert("p5", "5")
		del("p5")
		insert("p5", "50")
		tx.must("UPSERT INTO " + _PARENT + " VALUES ('p6', {'n': 6})")
		del("p6")
		tx.must("UPSERT INTO " + _PARENT + " VALUES ('p6', {'n': 60})")
		commit(true)
		tx.check(all, `["p1",1]`, `["p2",2]`, `["p3",3]`, `["p5",50]`, `["p6",60]`)
		tx.must("DELETE FROM " + _PARENT + " USE KEYS ['p5', 'p6']")
	}

	// the INSERT is undone
	tx.must("BEGIN WORK")
	tx.must("SAVEPOINT s1")
	insert("p1", "100")
	del("p1")
	tx.must("ROLLBACK TO SAVEPOINT s1")
	tx.check(all, `["p1",1]`, `["p2",2]`, `["p3",3]`)
	commit(true)

	// only the DELETE is undone
	tx.must("BEGIN WORK")
	insert("p4", "4")
	tx.must("SAVEPOINT s2")
	del("p4")
	tx.must("ROLLBACK TO SAVEPOINT s2")
	commit(true)
	tx.check(all, `["p1",1]`, `["p2",2]`, `["p3",3]`, `["p4",4]`)
}
