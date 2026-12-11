// Copyright 2026-Present Couchbase, Inc.
//
// Use of this software is governed by the Business Source License included in
// the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in
// that file, in accordance with the Business Source License, use of this
// software will be governed by the Apache License, Version 2.0, included in
// the file licenses/APL2.txt.

// Uses the evaluation helpers (parseExpr, makeItem, evalCase, checkResult, runEvalCases)
// defined in nav_test.go.

package expression_test

import (
	"testing"

	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/value"
)

const identItem = `{"Name": 1, "name": 2, "Only": 3}`

// top-level identifiers: exact match first, then (for `x`i) a case-insensitive scan
func TestIdentifier(t *testing.T) {
	runEvalCases(t, []evalCase{
		{"name", identItem, `2`},
		{"Name", identItem, `1`},
		{"only", identItem, "MISSING"}, // case-sensitive: no match
		{"`ONLY`i", identItem, `3`},    // no exact match: case-insensitive scan
		{"`nothere`i", identItem, "MISSING"},
	})

	if _, err := parseExpr(t, "name").Evaluate(nil, nil); err == nil {
		t.Errorf("nil item: want an error")
	}
}

// A case-insensitive identifier prefers the exact match, as a field name does.
func TestIdentifierCaseInsensitiveExactMatch(t *testing.T) {
	item := makeItem(t, identItem)
	for _, c := range []evalCase{
		{expr: "`name`i", want: `2`}, // "name" exists exactly
		{expr: "`Name`i", want: `1`}, // "Name" exists exactly
	} {
		e := parseExpr(t, c.expr)
		for i := 0; i < 50; i++ { // map order is random, so repeat
			got, err := e.Evaluate(item, nil)
			if err != nil {
				t.Fatalf("%s: %v", c.expr, err)
			}
			checkResult(t, c.expr, got, c.want)
		}
	}
}

// Rows can be nested scopes (e.g. LET variables over the keyspace aliases). An identifier
// is looked up in the inner scope, then the outer ones; an exact match in any scope wins
// over a match that differs only by case.
func TestIdentifierScopes(t *testing.T) {
	outer := value.NewScopeValue(map[string]any{"x": "outer", "y": "outer-y", "Z": "outer-Z",
		"d": "outer-exact"}, nil)
	item := value.NewScopeValue(map[string]any{"x": "inner", "D": "inner-case"}, outer)

	for _, c := range []struct{ expr, want string }{
		{"x", `"inner"`},          // inner scope hides the outer one
		{"y", `"outer-y"`},        // not in the inner scope: found in the outer one
		{"`z`i", `"outer-Z"`},     // case-insensitive scan covers the outer scope
		{"`d`i", `"outer-exact"`}, // exact match in the outer scope beats "D" in the inner one
	} {
		e := parseExpr(t, c.expr)
		for i := 0; i < 50; i++ { // map order is random, so repeat
			got, err := e.Evaluate(item, nil)
			if err != nil {
				t.Fatalf("%s: %v", c.expr, err)
			}
			checkResult(t, c.expr, got, c.want)
		}
	}
}

// Two identifiers are the same expression if their names match, or differ only by case
// and either of them is case-insensitive (`x`i).
func TestIdentifierEquivalentTo(t *testing.T) {
	ident := func(name string, ci bool) *expression.Identifier {
		id := expression.NewIdentifier(name)
		id.SetCaseInsensitive(ci)
		return id
	}
	for _, c := range []struct {
		label string
		a, b  expression.Expression
		want  bool
	}{
		{"same name", ident("name", false), ident("name", false), true},
		{"case differs", ident("name", false), ident("Name", false), false},
		{"case differs, first is i", ident("name", true), ident("Name", false), true},
		{"case differs, second is i", ident("name", false), ident("Name", true), true},
		{"different names, both i", ident("name", true), ident("other", true), false},
		{"not an identifier", ident("name", false), expression.NewFieldName("name", false), false},
	} {
		if got := c.a.EquivalentTo(c.b); got != c.want {
			t.Errorf("%s: got %v, want %v", c.label, got, c.want)
		}
	}
}

// A copy keeps the case-insensitive flag, so it evaluates like the original.
func TestIdentifierCopy(t *testing.T) {
	e := parseExpr(t, "`ONLY`i").Copy()
	got, err := e.Evaluate(makeItem(t, identItem), nil)
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	checkResult(t, "copy of `ONLY`i", got, `3`)
}
