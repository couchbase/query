//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/datastore/mock"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/parser/n1ql"
	"github.com/couchbase/query/settings"
	"github.com/couchbase/query/util"
)

type flattenTestIndex struct {
	condTestIndex
	keys expression.Expressions
}

func (this *flattenTestIndex) RangeKey() expression.Expressions { return this.keys.Copy() }
func (this *flattenTestIndex) RangeKey2() datastore.IndexKeys {
	rv := make(datastore.IndexKeys, 0, len(this.keys))
	for _, k := range this.keys {
		rv = append(rv, &datastore.IndexKey{Expr: k.Copy()})
	}
	return rv
}

// Implicit cover by a FLATTEN_KEYS index: the DISTINCT scan keeps one element of a document,
// it must be one that satisfies the ANY
func TestImplicitAnyInScan(t *testing.T) {
	const from = "SELECT META(r).id FROM [{'x':1}] AS o "
	const like = "ANY i IN r.items SATISFIES i.name LIKE '%en' END"
	const pen = "ANY i IN r.items SATISFIES i.name = 'pen' END"
	const qty = "ANY i IN r.items SATISFIES i.qty = 1 END"

	cases := []struct {
		stmt    string
		covered bool
	}{
		// the ANY is in the filter of the index scan
		{"SELECT META(r).id FROM b0 AS r WHERE r.k = 77 AND " + like, true},
		{from + "JOIN b0 AS r ON r.k = 77 AND " + like, true},
		{from + "LEFT JOIN b0 AS r ON r.k = 77 WHERE " + like, true}, // becomes an inner join
		// inner side of an outer join: no filter
		{from + "LEFT JOIN b0 AS r ON r.k = 77 AND " + like, false},
		// exact spans
		{from + "LEFT JOIN b0 AS r ON r.k = 77 AND " + pen, true},
		// not in the filter: a subquery, or a volatile function
		{"SELECT META(r).id FROM b0 AS r WHERE ANY i IN r.items SATISFIES i.name LIKE '%en' AND 1 IN (SELECT RAW 1) END", false},
		{"SELECT META(r).id FROM b0 AS r WHERE ANY i IN r.items SATISFIES i.name LIKE '%en' AND RANDOM() < 2 END", false},
		// join condition: evaluated after the scan
		{"SELECT META(r).id FROM [2] AS o JOIN b0 AS r ON r.k = 77 AND " +
			"ANY i IN r.items SATISFIES i.name LIKE '%en' AND i.qty < o END", false},
		// two clauses
		{"SELECT META(r).id FROM b0 AS r LEFT JOIN [{'x':1}] AS o ON o.x = 1 AND " + qty + " WHERE " + pen, false},
		{"SELECT META(r).id FROM b0 AS r LEFT JOIN [{'x':1}] AS o ON o.x = 1 AND " + pen + " WHERE " + pen, true},
		{from + "LEFT JOIN b0 AS r ON r.k = 77 AND " + pen + " WHERE META(r).id IS MISSING OR " + qty, false},
	}

	mockStore, err := mock.NewDatastore("mock:keyspaces=2")
	if err != nil {
		t.Fatalf("mock datastore: %v", err)
	}
	index := &flattenTestIndex{condTestIndex: condTestIndex{name: "ix_flatten"}}
	for _, k := range []string{"ALL ARRAY FLATTEN_KEYS(i.name, i.qty) FOR i IN items END", "k"} {
		key, err := n1ql.ParseExpression(k)
		if err != nil {
			t.Fatalf("%s: parse: %v", k, err)
		}
		index.keys = append(index.keys, key)
	}
	store := &condTestStore{Datastore: mockStore, indexes: []datastore.Index{index}}
	origStore := datastore.GetDatastore()
	datastore.SetDatastore(store)
	defer datastore.SetDatastore(origStore)

	for _, c := range cases {
		stmt, err := n1ql.ParseStatement2(c.stmt, "p0", "")
		if err != nil {
			t.Fatalf("%s: parse: %v", c.stmt, err)
		}
		var context PrepareContext
		NewPrepareContext(&context, "", "", nil, nil, datastore.INDEX_API_MAX, util.DEF_N1QL_FEAT_CTRL,
			false, false, nil, nil, datastore.NULL_QUERY_CONTEXT, false,
			settings.PS_MODE_OFF, settings.PS_ERROR_MODERATE, datastore.UNBOUNDED)
		qp, _, err, _ := Build(stmt, store, nil, "p0", false, false, false, &context)
		if err != nil {
			t.Fatalf("%s: build: %v", c.stmt, err)
		}
		b, err := json.Marshal(qp.PlanOp())
		if err != nil {
			t.Fatalf("%s: %v", c.stmt, err)
		}
		plan := string(b)
		if !strings.Contains(plan, "ix_flatten") {
			t.Errorf("%s: index not used: %s", c.stmt, plan)
		} else if covered := strings.Contains(plan, "\"covers\""); covered != c.covered {
			t.Errorf("%s: covered %v, want %v: %s", c.stmt, covered, c.covered, plan)
		}
	}
}
