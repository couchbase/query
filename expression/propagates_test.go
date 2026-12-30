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

// Every built-in function with MISSING and NULL in each position: it must not have a value when it claims to propagate them, the
// index spans and the constant folding depend on it.
func TestFunctionsPropagate(t *testing.T) {
	vals := []interface{}{1, "a", nil, true, []interface{}{1, "a"}, map[string]interface{}{"a": 1}}
	ctx := &IndexContext{}
	count := 0

	check := func(f Function, args Expressions, null bool) (ok bool) {
		defer func() {
			if recover() != nil {
				ok = true // not valid arguments, or needs a context that isn't available here
			}
		}()
		expr := f.Constructor()(args...)
		item := map[string]interface{}{}
		propagates := expr.PropagatesMissing()
		if null {
			item["m"] = nil
			propagates = expr.PropagatesNull()
		}
		if !propagates {
			return true
		}
		count++
		v, err := expr.Evaluate(value.NewValue(item), ctx)
		if err == nil && v != nil && v.Type() > value.NULL {
			t.Errorf("%v with m %v is %v", expr, item, v)
			return false
		}
		return true
	}

	for name, f := range _FUNCTIONS {
		if name == "flatten_keys" { // only for index keys
			continue
		}
	next:
		for argc := max(1, f.MinArgs()); argc <= min(4, f.MaxArgs()); argc++ {
			total := 1
			for i := 1; i < argc; i++ {
				total *= len(vals)
			}
			for n := 0; n < argc*total; n++ {
				args := make(Expressions, argc)
				for i, k := 0, n/argc; i < argc; i++ {
					if i == n%argc {
						args[i] = NewIdentifier("m")
					} else {
						args[i] = NewConstant(vals[k%len(vals)])
						k /= len(vals)
					}
				}
				if !check(f, args, false) || !check(f, args, true) {
					break next
				}
			}
		}
	}
	if count < 10000 {
		t.Errorf("only %d expressions checked", count)
	}
}

func TestFunctionsOfNullConstant(t *testing.T) {
	null := NewConstant(nil)
	for _, c := range []struct {
		expr     Expression
		expected interface{}
	}{
		{NewJSONEncode(null), "null"},
		{NewBase64Encode(null), "bnVsbA=="},
		{NewToNumber(NewConstant(1), null), 1},
		{NewLower(null), nil},
	} {
		if v := c.expr.Value(); v == nil || !v.EquivalentTo(value.NewValue(c.expected)) {
			t.Errorf("%v is %v, expected %v", c.expr, v, c.expected)
		}
	}

	a := NewIdentifier("a")
	for _, c := range []struct {
		expr      Expression
		propagate bool
	}{
		{NewToNumber(a), true},
		{NewToNumber(a, NewConstant(",")), true},
		{NewToNumber(NewConstant(1), a), false},
		{NewLower(NewJSONEncode(a)), false},
	} {
		if c.expr.PropagatesNull() != c.propagate || c.expr.PropagatesMissing() != c.propagate {
			t.Errorf("%v: propagates NULL %v, MISSING %v", c.expr, c.expr.PropagatesNull(), c.expr.PropagatesMissing())
		}
	}
}
