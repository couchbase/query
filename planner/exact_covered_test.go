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
	"fmt"
	"strings"
	"testing"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/datastore/mock"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/parser/n1ql"
	"github.com/couchbase/query/settings"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

// A predicate term covered only through the index condition must be implied by the index
// condition for exact spans (MB-76642), which includes a term that is a constant TRUE with the
// known values of the index condition fields (e.g. size + 1 = 8 for an index WHERE size = 7)
func TestExactCovered(t *testing.T) {
	parse := func(s string) expression.Expression {
		expr, err := n1ql.ParseExpression(s)
		if err != nil {
			t.Fatalf("%s: parse: %v", s, err)
		}
		return expr
	}

	cases := []struct {
		cond  string
		pred  string
		exact bool
	}{
		{"d.size = 7", "d.c1 > 1 AND d.size = 7", true},
		{"d.size = 7", "d.c1 > 1 AND d.size = 7 AND d.size + 1 = 8", true},
		{"d.size = 7", "d.c1 > 1 AND d.size = 7 AND d.size + 1 = 9", false},
		{"d.size = 7", "d.c1 > 1 AND d.size = 7 AND d.size = 8", false},
		{"d.brand = 'adidas' AND d.size = 7",
			"d.c1 > 1 AND d.brand = 'adidas' AND d.size = 7 AND d.brand || TO_STRING(d.size) = 'adidas7'", true},
		{"d.brand = 'adidas' AND d.size = 7",
			"d.c1 > 1 AND d.brand = 'adidas' AND d.size = 7 AND d.brand || TO_STRING(d.size) = 'adidas8'", false},
		// NULL or MISSING is not TRUE
		{"d.size IS NULL", "d.c1 > 1 AND d.size IS NULL AND d.size + 1 = 8", false},
		// not constant: MISSING, not TRUE, if d.c2 is MISSING
		{"d.size IS NULL", "d.c1 > 1 AND d.size IS NULL AND (d.size + d.c2) IS NULL", false},
		{"d.size = 7", "d.c1 > 1 AND d.size = 7 AND d.size + d.c2 = 8", false},
		{"d.size = 7", "d.c1 > 1 AND d.size = 7 AND d.size > RANDOM()", false},
	}

	for _, c := range cases {
		cond := parse(c.cond)
		pred := parse(c.pred)
		idxKeys := datastore.IndexKeys{
			&datastore.IndexKey{Expr: parse("d.c1")},
			&datastore.IndexKey{Expr: parse("d.c2")},
		}
		entry := &indexEntry{
			idxSargKeys: idxKeys,
			sargKeys:    expression.Expressions{idxKeys[0].Expr, idxKeys[1].Expr},
			cond:        cond,
			origCond:    cond.Copy(),
		}
		// index keys, and expressions of the index condition
		exprs := entry.sargKeys.Copy()
		for c, _ := range cond.FilterExpressionCovers(make(map[expression.Expression]value.Value)) {
			exprs = append(exprs, c)
		}
		if !expression.IsCovered(pred, "d", exprs, false) {
			t.Fatalf("%s: not covered by index WHERE %s", c.pred, c.cond)
		}

		predStr := pred.String()
		b := &builder{}
		if exact := b.exactCovered(entry, pred, "d", exprs, false); exact != c.exact {
			t.Errorf("index WHERE %s, predicate %s: expected %v, got %v", c.cond, c.pred, c.exact, exact)
		}
		// the predicate is used after this check
		if pred.String() != predStr {
			t.Errorf("predicate modified: from %s to %s", predStr, pred.String())
		}
	}
}

// mock datastore with partial indexes on keyspace b0 (primary index only on other keyspaces)

type condTestStore struct {
	datastore.Datastore
	indexes []datastore.Index
}

func (this *condTestStore) NamespaceByName(name string) (datastore.Namespace, errors.Error) {
	ns, err := this.Datastore.NamespaceByName(name)
	return &condTestNamespace{ns, this}, err
}

