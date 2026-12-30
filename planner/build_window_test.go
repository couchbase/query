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
	"github.com/couchbase/query/expression/parser"
	"github.com/couchbase/query/value"
)

// Window functions only share a sort if the collation and nulls position are the same
func TestWindowSortOrder(t *testing.T) {
	order := func(terms ...string) *algebra.Order {
		sortTerms := make(algebra.SortTerms, 0, len(terms)/3)
		for i := 0; i < len(terms); i += 3 {
			var exprs [2]expression.Expression
			for j, s := range terms[i+1 : i+3] {
				if s == "$p" {
					exprs[j] = algebra.NewNamedParameter("p")
				} else if s != "" {
					exprs[j] = expression.NewConstant(s)
				}
			}
			expr, err := parser.Parse(terms[i])
			if err != nil {
				t.Fatal(err)
			}
			sortTerms = append(sortTerms, algebra.NewSortTerm(expr, exprs[0], exprs[1]))
		}
		return algebra.NewOrder(sortTerms)
	}
	pby := expression.Expressions{expression.NewIdentifier("a")}

	for _, test := range []struct {
		name          string
		pby           expression.Expressions
		first, second *algebra.Order
		sorts         int
		arg           string // value of $p, if known
	}{
		{"default, last", nil, order("a", "", ""), order("a", "", "last"), 2, ""},
		{"last, default", nil, order("a", "", "last"), order("a", "", ""), 2, ""},
		{"first, LAST", nil, order("a", "", "first"), order("a", "", "LAST"), 2, ""},
		{"desc, desc first", nil, order("a", "desc", ""), order("a", "desc", "first"), 2, ""},
		{"default, desc", nil, order("a", "", ""), order("a", "desc", ""), 2, ""},
		{"first, desc first", nil, order("a", "", "first"), order("a", "desc", "first"), 2, ""},
		{"second term", nil, order("a", "", "", "b", "", ""), order("a", "", "", "b", "", "last"), 2, ""},

		{"default, default", nil, order("a", "", ""), order("a", "", ""), 1, ""},
		{"default, first", nil, order("a", "", ""), order("a", "", "first"), 1, ""},
		{"default, asc", nil, order("a", "", ""), order("a", "asc", ""), 1, ""},
		{"desc, desc", nil, order("a", "desc", ""), order("a", "DESC", ""), 1, ""},
		{"desc, desc last", nil, order("a", "desc", ""), order("a", "desc", "last"), 1, ""},
		{"prefix", nil, order("a", "desc", "", "b", "", ""), order("a", "desc", "last"), 1, ""},

		{"default, $p", nil, order("a", "", ""), order("a", "", "$p"), 2, ""},
		{"$p, default", nil, order("a", "", "$p"), order("a", "", ""), 2, ""},
		{"$p, $p", nil, order("a", "", "$p"), order("a", "", "$p"), 2, ""},
		{"direction $p, $p", nil, order("a", "$p", ""), order("a", "$p", ""), 2, ""},

		{"default, $p = last", nil, order("a", "", ""), order("a", "", "$p"), 2, "last"},
		{"default, $p = first", nil, order("a", "", ""), order("a", "", "$p"), 1, "first"},
		{"last, $p = LAST", nil, order("a", "", "last"), order("a", "", "$p"), 1, "LAST"},
		{"$p, $p = last", nil, order("a", "", "$p"), order("a", "", "$p"), 1, "last"},
		{"default, direction $p = desc", nil, order("a", "", ""), order("a", "$p", ""), 2, "desc"},
		{"desc, direction $p = desc", nil, order("a", "desc", ""), order("a", "$p", ""), 1, "desc"},
		{"direction $p, $p = desc", nil, order("a", "$p", ""), order("a", "$p", ""), 1, "desc"},

		{"partition, last", pby, nil, order("a", "", "last"), 1, ""},
		{"partition, $p", pby, nil, order("a", "", "$p"), 1, ""},
		{"partition, last and second term", pby, nil, order("a", "", "last", "b", "", ""), 1, ""},
		{"partition, desc and second term", pby, nil, order("a", "desc", "", "b", "", ""), 1, ""},
		{"partition, $p and second term", pby, nil, order("a", "", "$p", "b", "", ""), 1, ""},
	} {
		aggs := algebra.Aggregates{
			algebra.NewSum(nil, 0, nil, algebra.NewWindowTerm("", test.pby, test.first, nil, false)),
			algebra.NewSum(nil, 0, nil, algebra.NewWindowTerm("", nil, test.second, nil, false)),
		}
		b := &builder{context: &PrepareContext{}}
		if test.arg != "" {
			b.context.SetNamedArgs(map[string]value.Value{"p": value.NewValue(test.arg)})
		}
		if len(test.second.Terms()) > 1 {
			// the longer ORDER BY has to be first to share the sort
			aggs[0], aggs[1] = aggs[1], aggs[0]
		}
		if sorts := len(b.buildWindowGroups(aggs)); sorts != test.sorts {
			t.Errorf("%s: expected %d sorts, actual %d", test.name, test.sorts, sorts)
		}
	}
}
