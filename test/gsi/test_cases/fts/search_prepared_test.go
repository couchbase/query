//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package n1qlFts

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
)

// MB-76671 requests that run the same prepared statement at the same time, each with its own search text.
// SEARCH() without a Search index: the documents are only checked by the filter.
func TestSearchPreparedConcurrent(t *testing.T) {
	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" {
		return
	}

	qc := start_cs()
	qc.SetServicers(4)
	defer qc.SetServicers(1)

	keys := `ARRAY "ftsprep_" || TO_STR(i) FOR i IN ARRAY_RANGE(0, 200) END`
	defer runStmt(qc, "DELETE FROM product USE KEYS "+keys)

	stmts := []string{
		`UPSERT INTO product (KEY "ftsprep_" || TO_STR(i), VALUE {"txt": ["apple", "banana"][i % 2]}) SELECT i FROM ARRAY_RANGE(0, 200) AS i`,
		`PREPARE FORCE ftsprep1 FROM SELECT RAW t.txt FROM product AS t USE KEYS ` + keys + ` WHERE SEARCH(t, $q)`,
		`PREPARE FORCE ftsprep2 FROM SELECT RAW t.txt FROM [1] AS o JOIN product AS t ON KEYS ` + keys + ` WHERE SEARCH(t, $q)`,
	}
	for _, stmt := range stmts {
		if r := runStmt(qc, stmt); r.Err != nil {
			t.Fatalf("%s: %v", stmt, r.Err)
		}
	}

	var wg sync.WaitGroup
	for _, name := range []string{"ftsprep1", "ftsprep2"} {
		for _, word := range []string{"apple", "banana"} {
			wg.Add(1)
			go func(name, word string) {
				defer wg.Done()
				bad := 0
				for i := 0; i < 100; i++ {
					r := runStmt(qc, fmt.Sprintf(`EXECUTE %s USING {"q": "txt:%s"}`, name, word))
					if r.Err != nil {
						t.Errorf("%s %s: %v", name, word, r.Err)
						return
					}
					ok := len(r.Results) == 100
					for _, v := range r.Results {
						ok = ok && v == word
					}
					if !ok {
						bad++
					}
				}
				if bad > 0 {
					t.Errorf("%s: %d of 100 results for %s are wrong", name, bad, word)
				}
			}(name, word)
		}
	}
	wg.Wait()
}

// SEARCH() in the filter of a join, which has to check the documents
func TestSearchPreparedJoinFilter(t *testing.T) {
	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" {
		return
	}

	qc := start_cs()
	defer runStmt(qc, `DELETE FROM product USE KEYS ARRAY "ftsjoin_" || TO_STR(i) FOR i IN ARRAY_RANGE(0, 8) END`)
	defer runStmt(qc, "DROP INDEX product.ftsjoin_ix")

	stmts := []string{
		`UPSERT INTO product (KEY "ftsjoin_" || TO_STR(i), VALUE {"ftsjoin": i, "txt": ["apple", "banana"][i % 2]}) SELECT i FROM ARRAY_RANGE(0, 8) AS i`,
		"CREATE INDEX ftsjoin_ix ON product(ftsjoin)",
	}
	for _, stmt := range stmts {
		if r := runStmt(qc, stmt); r.Err != nil {
			t.Fatalf("%s: %v", stmt, r.Err)
		}
	}

	for op, join := range map[string]string{
		"NestedLoopJoin": "JOIN product AS b USE NL",
		"HashJoin":       "JOIN product AS b USE HASH(PROBE)",
	} {
		stmt := `SELECT RAW a.ftsjoin FROM product AS a ` + join + ` ON a.ftsjoin = b.ftsjoin ` +
			`WHERE a.ftsjoin >= 0 AND (SEARCH(a, "txt:apple") OR b.ftsjoin = 1) ORDER BY a.ftsjoin`
		r := runStmt(qc, "EXPLAIN "+stmt)
		if plan := fmt.Sprint(r.Results); r.Err != nil || !strings.Contains(plan, op) || !strings.Contains(plan, " filter:(search(") {
			t.Errorf("%s: expected %s with a filter, actual %v %v", stmt, op, plan, r.Err)
		}
		r = runStmt(qc, stmt)
		if actual := fmt.Sprint(r.Results); r.Err != nil || actual != "[0 1 2 4 6]" {
			t.Errorf("%s: actual %v %v", stmt, actual, r.Err)
		}
	}
}