func (this *condTestStore) NamespaceById(id string) (datastore.Namespace, errors.Error) {
	return this.NamespaceByName(id)
}

type condTestNamespace struct {
	datastore.Namespace
	store *condTestStore
}

func (this *condTestNamespace) KeyspaceByName(name string) (datastore.Keyspace, errors.Error) {
	ks, err := this.Namespace.KeyspaceByName(name)
	if err != nil || name != "b0" {
		return ks, err
	}
	return &condTestKeyspace{ks, this.store}, nil
}

func (this *condTestNamespace) KeyspaceById(id string) (datastore.Keyspace, errors.Error) {
	return this.KeyspaceByName(id)
}

type condTestKeyspace struct {
	datastore.Keyspace
	store *condTestStore
}

func (this *condTestKeyspace) Indexer(name datastore.IndexType) (datastore.Indexer, errors.Error) {
	indexer, err := this.Keyspace.Indexer(name)
	return &condTestIndexer{indexer, this.store}, err
}

func (this *condTestKeyspace) Indexers() ([]datastore.Indexer, errors.Error) {
	indexer, err := this.Indexer(datastore.GSI)
	return []datastore.Indexer{indexer}, err
}

type condTestIndexer struct {
	datastore.Indexer
	store *condTestStore
}

func (this *condTestIndexer) Indexes() ([]datastore.Index, errors.Error) {
	return this.store.indexes, nil
}

func (this *condTestIndexer) PrimaryIndexes() ([]datastore.PrimaryIndex, errors.Error) {
	return nil, nil
}

type condTestIndex struct {
	datastore.Index3
	name string
	key  expression.Expression
	cond expression.Expression
}

func (this *condTestIndex) BucketId() string                { return "" }
func (this *condTestIndex) ScopeId() string                 { return "" }
func (this *condTestIndex) KeyspaceId() string              { return "b0" }
func (this *condTestIndex) Id() string                      { return this.name }
func (this *condTestIndex) Name() string                    { return this.name }
func (this *condTestIndex) Type() datastore.IndexType       { return datastore.GSI }
func (this *condTestIndex) Indexer() datastore.Indexer      { return nil }
func (this *condTestIndex) SeekKey() expression.Expressions { return nil }
func (this *condTestIndex) IsPrimary() bool                 { return false }
func (this *condTestIndex) RangeKey() expression.Expressions {
	return expression.Expressions{this.key.Copy()}
}
func (this *condTestIndex) RangeKey2() datastore.IndexKeys {
	return datastore.IndexKeys{&datastore.IndexKey{Expr: this.key.Copy()}}
}
func (this *condTestIndex) Condition() expression.Expression {
	return expression.Copy(this.cond)
}
func (this *condTestIndex) State() (datastore.IndexState, string, errors.Error) {
	return datastore.ONLINE, "", nil
}
func (this *condTestIndex) PartitionKeys() (*datastore.IndexPartition, errors.Error) {
	return nil, nil
}

