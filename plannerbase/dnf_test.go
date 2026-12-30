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
	"unicode/utf8"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/expression"
	parser "github.com/couchbase/query/parser/n1ql"
	"github.com/couchbase/query/value"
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
//
// BETWEEN is rewritten, and a NULL or MISSING constant in AND or OR is folded, only where
// it is used directly as a condition: not e.g. under IS NULL, IS MISSING or = FALSE.
func TestDNFBetweenConstantBound(t *testing.T) {
	dxGT0 := func() expression.Expression { return expression.NewGT(field("d", "x"), num(0)) }
	btw := func() expression.Expression { return expression.NewBetween(num(0), num(3), field("a")) }
	bEQ1 := func() expression.Expression { return expression.NewEq(field("b"), num(1)) }

	cases := []struct {
		name   string
		expr   expression.Expression
		filter string // after the filter pass, and the DNF pass on the filter
		dnf    string // after the DNF pass, if not the same as filter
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
			// not folded to TRUE: NOT (0 BETWEEN 3 AND t.a) is MISSING, not TRUE, when
			// t.a is MISSING. As a condition it is TRUE exactly when t.a is valued
			name:   "NOT of false bound",
			expr:   expression.NewNot(expression.NewBetween(num(0), num(3), field("a"))),
			filter: "((`t`.`a`) is valued)",
		},
		{
			name:   "NOT of false bound AND other term",
			expr:   expression.NewAnd(expression.NewNot(expression.NewBetween(num(0), num(3), field("a"))), dxGT0()),
			filter: "(((`t`.`a`) is valued) and (0 < ((`t`.`d`).`x`)))",
		},
		{
			name:   "NOT of true bound",
			expr:   expression.NewNot(expression.NewBetween(num(5), num(3), field("a"))),
			filter: "((`t`.`a`) < 5)",
		},
		{
			// NULL or MISSING, never TRUE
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
			// rewritten under NOT, since both bounds are constants other than NULL or MISSING
			name:   "NOT BETWEEN constant bounds",
			expr:   expression.NewNotBetween(field("x"), num(1), num(5)),
			filter: "(((`t`.`x`) < 1) or (5 < (`t`.`x`)))",
		},
		{
			name:   "false bound in AND in OR",
			expr:   expression.NewOr(expression.NewAnd(btw(), bEQ1()), dxGT0()),
			filter: "(0 < ((`t`.`d`).`x`))",
		},
		{
			// the NOT term is not folded to TRUE: NOT (0 BETWEEN 3 AND t.a) is MISSING
			// when t.a is MISSING
			name:   "NOT of false bound in OR",
			expr:   expression.NewOr(expression.NewNot(btw()), dxGT0()),
			filter: "(((`t`.`a`) is valued) or (0 < ((`t`.`d`).`x`)))",
		},
		{
			// as a condition, NOT BETWEEN with bounds that are not constants keeps the
			// ranges of its first operand. It is not TRUE when a bound is NULL or MISSING
			name: "NOT BETWEEN parameters",
			expr: expression.NewNotBetween(field("x"), algebra.NewNamedParameter("lo"),
				algebra.NewNamedParameter("hi")),
			filter: "((((`t`.`x`) < $lo) or ($hi < (`t`.`x`))) and ($lo is valued) and ($hi is valued))",
			dnf: "((((`t`.`x`) < $lo) and ($lo is valued) and ($hi is valued)) or " +
				"(($hi < (`t`.`x`)) and ($lo is valued) and ($hi is valued)))",
		},
		{
			name:   "NOT BETWEEN constant and field",
			expr:   expression.NewNotBetween(field("x"), num(1), field("y")),
			filter: "((((`t`.`x`) < 1) or ((`t`.`y`) < (`t`.`x`))) and ((`t`.`y`) is valued))",
			dnf: "((((`t`.`x`) < 1) and ((`t`.`y`) is valued)) or " +
				"(((`t`.`y`) < (`t`.`x`)) and ((`t`.`y`) is valued)))",
		},
		{
			name: "NOT BETWEEN field bounds in OR",
			expr: expression.NewOr(expression.NewNotBetween(field("x"), field("lo"), field("hi")), dxGT0()),
			filter: "(((((`t`.`x`) < (`t`.`lo`)) or ((`t`.`hi`) < (`t`.`x`))) and ((`t`.`lo`) is valued) and " +
				"((`t`.`hi`) is valued)) or (0 < ((`t`.`d`).`x`)))",
			dnf: "((((`t`.`x`) < (`t`.`lo`)) and ((`t`.`lo`) is valued) and ((`t`.`hi`) is valued)) or " +
				"(((`t`.`hi`) < (`t`.`x`)) and ((`t`.`lo`) is valued) and ((`t`.`hi`) is valued)) or " +
				"(0 < ((`t`.`d`).`x`)))",
		},
		{
			// the BETWEEN in place of NOT NOT is used as a condition, so it is rewritten
			name: "NOT NOT BETWEEN parameters",
			expr: expression.NewNot(expression.NewNotBetween(field("x"), algebra.NewNamedParameter("lo"),
				algebra.NewNamedParameter("hi"))),
			filter: "(($lo <= (`t`.`x`)) and ((`t`.`x`) <= $hi))",
		},
		{
			// kept under IS NULL, where its value is used
			name: "NOT BETWEEN parameters under IS NULL",
			expr: expression.NewIsNull(expression.NewNotBetween(field("x"), algebra.NewNamedParameter("lo"),
				algebra.NewNamedParameter("hi"))),
			filter: "((not ((`t`.`x`) between $lo and $hi)) is null)",
		},
		{
			name:   "NULL BETWEEN under IS NULL",
			expr:   expression.NewIsNull(expression.NewBetween(expression.NULL_EXPR, num(3), field("a"))),
			filter: "((null between 3 and (`t`.`a`)) is null)",
		},
		{
			name:   "BETWEEN under IS MISSING",
			expr:   expression.NewIsMissing(btw()),
			filter: "((0 between 3 and (`t`.`a`)) is missing)",
		},
		{
			name:   "BETWEEN = FALSE",
			expr:   expression.NewEq(btw(), expression.FALSE_EXPR),
			filter: "((0 between 3 and (`t`.`a`)) = false)",
		},
		{
			name:   "NOT of BETWEEN IS NOT MISSING",
			expr:   expression.NewNot(expression.NewIsNotMissing(btw())),
			filter: "((0 between 3 and (`t`.`a`)) is missing)",
		},
		{
			// the LT put in place of the NOT has the BETWEEN as an operand
			name:   "NOT of BETWEEN <= field",
			expr:   expression.NewNot(expression.NewLE(btw(), field("b"))),
			filter: "((`t`.`b`) < (0 between 3 and (`t`.`a`)))",
		},
		{
			name: "NOT of AND under IS NULL",
			expr: expression.NewIsNull(expression.NewNot(expression.NewAnd(btw(), bEQ1()))),
			filter: "(((not (0 between 3 and (`t`.`a`))) or ((`t`.`b`) < 1) or (1 < (`t`.`b`))) " +
				"is null)",
		},
		{
			name:   "NULL AND under IS NULL",
			expr:   expression.NewIsNull(expression.NewAnd(expression.NULL_EXPR, bEQ1())),
			filter: "((null and ((`t`.`b`) = 1)) is null)",
		},
		{
			name:   "NULL OR under IS NULL",
			expr:   expression.NewIsNull(expression.NewOr(expression.NULL_EXPR, bEQ1())),
			filter: "((null or ((`t`.`b`) = 1)) is null)",
		},
		{
			// FALSE AND x is FALSE for any x
			name:   "FALSE AND under IS NULL",
			expr:   expression.NewIsNull(expression.NewAnd(expression.FALSE_EXPR, bEQ1())),
			filter: "(false is null)",
		},
		{
			// TRUE OR x is TRUE for any x
			name:   "TRUE OR under IS NULL",
			expr:   expression.NewIsNull(expression.NewOr(expression.TRUE_EXPR, bEQ1())),
			filter: "(true is null)",
		},
		{
			name:   "NULL AND as condition",
			expr:   expression.NewAnd(expression.NULL_EXPR, bEQ1()),
			filter: "false",
		},
		{
			// MB-76029: the NULL term is not folded to FALSE under NOT
			name: "NOT of AND with comparison with NULL",
			expr: expression.NewNot(expression.NewAnd(expression.NewEq(field("a"), num(2)),
				expression.NewEq(field("b"), expression.NULL_EXPR))),
			filter: "(((`t`.`a`) < 2) or (2 < (`t`.`a`)))",
		},
		{
			name: "NOT of AND with NULL under IS NULL",
			expr: expression.NewIsNull(expression.NewNot(expression.NewAnd(expression.NewEq(field("a"), num(2)),
				expression.NULL_EXPR))),
			filter: "((((`t`.`a`) < 2) or (2 < (`t`.`a`)) or (not null)) is null)",
		},
		{
			name:   "NULL OR as condition",
			expr:   expression.NewOr(expression.NULL_EXPR, bEQ1()),
			filter: "((`t`.`b`) = 1)",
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

// MB-76034: an AND (or OR) is folded as a condition, a NULL or MISSING constant term taken as
// FALSE, only where it is used directly as one. Under IS [NOT] VALUED, IS NULL, NOT or a
// comparison its value is used, and NULL is not FALSE: ((t.c = NULL) AND TRUE) IS NOT VALUED
// is TRUE, but was folded to (false is not valued). The predicate after each pass must give
// the same result as before on every document.
func TestDNFConstantUnderValue(t *testing.T) {
	cEqNull := func() expression.Expression { return expression.NewEq(field("c"), expression.NULL_EXPR) }
	aEq1 := func() expression.Expression { return expression.NewEq(field("a"), num(1)) }

	cases := []struct {
		name   string
		expr   func() expression.Expression
		filter string // after the filter pass, if not ""
	}{
		{"AND under IS NOT VALUED", func() expression.Expression {
			return expression.NewIsNotValued(expression.NewAnd(cEqNull(), expression.TRUE_EXPR))
		}, ""},
		{"AND under IS NULL", func() expression.Expression {
			return expression.NewIsNull(expression.NewAnd(aEq1(), expression.NULL_EXPR))
		}, ""},
		{"OR under IS NULL", func() expression.Expression {
			return expression.NewIsNull(expression.NewOr(aEq1(), expression.NULL_EXPR))
		}, ""},
		{"OR with NULL comparison under IS NOT VALUED", func() expression.Expression {
			return expression.NewIsNotValued(expression.NewOr(cEqNull(), expression.FALSE_EXPR))
		}, ""},
		{"AND compared with FALSE", func() expression.Expression {
			return expression.NewEq(expression.NewAnd(aEq1(), expression.NULL_EXPR), expression.FALSE_EXPR)
		}, ""},
		{"NOT of AND", func() expression.Expression {
			return expression.NewNot(expression.NewAnd(aEq1(), cEqNull()))
		}, ""},
		{"NOT of OR", func() expression.Expression {
			return expression.NewNot(expression.NewOr(aEq1(), expression.NULL_EXPR))
		}, ""},
		{"AND as a condition", func() expression.Expression {
			return expression.NewAnd(aEq1(), expression.NULL_EXPR)
		}, "false"},
		{"OR as a condition", func() expression.Expression {
			return expression.NewOr(aEq1(), expression.NULL_EXPR)
		}, "((`t`.`a`) = 1)"},
		{"NOT of AND as a condition", func() expression.Expression {
			return expression.NewAnd(expression.NewNot(expression.NewAnd(aEq1(), expression.NULL_EXPR)), aEq1())
		}, ""},
	}

	docs := []map[string]interface{}{{"a": 1}, {"a": 2}, {"a": 1, "c": 1}, {}, {"a": nil}, {"a": 1, "c": nil}}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			filter, err := NewDNF(c.expr(), true, false).Map(c.expr())
			if err != nil {
				t.Fatalf("filter pass: %v", err)
			}
			if c.filter != "" && filter.String() != c.filter {
				t.Errorf("filter pass:\n got %s\nwant %s", filter, c.filter)
			}
			dnf, err := NewDNF(filter.Copy(), true, true).Map(filter.Copy())
			if err != nil {
				t.Fatalf("DNF pass: %v", err)
			}

			for _, pass := range []struct {
				name string
				expr expression.Expression
			}{{"filter", filter}, {"DNF", dnf}} {
				for _, doc := range docs {
					item := value.NewValue(map[string]interface{}{"t": doc})
					want, err := c.expr().Evaluate(item, nil)
					if err != nil {
						t.Fatal(err)
					}
					got, err := pass.expr.Evaluate(item, nil)
					if err != nil {
						t.Fatal(err)
					}
					if got.Truth() != want.Truth() {
						t.Errorf("%s pass: %s on %v: got %v, want %v", pass.name, pass.expr, item, got, want)
					}
				}
			}
		})
	}
}