// MB-76671 the plan is also shared without PREPARE SELECT: by all the requests that call an inline function, and by the
// executions of a prepared UPDATE or DELETE, which would change the documents of another search.
func TestSearchSharedPlans(t *testing.T) {
	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" {
		return
	}

	qc := start_cs()
	qc.SetServicers(4)
	defer qc.SetServicers(1)

	keys := `ARRAY "ftsshare_" || TO_STR(i) FOR i IN ARRAY_RANGE(0, 40) END`
	defer runStmt(qc, "DELETE FROM product USE KEYS "+keys)
	defer runStmt(qc, "DROP FUNCTION ftsshare_filter IF EXISTS")
	defer runStmt(qc, "DROP FUNCTION ftsshare_join IF EXISTS")

	stmts := []string{
		`UPSERT INTO product (KEY "ftsshare_" || TO_STR(i), VALUE {"txt": ["apple", "banana"][i % 2]}) SELECT i FROM ARRAY_RANGE(0, 40) AS i`,
		`CREATE OR REPLACE FUNCTION ftsshare_filter(s) { (SELECT RAW t.txt FROM product AS t USE KEYS ` + keys + ` WHERE SEARCH(t, s)) }`,
		`CREATE OR REPLACE FUNCTION ftsshare_join(s) { (SELECT RAW t.txt FROM [1] AS o JOIN product AS t ON KEYS ` + keys + ` WHERE SEARCH(t, s)) }`,
		`PREPARE FORCE ftsshare_update FROM UPDATE product AS t USE KEYS ` + keys + ` SET t.n = 1 WHERE SEARCH(t, $q) RETURNING RAW t.txt`,
		`PREPARE FORCE ftsshare_delete FROM DELETE FROM product AS t USE KEYS ` + keys + ` WHERE SEARCH(t, $q) AND t.txt = $other RETURNING RAW t.txt`,
	}
	for _, stmt := range stmts {
		if r := runStmt(qc, stmt); r.Err != nil {
			t.Fatalf("%s: %v", stmt, r.Err)
		}
	}

	for _, test := range []struct {
		stmt string
		rows int
	}{
		{`SELECT RAW v FROM ftsshare_filter("txt:%[1]s") AS v`, 20},
		{`SELECT RAW v FROM ftsshare_join("txt:%[1]s") AS v`, 20},
		{`EXECUTE ftsshare_update USING {"q": "txt:%[1]s"}`, 20},
		{`EXECUTE ftsshare_delete USING {"q": "txt:%[1]s", "other": "%[2]s"}`, 0}, // no document has both
	} {
		var wg sync.WaitGroup
		for _, words := range [][]interface{}{{"apple", "banana"}, {"banana", "apple"}} {
			wg.Add(1)
			go func(stmt string, word interface{}) {
				defer wg.Done()
				bad := 0
				for i := 0; i < 100; i++ {
					r := runStmt(qc, stmt)
					ok := r.Err == nil && len(r.Results) == test.rows
					for _, v := range r.Results {
						ok = ok && v == word
					}
					if !ok {
						bad++
					}
				}
				if bad > 0 {
					t.Errorf("%s: %d of 100 results are wrong", stmt, bad)
				}
			}(fmt.Sprintf(test.stmt+"%[3]s", words[0], words[1], ""), words[0])
		}
		wg.Wait()
	}
}

