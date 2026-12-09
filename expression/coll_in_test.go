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

// MB-76036: NULL IN [] is FALSE, so IN (and WITHIN) must not propagate NULL for a second
// operand that may be an empty collection, nor constant fold to NULL
func TestInWithinPropagatesNull(t *testing.T) {
	null := func() Expression { return NewConstant(value.NULL_VALUE) }
	array := func(vals ...interface{}) Expression { return NewConstant(vals) }
	field := func() Expression { return NewField(NewIdentifier("t"), NewFieldName("x", false)) }
	arr := func() Expression { return NewField(NewIdentifier("t"), NewFieldName("arr", false)) }

	cases := []struct {
		name     string
		expr     Expression
		propNull bool
		value    value.Value // constant folded value, nil if not constant
	}{
		{"NULL IN []", NewIn(null(), array()), false, value.FALSE_VALUE},
		{"NOT (NULL IN [])", NewNot(NewIn(null(), array())), false, value.TRUE_VALUE},
		{"NULL IN [1]", NewIn(null(), array(1)), true, value.NULL_VALUE},
		{"NULL IN NULL", NewIn(null(), null()), true, value.NULL_VALUE},
		{"t.x IN []", NewIn(field(), array()), false, nil},
		{"t.x IN [1, 2]", NewIn(field(), array(1, 2)), true, nil},
		{"t.x IN t.arr", NewIn(field(), arr()), false, nil},
		{"NOT (t.x IN t.arr)", NewNot(NewIn(field(), arr())), false, nil},
		{"NULL WITHIN []", NewWithin(null(), array()), false, value.FALSE_VALUE},
		{"NULL WITHIN {}", NewWithin(null(), NewConstant(map[string]interface{}{})), false,
			value.FALSE_VALUE},
		{"NULL WITHIN [[]]", NewWithin(null(), array([]interface{}{})), true, value.NULL_VALUE},
		{"t.x WITHIN [1]", NewWithin(field(), array(1)), true, nil},
		{"t.x WITHIN t.arr", NewWithin(field(), arr()), false, nil},
	}

	for _, c := range cases {
		if propNull := c.expr.PropagatesNull(); propNull != c.propNull {
			t.Errorf("%s: PropagatesNull() = %v, expected %v", c.name, propNull, c.propNull)
		}
		if !c.expr.PropagatesMissing() {
			t.Errorf("%s: PropagatesMissing() = false, expected true", c.name)
		}
		val := c.expr.Value()
		if (val == nil) != (c.value == nil) || (val != nil && !val.EquivalentTo(c.value)) {
			t.Errorf("%s: Value() = %v, expected %v", c.name, val, c.value)
		}
	}
}
