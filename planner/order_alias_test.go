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
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/parser/n1ql"
)

// MB-76692: only a name by itself in ORDER BY can be a projection alias, a path that ends in the same name is not one
func TestProjectionAliasExpr(t *testing.T) {
	tests := []struct {
		stmt string
		expr string // the expression of the alias, empty if the ORDER BY term is not an alias
	}{
		{"SELECT d.b AS a FROM ks AS d ORDER BY a", "(`d`.`b`)"},
		{"SELECT d.b AS a FROM ks AS d ORDER BY a DESC", "(`d`.`b`)"},
		{"SELECT SEARCH_SCORE(d) AS a FROM ks AS d ORDER BY a", "search_score((`d`.`out`))"},
		{"SELECT d.b AS a FROM ks AS d ORDER BY d.a", ""},
		{"SELECT d.b AS a FROM ks AS d ORDER BY d.a DESC", ""},
		{"SELECT d.b AS a FROM ks AS d ORDER BY d.c.a", ""},
		{"SELECT d.b AS a FROM ks AS d ORDER BY d.b", ""},
		{"SELECT SEARCH_SCORE(d) AS a FROM ks AS d ORDER BY d.a", ""},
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
		hashProj := make(map[string]expression.Expression)
		for _, term := range sel.Subresult().(*algebra.Subselect).Projection().Terms() {
			hashProj[term.Alias()] = term.Expression()
		}
		expr, ok := projectionAliasExpr(sel.Order().Terms()[0].Expression(), hashProj)
		if ok != (test.expr != "") || (ok && expr.String() != test.expr) {
			t.Errorf("%s: got %v %v, want %q", test.stmt, expr, ok, test.expr)
		}
	}
}