// Every operator that evaluates SEARCH() has to prepare it, else it is FALSE for all documents.
func TestSearchOperators(t *testing.T) {
	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" {
		return
	}

	qc := start_cs()
	defer runStmt(qc, `DELETE FROM product USE KEYS ARRAY "ftsop_" || TO_STR(i) FOR i IN ARRAY_RANGE(0, 6) END`)

	const docs = `[{"k": "ftsop_0", "txt": "apple"}, {"k": "ftsop_1", "txt": "banana"}]`
	const on = ` ON META(c).id = o.k `
	const onKey = ` ON KEY o.k `
	for _, test := range []struct{ stmt, plan, expected string }{
		{`SELECT RAW c.txt FROM ` + docs + ` AS o JOIN product AS c` + on + `AND SEARCH(c, "txt:apple")`, "on_filter", "[apple]"},
		{`SELECT RAW [o.k, c[*].txt] FROM ` + docs + ` AS o NEST product AS c` + on + `AND SEARCH(c, "txt:apple")`, "on_filter",
			"[[ftsop_0 [apple]]]"},
		// any other condition in the same filter of NEST
		{`SELECT RAW [o.k, c[*].txt] FROM ` + docs + ` AS o NEST product AS c` + on + `AND c.txt = "banana"`, "on_filter",
			"[[ftsop_1 [banana]]]"},
		{`SELECT RAW [o.k, ARRAY x.txt FOR x IN c END] FROM ` + docs + ` AS o LEFT NEST product AS c` + on + `AND c.txt = o.txt AND c.txt = "apple"`,
			"on_filter", "[[ftsop_0 [apple]] [ftsop_1 []]]"},
		{`SELECT RAW o.txt FROM ` + docs + ` AS o UNNEST [1, 2] AS u WHERE SEARCH(o, "txt:apple")`, "ExpressionScan", "[apple apple]"},
		{`SELECT RAW c.txt FROM product AS c USE KEYS ["ftsop_0", "ftsop_1"] UNNEST [1, 2] AS u WHERE SEARCH(c, "txt:apple") OR u = 5`,
			"Unnest", "[apple apple]"},

		{`MERGE INTO product AS c USING ` + docs + ` AS o` + on + `WHEN MATCHED THEN DELETE WHERE NOT SEARCH(c, "txt:apple") RETURNING RAW META(c).id`,
			"Merge", "[ftsop_1]"},
		{`MERGE INTO product AS c USING ` + docs + ` AS o` + on + `WHEN MATCHED THEN UPDATE SET c.n = 1 WHERE SEARCH(c, "txt:apple") RETURNING RAW c.txt`,
			"Merge", "[apple]"},
		{`MERGE INTO product AS c USING ` + docs + ` AS o` + on +
			`WHEN NOT MATCHED THEN INSERT (KEY "ftsop_" || TO_STR(4 + TO_NUMBER(SUBSTR(o.k, 6))), VALUE {"txt": o.txt}) WHERE SEARCH(o, "txt:banana") RETURNING RAW c.txt`,
			"Merge", "[banana]"},
		{`MERGE INTO product AS c USING ` + docs + ` AS o` + onKey + `WHEN MATCHED THEN DELETE WHERE SEARCH(c, "txt:apple") RETURNING RAW META(c).id`,
			"Merge", "[ftsop_0]"},
	} {
		r := runStmt(qc, `UPSERT INTO product (KEY o.k, VALUE {"txt": o.txt}) SELECT o FROM `+docs+` AS o`)
		if r.Err == nil && strings.Contains(test.stmt, "INSERT") {
			r = runStmt(qc, `DELETE FROM product USE KEYS ["ftsop_1"]`)
		}
		if r.Err != nil {
			t.Fatalf("%s: %v", test.stmt, r.Err)
		}
		r = runStmt(qc, "EXPLAIN "+test.stmt)
		if plan := fmt.Sprint(r.Results); r.Err != nil || !strings.Contains(plan, test.plan) {
			t.Errorf("%s: expected %s, actual %v %v", test.stmt, test.plan, plan, r.Err)
		}
		r = runStmt(qc, test.stmt)
		if actual := fmt.Sprint(r.Results); r.Err != nil || actual != test.expected {
			t.Errorf("%s: expected %s, actual %v %v", test.stmt, test.expected, actual, r.Err)
		}
	}

	// an error in the WHERE of an action isn't the same as no match
	for _, action := range []string{`DELETE`, `UPDATE SET c.n = 9`} {
		stmt := `MERGE INTO product AS c USING ` + docs + ` AS o` + on + `WHEN MATCHED THEN ` + action +
			` WHERE NOT SEARCH(c, "txt:apple", {"index": "noidx"})`
		if r := runStmt(qc, stmt); r.Err == nil {
			t.Errorf("%s: no error", stmt)
		}
	}
	r := runStmt(qc, `SELECT RAW COUNT(1) FROM product AS c USE KEYS ["ftsop_1"] WHERE c.n IS MISSING`)
	if actual := fmt.Sprint(r.Results); r.Err != nil || actual != "[1]" {
		t.Errorf("document changed: %v %v", actual, r.Err)
	}
}
