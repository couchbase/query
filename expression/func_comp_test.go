//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"testing"

	"github.com/couchbase/query/value"
)

// MB-76032: GREATEST and LEAST skip NULL and MISSING arguments, so they do not propagate
// NULL or MISSING: GREATEST(t.b, 0) is 0 when t.b is MISSING. Their value is not known
// while an argument is not constant, even when another argument is MISSING or NULL.
func TestGreatestLeastNullMissing(t *testing.T) {
	b := NewField(NewIdentifier("t"), NewFieldName("b", false))
	zero := NewConstant(0)

	cases := []struct {
		name string
		expr Expression
		want value.Value // nil: not known
	}{
		{"GREATEST with MISSING and a field", NewGreatest(MISSING_EXPR, b), nil},
		{"LEAST with a field and NULL", NewLeast(b, NULL_EXPR), nil},
		{"GREATEST with MISSING and a constant", NewGreatest(MISSING_EXPR, zero), value.ZERO_NUMBER},
		{"LEAST with NULL and a constant", NewLeast(NULL_EXPR, zero), value.ZERO_NUMBER},
		{"GREATEST with NULL and MISSING", NewGreatest(NULL_EXPR, MISSING_EXPR), value.NULL_VALUE},
		{"LEAST with MISSING only", NewLeast(MISSING_EXPR, MISSING_EXPR), value.NULL_VALUE},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.expr.PropagatesMissing() || c.expr.PropagatesNull() {
				t.Errorf("propagates MISSING (%v) or NULL (%v)", c.expr.PropagatesMissing(), c.expr.PropagatesNull())
			}
			got := c.expr.Value()
			if c.want == nil {
				if got != nil {
					t.Errorf("got %v, want not known", got)
				}
				return
			}
			if got == nil || !got.Equals(c.want).Truth() && !(got.Type() == value.NULL && c.want.Type() == value.NULL) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}

	// on a document without b
	item := value.NewValue(map[string]interface{}{"t": map[string]interface{}{}})
	for _, expr := range []Expression{NewGreatest(b, zero), NewLeast(b, zero)} {
		v, err := expr.Evaluate(item, nil)
		if err != nil || !v.Equals(value.ZERO_NUMBER).Truth() {
			t.Errorf("%s on %v: got %v (%v), want 0", expr, item, v, err)
		}
	}
}