// MB-76031: LIKE (or REGEXP_LIKE) with a literal prefix is rewritten to a range of strings,
// or an equality, and is not TRUE for a value that is not a string; NOT LIKE is not either.
// The rewritten NOT LIKE must be TRUE for the same values as NOT LIKE, after the filter
// pass and after the DNF pass, and must not be left as NOT LIKE when it can be rewritten.
func TestDNFNotLike(t *testing.T) {
	str := func(s string) expression.Expression { return expression.NewConstant(s) }
	vInB := func() expression.Bindings {
		return expression.Bindings{expression.NewSimpleBinding("v", field("b"))}
	}
	notLikeV := func() expression.Expression {
		return expression.NewNotLike(expression.NewIdentifier("v"), str("x%"), expression.DEFAULT_ESCAPE_EXPR)
	}
	like := func() expression.Expression {
		return expression.NewLike(field("b"), str("x%"), expression.DEFAULT_ESCAPE_EXPR)
	}

	cases := []struct {
		name      string
		expr      func() expression.Expression
		rewritten bool // no LIKE is left after the rewrite
	}{
		{"NOT LIKE prefix", func() expression.Expression {
			return expression.NewNotLike(field("b"), str("x%"), expression.DEFAULT_ESCAPE_EXPR)
		}, true},
		{"NOT LIKE literal", func() expression.Expression {
			return expression.NewNotLike(field("b"), str("x"), expression.DEFAULT_ESCAPE_EXPR)
		}, true},
		{"NOT LIKE empty string", func() expression.Expression {
			return expression.NewNotLike(field("b"), str(""), expression.DEFAULT_ESCAPE_EXPR)
		}, true},
		{"NOT LIKE no prefix", func() expression.Expression {
			return expression.NewNotLike(field("b"), str("%x"), expression.DEFAULT_ESCAPE_EXPR)
		}, false},
		{"NOT REGEXP_LIKE prefix", func() expression.Expression {
			return expression.NewNot(expression.NewRegexpLike(field("b"), str("x.*")))
		}, false},
		// an operand of an AND or OR used as a condition is used as one too
		{"NOT LIKE prefix in an AND", func() expression.Expression {
			return expression.NewAnd(expression.NewNotLike(field("b"), str("x%"), expression.DEFAULT_ESCAPE_EXPR),
				expression.NewNE(field("b"), str("w")))
		}, true},
		{"NOT LIKE prefix in an OR", func() expression.Expression {
			return expression.NewOr(expression.NewNotLike(field("b"), str("x%"), expression.DEFAULT_ESCAPE_EXPR),
				expression.NewEq(field("b"), num(1)))
		}, true},
		// a LIKE below the NOT through an OR, AND or NOT is rewritten too
		{"NOT of LIKE prefix OR", func() expression.Expression {
			return expression.NewNot(expression.NewOr(like(), expression.NewEq(field("b"), num(1))))
		}, true},
		{"NOT of LIKE prefix AND", func() expression.Expression {
			return expression.NewNot(expression.NewAnd(like(), expression.NewNE(field("b"), str("xb"))))
		}, true},
		{"NOT NOT LIKE prefix", func() expression.Expression {
			return expression.NewNot(expression.NewNot(like()))
		}, true},
		{"NOT NOT NOT LIKE prefix", func() expression.Expression {
			return expression.NewNot(expression.NewNot(expression.NewNot(like())))
		}, true},
		{"NOT of NOT LIKE prefix OR", func() expression.Expression {
			return expression.NewNot(expression.NewOr(expression.NewNot(like()), expression.NewEq(field("b"), num(1))))
		}, true},
		// a LIKE not used as a condition is kept, below NOT too
		{"LIKE prefix IS NULL", func() expression.Expression {
			return expression.NewIsNull(like())
		}, false},
		{"NOT LIKE prefix IS NULL", func() expression.Expression {
			return expression.NewIsNull(expression.NewNotLike(field("b"), str("x%"), expression.DEFAULT_ESCAPE_EXPR))
		}, false},
		// the SATISFIES of ANY, EVERY or ANY AND EVERY is not mapped as a condition: a LIKE
		// in it is kept
		{"ANY NOT LIKE prefix", func() expression.Expression {
			return expression.NewAny(vInB(), notLikeV())
		}, false},
		{"EVERY NOT LIKE prefix", func() expression.Expression {
			return expression.NewEvery(vInB(), notLikeV())
		}, false},
		{"ANY AND EVERY NOT LIKE prefix", func() expression.Expression {
			return expression.NewAnyEvery(vInB(), notLikeV())
		}, false},
		{"ANY NOT of LIKE prefix OR", func() expression.Expression {
			return expression.NewAny(vInB(), expression.NewNot(expression.NewOr(
				expression.NewLike(expression.NewIdentifier("v"), str("x%"), expression.DEFAULT_ESCAPE_EXPR),
				expression.NewEq(expression.NewIdentifier("v"), num(5)))))
		}, false},
		{"NOT ANY LIKE prefix", func() expression.Expression {
			return expression.NewNot(expression.NewAny(vInB(),
				expression.NewLike(expression.NewIdentifier("v"), str("x%"), expression.DEFAULT_ESCAPE_EXPR)))
		}, false},
		{"ANY NOT LIKE prefix IS NULL", func() expression.Expression {
			return expression.NewIsNull(expression.NewAny(vInB(), notLikeV()))
		}, false},
	}

	values := []interface{}{nil, true, 0, 1, "", "x", "xa", "w", "y", []interface{}{}, []interface{}{"x"},
		[]interface{}{1}, []interface{}{"w", 1}, []interface{}{"xa", "y"},
		[]interface{}{"y", ""}, []interface{}{"xa"}, []interface{}{5}, []interface{}{nil}, []interface{}{"y", nil},
		map[string]interface{}{}, map[string]interface{}{"x": 1}}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			filter, err := NewDNF(c.expr(), true, false).Map(c.expr())
			if err != nil {
				t.Fatalf("filter pass: %v", err)
			}
			dnf, err := NewDNF(filter.Copy(), true, true).Map(filter.Copy())
			if err != nil {
				t.Fatalf("DNF pass: %v", err)
			}

			for _, pass := range []struct {
				name string
				expr expression.Expression
			}{{"filter", filter}, {"DNF", dnf}} {
				if c.rewritten && hasLike(pass.expr) {
					t.Errorf("%s pass: not rewritten: %s", pass.name, pass.expr)
				}

				items := []value.Value{value.NewValue(map[string]interface{}{"t": map[string]interface{}{}})}
				for _, v := range values {
					items = append(items, value.NewValue(map[string]interface{}{"t": map[string]interface{}{"b": v}}))
				}
				for _, item := range items {
					want, err := c.expr().Evaluate(item, nil)
					if err != nil {
						t.Fatal(err)
					}
					got, err := pass.expr.Evaluate(item, nil)
					if err != nil {
						t.Fatal(err)
					}
					if got.Truth() != want.Truth() || (want.Truth() && got.Type() != want.Type()) {
						t.Errorf("%s pass: %s on %v: got %v, want %v", pass.name, pass.expr, item, got, want)
					}
				}
			}
		})
	}
}

