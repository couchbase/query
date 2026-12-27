//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"testing"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/plan"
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
