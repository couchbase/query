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

// MB-76738: ARRAY_AGG() includes NULL values, the inferred predicate must not remove them
func TestConstrainAggregate(t *testing.T) {
	const notNull, notMissing = "((`t`.`a`) is not null)", "((`t`.`a`) is not missing)"
	tests := []struct {
		proj  string
		where string
		want  string
	}{
		{"SUM(t.a)", "", notNull},
		{"MIN(t.a), COUNT(t.a)", "", notNull},
		{"COUNT(DISTINCT t.a)", "", notNull},
		{"ARRAY_AGG(t.a)", "", notMissing},
		{"ARRAY_AGG(DISTINCT t.a)", "", notMissing},
		{"ARRAY_AGG(t.a), SUM(t.a)", "", notMissing},
		{"SUM(t.a), MAX(t.a), ARRAY_AGG(t.a)", "", notMissing},
		{"ARRAY_AGG(t.a) FILTER (WHERE t.b = 1)", "", notMissing},
		{"ARRAY_AGG(t.a), COUNT(*)", "", ""},
		{"ARRAY_AGG(t.a), SUM(t.b)", "", ""},
		{"ARRAY_AGG([t.a])", "", ""},
		{"SUM(t.a)", "t.b = 1", "(((`t`.`b`) = 1) and " + notNull + ")"},
		{"ARRAY_AGG(t.a)", "t.b = 1", "(((`t`.`b`) = 1) and " + notMissing + ")"},
		{"ARRAY_AGG(t.a)", "t.a > 1", "(1 < (`t`.`a`))"},
		{"ARRAY_AGG(t.a)", "t.a IS NOT NULL", notNull},
		{"SUM(t.a)", "t.a IS NOT MISSING", "(" + notMissing + " and " + notNull + ")"},
	}

	for _, test := range tests {
		text := "SELECT " + test.proj + " FROM ks AS t"
		if test.where != "" {
			text += " WHERE " + test.where
		}
		stmt, err := n1ql.ParseStatement2(text, "default", "")
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		sel := stmt.(*algebra.Select)
		if err = sel.Formalize(); err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		sub := sel.Subresult().(*algebra.Subselect)
		aggs, _, err := allAggregates(sub, nil)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		// the order of the aggregates must not matter
		rev := make(algebra.Aggregates, 0, len(aggs))
		for i := len(aggs) - 1; i >= 0; i-- {
			rev = append(rev, aggs[i])
		}
		for _, a := range []algebra.Aggregates{aggs, rev} {
			got := ""
			if cond := (&builder{}).constrainAggregate(expression.Copy(sub.Where()), a); cond != nil {
				got = cond.String()
			}
			if got != test.want {
				t.Errorf("%s: got %s, want %s", text, got, test.want)
			}
		}
	}
}
