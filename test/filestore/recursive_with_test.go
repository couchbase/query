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
	"strings"
	"testing"

	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/prepareds"
	"github.com/couchbase/query/server"
	"github.com/couchbase/query/settings"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

// runDecoded prepares the statement, and runs the plan that another node would decode
func runDecoded(qc *MockServer, stmt string) *RunResult {
	rr := Run(qc, true, "PREPARE "+stmt, nil, nil, _NAMESPACE)
	if rr.Err != nil {
		return rr
	}
	res := rr.Results[0].(map[string]interface{})
	prepared, err, _ := prepareds.DecodePreparedWithContext(res["name"].(string), "", res["encoded_plan"].(string), false, nil,
		false, false, false, false, settings.PS_MODE_OFF, settings.PS_ERROR_MODERATE, logging.NULL_LOG)
	if err != nil {
		return &RunResult{Err: err}
	}

	mr := &MockResponse{results: []interface{}{}, warnings: []errors.Error{}, done: make(chan bool)}
	query := &MockQuery{response: mr}
	server.NewBaseRequest(&query.BaseRequest)
	query.SetPrepared(prepared)
	query.SetNamespace(_NAMESPACE)
	query.SetReadonly(value.FALSE)
	query.SetSignature(value.TRUE)
	query.SetPretty(value.TRUE)
	query.SetScanConfiguration(&scanConfigImpl{})
	query.SetCredentials(_ALL_USERS)
	if !qc.server.ServiceRequest(query) {
		return &RunResult{Err: errors.NewError(nil, "Query timed out")}
	}
	<-mr.done
	return &RunResult{Results: mr.results, Err: mr.err}
}

// resultField returns the field of each result: the results of a SELECT RAW are not kept by MockQuery
func resultField(rr *RunResult, name string) []interface{} {
	res := make([]interface{}, len(rr.Results))
	for i, r := range rr.Results {
		res[i] = r.(map[string]interface{})[name]
	}
	return res
}

// MB-77061: a decoded plan has the same results, for each row of the outer query
func TestRecursiveWithDecodedPlan(t *testing.T) {
	qc := start()
	flags := util.GetN1qlFeatureControl()
	util.SetN1qlFeatureControl(flags &^ util.N1QL_ENCODED_PLAN)
	defer util.SetN1qlFeatureControl(flags)

	const emp = `[{"id":1,"b":0},{"id":2,"b":1},{"id":3,"b":2},{"id":4,"b":0},{"id":5,"b":4}]`
	for _, c := range []struct{ subq, from, want string }{
		// both parts use the outer query, or only one of them
		{"(WITH RECURSIVE r AS (SELECT p.id AS id UNION SELECT e.id FROM r JOIN EMP AS e ON e.b = r.id) " +
			"SELECT RAW r.id FROM r ORDER BY r.id)", "EMP AS p", "[[1,2,3],[2,3],[3],[4,5],[5]]"},
		{"(WITH RECURSIVE r AS (SELECT x AS n UNION ALL SELECT r.n + 1 AS n FROM r WHERE r.n < 4) " +
			"SELECT RAW q.n FROM r AS q)", "[1,2,3] AS x", "[[1,2,3,4],[2,3,4],[3,4]]"},
		{"(WITH RECURSIVE r AS (SELECT 1 AS n UNION ALL SELECT r.n + x AS n FROM r WHERE r.n < 4) " +
			"SELECT RAW r.n FROM r)", "[1,2,3] AS x", "[[1,2,3,4],[1,3,5],[1,4]]"},
		{"(WITH RECURSIVE r AS (SELECT 1 AS n UNION ALL SELECT r.n + 1 AS n FROM r WHERE r.n < 3) " +
			"SELECT RAW r.n FROM r)", "[1,2] AS x", "[[1,2,3],[1,2,3]]"},
		// two levels up
		{"(SELECT RAW (WITH RECURSIVE r AS (SELECT x AS n UNION ALL SELECT r.n + y AS n FROM r WHERE r.n < 4) " +
			"SELECT RAW r.n FROM r) FROM [1,2] AS y)", "[1,2] AS x", "[[[1,2,3,4],[1,3,5]],[[2,3,4],[2,4]]]"},
		// a subquery or another WITH in a part
		{"(WITH RECURSIVE r AS (SELECT 1 AS n UNION ALL SELECT r.n + 1 AS n FROM r " +
			"WHERE r.n IN (SELECT RAW v FROM [1,2,3] AS v WHERE v <= x)) SELECT RAW r.n FROM r)", "[1,2,3] AS x",
			"[[1,2],[1,2,3],[1,2,3,4]]"},
		{"(WITH RECURSIVE r AS ((WITH RECURSIVE i AS (SELECT x AS m UNION ALL SELECT i.m + 1 AS m FROM i WHERE i.m < 3) " +
			"SELECT i.m AS n FROM i) UNION ALL SELECT r.n + 10 AS n FROM r WHERE r.n < 10) SELECT RAW r.n FROM r)", "[1,2,3] AS x",
			"[[1,2,3,11,12,13],[2,3,12,13],[3,13]]"},
		{"(WITH RECURSIVE a AS (SELECT x AS n UNION ALL SELECT a.n + 1 AS n FROM a WHERE a.n < 3), " +
			"b AS (SELECT a.n FROM a UNION ALL SELECT b.n * 10 AS n FROM b WHERE b.n < 5) SELECT RAW b.n FROM b)", "[1,2,3] AS x",
			"[[1,2,3,10,20,30],[2,3,20,30],[3,30]]"},
		// an arm of a set operation with a correlated subquery
		{"((SELECT RAW v FROM [1,2,3] AS v WHERE v IN (SELECT RAW x)) INTERSECT (SELECT RAW v FROM [2,3] AS v))", "[1,2,3] AS x", "[[],[2],[3]]"},
	} {
		stmt := strings.ReplaceAll("SELECT "+c.subq+" AS s FROM "+c.from, "EMP", emp)
		for how, rr := range map[string]*RunResult{"direct": Run(qc, true, stmt, nil, nil, _NAMESPACE), "decoded": runDecoded(qc, stmt)} {
			if rr.Err != nil {
				t.Errorf("%s: %s: %v", how, c.subq, rr.Err)
			} else if got, _ := json.Marshal(resultField(rr, "s")); string(got) != c.want {
				t.Errorf("%s: %s: got %s, want %s", how, c.subq, got, c.want)
			}
		}
	}
}
