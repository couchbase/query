//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package inline

import (
	"testing"

	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/functions"
	"github.com/couchbase/query/value"
)

type testName struct {
	functions.FunctionName
	name   string
	bodies map[string]functions.FunctionBody
}

func (this *testName) Name() string                           { return this.name }
func (this *testName) Key() string                            { return this.name }
func (this *testName) ProtectedKey() string                   { return this.name }
func (this *testName) Path() []string                         { return []string{"default", this.name} }
func (this *testName) IsGlobal() bool                         { return true }
func (this *testName) QueryContext() string                   { return "" }
func (this *testName) CheckStorage() bool                     { return false }
func (this *testName) ResetStorage()                          {}
func (this *testName) GetSystemEntry() functions.FunctionName { return nil }
func (this *testName) Load() (functions.FunctionBody, errors.Error) {
	return this.bodies[this.name], nil
}

func TestExprDepth(t *testing.T) {
	var expr expression.Expression = expression.NewIdentifier("x")
	if d := exprDepth(nil); d != 0 {
		t.Errorf("no expression: expected 0, got %v", d)
	}
	for depth := 1; depth <= 200; depth++ {
		if d := exprDepth(expr); d != depth {
			t.Fatalf("expected depth %v, got %v", depth, d)
		}
		body, err := NewInlineBody(expr, "")
		if err != nil {
			t.Fatalf("unexpected error %v", err)
		}
		if l := body.(*inlineBody).levels; l != 1+depth/_LEVEL_EXPR_DEPTH {
			t.Errorf("depth %v: unexpected number of levels %v", depth, l)
		}
		// the deepest operand counts, not the number of them
		expr = expression.NewAdd(expression.ONE_EXPR, expr, expression.ONE_EXPR)
	}
}

func TestIsRecursive(t *testing.T) {
	functions.FunctionsInit(64, func() bool { return false })

	bodies := make(map[string]functions.FunctionBody)
	call := func(name string, args ...expression.Expression) expression.Expression {
		return expression.NewUserDefinedFunction(&testName{name: name, bodies: bodies}, args...)
	}
	x := expression.NewIdentifier("x")
	one := expression.ONE_EXPR

	exprs := map[string]expression.Expression{
		"plain":      expression.NewAdd(x, one),
		"twice":      expression.NewAdd(call("plain", x), call("plain", one)),
		"diamond":    expression.NewAdd(call("twice", x), call("plain", x)),
		"nested_arg": call("plain", call("plain", x)),
		"unknown":    call("does_not_exist", x),
		"self":       expression.NewAdd(call("self", x), one),
		"mutual_a":   call("mutual_b", x),
		"mutual_b":   expression.NewAdd(one, call("mutual_a", x)),
		"calls_self": expression.NewAdd(call("plain", x), call("self", x)),
		"self_arg":   call("plain", call("self_arg", x)),
	}
	for name, expr := range exprs {
		body, err := NewInlineBody(expr, "")
		if err != nil {
			t.Fatalf("%v: unexpected error %v", name, err)
		}
		bodies[name] = body
	}

	for name, expected := range map[string]bool{
		"plain":      false,
		"twice":      false,
		"diamond":    false,
		"nested_arg": false,
		"unknown":    false,
		"self":       true,
		"mutual_a":   true,
		"mutual_b":   true,
		"calls_self": true,
		"self_arg":   true,
	} {
		if r := isRecursive(exprs[name], make(map[string]bool)); r != expected {
			t.Errorf("%v: expected recursive %v, got %v", name, expected, r)
		}
		if expected && bodies[name].Indexable() != value.FALSE {
			t.Errorf("%v: a recursive function must not be indexable", name)
		}
	}
	for _, name := range []string{"plain", "twice", "diamond"} {
		if bodies[name].Indexable() != value.TRUE {
			t.Errorf("%v: expected to be indexable", name)
		}
	}
}
