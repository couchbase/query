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

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/parser/n1ql"
)

// MB-76604: an ORDER BY term can depend on a LET binding through a projection alias
func TestOrderDependsOnLet(t *testing.T) {
	tests := []struct {
		stmt    string
		depends bool
	}{
		{"SELECT total AS t, s.note FROM ks AS s LET total = s.points * 2 ORDER BY t DESC LIMIT 3", true},
		{"SELECT total AS t, s.note FROM ks AS s LET total = s.points * 2 ORDER BY total DESC LIMIT 3", true},
		{"SELECT total + 1 AS t FROM ks AS s LET total = s.points * 2 ORDER BY -t LIMIT 3", true},
		{"SELECT s.points AS t, total FROM ks AS s LET total = s.points * 2 ORDER BY t DESC LIMIT 3", false},
		{"SELECT s.points AS total FROM ks AS s LET x = s.points * 2 ORDER BY total DESC LIMIT 3", false},
	}

	for _, test := range tests {
		stmt, err := n1ql.ParseStatement2(test.stmt, "default", "")
		if err != nil {
			t.Fatalf("%s: %v", test.stmt, err)
		}
		sel := stmt.(*algebra.Select)
		if err = sel.Formalize(); err != nil {
			t.Fatalf("%s: %v", test.stmt, err)
		}
		sub := sel.Subresult().(*algebra.Subselect)
		depends, err := orderDependsOnLet(sel.Order().Expressions(), sub.Let(), sub.Projection())
		if err != nil {
			t.Fatalf("%s: %v", test.stmt, err)
		}
		if depends != test.depends {
			t.Errorf("%s: got depends %v, want %v", test.stmt, depends, test.depends)
		}
	}
}
