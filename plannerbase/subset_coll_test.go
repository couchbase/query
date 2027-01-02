//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package plannerbase

import (
	"testing"

	"github.com/couchbase/query/parser/n1ql"
)

// Which ANY, EVERY and ANY AND EVERY of a query imply the condition of a partial index
func TestSubsetCollPredicates(t *testing.T) {
	cases := []struct {
		pred, cond string
		subset     bool
	}{
		{"ANY v IN a SATISFIES v = 1 END", "ANY v IN a SATISFIES v = 1 END", true},
		{"ANY x IN a SATISFIES x = 1 END", "ANY v IN a SATISFIES v = 1 END", true},
		{"ANY v IN a SATISFIES v = 1 END", "ANY v WITHIN a SATISFIES v = 1 END", true},
		{"ANY v WITHIN a SATISFIES v = 1 END", "ANY v IN a SATISFIES v = 1 END", false},
		{"ANY v IN a, w IN b SATISFIES v = w END", "ANY v WITHIN a, w IN b SATISFIES v = w END", false},
		{"ANY v IN a SATISFIES v = 1 END", "ANY AND EVERY v IN a SATISFIES v = 1 END", false},
		{"EVERY v IN a SATISFIES v = 1 END", "ANY AND EVERY v IN a SATISFIES v = 1 END", false},
		{"EVERY v IN a SATISFIES v = 1 END", "EVERY v IN a SATISFIES v = 1 END", true},
		{"EVERY x IN a SATISFIES x = 1 END", "EVERY v IN a SATISFIES v = 1 END", true},
		{"EVERY v IN a SATISFIES v = 1 END", "EVERY v WITHIN a SATISFIES v = 1 END", false},
		{"ANY AND EVERY x IN a SATISFIES x = 1 END", "ANY AND EVERY v IN a SATISFIES v = 1 END", true},
		{"ANY AND EVERY v IN a SATISFIES v = 1 END", "ANY AND EVERY v WITHIN a SATISFIES v = 1 END", false},
		{"ANY AND EVERY v IN a SATISFIES v = 1 END", "ANY AND EVERY n:v IN a SATISFIES v = 1 END", false},
		// c is not a variable of the query's predicate
		{"ANY v IN a SATISFIES v.x = c.y END", "ANY c IN a SATISFIES c.x = c.y END", false},
		{"EVERY v IN a SATISFIES v.x = c.y END", "EVERY c IN a SATISFIES c.x = c.y END", false},
		{"ANY AND EVERY v IN a SATISFIES v.x = c.y END", "ANY AND EVERY c IN a SATISFIES c.x = c.y END", false},
	}
	for _, c := range cases {
		pred, err := n1ql.ParseExpression(c.pred)
		if err != nil {
			t.Fatalf("%s: %v", c.pred, err)
		}
		cond, err := n1ql.ParseExpression(c.cond)
		if err != nil {
			t.Fatalf("%s: %v", c.cond, err)
		}
		if got := SubsetOf(pred, cond); got != c.subset {
			t.Errorf("SubsetOf(%s, %s) = %v, want %v", c.pred, c.cond, got, c.subset)
		}
	}
}
