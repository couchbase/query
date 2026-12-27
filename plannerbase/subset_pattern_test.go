//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package plannerbase

import (
	"regexp"
	"testing"

	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/value"
)

// all sequences of up to max of the elements
func sequences(elements []string, max int) []string {
	rv := []string{""}
	for start, n := 0, 0; n < max; n++ {
		end := len(rv)
		for ; start < end; start++ {
			for _, e := range elements {
				rv = append(rv, rv[start]+e)
			}
		}
	}
	return rv
}

func isTrueFor(t *testing.T, expr expression.Expression, item value.Value) bool {
	rv, err := expr.Evaluate(item, expression.NewIndexContext())
	if err != nil {
		t.Fatalf("%s: %v", expr, err)
	}
	return rv.Truth()
}

// A partial index can be used only if its condition is TRUE for every document the query condition is TRUE for,
// and a condition that is changed has to be TRUE for the same documents.
func TestSubsetPatterns(t *testing.T) {
	items := make([]value.Value, 0, 400)
	for _, s := range sequences([]string{"a", "b", ".", "_", "%", "\n"}, 4) {
		items = append(items, value.NewValue(map[string]any{"t": map[string]any{"b": s}}))
	}

	conds := make([]expression.Expression, 0, 300)
	for _, p := range sequences([]string{"a", "b", ".", "_", "%", "\\_", "\\%"}, 3) {
		conds = append(conds, expression.NewLike(field("b"), expression.NewConstant(p), expression.DEFAULT_ESCAPE_EXPR))
	}
	for _, p := range sequences([]string{"a", "b", "\\.", ".", ".*", "(.*)", "\n"}, 3) {
		conds = append(conds, expression.NewRegexpLike(field("b"), expression.NewConstant(p)))
	}

	for _, p := range append(sequences([]string{"a", "b", "|", "(.*)", "{0}", "(?m)", "\\Q", "^", "$"}, 3),
		"ab|ab.", "aba|abb", "a{4}(.)", "a{12}(.*)", "aba(.*){0}[ab]", "ab(.*){0}[ab]", "ab(.*){2}", "a(.*){2}") {
		if _, err := regexp.Compile(p); err == nil {
			conds = append(conds, expression.NewRegexpLike(field("b"), expression.NewConstant(p)))
		}
	}
	for _, s := range []string{"", "a", "ab", "aba", "ab\n", "b"} {
		conds = append(conds, expression.NewEq(field("b"), expression.NewConstant(s)),
			expression.NewAnd(expression.NewGE(field("b"), expression.NewConstant(s)),
				expression.NewLT(field("b"), expression.NewConstant(s+"b"))))
	}

	matches := make([][]bool, len(conds))
	for i, cond := range conds {
		matches[i] = make([]bool, len(items))
		for j, item := range items {
			matches[i][j] = isTrueFor(t, cond, item)
		}

		mapped, err := NewDNF(cond.Copy(), true, true).Map(cond.Copy())
		if err != nil {
			t.Fatalf("%s: %v", cond, err)
		}
		for j, item := range items {
			if isTrueFor(t, mapped, item) != matches[i][j] {
				t.Errorf("%s changed to %s: different for %v", cond, mapped, item)
				break
			}
		}
	}

	found := 0
	for i := range matches {
		for _, m := range matches[i] {
			if m {
				found++
				break
			}
		}
	}
	if found < len(conds)/2 {
		t.Errorf("only %d of %d conditions match a string", found, len(conds))
	}

	implied := 0
	for i := range conds {
		for k := range conds {
			if i == k || !SubsetOf(conds[i], conds[k]) {
				continue
			}
			implied++
			for j := range items {
				if matches[i][j] && !matches[k][j] {
					t.Errorf("%s doesn't imply %s: %v", conds[i], conds[k], items[j])
					break
				}
			}
		}
	}
	if implied < 40 {
		t.Errorf("only %d conditions are implied", implied)
	}

	like := func(p string) expression.Expression {
		return expression.NewLike(field("b"), expression.NewConstant(p), expression.DEFAULT_ESCAPE_EXPR)
	}
	if !SubsetOf(like("abc%"), like("ab%")) || !SubsetOf(like("abc%x"), like("ab%x")) || SubsetOf(like("abc_"), like("ab_")) {
		t.Errorf("unexpected result for LIKE")
	}
	eq := expression.NewEq(field("b"), expression.NewConstant("abc"))
	if !SubsetOf(eq, like("ab_")) || SubsetOf(eq, like("ab")) ||
		!SubsetOf(eq, expression.NewRegexpLike(field("b"), expression.NewConstant("ab(.*)"))) {
		t.Errorf("unexpected result for =")
	}
	// an escaped wildcard is a character of the prefix
	if !SubsetOf(like("a\\_b%"), like("a\\_%")) || SubsetOf(like("a_b%"), like("a\\_%")) || !SubsetOf(like("a\\_%"), like("a%")) {
		t.Errorf("unexpected result for LIKE with an escaped wildcard")
	}
}

