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
	"github.com/couchbase/query/value"
)

// The sort removes the covers of its rows, but not the ones of the outer row: they are used after an early order.
func TestOrderKeepsOuterCovers(t *testing.T) {
	outer := value.NewAnnotatedValue(map[string]interface{}{})
	outer.SetCover("outer", value.NewValue(1))

	terms := algebra.SortTerms{algebra.NewSortTerm(expression.NewIdentifier("x"), nil, nil)}
	context := &Context{}
	for _, parent := range []value.Value{outer, nil} {
		order, err := NewOrder(plan.NewOrder(algebra.NewOrder(terms), 0, nil, nil, 0, 0, 0, 0, true, false), context, nil)
		if err != nil {
			t.Fatalf("order: %v", err)
		}
		row := value.NewAnnotatedValue(value.NewScopeValue(map[string]interface{}{"x": 1}, parent))
		if parent != nil {
			row.InheritCovers(parent)
		}
		row.SetCover("inner", value.NewValue(2))

		order.setupTerms(parent, context)
		order.makeMinimal(row, context)

		if v := row.GetCover("inner"); v != nil && v.Type() != value.MISSING {
			t.Errorf("cover of the row itself not removed: %v", v)
		}
		if parent != nil {
			if v := row.GetCover("outer"); v == nil || !v.Equals(value.NewValue(1)).Truth() {
				t.Errorf("cover of the outer row: %v", v)
			}
		}
		order.releaseValues()
		if order.parent != nil {
			t.Errorf("outer row not released")
		}
	}
}
