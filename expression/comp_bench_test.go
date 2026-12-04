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

func BenchmarkComparison(b *testing.B) {
	item := value.NewValue(map[string]any{
		"i": int64(1000), "j": int64(2000), "f": 10.5,
		"s": "customer_0042", "t": "customer_0099",
		"a": []any{int64(1), int64(2)}, "b": []any{int64(1), int64(3)},
		"n": nil,
	})
	id := NewIdentifier
	for _, c := range []struct {
		name string
		e    Expression
		want value.Value
	}{
		{"lt_int", NewLT(id("i"), id("j")), value.TRUE_VALUE},
		{"lt_float", NewLT(id("f"), NewConstant(int64(20))), value.TRUE_VALUE},
		{"lt_str", NewLT(id("s"), id("t")), value.TRUE_VALUE},
		{"le_int", NewLE(id("i"), NewConstant(int64(1000))), value.TRUE_VALUE},
		{"gt_int", NewGT(id("j"), id("i")), value.TRUE_VALUE},
		{"ge_str", NewGE(id("t"), id("s")), value.TRUE_VALUE},
		{"between_int", NewBetween(id("i"), NewConstant(int64(500)), NewConstant(int64(1500))), value.TRUE_VALUE},
		{"between_str", NewBetween(id("s"), NewConstant("customer_0000"), NewConstant("customer_0050")), value.TRUE_VALUE},
		{"lt_array", NewLT(id("a"), id("b")), value.TRUE_VALUE},
		{"lt_null", NewLT(id("i"), id("n")), value.NULL_VALUE},
		{"lt_missing", NewLT(id("i"), id("zz")), value.MISSING_VALUE},
	} {
		b.Run(c.name, func(b *testing.B) {
			// Without this check a wrong operand name would time the wrong path.
			if v, err := c.e.Evaluate(item, nil); err != nil || v.Type() != c.want.Type() || v.Truth() != c.want.Truth() {
				b.Fatalf("got %v (%v), want %v", v, err, c.want)
			}
			b.ReportAllocs()
			for b.Loop() {
				c.e.Evaluate(item, nil)
			}
		})
	}
}
