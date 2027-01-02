//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"testing"

	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/parser/n1ql"
)

// Which predicates can use an adaptive index: d is the keyspace, u an UNNEST of one of its arrays
func TestDynamicFor(t *testing.T) {
	cases := []struct {
		pred    string
		changed bool
	}{
		{"d.x = 1", true},
		{"u.x = 1", true},
		{"w.x = 1", false}, // WITH variable, or another keyspace
		{"ANY v IN d.a SATISFIES v = 1 END", true},
		{"ANY v IN u.a SATISFIES v = 1 END", true},
		{"ANY v WITHIN d.a SATISFIES v = 1 END", false},
		{"ANY n:v IN d.a SATISFIES v = 1 END", false},
		{"ANY v IN d.k SATISFIES v = 1 END", false}, // d.k is another key of the index
		{"ANY AND EVERY v IN d.k SATISFIES v.x = 1 END", false},
		{"d.k = 1", true},
		{"ANY AND EVERY n:v IN d.a SATISFIES v = 1 END", false},
	}
	variable := expression.NewIdentifier("p")
	pairs := expression.NewPairs(expression.NewIdentifier("d")).(*expression.Pairs)
	key, err := n1ql.ParseExpression("d.k")
	if err != nil {
		t.Fatal(err)
	}
	otherKeys := expression.Expressions{key}
	for _, c := range cases {
		pred, err := n1ql.ParseExpression(c.pred)
		if err != nil {
			t.Fatalf("%s: %v", c.pred, err)
		}
		rv, err := DynamicFor(pred, map[string]bool{"d": true, "u": true}, variable, pairs, otherKeys)
		if err != nil {
			t.Fatalf("%s: %v", c.pred, err)
		}
		if changed := !rv.EquivalentTo(pred); changed != c.changed {
			t.Errorf("DynamicFor(%s) = %v, changed %v, want %v", c.pred, rv, changed, c.changed)
		}
	}
}
