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

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/datastore/mock"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/parser/n1ql"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/settings"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

type testCoveringScan struct {
	plan.CoveringOperator
	covers expression.Covers
}

func (this *testCoveringScan) Covers() expression.Covers                       { return this.covers }
func (this *testCoveringScan) FilterCovers() map[*expression.Cover]value.Value { return nil }
func (this *testCoveringScan) ImplicitArrayKey() *expression.All               { return nil }
func (this *testCoveringScan) GroupAggs() *plan.IndexGroupAggregates           { return nil }

func subqCoverPointsExpr() expression.Expression {
	return expression.NewField(expression.NewIdentifier("t"), expression.NewFieldName("points", false))
}

// MB-76603: the ORDER BY of a subquery in FROM is planned on top of the subselect (VisitSelect);
// when the cover transformation of the subquery is deferred (join enumeration), the Order
// operator must be transformed along with the operator of the subselect
func TestSubqCoveringOrder(t *testing.T) {
	scan := &testCoveringScan{
		covers: expression.Covers{expression.NewCover(subqCoverPointsExpr()), expression.NewCover(expression.NewField(
			expression.NewIdentifier("t"), expression.NewFieldName("player", false)))},
	}
	sub := &algebra.Subselect{}
	subOp := plan.NewSequence()
	order := plan.NewOrder(algebra.NewOrder(algebra.SortTerms{algebra.NewSortTerm(subqCoverPointsExpr(),
		expression.TRUE_EXPR, nil)}), 0, nil, nil, -1.0, -1.0, -1, -1.0, true, true)

	this := &builder{
		subqCoveringInfo: map[*algebra.Subselect]CoveringSubqInfo{
			sub: &coveringSubqInfo{
				subqTermPlans: []*subqTermPlan{&subqTermPlan{
					op:            subOp,
					flags:         _SUBQPLAN_JOIN_ENUM,
					coveringScans: []plan.CoveringOperator{scan},
				}},
			},
		},
	}

	// an Order for another subselect plan is not recorded
	this.addSubqCoveringOrder(sub, plan.NewSequence(), order)
	if ops := this.subqCoveringInfo[sub].SubqTermPlans()[0].Operators(); len(ops) != 1 {
		t.Fatalf("Order recorded for another plan: %v", ops)
	}

	this.addSubqCoveringOrder(sub, subOp, order)
	err := this.CoverSubSelect(sub, false)
	if err != nil {
		t.Fatalf("CoverSubSelect: %v", err)
	}
	if _, ok := order.Terms()[0].Expression().(*expression.Cover); !ok {
		t.Errorf("ORDER BY term not covered: %v", order.Terms()[0].Expression())
	}
}

// A subquery before a join can have a keyspace with the same alias as the joined one, and must not use its covering index
func TestSubqSameAliasCover(t *testing.T) {
	mockStore, err := mock.NewDatastore("mock:keyspaces=2")
	if err != nil {
		t.Fatalf("mock datastore: %v", err)
	}
	key, err1 := n1ql.ParseExpression("c1")
	if err1 != nil {
		t.Fatal(err1)
	}
	store := &condTestStore{Datastore: mockStore, indexes: []datastore.Index{&condTestIndex{name: "ix1", key: key}}}
	origStore := datastore.GetDatastore()
	datastore.SetDatastore(store)
	defer datastore.SetDatastore(origStore)

	const keys = "(SELECT RAW c.c1 FROM b1 AS c WHERE c.n > 3 AND META(c).id > '')"
	for _, s := range []string{
		"SELECT META(p).id AS pid, META(c).id AS cid FROM b1 AS p USE KEYS " + keys + " JOIN b0 AS c ON KEY c.c1 FOR p",
		"SELECT META(p).id AS pid, META(c).id AS cid FROM b1 AS p USE KEYS " + keys + " LEFT JOIN b0 AS c ON KEY c.c1 FOR p",
		"SELECT META(p).id AS pid, META(c).id AS cid FROM b1 AS p USE KEYS " + keys + " JOIN b0 AS c ON c.c1 = META(p).id",
		"SELECT META(p).id AS pid, META(c).id AS cid FROM b1 AS p USE KEYS ARRAY_DISTINCT(" + keys + ") " +
			"JOIN b0 AS c ON c.c1 = META(p).id",
		// correlated with another keyspace
		"SELECT META(p).id AS pid, META(c).id AS cid FROM b1 AS p JOIN b1 AS q ON KEYS (SELECT RAW c.c1 FROM b1 AS c WHERE c.n = p.n) " +
			"JOIN b0 AS c ON KEY c.c1 FOR q",
		"SELECT s.c1 AS i, META(c).id AS cid FROM (SELECT c.c1 FROM b1 AS c WHERE c.c1 > 3) AS s JOIN b0 AS c ON c.c1 = s.c1",
		"SELECT s.c1 AS i, META(c).id AS cid FROM (SELECT c.c1 FROM b1 AS c WHERE c.c1 > 3 GROUP BY c.c1) AS s " +
			"LEFT JOIN b0 AS c ON c.c1 = s.c1",
	} {
		stmt, err := n1ql.ParseStatement2(s, "p0", "")
		if err != nil {
			t.Fatalf("%s: parse: %v", s, err)
		}
		var context PrepareContext
		NewPrepareContext(&context, "", "", nil, nil, datastore.INDEX_API_MAX, util.DEF_N1QL_FEAT_CTRL,
			false, false, nil, nil, datastore.NULL_QUERY_CONTEXT, false, settings.PS_MODE_OFF,
			settings.PS_ERROR_MODERATE, datastore.UNBOUNDED)
		qp, _, err, _ := Build(stmt, store, nil, "p0", false, false, false, &context)
		if err != nil {
			t.Fatalf("%s: build: %v", s, err)
		}
		bytes, err := json.Marshal(qp.PlanOp())
		if err != nil {
			t.Fatalf("%s: marshal: %v", s, err)
		}
		p := string(bytes)
		if !strings.Contains(p, "\"ix1\"") || !strings.Contains(p, "\"covers\"") {
			t.Errorf("%s: expected the covering index ix1: %s", s, p)
		}
		if strings.Contains(s, "AS s ") {
			if !strings.Contains(p, "\"(`c`.`c1`)\"") {
				t.Errorf("%s: subquery in FROM uses the covers of the other keyspace: %s", s, p)
			}
			continue
		}
		subq := p[strings.Index(p, "(select raw"):]
		subq = subq[:strings.Index(subq, "\"")]
		if strings.Contains(subq, "cover") {
			t.Errorf("%s: subquery uses the covers of the other keyspace: %s", s, subq)
		}
	}
}
