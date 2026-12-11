// Copyright 2026-Present Couchbase, Inc.
//
// Use of this software is governed by the Business Source License included in
// the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in
// that file, in accordance with the Business Source License, use of this
// software will be governed by the Apache License, Version 2.0, included in
// the file licenses/APL2.txt.

// Tests for the navigation expressions (nav_*.go). Cases are written as SQL++ expression
// text and parsed, so they exercise the trees the parser really builds.

package expression_test

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/parser/n1ql"
	"github.com/couchbase/query/value"
)

// ---- shared helpers ------------------------------------------------------------------

// parseExpr parses an expression from text, failing the test on a parse error.
func parseExpr(t testing.TB, s string) expression.Expression {
	t.Helper()
	e, err := n1ql.ParseExpression(s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return e
}

// makeItem builds a row the way operators do: a scope value over a JSON object.
func makeItem(t testing.TB, js string) value.Value {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(js), &m); err != nil {
		t.Fatalf("bad item JSON %q: %v", js, err)
	}
	return value.NewScopeValue(m, nil)
}

// evalCase is one expression evaluated against one item.
// want is the expected result as JSON, or "MISSING".
type evalCase struct {
	expr string
	item string
	want string
}

// checkResult compares an evaluation result with the expected JSON (or "MISSING").
func checkResult(t testing.TB, what string, got value.Value, want string) {
	t.Helper()
	if want == "MISSING" {
		if got.Type() != value.MISSING {
			t.Errorf("%s: got %v (%v), want MISSING", what, got, got.Type())
		}
		return
	}
	w := value.NewValue([]byte(want))
	if got.Type() != w.Type() || w.Collate(got) != 0 {
		t.Errorf("%s: got %v (%v), want %v (%v)", what, got, got.Type(), w, w.Type())
	}
}

// runEvalCases evaluates each case as a subtest named after its expression.
func runEvalCases(t *testing.T, cases []evalCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.expr, func(t *testing.T) {
			got, err := parseExpr(t, c.expr).Evaluate(makeItem(t, c.item), nil)
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			checkResult(t, c.expr, got, c.want)
		})
	}
}

// evalConcurrently evaluates one shared expression from many goroutines, the way parallel
// operators share a plan, and checks every result. Run with -race to detect writes to the
// expression during Evaluate.
func evalConcurrently(t *testing.T, expr expression.Expression, item value.Value, want string,
	goroutines, loops int) {

	t.Helper()
	errs := make(chan error, goroutines)
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < loops; i++ {
				got, err := expr.Evaluate(item, nil)
				if err == nil && (got.Type() == value.MISSING ||
					value.NewValue([]byte(want)).Collate(got) != 0) {
					err = fmt.Errorf("got %v, want %s", got, want)
				}
				if err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("%v: %v", expr, err)
	}
}

// paramContext is a minimal evaluation context that supplies named parameters ($name).
// It embeds algebra.Context to satisfy the interface; only NamedArg is implemented, and
// any other method called on it panics.
type paramContext struct {
	algebra.Context
	args map[string]value.Value
}

func (this *paramContext) NamedArg(name string) (value.Value, bool) {
	v, ok := this.args[name]
	return v, ok
}

// ---- Field (nav_field.go) ------------------------------------------------------------

const navDoc = `{
	"status": "shipped", "STATUS": "OLD", "total": 40, "sortField": "total",
	"Name": 1, "name": 2, "k": "name",
	"address": {"city": "Pune"},
	"items": [{"sku": "A", "price": 10}, {"sku": "B", "price": 30}, {"sku": "C"}],
	"m": [[{"x": 1}, {"x": 2}], [{"x": 3}]],
	"tagsets": [{"tags": ["a", "b"]}, {"tags": ["c"]}, {"tags": "d"}, {"other": 1}]
}`

var navItem = `{"d": ` + navDoc + `, "k": "total"}`

// literal names (d.f): the name comes from the FieldName without being evaluated
func TestFieldLiteral(t *testing.T) {
	runEvalCases(t, []evalCase{
		{"d.status", navItem, `"shipped"`},
		{"d.address.city", navItem, `"Pune"`},
		{"d.nothere", navItem, "MISSING"},
		{"d.status.x", navItem, "MISSING"},
		{"x.y", navItem, "MISSING"},
		{"d.address.city", `{"d": {"address": null}}`, "MISSING"},

		// case-insensitive: exact match first, then lower-cased scan
		{"d.`STATUS`i", navItem, `"OLD"`},
		{"d.`ADDRESS`i.city", navItem, `"Pune"`},
		{"d.`NOTHERE`i", navItem, "MISSING"},
	})
}

// computed names (d.[expr]): the name is evaluated for each item
func TestFieldComputed(t *testing.T) {
	runEvalCases(t, []evalCase{
		{"d.[d.sortField]", navItem, `40`},
		{"d.[k]", navItem, `40`},
		{"d.[k]", `{"d": ` + navDoc + `, "k": "status"}`, `"shipped"`},
		{`d.["status"]`, navItem, `"shipped"`},
		{`FIELD(d, "status")`, navItem, `"shipped"`},
		{`d.["ADDRESS"]i.city`, navItem, `"Pune"`},

		// names that are not strings
		{"d.[5]", navItem, `null`},
		{"d.[d.nothere]", navItem, "MISSING"},
		{"x.[5]", navItem, "MISSING"},
	})
}