func hasLike(expr expression.Expression) bool {
	if _, ok := expr.(expression.LikeFunction); ok {
		return true
	}
	for _, child := range expr.Children() {
		if hasLike(child) {
			return true
		}
	}
	return false
}

// the first string constant in the expression that is not valid UTF-8, if any
func invalidUTF8(expr expression.Expression) expression.Expression {
	if v := expr.Value(); v != nil && v.Type() == value.STRING && !utf8.ValidString(v.ToString()) {
		return expr
	}
	for _, child := range expr.Children() {
		if c := invalidUTF8(child); c != nil {
			return c
		}
	}
	return nil
}

// MB-76685: the range a LIKE with a literal prefix is rewritten to must be TRUE for the same
// strings as the LIKE, whatever the last character of the prefix is.
func TestDNFLikeNonASCII(t *testing.T) {
	last := "\U0010ffff"
	prefixes := []string{"a", "a\x7f", "\u00bf", "\u00ff", "\ud7ff", "\u4ebf", "\U0001f33f", "a" + last, last}
	var strs []string
	for _, p := range append(prefixes, "\u0080", "\u00c0", "\u0100", "\ue000", "\ufffd", "\U0001f340", "b") {
		strs = append(strs, p, p+"x", p+last)
	}

	for _, p := range prefixes {
		like := func() expression.Expression {
			return expression.NewLike(field("b"), expression.NewConstant(p+"%"), expression.DEFAULT_ESCAPE_EXPR)
		}
		for _, expr := range []expression.Expression{like(), expression.NewNot(like())} {
			mapped, err := NewDNF(expr.Copy(), true, true).Map(expr.Copy())
			if err != nil {
				t.Fatal(err)
			}
			if p != last && hasLike(mapped) {
				t.Errorf("%s: not rewritten: %s", expr, mapped)
			}

			// an invalid one compares correctly here, but not once it has been written as JSON
			if c := invalidUTF8(mapped); c != nil {
				t.Errorf("%s: bound is not valid UTF-8: %q", expr, c.Value().ToString())
			}
			for _, s := range strs {
				item := value.NewValue(map[string]interface{}{"t": map[string]interface{}{"b": s}})
				want, err := expr.Evaluate(item, nil)
				if err != nil {
					t.Fatal(err)
				}
				got, err := mapped.Evaluate(item, nil)
				if err != nil {
					t.Fatal(err)
				}
				if got.Truth() != want.Truth() {
					t.Errorf("%s: %s on %q: got %v, want %v", expr, mapped, s, got, want)
				}
			}
		}
	}
}