// plans of queries using partial indexes on b0(c1)
func TestIndexCondValuesPlan(t *testing.T) {
	const count = "index_group_aggs"
	const limit = "\"limit\":"

	cases := []struct {
		conds    []string // index conditions
		stmt     string
		contains []string
		excludes []string
	}{
		// a subquery cannot be copied, it must not be modified while checking for exact spans
		{[]string{"size = 7", "size = 8"},
			"SELECT META(d).id FROM b0 AS d WHERE (d.size = 7 OR d.size = 8) AND d.c1 > 1 " +
				"AND EXISTS (SELECT 1 FROM b1 AS e WHERE e.x = d.size)",
			[]string{"\"Filter\"", "exists", "`size`"}, []string{"(`e`.`x`) = 7", "(`e`.`x`) = 8"}},
		{[]string{"size = 7"},
			"SELECT COUNT(*) FROM b0 AS d WHERE d.size = 7 AND d.c1 > 1 " +
				"AND EXISTS (SELECT 1 FROM b1 AS e WHERE e.x = d.size)",
			[]string{"\"Filter\"", "exists"}, []string{count, "(`e`.`x`) = 7"}},

		// TRUE with the values of the index condition
		{[]string{"size = 7"}, "SELECT COUNT(*) FROM b0 AS d WHERE d.size = 7 AND d.c1 > 1 AND d.size + 1 = 8",
			[]string{count}, nil},
		{[]string{"size = 7"}, "SELECT META(d).id FROM b0 AS d WHERE d.size = 7 AND d.c1 > 1 AND d.size + 1 = 8 LIMIT 4",
			[]string{limit}, nil},
		{[]string{"size = 7"}, "SELECT COUNT(*) FROM b0 AS d WHERE d.size = 7 AND d.c1 > 1 AND d.size + 1 = 9",
			nil, []string{count}},

		// an expression of the index condition contains another one
		{[]string{"type = 'o' AND type || cat = 'oA'"},
			"SELECT META(d).id FROM b0 AS d WHERE d.type = 'o' AND d.type || d.cat = 'oA' AND d.c1 > 1 " +
				"AND UPPER(d.type || d.cat) = 'OA' LIMIT 4",
			[]string{limit}, nil},
	}

	mockStore, err := mock.NewDatastore("mock:keyspaces=2")
	if err != nil {
		t.Fatalf("mock datastore: %v", err)
	}
	store := &condTestStore{Datastore: mockStore}
	origStore := datastore.GetDatastore()
	datastore.SetDatastore(store)
	defer datastore.SetDatastore(origStore)

	parse := func(s string) expression.Expression {
		expr, err := n1ql.ParseExpression(s)
		if err != nil {
			t.Fatalf("%s: parse: %v", s, err)
		}
		return expr
	}

	indexName := func(i int) string { return fmt.Sprintf("ix_cond%d", i) }

	for _, c := range cases {
		store.indexes = nil
		for i, cond := range c.conds {
			store.indexes = append(store.indexes,
				&condTestIndex{name: indexName(i), key: parse("c1"), cond: parse(cond)})
		}

		// repeat, the plan must not depend on the iteration order of a map
		for i := 0; i < 50; i++ {
			stmt, err := n1ql.ParseStatement2(c.stmt, "p0", "")
			if err != nil {
				t.Fatalf("%s: parse: %v", c.stmt, err)
			}
			var context PrepareContext
			NewPrepareContext(&context, "", "", nil, nil, datastore.INDEX_API_MAX, util.DEF_N1QL_FEAT_CTRL,
				false, false, nil, nil, datastore.NULL_QUERY_CONTEXT, false, settings.PS_MODE_OFF,
				settings.PS_ERROR_MODERATE, datastore.UNBOUNDED)
			qp, _, err, _ := Build(stmt, store, nil, "p0", false, false, false, &context)
			if err != nil {
				t.Fatalf("%s: build: %v", c.stmt, err)
			}
			bytes, err := json.Marshal(qp.PlanOp())
			if err != nil {
				t.Fatalf("%s: marshal: %v", c.stmt, err)
			}
			plan := string(bytes)
			ok := true
			for i := range c.conds {
				if s := indexName(i); !strings.Contains(plan, s) {
					ok = false
					t.Errorf("%s: index %s expected in plan", c.stmt, s)
				}
			}
			for _, s := range c.contains {
				if !strings.Contains(plan, s) {
					ok = false
					t.Errorf("%s: %s expected in plan", c.stmt, s)
				}
			}
			for _, s := range c.excludes {
				if strings.Contains(plan, s) {
					ok = false
					t.Errorf("%s: %s not expected in plan", c.stmt, s)
				}
			}
			if !ok {
				t.Logf("build %d: %s", i, plan)
				break
			}
		}
	}
}