func TestSubsetCollections(t *testing.T) {
	items := make([]value.Value, 0, 16)
	for _, a := range []string{`[]`, `[1]`, `[2]`, `[1,2]`, `[[1]]`, `[1,[2]]`, `[1,[1]]`, `[2,[1]]`, `{"x":1}`, `{"x":[1]}`, `1`, `null`} {
		items = append(items, value.NewValue([]byte(`{"t":{"a":`+a+`}}`)))
	}
	items = append(items, value.NewValue([]byte(`{"t":{}}`)))
	for _, a := range []string{`[]`, `[1]`, `[2]`, `[1,2]`, `[[2],1]`, `{"x":1}`, `{"x":2,"y":1}`} {
		for _, b := range []string{`[]`, `[1]`, `[2]`, `[1,2]`, `[2,1]`} {
			items = append(items, value.NewValue([]byte(`{"t":{"a":`+a+`,"b":`+b+`}}`)))
		}
	}

	conds := make([]expression.Expression, 0, 6)
	for _, descend := range []bool{false, true} {
		b := func() expression.Bindings {
			return expression.Bindings{expression.NewBinding("", "v", field("a"), descend)}
		}
		s := func() expression.Expression {
			return expression.NewEq(expression.NewIdentifier("v"), expression.ONE_EXPR)
		}
		conds = append(conds, expression.NewAny(b(), s()), expression.NewEvery(b(), s()), expression.NewAnyEvery(b(), s()))
	}
	// more than one variable, with the names swapped too; v = 1 is for one of them
	for _, descend := range []bool{false, true} {
		for _, names := range [][4]string{{"", "v", "", "w"}, {"", "w", "", "v"}, {"n", "v", "", ""}, {"v", "n", "", ""}, {"", "v", "", ""},
			{"", "z", "", ""}} {
			b := func() expression.Bindings {
				rv := expression.Bindings{expression.NewBinding(names[0], names[1], field("a"), descend)}
				if names[3] != "" {
					rv = append(rv, expression.NewBinding(names[2], names[3], field("b"), false))
				}
				return rv
			}
			for _, name := range names {
				if name == "" {
					continue
				}
				s := func() expression.Expression {
					return expression.NewEq(expression.NewIdentifier(name), expression.ONE_EXPR)
				}
				conds = append(conds, expression.NewAny(b(), s()), expression.NewEvery(b(), s()), expression.NewAnyEvery(b(), s()))
			}
		}
	}
	for i := range conds {
		for k := range conds {
			if !SubsetOf(conds[i], conds[k]) {
				if i == k {
					t.Errorf("%s doesn't imply itself", conds[i])
				}
				continue
			}
			for _, item := range items {
				if isTrueFor(t, conds[i], item) && !isTrueFor(t, conds[k], item) {
					t.Errorf("%s doesn't imply %s: %v", conds[i], conds[k], item)
					break
				}
			}
		}
	}
	if !SubsetOf(conds[0], conds[3]) {
		t.Errorf("%s implies %s", conds[0], conds[3])
	}
}
