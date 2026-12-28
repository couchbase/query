//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression_test

import (
	"fmt"
	"testing"

	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/expression/parser"
	"github.com/couchbase/query/value"
)

// The result of an expression can outlive the row, ex: MIN() keeps it. It is then tracked and the row is recycled. A row of
// FROM (SELECT RAW ..) AS x is x itself: a new array or object that has x in it must track it too.
func TestResultOutlivesRow(t *testing.T) {
	exprs := []string{
		"x", "[x]", "{'a':x}", "x.o",
		"ARRAY_APPEND([1], x)", "ARRAY_APPEND([1], 2, x)", "ARRAY_PREPEND(x, [1])", "ARRAY_PUT([1], x)",
		"ARRAY_INSERT([1], 0, x)", "ARRAY_REPLACE([1,2], 1, x)", "ARRAY_REPLACE_EQUIVALENT([1,2], 1, x)",
		"ARRAY_REPEAT(x, 2)", "ARRAY_CONCAT([x], [1])", "ARRAY_REVERSE([1, x])", "ARRAY_SWAP([1, x], 0, 1)",
		"ARRAY_DISTINCT([x, x])", "ARRAY_FLATTEN([[x]], 1)", "ARRAY_REMOVE([1, x], 1)", "ARRAY_SORT([x, 1])",
		"ARRAY_UNION([x], [1])", "ARRAY_INTERSECT([x], [x, 1])", "ARRAY_SYMDIFF([x], [1])", "ARRAY_SYMDIFFN([x], [1])",
		"ARRAY_EXCEPT([x], [1])", "ARRAY_STAR([x])", "[1, x][0:2]", "TO_ARRAY(x)", "ARRAY_MOVE([1, x], 0, 1)",
		"ARRAY x FOR v IN [1] END", "ARRAY v FOR v IN [x] END", "FIRST x FOR v IN [1] END", "FIRST v FOR v IN [x] END",
		"ARRAY {'v':x} FOR v IN [1] END", "OBJECT v:x FOR v IN ['a'] END", "OBJECT 'a':v FOR v IN [x] END",
		"OBJECT_VALUES({'a':x})", "OBJECT_PAIRS({'a':x})", "OBJECT_PAIRS_NESTED({'a':x})", "OBJECT_ADD({'b':1}, 'a', x)",
		"OBJECT_PUT({'a':1}, 'a', x)", "OBJECT_CONCAT({'b':1}, {'a':x})", "OBJECT_CONCAT2({'b':1}, [{'a':x}])",
		"OBJECT_REPLACE({'a':1}, 1, x)", "OBJECT_RENAME({'a':x}, 'a', 'b')", "OBJECT_REMOVE({'a':x,'b':1}, 'b')",
		"OBJECT_UNWRAP({'a':x})", "OBJECT_FILTER({'a':x}, {'pattern':'a'})", "OBJECT_TYPES({'a':x})",
		"OBJECT_VALUES(x)", "OBJECT_PAIRS(x)", "OBJECT_PAIRS_NESTED(x)", "OBJECT_ADD(x, 'z', 1)", "OBJECT_PUT(x, 'z', 1)",
		"OBJECT_CONCAT(x, {'z':1})", "OBJECT_REPLACE(x, 1, 2)", "OBJECT_RENAME(x, 'n', 'z')", "OBJECT_REMOVE(x, 'n')",
		"OBJECT_FILTER(x, {'pattern':'o'})", "OBJECT_FILTER({'a':{'b':x}}, {'pattern':'a.b'})",
		"OBJECT_FILTER([{'a':x}], {'pattern':'a'})", "x.arr[].k", "[{'f':x}][].f", "OBJECT_ADD({'b':1}, 'a', x.o)", "ARRAY_APPEND([1], x.o)", "ARRAY v FOR v IN x.arr END",
		"ARRAY_REVERSE(x.arr)", "x.arr[0:1]", "x.arr[0]", "ARRAY_CONCAT(x.arr, [1])", "ARRAY_FLATTEN(x.arr, 1)",
		"ARRAY_DISTINCT(x.arr)", "ARRAY_SORT(x.arr)", "x.arr[*].k", "ARRAY_STAR(x.arr)", "[x][*].o", "TO_OBJECT(x)",
		"ARRAY_UNION(x.arr, [1])", "ARRAY_INTERSECT(x.arr, x.arr)", "ARRAY_SYMDIFF(x.arr, [1])", "ARRAY_SYMDIFFN(x.arr, [1])",
		"ARRAY_EXCEPT(x.arr, [1])", "ARRAY_REMOVE(x.arr, 1)", "ARRAY_REPLACE(x.arr, 1, 2)", "ARRAY_MOVE(x.arr, 0, 0)",
		"ARRAY_SWAP(ARRAY_CONCAT(x.arr, [1]), 0, 1)", "x.arr[0:]", "ARRAY_CONCAT([1], x.arr)[1:]",
		"OBJECT_INNERPAIRS(x)", "OBJECT_INNERVALUES(x)", "OBJECT_REMOVE_FIELDS(x, 'n')", "OBJECT_EXTRACT(x, {'pattern':''})",
		"IFMISSING(x, 1)", "CASE WHEN true THEN x ELSE 1 END", "GREATEST(x, 1)", "LEAST(x, {'a':1})",
	}

	ctx := expression.NewIndexContext()
	for _, s := range exprs {
		expr, err := parser.Parse(s)
		if err != nil {
			t.Errorf("%s: %v", s, err)
			continue
		}
		func() {
			step := "evaluate"
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: %s: %v", s, step, r)
				}
			}()
			inner := value.NewAnnotatedValue(map[string]interface{}{"k": 7})
			elem := value.NewAnnotatedValue(map[string]interface{}{"k": 8})
			obj := map[string]interface{}{"n": 1, "o": inner, "arr": value.NewTrackedValue([]interface{}{elem})}
			x := value.NewAnnotatedValue(value.NewTrackedValue(obj))
			elem.Recycle() // the array has its own reference

			item := value.NewAnnotatedValue(value.NewScopeValue(map[string]interface{}{"x": x}, nil))
			rv, err := expr.Evaluate(item, ctx)
			if err != nil {
				t.Errorf("%s: %v", s, err)
				return
			}
			want := fmt.Sprint(rv.String())
			step = "use after the row is recycled"
			rv.Track()
			x.Recycle()
			if x.RefCnt() > 0 {
				// some other reference is never released, the pool doesn't get it
				step = "use"
			}
			for i := 0; i < 4; i++ {
				// use whatever went back to the pool
				value.NewAnnotatedValue(map[string]interface{}{"other": i})
			}
			if got := rv.String(); got != want {
				t.Errorf("%s: got %s, want %s", s, got, want)
			}
		}()
	}
}

