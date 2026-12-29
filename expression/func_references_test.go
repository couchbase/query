//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression_test

import (
	"strings"
	"testing"

	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/expression/parser"
	"github.com/couchbase/query/value"
)

type parseContext struct {
	expression.Context
}

func (this *parseContext) Parse(s string) (interface{}, error) {
	return parser.Parse(s)
}

type upperIdentifiers struct {
	expression.MapperBase
}

func newUpperIdentifiers() *upperIdentifiers {
	rv := &upperIdentifiers{}
	rv.SetMapper(rv)
	rv.SetMapFunc(func(expr expression.Expression) (expression.Expression, error) {
		if id, ok := expr.(*expression.Identifier); ok {
			return expression.NewIdentifier(strings.ToUpper(id.Identifier())), nil
		}
		return expr, expr.MapChildren(rv)
	})
	return rv
}

// MB-76709, MB-76710: the values used in the paths of EXCLUDE
func TestReferences(t *testing.T) {
	tests := []struct {
		expr     string
		values   string
		mapped   string
		constant bool
	}{
		{"d", "", "`d`", true},
		{"d.a", "", "(`d`.`a`)", true},
		{"d.a[1]", "1", "((`d`.`a`)[1])", true},
		{"d.a[*].x", "", "(((`d`.`a`)[*]).`x`)", true},
		{"d.a[0:1]", "0,1", "((`d`.`a`)[0 : 1])", true},
		{"d.[\"a\"]", "\"a\"", "(`d`.[\"a\"])", true},
		{"d.[k]", "`k`", "(`d`.[`K`])", false},
		{"d.[k].x", "`k`", "((`d`.[`K`]).`x`)", false},
		{"d.a[i]", "`i`", "((`d`.`a`)[`I`])", false},
		{"d.a[i].[k]", "`k`,`i`", "(((`d`.`a`)[`I`]).[`K`])", false},
		{"d.a[i:]", "`i`", "((`d`.`a`)[`I` : ])", false},
		{"d.a[0:j]", "0,`j`", "((`d`.`a`)[0 : `J`])", false},
		{"\"d.a\"", "\"d.a\"", "\"d.a\"", true},
		{"\"d.a, d.[k]\"", "\"d.a, d.[k]\"", "\"d.a, d.[k]\"", false},
		{"h || \"\"", "(`h` || \"\")", "(`H` || \"\")", false},
	}

	item := value.NewAnnotatedValue(map[string]interface{}{"d": map[string]interface{}{"a": 1}, "k": "a", "i": 0, "j": 1,
		"h": "d.a"})
	context := &parseContext{expression.NewIndexContext()}
	for _, test := range tests {
		expr, err := parser.Parse(test.expr)
		if err != nil {
			t.Fatalf("%s: %v", test.expr, err)
		}
		exprs := expression.Expressions{expr}
		var values []string
		for _, v := range expression.ReferenceValues(exprs) {
			values = append(values, v.String())
		}
		if s := strings.Join(values, ","); s != test.values {
			t.Errorf("%s: values %s, want %s", test.expr, s, test.values)
		}
		if _, constant, err := expression.GetReferences(exprs, item, context, nil); err != nil || constant != test.constant {
			t.Errorf("%s: constant %v %v, want %v", test.expr, constant, err, test.constant)
		}
		if err := expression.MapReferenceValues(exprs, newUpperIdentifiers()); err != nil || exprs[0].String() != test.mapped {
			t.Errorf("%s: mapped to %s %v, want %s", test.expr, exprs[0].String(), err, test.mapped)
		}
	}
}

// The values used in the paths of a constant string
func TestExpandReferences(t *testing.T) {
	for _, test := range []struct {
		expr     string
		expanded string
	}{
		{"\"d.[t.k]\"", "(`d`.[(`t`.`k`)])"},
		{"\"d.a, d.b[t.i].c\"", "(`d`.`a`),(((`d`.`b`)[(`t`.`i`)]).`c`)"},
		{"\"d.\" || \"[k]\"", "(`d`.[`k`])"},
		{"\"d.a\"", "\"d.a\""},
		{"\"d.[\\\"a\\\"]\"", "\"d.[\\\"a\\\"]\""},
		{"\"d.[\"", "\"d.[\""},
		{"\"d.[k] || 1\"", "\"d.[k] || 1\""},
		{"\"d.[curl(k)]\"", "\"d.[curl(k)]\""},
		{"d.[k]", "(`d`.[`k`])"},
		{"h || \"d.[k]\"", "(`h` || \"d.[k]\")"},
		{"$p", "$p"},
	} {
		expr, err := parser.Parse(test.expr)
		if err != nil {
			t.Fatalf("%s: %v", test.expr, err)
		}
		var expanded []string
		for _, e := range expression.ExpandReferences(expression.Expressions{expr}, parser.Parse) {
			expanded = append(expanded, e.String())
		}
		if s := strings.Join(expanded, ","); s != test.expanded {
			t.Errorf("%s: %s, want %s", test.expr, s, test.expanded)
		}
	}
}

// Nothing is excluded if a value in a path is MISSING. It is an error in a string that is only known at run time: the value may
// not have been fetched.
func TestReferencesMissingValue(t *testing.T) {
	item := value.NewAnnotatedValue(map[string]interface{}{"d": map[string]interface{}{"a": 1}, "h": "d.[k]"})
	context := &parseContext{expression.NewIndexContext()}
	for _, test := range []struct {
		expr string
		fail bool
	}{
		{"d.[k]", false},
		{"d.a[k]", false},
		{"nothing || \"\"", false},
		{"h || \"\"", true},
	} {
		expr, err := parser.Parse(test.expr)
		if err != nil {
			t.Fatalf("%s: %v", test.expr, err)
		}
		refs, _, err := expression.GetReferences(expression.Expressions{expr}, item, context, nil)
		if (err != nil) != test.fail || len(refs) > 0 {
			t.Errorf("%s: %v %v, want error %v", test.expr, refs, err, test.fail)
		}
	}
}
