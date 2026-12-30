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

// Values of UNNEST are annotated: the result must be the same as for the plain number.
func TestAnnotatedNumberOptions(t *testing.T) {
	evaluate := func(f func(options Expression) Expression, name string, n value.Value) value.Value {
		item := value.NewValue(map[string]interface{}{"n": n})
		options := NewObjectConstruct(map[Expression]Expression{
			NewConstant("algorithm"): NewConstant("crc32"),
			NewConstant(name):        NewIdentifier("n"),
		})
		rv, err := f(options).Evaluate(item, nil)
		if err != nil {
			t.Fatalf("%s: unexpected error %v", name, err)
		}
		return rv
	}
	mask := func(options Expression) Expression {
		return NewMask(NewConstant("4111111111111111"), options)
	}
	hashbytes := func(options Expression) Expression {
		return NewHashbytes(NewConstant("abc"), options)
	}

	for _, n := range []interface{}{4, 4.0, "0x82f63b78"} {
		v := value.NewValue(n)
		for name, f := range map[string]func(Expression) Expression{"anchor": mask, "polynomial": hashbytes} {
			expected := evaluate(f, name, v)
			if actual := evaluate(f, name, value.NewAnnotatedValue(v)); !actual.EquivalentTo(expected) ||
				actual.Type() != value.STRING {
				t.Errorf("%s %v: expected %v, actual %v", name, n, expected, actual)
			}
		}
	}
}