// MB-76149: != and NOT IN of an array construct are rewritten to x < s OR s < x (AND ... for
// each element s of NOT IN) for index spans. That is not TRUE for the same values when x and s
// can both be arrays or both objects: [null] != [1, 1] and [null] NOT IN [["b"]] are TRUE, but
// [null] < ["b"] and ["b"] < [null] are NULL. The rewritten expression must then be marked as
// derived, so it is not used as a filter (e.g. one pushed to the indexer) in place of the
// original, also when its OR is flattened into an enclosing OR, or its AND is split into
// separate filters. When it is not marked, it must be TRUE for the same values.
func TestDNFNotEqualDerived(t *testing.T) {
	arr := func(s ...interface{}) expression.Expression { return expression.NewConstant(s) }
	notIn := func(elems ...expression.Expression) expression.Expression {
		return expression.NewNotIn(field("b"), expression.NewArrayConstruct(elems...))
	}
	ne := func(y expression.Expression) expression.Expression { return expression.NewNE(field("b"), y) }
	likeNoPrefix := func() expression.Expression {
		return expression.NewLike(field("b"), expression.NewConstant("%z"), expression.DEFAULT_ESCAPE_EXPR)
	}
	obj := expression.NewConstant(map[string]interface{}{"x": 1, "y": 2})

	cases := []struct {
		name    string
		expr    func() expression.Expression
		derived bool
	}{
		{"NOT IN array", func() expression.Expression { return notIn(arr("b")) }, true},
		{"NOT IN two arrays", func() expression.Expression { return notIn(arr("b"), arr("c")) }, true},
		{"NOT IN parameter", func() expression.Expression {
			return notIn(algebra.NewPositionalParameter(1))
		}, true},
		{"NOT IN field", func() expression.Expression { return notIn(field("c")) }, true},
		{"LIKE OR NOT IN array", func() expression.Expression {
			return expression.NewOr(likeNoPrefix(), notIn(arr("b")))
		}, true},
		{"LIKE OR NOT IN two arrays", func() expression.Expression {
			return expression.NewOr(likeNoPrefix(), notIn(arr("b"), arr("c")))
		}, true},
		{"NE array", func() expression.Expression { return ne(arr("b")) }, true},
		{"NE array of two", func() expression.Expression { return ne(arr("b", "c")) }, true},
		{"NE object", func() expression.Expression { return ne(obj) }, true},
		{"NE parameter", func() expression.Expression { return ne(algebra.NewPositionalParameter(1)) }, true},
		// the type a function reports is not relied on
		{"NE LOWER()", func() expression.Expression { return ne(expression.NewLower(field("c"))) }, true},
		{"LIKE OR NE array of two", func() expression.Expression {
			return expression.NewOr(likeNoPrefix(), ne(arr("b", "c")))
		}, true},
		// a comparison with a constant that is not an array or object is not marked
		{"NOT IN scalars", func() expression.Expression {
			return notIn(num(5), expression.NewConstant("b"))
		}, false},
		{"NE number", func() expression.Expression { return ne(num(5)) }, false},
		{"NE string", func() expression.Expression { return ne(expression.NewConstant("b")) }, false},
		{"LIKE OR NE string", func() expression.Expression {
			return expression.NewOr(likeNoPrefix(), ne(expression.NewConstant("b")))
		}, false},
	}

	values := []interface{}{nil, true, 0, 5, "", "b", "x", []interface{}{}, []interface{}{nil},
		[]interface{}{"a"}, []interface{}{"b"}, []interface{}{"b", "c"}, []interface{}{nil, "a"},
		[]interface{}{1, 1}, []interface{}{nil, nil}, map[string]interface{}{},
		map[string]interface{}{"x": nil, "y": 1}, map[string]interface{}{"x": 1, "y": 2}}
	items := []value.Value{value.NewValue(map[string]interface{}{"t": map[string]interface{}{}})}
	for _, v := range values {
		for _, c := range []interface{}{"b", []interface{}{"b"}} {
			items = append(items, value.NewValue(map[string]interface{}{"t": map[string]interface{}{"b": v, "c": c}}))
		}
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			filter, err := NewDNF(c.expr(), true, false).Map(c.expr())
			if err != nil {
				t.Fatalf("filter pass: %v", err)
			}
			dnf, err := NewDNF(filter.Copy(), true, true).Map(filter.Copy())
			if err != nil {
				t.Fatalf("DNF pass: %v", err)
			}

			for _, pass := range []struct {
				name string
				expr expression.Expression
			}{{"filter", filter}, {"DNF", dnf}, {"copy", dnf.Copy()}} {
				terms := expression.Expressions{pass.expr}
				if and, ok := pass.expr.(*expression.And); ok {
					// an AND is split into separate filters
					terms = and.Operands()
				}
				for _, term := range terms {
					if got := IsDerivedExpr(term); got != c.derived {
						t.Errorf("%s pass: IsDerivedExpr(%s) = %v, want %v", pass.name, term, got, c.derived)
					}
				}
				if c.derived {
					// e.g. a parameter, which is not evaluated here
					continue
				}
				for _, item := range items {
					want, err := c.expr().Evaluate(item, nil)
					if err != nil {
						t.Fatal(err)
					}
					got, err := pass.expr.Evaluate(item, nil)
					if err != nil {
						t.Fatal(err)
					}
					if got.Truth() != want.Truth() {
						t.Errorf("%s pass: %s on %v: got %v, want %v", pass.name, pass.expr, item, got, want)
					}
				}
			}
		})
	}
}

