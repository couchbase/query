//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package execution

import (
	"sync"
	"testing"

	"github.com/couchbase/query/parser/n1ql"
)

// MB-76686
func TestFilterNeedsReeval(t *testing.T) {
	cases := []struct {
		filter string
		reeval bool
	}{
		{"b % 5000 = 7", false},
		{"b.k = 1 AND b.s = \"a\"", false},
		{"ANY v IN b.l SATISFIES v = 1 END", false},
		{"ARRAY v FOR v IN b.l WHEN v > 1 END = [2]", false},
		{"ANY v IN b.l, w IN v SATISFIES w = 1 END", false},
		{"OBJECT n:v FOR n:v IN b END = {}", false},
		{"$p = b AND ?  = b", false},
		{"b = o.n", true},
		{"b = x", true},
		{"b.k = o.n AND b.s = \"a\"", true},
		{"ANY v IN b.l SATISFIES v = x END", true},
		{"ANY v IN x SATISFIES v = b END", true},
		{"ANY v IN v SATISFIES v = b END", true}, // the binding expression v is not the variable v
		{"ANY v IN b.l SATISFIES v = 1 END AND v = b", true},
		{"b = RANDOM()", true},
		{"b IN (SELECT RAW 1)", true},
	}
	for _, c := range cases {
		expr, err := n1ql.ParseExpression(c.filter)
		if err != nil {
			t.Fatalf("%s: %v", c.filter, err)
		}
		if r := filterNeedsReeval(expr, "b"); r != c.reeval {
			t.Errorf("%s: expected %v, got %v", c.filter, c.reeval, r)
		}
	}

	// the filter belongs to the plan, which can be shared by concurrent executions
	expr, err := n1ql.ParseExpression("ANY v IN b.l SATISFIES v = o.n END AND LOWER(b.s) = \"a\"")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if !filterNeedsReeval(expr, "b") {
					t.Error("expected true")
					return
				}
			}
		}()
	}
	wg.Wait()
}
