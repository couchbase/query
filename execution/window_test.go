//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package execution

import (
	"testing"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/plan"
)

// Plan is shared by all executions of prepared statement. Aggregates that keep state while evaluating must not be shared
func TestWindowAggregateState(t *testing.T) {
	wTerm := algebra.NewWindowTerm("", nil, nil, nil, false)
	x := expression.NewIdentifier("x")
	two := expression.NewConstant(2)
	planAggs := algebra.Aggregates{
		algebra.NewNtile(expression.Expressions{two}, 0, nil, wTerm),
		algebra.NewLag(expression.Expressions{x, two}, 0, nil, wTerm),
		algebra.NewLead(expression.Expressions{x, two}, 0, nil, wTerm),
		algebra.NewNthValue(expression.Expressions{x, two}, 0, nil, wTerm),
	}

	context := &Context{}
	planOp := plan.NewWindowAggregate(planAggs, 0, 0, 0, 0)
	op1 := NewWindowAggregate(planOp, context)
	op2 := NewWindowAggregate(planOp, context)
	if !op1.setupTerms(nil) || !op2.setupTerms(nil) {
		t.Fatalf("setupTerms failed")
	}
	for i, agg := range planAggs {
		a1, a2 := op1.aggs[i], op2.aggs[i]
		if a1.agg == agg || a2.agg == agg || a1.agg == a2.agg {
			t.Errorf("%s: aggregate is shared", agg.Name())
		}
		if a1.id != agg.String() || !a1.agg.EquivalentTo(agg) {
			t.Errorf("%s: aggregate differs from the plan: %s", agg.String(), a1.agg.String())
		}
	}

	// reopen of the operator must not copy again
	aggs := op1.aggs
	if !op1.setupTerms(nil) {
		t.Fatalf("setupTerms failed")
	}
	for i, agg := range planAggs {
		if op1.aggs[i].agg != aggs[i].agg {
			t.Errorf("%s: aggregate is copied again", agg.Name())
		}
	}
}