// MB-76912: x NOT IN [] is MISSING if x is MISSING, and TRUE otherwise (NULL IN [] is FALSE), so
// where it is used as a condition it is x IS NOT MISSING, not TRUE (it was rewritten to an AND of
// no terms). Where its value is used, e.g. under IS MISSING or another NOT, it is kept.
func TestDNFNotInEmpty(t *testing.T) {
	cases := []struct {
		expr string
		dnf  string
		cond bool // compare only whether the result is TRUE, not the value
	}{
		{"r.k NOT IN []", "((`r`.`k`) is not missing)", true},
		{"NOT (r.k IN [])", "((`r`.`k`) is not missing)", true},
		{"r.k NOT IN [] OR l.b = 3", "(((`r`.`k`) is not missing) or ((`l`.`b`) = 3))", true},
		{"NOT (r.k IN [] OR l.b = 3)", "", true},
		{"NOT (r.k = 1 AND r.k IN [])", "", true},
		{"(r.k NOT IN []) IS MISSING", "((not ((`r`.`k`) in [])) is missing)", false},
		{"NOT (NOT (r.k IN []))", "((`r`.`k`) in [])", true},
		{"r.k NOT IN [1]", "", true},
	}

	items := []value.Value{}
	for _, r := range []string{`{}`, `{"k": null}`, `{"k": 1}`, `{"k": 2}`} {
		for _, l := range []string{`{"b": 3}`, `{"b": 4}`} {
			items = append(items, value.NewValue([]byte(`{"r": `+r+`, "l": `+l+`}`)))
		}
	}

	for _, c := range cases {
		expr, err := parser.ParseExpression(c.expr)
		if err != nil {
			t.Fatal(err)
		}
		for _, doDNF := range []bool{false, true} {
			dnf := NewDNF(expr.Copy(), true, doDNF)
			res, err := dnf.Map(expr.Copy())
			if err != nil {
				t.Fatal(err)
			}
			if isTrue(res) {
				t.Errorf("%s (doDNF %v): folded to TRUE", c.expr, doDNF)
				continue
			}
			if c.dnf != "" && res.String() != c.dnf {
				t.Errorf("%s (doDNF %v): got %s, want %s", c.expr, doDNF, res, c.dnf)
			}
			for _, item := range items {
				v1, err1 := expr.Evaluate(item, nil)
				v2, err2 := res.Evaluate(item, nil)
				if err1 != nil || err2 != nil {
					t.Fatalf("%s: evaluation errors %v, %v", c.expr, err1, err2)
				}
				same := v1.Truth() == v2.Truth()
				if !c.cond {
					same = v1.Type() == v2.Type() && v1.Equals(v2).Truth()
				}
				if !same {
					t.Errorf("%s (doDNF %v) on %v: %v, but %s is %v", c.expr, doDNF, item, v1, res, v2)
				}
			}
		}
	}
}
