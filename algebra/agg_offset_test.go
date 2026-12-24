//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package algebra

import (
	"testing"

	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/value"
)

// Memory must not depend on the offset, only on the rows. Limits are small to not exhaust memory when it fails
func TestWindowOffsetAllocation(t *testing.T) {
	item := value.NewAnnotatedValue(map[string]interface{}{"x": 1})
	aggs := map[string]func(expression.Expressions) Aggregate{
		"lag":       func(ops expression.Expressions) Aggregate { return NewLag(ops, 0, nil, nil) },
		"lead":      func(ops expression.Expressions) Aggregate { return NewLead(ops, 0, nil, nil) },
		"nth_value": func(ops expression.Expressions) Aggregate { return NewNthValue(ops, 0, nil, nil) },
	}
	for name, newAgg := range aggs {
		for _, offset := range []int{1, 2, _INITIAL_LIST_SIZE + 1, 100000} {
			agg := newAgg(expression.Expressions{expression.NewIdentifier("x"), expression.NewConstant(offset)})
			val, err := agg.Default(item, nil)
			if err != nil {
				t.Fatalf("%s(%d): %v", name, offset, err)
			}
			list, err := getList(val)
			if err != nil {
				t.Fatalf("%s(%d): %v", name, offset, err)
			}
			if c := cap(list.Values()); c > _INITIAL_LIST_SIZE {
				t.Errorf("%s(%d): list capacity is %d", name, offset, c)
			}
		}
	}
}