// SET a = ARRAY_APPEND(a, 2), a[4] = 9: the copy of the result can be extended
func TestTrackedResultExtend(t *testing.T) {
	ctx := expression.NewIndexContext()
	for s, want := range map[string]string{
		"ARRAY_APPEND([1],2)":        "[1,2,null,null,9]",
		"ARRAY_SORT([2,1])":          "[1,2,null,null,9]",
		"ARRAY_CONCAT([1],[2])":      "[1,2,null,null,9]",
		"ARRAY v FOR v IN [1,2] END": "[1,2,null,null,9]",
		"[1,2]":                      "[1,2,null,null,9]",
	} {
		expr, err := parser.Parse(s)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		rv, err := expr.Evaluate(nil, ctx)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		before := rv.String()
		c := rv.CopyForUpdate()
		if err = c.SetIndex(4, 9); err != nil || c.String() != want {
			t.Errorf("%s: got %v %v, want %s", s, c, err, want)
		}
		if rv.String() != before {
			t.Errorf("%s: original changed to %v", s, rv)
		}
	}
}

// the arrays in the result of arr[*]: MISSING is removed, a single value is unwrapped
func TestInnerValuesArrayStar(t *testing.T) {
	ctx := expression.NewIndexContext()
	for s, want := range map[string]string{
		`OBJECT_INNERVALUES([{"a":1},{"b":2},{"a":3}][*])`: `[[1,3],2]`,
		`OBJECT_INNERPAIRS([{"a":1},{"b":2},{"a":3}][*])`:  `[{"name":"a","val":[1,3]},{"name":"b","val":2}]`,
	} {
		expr, err := parser.Parse(s)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		rv, err := expr.Evaluate(nil, ctx)
		if err != nil || rv.String() != want {
			t.Errorf("%s: got %v %v, want %s", s, rv, err, want)
		}
	}
}

// TO_ARRAY() of a raw document: field names are sorted, whether the document was used before or not
func TestToArrayRawDocument(t *testing.T) {
	expr, err := parser.Parse("TO_ARRAY(x)")
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"n":1,"a":{"z":1,"b":2}}`)
	for _, x := range []value.Value{value.NewValue(raw), value.NewAnnotatedValue(value.NewValue(raw))} {
		item := value.NewAnnotatedValue(value.NewScopeValue(map[string]interface{}{"x": x}, nil))
		rv, err := expr.Evaluate(item, expression.NewIndexContext())
		if err != nil {
			t.Fatal(err)
		}
		b, err := rv.MarshalJSON()
		if want := `[{"a":{"b":2,"z":1},"n":1}]`; err != nil || string(b) != want {
			t.Errorf("got %s %v, want %s", b, err, want)
		}
	}
}
