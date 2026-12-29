//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"testing"

	"github.com/couchbase/query/value"
)

// Every built-in function and operator, with the MISSING operand in each position: if MissingWithOperand() is true the result has to
// be MISSING.
func TestMissingWithOperand(t *testing.T) {
	m := NewIdentifier("m")
	vals := []interface{}{1, "a", "day", "2020-01-01T00:00:00Z", nil, true, []interface{}{1, "a"}, map[string]interface{}{"a": 1}}
	item := value.NewValue(map[string]interface{}{})
	ctx := &IndexContext{}

	check := func(name string, argc int, create func(args ...Expression) Expression) bool {
		found := false
		for pos := 0; pos < argc; pos++ {
			total := 1
			for i := 1; i < argc; i++ {
				total *= len(vals)
			}
			for n := 0; n < total; n++ {
				args := make(Expressions, argc)
				for i, k := 0, n; i < argc; i++ {
					if i == pos {
						args[i] = m
					} else {
						args[i] = NewConstant(vals[k%len(vals)])
						k /= len(vals)
					}
				}
				expr := func() (expr Expression) {
					defer func() { recover() }() // e.g. options that are not an object
					return create(args...)
				}()
				if expr == nil || !MissingWithOperand(expr, m) {
					continue
				}
				found = true
				v, err := func() (v value.Value, err error) {
					defer func() {
						if recover() != nil {
							v = nil // needs a context that isn't available here
						}
					}()
					return expr.Evaluate(item, ctx)
				}()
				if err == nil && v != nil && v.Type() != value.MISSING {
					t.Errorf("%s: %v is %v", name, expr, v)
					return true
				}
			}
		}
		return found
	}

	count := 0
	for name, f := range _FUNCTIONS {
		for argc := max(1, f.MinArgs()); argc <= min(4, f.MaxArgs()); argc++ {
			if check(name, argc, func(args ...Expression) Expression { return f.Constructor()(args...) }) {
				count++
			}
		}
	}
	if count < 200 {
		t.Errorf("only %d functions checked", count)
	}

	for name, create := range map[string]func(args ...Expression) Expression{
		"add":     func(a ...Expression) Expression { return NewAdd(a...) },
		"sub":     func(a ...Expression) Expression { return NewSub(a[0], a[1]) },
		"mult":    func(a ...Expression) Expression { return NewMult(a...) },
		"div":     func(a ...Expression) Expression { return NewDiv(a[0], a[1]) },
		"mod":     func(a ...Expression) Expression { return NewMod(a[0], a[1]) },
		"concat":  func(a ...Expression) Expression { return NewConcat(a...) },
		"field":   func(a ...Expression) Expression { return NewField(a[0], a[1]) },
		"element": func(a ...Expression) Expression { return NewElement(a[0], a[1]) },
		"slice":   func(a ...Expression) Expression { return NewSlice(a[0], a[1]) },
	} {
		if !check(name, 2, create) {
			t.Errorf("%s: not checked", name)
		}
	}

	for _, expr := range []Expression{
		NewIfMissing(m, NewConstant(1)),
		NewLower(NewIfMissing(m, NewConstant("a"))),
		NewArrayConstruct(m),
		NewJSONEncode(m),
		NewIsNull(NewIfNull(m, NewConstant(1))),
		NewLower(NewIdentifier("x")),
	} {
		if MissingWithOperand(expr, m) {
			t.Errorf("%v: must be false", expr)
		}
	}
}
