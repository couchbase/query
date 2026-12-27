//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package indexscan

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// An index must give the same results as the documents. If it can't then it must not be used.
func TestPatternIndexes(t *testing.T) {
	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" {
		return
	}

	qc := start_cs()

	for _, stmt := range []string{
		`UPSERT INTO orders (KEY "patix_" || TO_STR(UUID()), VALUE OBJECT_PUT(d, "test_id", "patix")) SELECT d FROM [
			{"b": "ab"}, {"b": "abc"}, {"b": "abcd"}, {"b": "ab\nc"}, {"b": "ab\n"}, {"b": "xabc"}, {"b": "x\nabc"}, {"b": ""}, {"b": "🌿abc"}, {"b": "a\\b"}, {"b": "xabd"}, {"b": "a;b"},
			{"a": []}, {"a": [1]}, {"a": [1, 2]}, {"a": [[1]]}, {"a": [1, [1, 2]]}, {"a": [2]}, {"a": 1}] AS d`,
		`CREATE INDEX patix_b ON orders(b) WHERE test_id = "patix"`,
		`CREATE INDEX patix_like ON orders(b) WHERE test_id = "patix" AND b LIKE "ab_"`,
		`CREATE INDEX patix_likeall ON orders(b) WHERE test_id = "patix" AND b LIKE "ab%"`,
		`CREATE INDEX patix_re ON orders(b) WHERE test_id = "patix" AND REGEXP_LIKE(b, "ab.*")`,
		`CREATE INDEX patix_suffixes ON orders(DISTINCT ARRAY s FOR s IN SUFFIXES(b) END) WHERE test_id = "patix"`,
		`CREATE INDEX patix_anyevery ON orders(test_id) WHERE test_id = "patix" AND ANY AND EVERY v IN a SATISFIES v = 1 END`,
		`CREATE INDEX patix_within ON orders(test_id) WHERE test_id = "patix" AND EVERY v WITHIN a SATISFIES v = 1 END`,
		`CREATE PRIMARY INDEX patix_primary ON orders`,
	} {
		if r := runStmt(qc, stmt); r.Err != nil {
			t.Errorf("%s: %v", stmt, r.Err)
		}
	}

	for _, c := range []struct {
		cond  string
		index string
		used  bool
	}{
		{`t.b LIKE "ab_"`, "patix_like", true},
		{`t.b LIKE "abc_"`, "patix_like", false},
		{`t.b LIKE "abc%"`, "patix_likeall", true},
		{`t.b = "abc"`, "patix_like", true},
		{`t.b = "abcd"`, "patix_like", false},
		{`t.b LIKE "ab%"`, "patix_b", true},
		{`REGEXP_LIKE(t.b, "ab(.*)")`, "patix_b", true},
		{`REGEXP_LIKE(t.b, "abc|abd")`, "patix_b", true},
		{`REGEXP_LIKE(t.b, "(?m)ab")`, "patix_b", true},
		{`REGEXP_LIKE(t.b, "a{12}(.*)")`, "patix_b", true},
		{`REGEXP_LIKE(t.b, "abc.*")`, "patix_re", true},
		{"REGEXP_LIKE(t.b, \"ab\\n.*\")", "patix_re", false},
		{`REGEXP_LIKE(t.b, "abc")`, "patix_suffixes", true},
		{`REGEXP_LIKE(t.b, ".*abc")`, "patix_suffixes", true},
		{`REGEXP_LIKE(t.b, "🌿*abc")`, "patix_suffixes", true},
		{`REGEXP_LIKE(t.b, "[xy]abc")`, "patix_suffixes", true},
		{`REGEXP_LIKE(t.b, "ab|xabc")`, "patix_suffixes", true},
		{`REGEXP_LIKE(t.b, ".*")`, "patix_suffixes", false},
		{`REGEXP_CONTAINS(t.b, "ab")`, "patix_suffixes", true},
		{`REGEXP_CONTAINS(t.b, "\\Bbc")`, "patix_suffixes", true},
		{`REGEXP_CONTAINS(t.b, "x*")`, "patix_suffixes", false},
		{`t.b LIKE "%"`, "patix_suffixes", false},
		{`t.b LIKE "_%"`, "patix_suffixes", true},
		{`t.b LIKE "__"`, "patix_suffixes", true},
		{`t.b LIKE "%b%"`, "patix_suffixes", true},
		{`CONTAINS(t.b, "")`, "patix_suffixes", false},
		{`CONTAINS(t.b, "a\\")`, "patix_suffixes", true},
		{`ANY v IN t.a SATISFIES v = 1 END`, "patix_anyevery", false},
		{`ANY AND EVERY v IN t.a SATISFIES v = 1 END`, "patix_anyevery", true},
		{`EVERY v IN t.a SATISFIES v = 1 END`, "patix_anyevery", false},
		{`EVERY v IN t.a SATISFIES v = 1 END`, "patix_within", false},
		{`EVERY v WITHIN t.a SATISFIES v = 1 END`, "patix_within", true},
	} {
		query := func(index string) string {
			return `SELECT RAW META(t).id FROM orders AS t USE INDEX (` + index + `) WHERE t.test_id = "patix" AND ` + c.cond +
				` ORDER BY META(t).id`
		}
		expected := runStmt(qc, query("patix_primary"))
		if expected.Err != nil {
			t.Errorf("%s: %v", query("patix_primary"), expected.Err)
			continue
		}

		// other indexes can be used if the one in the hint can't
		r := runStmt(qc, "EXPLAIN "+query(c.index))
		if used := strings.Contains(fmt.Sprint(r.Results), "index:"+c.index+" "); r.Err != nil || used != c.used {
			t.Errorf("%s: index used %v %v", query(c.index), used, r.Err)
		}
		r = runStmt(qc, query(c.index))
		if r.Err != nil || fmt.Sprint(r.Results) != fmt.Sprint(expected.Results) {
			t.Errorf("%s: expected %v, actual %v %v", query(c.index), expected.Results, r.Results, r.Err)
		}
	}

	for _, index := range []string{"b", "like", "likeall", "re", "suffixes", "anyevery", "within"} {
		runStmt(qc, "DROP INDEX orders.patix_"+index)
	}
	runStmt(qc, `DELETE FROM orders WHERE test_id = "patix"`)
	runStmt(qc, "DROP INDEX orders.patix_primary")
}
