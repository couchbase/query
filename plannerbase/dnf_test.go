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

	"github.com/couchbase/query/expression"
)

// field returns t.<names...>
func field(names ...string) expression.Expression {
	var expr expression.Expression = expression.NewIdentifier("t")
	for _, n := range names {
		expr = expression.NewField(expr, expression.NewFieldName(n, false))
	}
	return expr
}

func num(n int) expression.Expression {
	return expression.NewConstant(n)
}

// MB-76035: a BETWEEN with a constant bound is folded when it is rewritten, so that the
// filter (DNF without the DNF transformation, as in exprClassifier) and the keyspace's
// DNF predicate (DNF again, as in CombineFilters) are the same. Only a boolean bound is
// folded: NULL or MISSING is not FALSE, e.g. under NOT.
func TestDNFBetweenConstantBound(t *testing.T) {
	dxGT0 := func() expression.Expression { return expression.NewGT(field("d", "x"), num(0)) }

	cases := []struct {
		name   string
		expr   expression.Expression
		filter string // after the filter pass
		dnf    string // after the DNF pass on the filter; "" means same as filter
		noDNF  bool   // do not check the DNF pass
	}{
		{
			name:   "false bound in OR",
			expr:   expression.NewOr(expression.NewBetween(num(0), num(3), field("a")), dxGT0()),
			filter: "(0 < ((`t`.`d`).`x`))",
		},
		{
			name:   "true bound in OR",
			expr:   expression.NewOr(expression.NewBetween(num(5), num(3), field("a")), dxGT0()),
			filter: "((5 <= (`t`.`a`)) or (0 < ((`t`.`d`).`x`)))",
		},
		{
			name:   "true upper bound",
			expr:   expression.NewBetween(num(2), field("c"), num(5)),
			filter: "((`t`.`c`) <= 2)",
		},
		{
			name:   "NOT of false bound",
			expr:   expression.NewNot(expression.NewBetween(num(0), num(3), field("a"))),
			filter: "true",
		},
		{
			name:   "NOT of false bound AND other term",
			expr:   expression.NewAnd(expression.NewNot(expression.NewBetween(num(0), num(3), field("a"))), dxGT0()),
			filter: "(0 < ((`t`.`d`).`x`))",
		},
		{
			name:   "NOT of true bound",
			expr:   expression.NewNot(expression.NewBetween(num(5), num(3), field("a"))),
			filter: "((`t`.`a`) < 5)",
		},
		{
			name:   "NULL NOT BETWEEN",
			expr:   expression.NewNotBetween(expression.NULL_EXPR, num(3), field("a")),
			filter: "false",
		},
		{
			name:   "NOT of MISSING BETWEEN",
			expr:   expression.NewNot(expression.NewBetween(expression.MISSING_EXPR, num(3), field("a"))),
			filter: "false",
		},
		{
			// the AND becomes FALSE once its BETWEEN term is folded
			name: "false bound in AND in OR",
			expr: expression.NewOr(expression.NewAnd(expression.NewBetween(num(0), num(3), field("a")),
				expression.NewEq(field("b"), num(1))), dxGT0()),
			filter: "(0 < ((`t`.`d`).`x`))",
		},
		{
			// the OR becomes TRUE once its NOT term is folded
			name:   "NOT of false bound in OR",
			expr:   expression.NewOr(expression.NewNot(expression.NewBetween(num(0), num(3), field("a"))), dxGT0()),
			filter: "true",
		},
		{
			// the filter pass must not fold the NULL bound. The DNF pass is not checked:
			// it gives (false is null), which is wrong (the expression is true whenever
			// t.a is not missing), since FlattenAnd treats a NULL operand as FALSE. That
			// is not from MB-76035 and should not be pinned here.
			name:   "NULL BETWEEN under IS NULL",
			expr:   expression.NewIsNull(expression.NewBetween(expression.NULL_EXPR, num(3), field("a"))),
			filter: "(((3 <= null) and (null <= (`t`.`a`))) is null)",
			noDNF:  true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			filter, err := NewDNF(c.expr.Copy(), true, false).Map(c.expr.Copy())
			if err != nil {
				t.Fatalf("filter pass: %v", err)
			}
			if s := filter.String(); s != c.filter {
				t.Errorf("filter pass:\n got %s\nwant %s", s, c.filter)
			}

			if c.noDNF {
				return
			}

			dnf, err := NewDNF(filter.Copy(), true, true).Map(filter.Copy())
			if err != nil {
				t.Fatalf("DNF pass: %v", err)
			}
			want := c.dnf
			if want == "" {
				want = c.filter
			}
			if s := dnf.String(); s != want {
				t.Errorf("DNF pass:\n got %s\nwant %s", s, want)
			}
		})
	}
}
