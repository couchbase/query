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
	"github.com/couchbase/query/parser/n1ql"
)

// An array index key on i.name answers the SATISFIES clause of ANY i ... only if it has nothing but i.name.
// EVERY never uses the index: one nested in the clause must be checked on the document.
func TestArrayKeyCoversNestedPredicate(t *testing.T) {
	// resolve the names, as for a query on c
	parse := func(s string) expression.Expression {
		expr, err := n1ql.ParseExpression(s)
		if err == nil {
			expr, err = expression.NewFormalizer("c", nil).Map(expr)
		}
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		return expr
	}
	key := func(mapping string) expression.Expressions {
		array := parse("ARRAY " + mapping + " FOR i IN c.items END").(*expression.Array)
		return expression.Expressions{array.ValueMapping()}
	}
	name := key("i.name")
	tags := expression.Expressions{expression.NewAll(key("(ARRAY w FOR w IN i.tags END)")[0], true)}
	for _, c := range []struct {
		keys      expression.Expressions
		satisfies string
		covered   bool
	}{
		{name, "i.name = 'a'", true},
		{name, "i.name = 'a' AND i.qty = 1", false},
		{name, "i.name = 'a' AND ANY w IN i.tags SATISFIES w = 1 END", false},
		{name, "i.name = 'a' AND EVERY w IN i.tags SATISFIES w = 1 END", false},
		{name, "i.name = 'a' AND ANY AND EVERY w IN i.tags SATISFIES w = 1 END", false},
		{tags, "ANY w IN i.tags SATISFIES w = 1 END", true},
		{tags, "ANY AND EVERY w IN i.tags SATISFIES w = 1 END", false},
		{tags, "ANY w IN i.tags SATISFIES w = 1 END AND EVERY w IN i.tags SATISFIES w = 1 END", false},
		{name, "i.name = 'a' AND NOT (EVERY w IN i.tags SATISFIES w = 1 END)", false},
	} {
		pred := parse("ANY i IN c.items SATISFIES " + c.satisfies + " END").(*expression.Any)
		if covered := expression.IsArrayCovered(pred.Satisfies(), "i", c.keys); covered != c.covered {
			t.Errorf("%s: covered %v, expected %v", c.satisfies, covered, c.covered)
		}
	}
}

// v.qty can't be renamed to i.qty in a nested predicate that has its own variable i
func TestNestedPredicateShadowsVariable(t *testing.T) {
	cond := parsePred(t, "ANY i IN c.items SATISFIES EVERY t IN i.tags SATISFIES t.qty = 1 END END")
	for _, nested := range []string{"EVERY", "ANY", "ANY AND EVERY"} {
		pred := parsePred(t, "ANY v IN c.items SATISFIES "+nested+" i IN v.tags SATISFIES v.qty = 1 END END")
		if SubsetOf(pred, cond) {
			t.Errorf("%s: subset of a condition on another variable", nested)
		}
	}
	pred := parsePred(t, "ANY v IN c.items SATISFIES EVERY t IN v.tags SATISFIES t.qty = 1 END END")
	if !SubsetOf(pred, cond) {
		t.Errorf("not a subset of the same condition")
	}
}

func parsePred(t *testing.T, s string) expression.Expression {
	expr, err := n1ql.ParseExpression(s)
	if err == nil {
		expr, err = expression.NewFormalizer("c", nil).Map(expr)
	}
	if err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return expr
}
