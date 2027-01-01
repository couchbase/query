//  Copyright 2019-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package ttl

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/couchbase/gocb/v2"
	"github.com/couchbase/query/test/gsi"
)

/*
Basic test to ensure connections to both
Datastore and Couchbase server, work.
*/
func TestWindow(t *testing.T) {
	if strings.ToLower(os.Getenv("GSI_TEST")) != "true" {
		return
	}

	qc := start_cs()

	runMatch("insert_test.json", false, false, qc, t)  // non-prepared, no-explain
	runMatch("insert_test.json", true, false, qc, t)   // prepared, no-explain
	runMatch("upsert_test.json", false, false, qc, t)  // non-prepared, no-explain
	runMatch("upsert_test.json", true, false, qc, t)   // prepared, no-explain
	runMatch("update_test.json", false, false, qc, t)  // non-prepared, no-explain
	runMatch("update_test.json", true, false, qc, t)   // prepared, no-explain
	runMatch("merge_test.json", false, false, qc, t)   // non-prepared, no-explain
	runMatch("merge_test.json", true, false, qc, t)    // prepared, no-explain
	runMatch("preserve_ttl.json", false, false, qc, t) // non-prepared, no-explain
	runMatch("preserve_ttl.json", true, false, qc, t)  // prepared, no-explain

	testPreparedExpiration(qc, t)
	testFlags(qc, t)
}

// MB-76666: a relative expiration in a constant is relative to each execution of a prepared statement, not to the first one
func testPreparedExpiration(qc *gsi.MockServer, t *testing.T) {
	run := func(stmt string) []interface{} {
		r := runStmt(qc, stmt)
		if r.Err != nil {
			t.Fatalf("%s: %v", stmt, r.Err)
		}
		return r.Results
	}

	cleanup := func() {
		runStmt(qc, "DELETE FROM orders USE KEYS ['ttlk41', 'ttlk42']")
		runStmt(qc, "DELETE FROM system:prepareds WHERE name LIKE 'ttl_exp_%'")
	}
	defer cleanup()

	for _, op := range []string{"INSERT", "UPSERT"} {
		cleanup()
		name := "ttl_exp_" + strings.ToLower(op)
		run(fmt.Sprintf("PREPARE %s FROM %s INTO orders (KEY k, VALUE {'a': 1}, OPTIONS opt) "+
			"SELECT $k AS k, {'expiration': 1000} AS opt", name, op))
		run(fmt.Sprintf("EXECUTE %s USING {'k': 'ttlk41'}", name))
		time.Sleep(2 * time.Second)
		run(fmt.Sprintf("EXECUTE %s USING {'k': 'ttlk42'}", name))

		res := run("SELECT RAW META(b).expiration - META(a).expiration " +
			"FROM orders AS a USE KEYS 'ttlk41' JOIN orders AS b ON KEYS 'ttlk42'")
		if len(res) != 1 {
			t.Fatalf("%s: expected both documents, got %v", op, res)
		}
		if diff, ok := res[0].(float64); !ok || diff < 2 || diff > 60 {
			t.Errorf("%s: expiration of the second execution is %v seconds after the first, expected about 2", op, res[0])
		}
	}
}

// MB-77042: a mutation that uses the expiration must keep the flags that an SDK has set, which are the format of the document.
// MERGE ... ON KEY didn't find the expiration.
func testFlags(qc *gsi.MockServer, t *testing.T) {
	cluster, err := gocb.Connect(gsi.Pool_CBS, gocb.ClusterOptions{
		Authenticator: gocb.PasswordAuthenticator{
			Username: gsi.Username,
			Password: gsi.Password,
		},
	})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer cluster.Close(nil)
	bucket := cluster.Bucket("orders")
	if err = bucket.WaitUntilReady(10*time.Second, nil); err != nil {
		t.Fatalf("open bucket: %v", err)
	}
	defer runStmt(qc, "DELETE FROM orders USE KEYS 'ttlk61'")

	const _JSON_FLAGS = 0x2000000
	for _, stmt := range []string{
		"UPDATE orders AS o USE KEYS 'ttlk61' SET o.b = 1 WHERE META(o).expiration > 0",
		"MERGE INTO orders AS o USING [{'k': 'ttlk61'}] AS s ON KEY s.k " +
			"WHEN MATCHED THEN UPDATE SET o.b = 1 WHERE META(o).expiration > 0",
		"MERGE INTO orders AS o USING [{'k': 'ttlk61'}] AS s ON META(o).id = s.k " +
			"WHEN MATCHED THEN UPDATE SET o.b = 1 WHERE META(o).expiration > 0",
	} {
		if _, err = bucket.DefaultCollection().Upsert("ttlk61", map[string]interface{}{"a": 1},
			&gocb.UpsertOptions{Expiry: time.Hour}); err != nil {

			t.Fatalf("upsert: %v", err)
		}
		if r := runStmt(qc, stmt); r.Err != nil {
			t.Errorf("%s: %v", stmt, r.Err)
			continue
		}
		r := runStmt(qc, "SELECT o.b, META(o).flags FROM orders AS o USE KEYS 'ttlk61'")
		if r.Err != nil || len(r.Results) != 1 {
			t.Errorf("%s: expected the document, got %v, error %v", stmt, r.Results, r.Err)
			continue
		}
		doc, _ := r.Results[0].(map[string]interface{})
		if doc["b"] != float64(1) || doc["flags"] != float64(_JSON_FLAGS) {
			t.Errorf("%s: expected b 1 and flags %v, got %v", stmt, _JSON_FLAGS, doc)
		}
	}
}

func runStmt(mockServer *gsi.MockServer, q string) *gsi.RunResult {
	return gsi.RunStmt(mockServer, q)
}

func runMatch(filename string, prepared, explain bool, qc *gsi.MockServer, t *testing.T) {
	gsi.RunMatch(filename, prepared, explain, qc, t)
}

func start_cs() *gsi.MockServer {
	return gsi.Start_cs(true)
}
