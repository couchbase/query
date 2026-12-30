//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package n1qlFts

import (
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/test/gsi"
	"github.com/couchbase/query/value"
)

// set by knn_vectors_test.go
var vectorsBuild bool

const _KNN_INDEX = `{"type": "fulltext-index", "name": "knn_index", "sourceType": "gocbcore", "sourceName": "product",
	"planParams": {"maxPartitionsPerPIndex": 1024, "indexPartitions": 1},
	"params": {"doc_config": {"mode": "type_field", "type_field": "type"},
		"mapping": {"default_mapping": {"enabled": true, "dynamic": false, "properties": {
			"vec": {"enabled": true, "fields": [
				{"name": "vec", "type": "vector", "dims": 2, "similarity": "l2_norm", "index": true}]}}}}}}`

const _TAGS_INDEX = `{"type": "fulltext-index", "name": "tags_index", "sourceType": "gocbcore", "sourceName": "product",
	"planParams": {"maxPartitionsPerPIndex": 1024, "indexPartitions": 1},
	"params": {"doc_config": {"mode": "type_field", "type_field": "type"},
		"mapping": {"default_mapping": {"enabled": true, "dynamic": false, "properties": {
			"tags": {"enabled": true, "fields": [{"name": "tags", "type": "text", "index": true}]}}}}}}`

func ftsRequest(t *testing.T, method, name, body string) error {
	req, err := http.NewRequest(method, "http://"+gsi.Auth_param+"@"+gsi.FTS_CBS+gsi.FTS_API_PATH+name, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		t.Logf("%s %s: %s", method, name, resp.Status)
		resp.Body.Close()
	}
	return err
}

