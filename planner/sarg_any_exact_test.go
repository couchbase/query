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

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/parser/n1ql"
	base "github.com/couchbase/query/plannerbase"
	"github.com/couchbase/query/settings"
)

// MB-76687: an ANY (or ANY AND EVERY) predicate with an IN binding can use an array index
// key with a WITHIN or a name:value binding, since the index key holds a superset of the
// values; the spans are then not exact, and the index does not cover the predicate.
func TestSargAnyExactBindings(t *testing.T) {
	cases := []struct {
		pred  string
		key   string
		exact bool
	}{
		{"ANY v IN t.a SATISFIES v = 1 END", "DISTINCT ARRAY v FOR v IN t.a END", true},
		{"ANY v IN t.a SATISFIES v = 1 END", "DISTINCT ARRAY v FOR v WITHIN t.a END", false},
		{"ANY v IN t.a SATISFIES v = 1 END", "ALL ARRAY v FOR v WITHIN t.a END", false},
		{"ANY v IN t.a SATISFIES v.x = 1 END", "DISTINCT ARRAY v.x FOR v WITHIN t.a END", false},
		{"ANY v IN t.a SATISFIES v = 1 END", "DISTINCT ARRAY v FOR n:v IN t.a END", false},
		{"ANY v WITHIN t.a SATISFIES v = 1 END", "DISTINCT ARRAY v FOR v WITHIN t.a END", true},
		{"ANY n:v IN t.a SATISFIES v = 1 END", "DISTINCT ARRAY v FOR n:v IN t.a END", true},
		{"ANY v WITHIN t.a SATISFIES v = 1 END", "DISTINCT ARRAY v FOR n:v WITHIN t.a END", true},
		{"ANY u IN t.a SATISFIES u = 1 END", "DISTINCT ARRAY v FOR v WITHIN t.a END", false},
		{"ANY AND EVERY v IN t.a SATISFIES v = 1 END", "DISTINCT ARRAY v FOR v WITHIN t.a END", false},
		{"ANY v IN t.a SATISFIES (ANY w IN v.b SATISFIES w = 1 END) END",
			"DISTINCT ARRAY (DISTINCT ARRAY w FOR w IN v.b END) FOR v IN t.a END", true},
		{"ANY v IN t.a SATISFIES (ANY w IN v.b SATISFIES w = 1 END) END",
			"DISTINCT ARRAY (DISTINCT ARRAY w FOR w WITHIN v.b END) FOR v IN t.a END", false},
	}

	keyspaceNames := map[string]string{"t": "t"}
	var context PrepareContext
	NewPrepareContext(&context, "", "", nil, nil, 0, 0, false, true, nil, nil, nil, false,
		settings.PS_MODE_OFF, settings.PS_ERROR_MODERATE, datastore.UNBOUNDED)

	arrayId := 0
	var setArrayIds func(expr expression.Expression)
	setArrayIds = func(expr expression.Expression) {
		switch e := expr.(type) {
		case *expression.Any:
			arrayId++
			e.SetArrayId(arrayId)
		case *expression.AnyEvery:
			arrayId++
			e.SetArrayId(arrayId)
		}
		for _, child := range expr.Children() {
			if child != nil {
				setArrayIds(child)
			}
		}
	}

	for _, c := range cases {
		t.Run(c.pred+" / "+c.key, func(t *testing.T) {
			pred, err := n1ql.ParseExpression(c.pred)
			if err != nil {
				t.Fatal(err)
			}
			key, err := n1ql.ParseExpression(c.key)
			if err != nil {
				t.Fatal(err)
			}
			setArrayIds(pred)

			baseKeyspace, _ := base.NewBaseKeyspace("t", nil, nil, 1)
			sp, _, err := sargFor(pred, nil, key, false, false, baseKeyspace, keyspaceNames, false,
				false, false, false, "", false, 0, nil, &context)
			if err != nil {
				t.Fatal(err)
			}
			if sp == nil || sp.Size() == 0 {
				t.Fatalf("no spans")
			}
			if sp.Exact() != c.exact {
				t.Errorf("got exact spans %v, want %v", sp.Exact(), c.exact)
			}

			if _, ok := pred.(*expression.Any); ok {
				fc, err := coversFor(pred, datastore.IndexKeys{&datastore.IndexKey{Expr: key}}, &context)
				if err != nil {
					t.Fatal(err)
				}
				if covered := len(fc) > 0; covered != c.exact {
					t.Errorf("got filter covers %v, want covered %v", fc, c.exact)
				}
			}
		})
	}
}
