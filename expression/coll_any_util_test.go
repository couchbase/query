//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression_test

import (
	"testing"

	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/parser/n1ql"
)

func parseArrayKey(t *testing.T, s string) *expression.All {
	t.Helper()
	e, err := n1ql.ParseExpression(s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	all, ok := e.(*expression.All)
	if !ok {
		t.Fatalf("%q is %T, not *expression.All", s, e)
	}
	return all
}

func TestImplicitAnyFilterSafe(t *testing.T) {
	flat := parseArrayKey(t, "ALL ARRAY FLATTEN_KEYS(i.sku, i.qty) FOR i IN o.items END")
	nested := parseArrayKey(t, "ALL ARRAY (ALL ARRAY FLATTEN_KEYS(p.num, p.name) FOR p IN c.pages END) "+
		"FOR c IN o.chapters END")

	cases := []struct {
		key  *expression.All
		pred string
		safe bool
	}{
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" END`, true},
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" AND i.qty > 2 END`, true},
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" END AND o.x = 1`, true},
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" END OR ANY i IN o.items SATISFIES i.qty > 2 END`, true},
		{flat, `(ANY i IN o.items SATISFIES i.sku = "A1" END OR o.x = 1) AND o.y = 2`, true},
		{flat, `ANY v IN o.items SATISFIES v.sku = "A1" END`, true},
		{flat, `ANY g IN o.other SATISFIES g.sku = "A1" END AND ANY g IN o.other SATISFIES g.qty > 2 END`, true},

		// MB-77091: the variable name of the index key is used for something else
		{flat, `ANY i IN o.other SATISFIES i.sku = "A1" END AND ANY i IN o.other SATISFIES i.qty > 2 END`, false},
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" END AND ANY i IN o.other SATISFIES i.sku = "B1" END`, false},
		{flat, `ANY x IN o.items SATISFIES x.sku = "A1" END AND ANY i IN o.other SATISFIES i.sku = "B1" END`, false},
		{flat, `ANY x IN o.items SATISFIES x.sku = "A1" END AND ANY g IN o.other SATISFIES g.sku = "B1" END`, true},
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" END AND ANY i WITHIN o.items SATISFIES i.qty > 2 END`, false},
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" AND i.qty IN ARRAY i.qty FOR i IN o.other END END`, false},
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" AND i.qty < ARRAY_LENGTH(o.items) END`, false},
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" END AND i.sku = 1`, false},
		{flat, `ANY x IN o.items SATISFIES x.sku = i END`, false},
		{flat, `ANY i IN o.items SATISFIES i.sku = x END`, true},
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" END AND EVERY i IN o.other SATISFIES i.qty > 2 END`, false},
		// the array itself is replaced by [true]
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" END AND ARRAY_LENGTH(o.items) > 1`, false},
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" END AND EVERY j IN o.items SATISFIES j.x > 1 END`, false},
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" END AND o.items IS NOT MISSING`, true},
		// not a flattened key, thus not replaced
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" END AND i.x = 1`, true},
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" END AND ANY i IN o.other SATISFIES i.color = "red" END`, true},
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" END AND ARRAY_LENGTH(ARRAY i FOR i IN o.other END) > 1`, true},

		// MB-75771
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" END AND ANY i IN o.items SATISFIES i.qty > 2 END`, false},
		{flat, `ANY x IN o.items SATISFIES x.sku = "A1" END AND ANY y IN o.items SATISFIES y.qty > 2 END`, false},
		{flat, `ANY i IN o.items SATISFIES i.sku = "A1" END AND NOT ANY i IN o.items SATISFIES i.qty < 2 END`, false},
		{flat, `NOT ANY i IN o.items SATISFIES i.qty < 2 END`, false},
		{flat, `(ANY i IN o.items SATISFIES i.sku = "A1" END OR o.x = 1) AND ANY i IN o.items SATISFIES i.qty > 2 END`, false},
		{flat, `(ANY i IN o.items SATISFIES i.sku = "A1" END) = true`, false},

		{nested, `ANY c IN o.chapters SATISFIES (ANY p IN c.pages SATISFIES p.num = 1 AND p.name = "x" END) END`, true},
		{nested, `ANY c IN o.chapters SATISFIES c.n = 1 AND (ANY p IN c.pages SATISFIES p.num = 1 END) END`, true},
		{nested, `ANY ch IN o.chapters SATISFIES (ANY pg IN ch.pages SATISFIES pg.num = 1 END) END`, true},
		{nested, `ANY c IN o.chapters SATISFIES (ANY p IN c.pages SATISFIES p.num = 1 END AND ` +
			`ANY p IN c.pages SATISFIES p.name = "x" END) END`, false},
		{nested, `ANY c IN o.chapters SATISFIES (ANY p IN c.pages SATISFIES p.num = 1 END) END AND ` +
			`ANY c IN o.chapters SATISFIES (ANY p IN c.pages SATISFIES p.name = "x" END) END`, false},
		{nested, `ANY c IN o.chapters SATISFIES NOT (ANY p IN c.pages SATISFIES p.num = 1 END) END`, false},
	}

	for _, c := range cases {
		pred, err := n1ql.ParseExpression(c.pred)
		if err != nil {
			t.Fatalf("parse %q: %v", c.pred, err)
		}
		if got := expression.ImplicitAnyFilterSafe(pred, c.key); got != c.safe {
			t.Errorf("ImplicitAnyFilterSafe(%s) = %v, want %v", c.pred, got, c.safe)
		}
	}
}

func TestHasImplicitAny(t *testing.T) {
	flat := parseArrayKey(t, "ALL ARRAY FLATTEN_KEYS(i.sku, i.qty) FOR i IN o.items END")

	cases := []struct {
		expr string
		has  bool
	}{
		{`ANY i IN o.items SATISFIES i.qty < 2 END`, true},
		{`IFMISSING(ANY v IN o.items SATISFIES v.qty < 2 END, false)`, true},
		{`ANY i IN o.other SATISFIES i.qty < 2 END`, false},
		{`EVERY i IN o.items SATISFIES i.qty < 2 END`, false},
		{`o.x + 1`, false},
	}

	for _, c := range cases {
		expr, err := n1ql.ParseExpression(c.expr)
		if err != nil {
			t.Fatalf("parse %q: %v", c.expr, err)
		}
		if got := expression.HasImplicitAny(expr, flat); got != c.has {
			t.Errorf("HasImplicitAny(%s) = %v, want %v", c.expr, got, c.has)
		}
	}
}