/*
MB-76807: a vector search must be answered by the search index, else error 4380
MB-76806: SEARCH() of documents that the transaction has changed
*/
func TestKnn(t *testing.T) {
	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" || !isFTSPresent() {
		return
	}

	qc := start_cs()
	gsi.SetConsistencyParam(datastore.UNBOUNDED) // a search index doesn't support scan_plus
	defer gsi.SetConsistencyParam(datastore.AT_PLUS)
	params := map[string]interface{}{"txgroup": float64(1), "durability_level": "none", "txtimeout": "2m"}
	named := map[string]value.Value{
		"v": value.NewValue([]interface{}{0.0, 0.0}),
		"q": value.NewValue(map[string]interface{}{"query": map[string]interface{}{"match_none": map[string]interface{}{}},
			"knn": []interface{}{map[string]interface{}{"field": "vec", "vector": []interface{}{0.0, 0.0}, "k": 1.0}}}),
	}
	run := func(q string) *gsi.RunResult {
		return gsi.Run(qc, params, q, gsi.Namespace_CBS, named, nil, nil)
	}
	must := func(q string) {
		t.Helper()
		if rr := run(q); rr.Err != nil {
			t.Fatalf("%s: %v", q, rr.Err)
		}
	}
	check := func(q string, expected ...string) {
		t.Helper()
		rr := run(q)
		if rr.Err != nil {
			t.Errorf("%s: %v", q, rr.Err)
			return
		}
		res := make([]string, len(rr.Results))
		for i, r := range rr.Results {
			b, _ := json.Marshal(r)
			res[i] = strings.Trim(string(b), `"`)
		}
		sort.Strings(res)
		if strings.Join(res, " ") != strings.Join(expected, " ") {
			t.Errorf("%s: results %v, expected %v", q, res, expected)
		}
	}
	fails := func(q string) {
		t.Helper()
		rr := run(q)
		if rr.Err == nil || !strings.Contains(rr.Err.Error(), "using KNN") {
			t.Errorf("%s: results %v error %v, expected error %v", q, rr.Results, rr.Err, errors.E_NO_KNN_SEARCH_INDEX)
		}
	}

	clean := func() {
		runStmt(qc, "DELETE FROM product USE KEYS ['knn1', 'knn2', 'knn3', 'knn4', 'knn5']")
		runStmt(qc, "DROP INDEX knn_primary IF EXISTS ON product")
		runStmt(qc, "DROP INDEX knn_id IF EXISTS ON product")
		runStmt(qc, "DROP INDEX knn_key IF EXISTS ON product")
		ftsRequest(t, "DELETE", "knn_index", "")
		ftsRequest(t, "DELETE", "tags_index", "")
	}
	clean() // of a run that was stopped
	defer clean()

	must("INSERT INTO product (KEY k, VALUE v) SELECT 'knn' || TO_STRING(i) AS k, " +
		"{'test_id': 'knn', 'id': i, 'vec': [i, 0], 'tags': ['red', 't' || TO_STRING(i)]} AS v FROM ARRAY_RANGE(1, 6) AS i")
	must("CREATE PRIMARY INDEX knn_primary ON product")
	must("CREATE INDEX knn_id ON product(test_id, id)")
	must("CREATE INDEX knn_key ON product(id)")
	for name, index := range map[string]string{"knn_index": _KNN_INDEX, "tags_index": _TAGS_INDEX} {
		if err := ftsRequest(t, "PUT", name, index); err != nil {
			t.Fatal(err)
		}
	}

	const opts = `, {"index": "knn_index"})`
	const query = `{"query": {"match_none": {}}, "knn": [{"field": "vec", "vector": [0, 0], "k": 1}]}`
	knn := func(alias string) string { return "SEARCH(" + alias + ", " + query + opts }

	tags := `SELECT RAW META(t).id FROM product AS t WHERE SEARCH(t, "tags:t2", {"index": "tags_index"})`

	// until the indexes have the documents
	for _, q := range []string{"SELECT RAW META(t).id FROM product AS t WHERE " + knn("t"), tags} {
		for i := 0; ; i++ {
			rr := run(q)
			if rr.Err == nil && len(rr.Results) == 1 {
				break
			} else if i == 60 {
				t.Fatalf("index isn't ready: %v %v", rr.Results, rr.Err)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	time.Sleep(2 * time.Second)
	check("SELECT RAW META(t).id FROM product AS t WHERE "+knn("t"), "knn1")

	// only the plan: a filter with a vector search can't be evaluated here, it needs a build with the tag "vectors"
	var plans []string
	for _, q := range []string{
		"SELECT RAW META(t).id FROM product AS t WHERE " + knn("t"),
		"SELECT RAW META(t).id FROM product AS t USE INDEX (knn_index USING FTS) WHERE " + knn("t"),
		"SELECT RAW t.id FROM product AS t WHERE " + knn("t") + " AND t.test_id = 'knn'",
		"SELECT RAW META(t).id FROM product AS t WHERE SEARCH(t, $q" + opts,
		"SELECT RAW META(t).id FROM product AS t WHERE SEARCH(t, " + strings.Replace(query, "[0, 0]", "$v", 1) + opts,
		"SELECT RAW META(t).id FROM product AS t WHERE t.test_id = 'knn' AND SEARCH(t, $q" + opts,
		// other plans have an index for the join or the order
		"SELECT RAW META(t).id FROM product AS b JOIN product AS t ON b.id = t.id JOIN product AS c ON c.id = t.id WHERE " + knn("t"),
		"SELECT RAW META(t).id FROM product AS b JOIN product AS t ON b.id = t.id WHERE " + knn("t") + " ORDER BY t.id",
		"SELECT RAW META(t).id FROM product AS t JOIN product AS b ON b.id = t.id WHERE t.id > 0 AND " + knn("t") +
			" ORDER BY t.id LIMIT 3",
		"SELECT RAW META(t).id FROM product AS t LEFT JOIN product AS b ON b.id = t.id WHERE t.id > 0 AND " + knn("t") +
			" ORDER BY t.id LIMIT 3",
		"SELECT RAW META(t).id FROM product AS t LET x = t.id WHERE " + knn("t") + " AND x > 0",
		"SELECT RAW META(t).id FROM product AS t UNNEST t.tags AS g WHERE " + knn("t") + " AND g = 'red'",
		"SELECT RAW META(t).id FROM product AS t WHERE SEARCH(t, " + strings.Replace(query, `"k": 1`, `"k": 2`, 1) +
			opts + " AND " + knn("t"),
		"SELECT RAW META(t).id FROM product AS t JOIN product AS b ON b.id = t.id AND b.test_id = 'knn' WHERE " + knn("t"),
		// the other side is a hash join
		"SELECT RAW META(t).id FROM product AS b JOIN product AS t ON b.id = t.id AND b.test_id = 'knn' AND " + knn("t"),
		"SELECT RAW META(t).id FROM product AS b JOIN product AS t ON b.id = t.id WHERE b.test_id = 'knn' AND " + knn("t"),
		"SELECT RAW META(t).id FROM product AS b JOIN product AS t USE NL ON b.id = t.id AND b.test_id = 'knn' AND " + knn("t"),
		"SELECT RAW META(t).id FROM product AS a JOIN product AS t ON META(t).id = META(a).id WHERE a.test_id = 'knn' AND " + knn("t"),
		"SELECT RAW META(t).id FROM product AS t WHERE " + knn("t") + " UNION SELECT RAW META(t).id FROM product AS t WHERE " + knn("t"),
		"SELECT RAW META(t).id FROM product AS b LEFT JOIN product AS t ON b.id = t.id AND " + knn("t") +
			" WHERE b.test_id = 'knn' AND t.id IS NOT MISSING",
		"SELECT RAW META(t).id FROM product AS t WHERE (" + knn("t") + ") OR (t.test_id = 'knn' AND t.id = 4)",
		"SELECT RAW META(t).id FROM product AS t WHERE " + knn("t") + " OR t.id = 4",
		"SELECT RAW META(t).id FROM product AS t WHERE " + knn("t") + " AND (t.id = 1 OR t.tags[1] = 't2')",
		// the spans aren't exact, the filter of the index scan is
		"SELECT RAW META(t).id FROM product AS t WHERE " + knn("t") + " OR t.test_id LIKE '%nn'",
		"SELECT RAW META(t).id FROM product AS t WHERE " + knn("t") + " OR UPPER(t.test_id) = 'KNN'",
		"SELECT RAW META(t).id FROM product AS t WHERE " + knn("t") + " OR (t.id > 1 AND t.id % 2 = 0)",
		"SELECT RAW s.i FROM product AS b JOIN (SELECT META(t).id AS i FROM product AS t WHERE " + knn("t") +
			") AS s ON b.test_id = 'knn' AND b.id = 5",
	} {
		plans = append(plans, q, "SELECT RAW r FROM ("+q+") AS r")
	}
	explain := func(cbo bool) {
		t.Helper()
		params["use_cbo"] = cbo
		for _, q := range plans {
			rr := run("EXPLAIN " + q)
			b, _ := json.Marshal(rr.Results)
			if rr.Err != nil || !strings.Contains(string(b), "IndexFtsSearch") ||
				(strings.Contains(string(b), "IntersectScan") && !strings.Contains(string(b), "\"all_scan\":true")) {
				t.Errorf("%s (use_cbo %v): no search index in the plan: %v %s", q, cbo, rr.Err, b)
			}
		}
		delete(params, "use_cbo")
	}
	explain(false)
	must("UPDATE STATISTICS FOR product(id, test_id, META().id)")
	defer runStmt(qc, "UPDATE STATISTICS FOR product DELETE ALL")
	explain(true)

	// not a vector search
	check(`SELECT RAW META(t).id FROM product AS t USE KEYS ['knn1', 'knn2'] WHERE SEARCH(t, {"query": {"match": "t2", "field": "tags"}, `+
		`"knn": []}, {"index": "tags_index"})`, "knn2")

	// vector search in an OR: the documents of the other terms must match all of their term
	near5 := strings.Replace(knn("t"), "[0, 0]", "[9, 0]", 1)
	for q, expected := range map[string][]string{
		knn("t") + " AND t.id > 0":                        {"knn1"},
		knn("t") + " OR t.id = 4":                         {"knn1", "knn4"},
		knn("t") + " OR (t.test_id = 'knn' AND t.id = 4)": {"knn1", "knn4"},
		knn("t") + " OR " + near5:                         {"knn1", "knn5"},
		"(" + knn("t") + " AND t.id = 1) OR t.id = 4":     {"knn1", "knn4"},
		"(" + knn("t") + " AND t.id = 9) OR t.id = 4":     {"knn4"},
		knn("t") + " AND (t.id = 1 OR t.tags[1] = 't2')":  {"knn1"},
		knn("t") + " AND (t.id = 9 OR t.tags[1] = 't2')":  {},
		knn("t") + " OR t.test_id LIKE '%nn'":             {"knn1", "knn2", "knn3", "knn4", "knn5"},
		knn("t") + " OR UPPER(t.test_id) = 'KNN'":         {"knn1", "knn2", "knn3", "knn4", "knn5"},
		knn("t") + " OR (t.id > 1 AND t.id % 2 = 0)":      {"knn1", "knn2", "knn4"},
	} {
		q = "SELECT RAW META(t).id FROM product AS t WHERE " + q
		if !vectorsBuild {
			// the filter after the fetch can't evaluate a vector search
			t.Logf("needs a build with the tag vectors, results not checked: %s", q)
			continue
		}
		check(q, expected...)
	}

	for _, q := range []string{
		// the index of the other term doesn't have all of its predicates
		"SELECT RAW META(t).id FROM product AS t WHERE " + knn("t") + " OR (t.tags[1] = 'x' AND t.id = 4)",
		"SELECT RAW META(t).id FROM product AS t WHERE (t.tags[1] = 'x' AND t.id = 4) OR " + knn("t"),
		"SELECT RAW META(t).id FROM product AS t WHERE " + knn("t") + " OR (t.id > 1 AND t.id % 2 = 0 AND t.tags[1] = 'x')",
		"SELECT RAW META(t).id FROM product AS t WHERE " + knn("t") + " OR (t.tags[1] = 'x' AND t.id = 4) ORDER BY t.id LIMIT 3",
		"SELECT RAW META(t).id FROM product AS t WHERE (" + knn("t") + " AND t.tags[1] = 'x') OR (" + near5 + " AND t.id = 1)",
		"SELECT RAW META(t).id FROM product AS t WHERE " + knn("t") + " OR (t.id = 4 AND NOT " + knn("t") + ")",
		"SELECT RAW META(t).id FROM product AS b JOIN product AS t ON b.id = t.id WHERE b.test_id = 'knn' AND (" + knn("t") +
			" OR (t.id = 4 AND b.tags[1] = 'x'))",
		"SELECT RAW META(t).id FROM product AS t USE INDEX (knn_primary) WHERE " + knn("t"),
		"SELECT RAW META(t).id FROM product AS t USE INDEX (knn_id) WHERE " + knn("t") + " AND t.test_id = 'knn'",
		"SELECT RAW META(t).id FROM product AS t USE INDEX (knn_primary) WHERE SEARCH(t, $q" + opts,
		"SELECT RAW META(t).id FROM product AS t USE KEYS ['knn1', 'knn2'] WHERE " + knn("t"),
		"SELECT RAW META(t).id FROM product AS a JOIN product AS t ON META(a).id = 'knn5' AND " + knn("t"),
		"SELECT RAW META(t).id FROM product AS a USE KEYS 'knn5' LEFT JOIN product AS t ON " + knn("t"),
		"SELECT RAW META(t).id FROM product AS a USE KEYS 'knn5' LEFT NEST product AS t ON " + knn("t"),
		"SELECT RAW META(t).id FROM product AS t WHERE " + knn("t") +
			" UNION ALL SELECT RAW META(t).id FROM product AS t USE KEYS ['knn1', 'knn2'] WHERE " + knn("t"),
		"SELECT RAW META(t).id FROM (SELECT META(t).id FROM product AS t WHERE " + knn("t") +
			") AS d JOIN product AS t ON KEYS d.id WHERE " + knn("t"),
		"EXPLAIN SELECT RAW (SELECT RAW META(t).id FROM product AS t USE KEYS ['knn1', 'knn2'] WHERE " + knn("t") + ")",
		"SELECT RAW META(a).id FROM product AS a LEFT JOIN product AS t ON a.id = t.id AND " + knn("a") + " WHERE a.test_id = 'knn'",
		"SELECT RAW META(t).id FROM product AS t WHERE NOT " + knn("t"),
		"UPDATE product AS t USE KEYS ['knn1', 'knn2'] SET t.x = 1 WHERE " + knn("t"),
		"DELETE FROM product AS t USE INDEX (knn_primary) WHERE " + knn("t"),
		"SELECT RAW (SELECT RAW META(t).id FROM product AS t USE KEYS ['knn1', 'knn2'] WHERE " + knn("t") + ")",
		"EXPLAIN SELECT RAW META(t).id FROM product AS t USE KEYS ['knn1', 'knn2'] WHERE " + knn("t"),
	} {
		fails(q)
	}

	// a query without a value may be a vector search: wait for all of the search result
	for q, all := range map[string]bool{
		`$noval, {"index": "tags_index"})`:                             true,
		`{"match": $noval, "field": "tags"}, {"index": "tags_index"})`: false,
	} {
		rr := run("EXPLAIN SELECT RAW META(t).id FROM product AS t WHERE t.test_id = 'knn' AND SEARCH(t, " + q)
		b, _ := json.Marshal(rr.Results)
		if rr.Err != nil || !strings.Contains(string(b), "IntersectScan") || strings.Contains(string(b), "\"all_scan\":true") != all {
			t.Errorf("%s: %s error %v, expected all_scan %v", q, b, rr.Err, all)
		}
	}

	must("PREPARE knn_tags FROM " + tags)
	must("PREPARE knn_vec FROM SELECT RAW META(t).id FROM product AS t WHERE " + knn("t"))
	must("BEGIN WORK")
	check("EXECUTE knn_vec", "knn1")
	must("UPDATE product USE KEYS ['knn1', 'knn2'] SET seen = true")
	must("UPDATE product USE KEYS 'knn3' SET tags = ['t2']")
	for _, q := range []string{tags, "EXECUTE knn_tags", strings.Replace(tags, "AS t", "AS t USE INDEX (knn_primary)", 1)} {
		check(q, "knn2", "knn3")
	}
	fails("SELECT RAW META(t).id FROM product AS t WHERE " + knn("t"))
	fails("EXECUTE knn_vec")
	fails("DELETE FROM product AS t WHERE " + knn("t"))
	must("ROLLBACK")
	check("EXECUTE knn_vec", "knn1")
	check(tags, "knn2")

	// MB-76806: everything that isn't tagged red, only documents of this test
	must("BEGIN WORK")
	must("UPDATE product USE KEYS ['knn1', 'knn2'] SET seen = true")
	check("DELETE FROM product AS d USE KEYS ['knn1', 'knn2'] WHERE META(d).id NOT IN ("+tags+") RETURNING RAW META(d).id", "knn1")
	must("ROLLBACK")
}