// A case-insensitive computed name prefers the exact match, as a literal name does.
func TestFieldComputedCaseInsensitiveExactMatch(t *testing.T) {
	item := makeItem(t, navItem)
	for _, c := range []evalCase{
		{expr: "d.[d.k]i", want: `2`},    // "name" exists exactly
		{expr: `d.["Name"]i`, want: `1`}, // "Name" exists exactly
		{expr: "d.`name`i", want: `2`},   // literal form: same rule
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

// A prepared statement keeps one expression tree and evaluates it in every execution, each
// time with its own parameter values. A computed name built from a parameter (d.[$f]) must
// use the value of the current execution, not the one from the first.
func TestFieldComputedNameParameter(t *testing.T) {
	item := makeItem(t, navItem)
	e := parseExpr(t, "d.[$f]") // parsed once, like a prepared plan

	for _, c := range []struct{ f, want string }{
		{"status", `"shipped"`},
		{"total", `40`},
		{"status", `"shipped"`},
	} {
		ctx := &paramContext{args: map[string]value.Value{"f": value.NewValue(c.f)}}
		got, err := e.Evaluate(item, ctx)
		if err != nil {
			t.Fatalf("$f = %q: %v", c.f, err)
		}
		checkResult(t, "d.[$f] with $f = "+c.f, got, c.want)
	}
}

// array walk after empty brackets (arr[].f)
func TestFieldArrayWalk(t *testing.T) {
	runEvalCases(t, []evalCase{
		{"d.items[].price", navItem, `[10, 30]`},              // elements without the field are skipped
		{"d.items[:].price", navItem, `[10, 30]`},             // [:] is the same as []
		{"d.items[].nothere", navItem, "MISSING"},             // nothing found
		{"d.m[].x", navItem, `[1, 2, 3]`},                     // element arrays are walked too
		{"d.tagsets[].tags", navItem, `["a", "b", "c", "d"]`}, // array results flattened one level
		{"d.status[].x", navItem, "MISSING"},                  // [] on a non-array
		{"d.items[1:].price", navItem, "MISSING"},             // a non-empty slice does not walk
		{`d.items[].["price"]`, navItem, "MISSING"},           // computed names do not walk
	})
}

// array walk over more elements than the initial result capacity (16)
func TestFieldArrayWalkLarge(t *testing.T) {
	items := make([]any, 40)
	want := make([]any, 0, 40)
	for i := range items {
		items[i] = map[string]any{"p": i}
		want = append(want, i)
	}
	doc, _ := json.Marshal(map[string]any{"d": map[string]any{"items": items}})
	exp, _ := json.Marshal(want)
	runEvalCases(t, []evalCase{{"d.items[].p", string(doc), string(exp)}})
}

// Field.DoEvaluate is called directly by SEARCH_META
func TestFieldDoEvaluate(t *testing.T) {
	obj := value.NewValue(map[string]any{"a": 1, "B": 2})
	sensitive := expression.NewField(nil, expression.NewFieldName("a", false))
	insensitive := expression.NewField(nil, expression.NewFieldName("b", true))

	cases := []struct {
		label string
		field *expression.Field
		first value.Value
		fname value.Value
		want  string
	}{
		{"object, string name", sensitive, obj, value.NewValue("a"), `1`},
		{"object, missing field", sensitive, obj, value.NewValue("zz"), "MISSING"},
		{"case-insensitive", insensitive, obj, value.NewValue("b"), `2`},
		{"MISSING object", sensitive, value.MISSING_VALUE, value.NewValue("a"), "MISSING"},
		{"NULL object", sensitive, value.NULL_VALUE, value.NewValue("a"), `null`},
		{"MISSING name", sensitive, obj, value.MISSING_VALUE, "MISSING"},
		{"number name", sensitive, obj, value.NewValue(5), `null`},
	}
	for _, c := range cases {
		got, err := c.field.DoEvaluate(nil, c.first, c.fname)
		if err != nil {
			t.Fatalf("%s: %v", c.label, err)
		}
		checkResult(t, c.label, got, c.want)
	}
}

// Field must not write to itself during Evaluate: the expression tree is shared by parallel
// operators and by executions of a prepared statement. Run with -race.
func TestFieldConcurrentEvaluate(t *testing.T) {
	item := makeItem(t, navItem)
	for _, c := range []struct{ expr, want string }{
		{`d.["status"]`, `"shipped"`}, // constant computed name (was cached)
		{"d.[k]", `40`},
		{"d.status", `"shipped"`},
		{"d.items[].price", `[10, 30]`},
	} {
		evalConcurrently(t, parseExpr(t, c.expr), item, c.want, 8, 500)
	}
}
