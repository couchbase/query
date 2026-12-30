//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package algebra

import (
	"math"
	"testing"

	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/value"
)

// Values of UNNEST are annotated: the result must be the same as for plain numbers.
func TestAggregateAnnotatedNumbers(t *testing.T) {
	operands := expression.Expressions{expression.NewIdentifier("n")}
	for _, name := range []string{"median", "stddev", "stddev_pop", "stddev_samp", "variance", "var_pop", "var_samp",
		"sum", "avg", "countn"} {
		for _, flags := range []uint32{0, AGGREGATE_DISTINCT} {
			for _, numbers := range [][]interface{}{{1}, {1, 2}, {5, 1, 2}, {4, 1.5, 3, 2, 9, 7}} {
				var results [2]value.Value
				for i := range results {
					a, _ := GetAggregate(name, flags&AGGREGATE_DISTINCT != 0, false, false)
					if a == nil {
						t.Fatalf("%s: no aggregate", name)
					}
					agg := a.Constructor()(operands...).(Aggregate)
					agg.SetAggregateModifiers(flags, nil, nil)
					part, err := agg.Default(nil, nil)
					for _, n := range numbers {
						v := value.NewValue(n)
						if i == 1 {
							v = value.NewAnnotatedValue(v)
						}
						if err == nil {
							item := value.NewAnnotatedValue(map[string]interface{}{"n": v})
							part, err = agg.CumulateInitial(item, part, nil)
							if err == nil {
								part.Track() // as the group operator does
							}
						}
						v.Recycle() // as the row is, before the final step
					}
					if err == nil {
						results[i], err = agg.ComputeFinal(part, nil)
					}
					if err != nil {
						t.Fatalf("%s %v: unexpected error %v", name, numbers, err)
					}
				}
				// order of the DISTINCT values is random, so is the rounding
				if results[0].Type() != value.NUMBER || results[1].Type() != value.NUMBER {
					if results[0].Type() != results[1].Type() {
						t.Errorf("%s %v: expected %v, actual %v", name, numbers, results[0], results[1])
					}
				} else if d := value.AsNumberValue(results[0]).Float64() - value.AsNumberValue(results[1]).Float64(); math.Abs(d) > 1e-9 {
					t.Errorf("%s %v: expected %v, actual %v", name, numbers, results[0], results[1])
				}
			}
		}
	}
}
