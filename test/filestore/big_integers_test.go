// Copyright 2026-Present Couchbase, Inc.
//
// Use of this software is governed by the Business Source License included
// in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
// in that file, in accordance with the Business Source License, use of this
// software will be governed by the Apache License, Version 2.0, included in
// the file licenses/APL2.txt.
package test

import (
	"encoding/json"
	"testing"
)

// MB-77059: neighbouring integers above 2^53 are not the same
func TestBigIntegers(t *testing.T) {
	qc := start()
	const ids = "[9007199254740992, 9007199254740993, 9007199254740994]"
	for stmt, want := range map[string]string{
		"SELECT TO_STR(d) AS s FROM " + ids + " AS d WHERE d IN (SELECT RAW v FROM " + ids + " AS v WHERE v = 9007199254740993)": `["9007199254740993"]`,
		"SELECT TO_STR(d) AS s FROM " + ids + " AS d WHERE d NOT IN (SELECT RAW v FROM " + ids + " AS v " +
			"WHERE v = 9007199254740993) ORDER BY d": `["9007199254740992","9007199254740994"]`,
		"WITH RECURSIVE r AS (SELECT 9007199254740992 AS a UNION SELECT r.a + 1 AS a FROM r WHERE r.a < 9007199254740995) " +
			"CYCLE a RESTRICT SELECT TO_STR(r.a) AS s FROM r": `["9007199254740992","9007199254740993","9007199254740994","9007199254740995"]`,
		// and a cycle is still found
		"WITH RECURSIVE r AS (SELECT 9007199254740992 AS a UNION ALL SELECT CASE WHEN r.a < 9007199254740994 THEN r.a + 1 " +
			"ELSE 9007199254740992 END AS a FROM r) CYCLE a RESTRICT SELECT TO_STR(r.a) AS s FROM r": `["9007199254740992","9007199254740993","9007199254740994"]`,
	} {
		rr := Run(qc, true, stmt, nil, nil, _NAMESPACE)
		if rr.Err != nil {
			t.Errorf("%s: %v", stmt, rr.Err)
			continue
		}
		res := make([]interface{}, len(rr.Results)) // the results of a SELECT RAW are not kept by MockQuery
		for i, r := range rr.Results {
			res[i] = r.(map[string]interface{})["s"]
		}
		if got, _ := json.Marshal(res); string(got) != want {
			t.Errorf("%s: got %s, want %s", stmt, got, want)
		}
	}
}
