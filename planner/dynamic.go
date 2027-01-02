//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"github.com/couchbase/query/expression"
)

// Converts the predicate to use a dynamic index. aliases are the keyspace and the UNNESTs of its arrays,
// otherKeys the other keys of the index
func DynamicFor(pred expression.Expression, aliases map[string]bool, variable *expression.Identifier,
	pairs *expression.Pairs, otherKeys expression.Expressions) (expr expression.Expression, err error) {

	pred = pred.Copy()
	pred, err = Fold(pred)
	if err != nil {
		return nil, err
	}

	dyn := newDynamic(aliases, variable, pairs, otherKeys)
	rv, err := pred.Accept(dyn)
	if err != nil {
		return nil, err
	}

	return rv.(expression.Expression), nil
}

type dynamic struct {
	expression.MapperBase

	aliases   map[string]bool // keyspace alias and UNNEST aliases
	variable  *expression.Identifier
	pairs     *expression.Pairs
	otherKeys expression.Expressions
}

func newDynamic(aliases map[string]bool, variable *expression.Identifier, pairs *expression.Pairs,
	otherKeys expression.Expressions) *dynamic {
	rv := &dynamic{
		aliases:   aliases,
		variable:  variable,
		pairs:     pairs,
		otherKeys: otherKeys,
	}

	rv.SetMapper(rv)
	rv.SetMapFunc(
		func(expr expression.Expression) (expression.Expression, error) {
			alias := rv.fieldName(expr)
			if alias == "" {
				return expr, nil
			}

			sat := expression.NewAnd(
				expression.NewGE(
					rv.NewVariable(),
					rv.NewArray(alias, true),
				),
				expression.NewLT(
					rv.NewVariable(),
					rv.NewArray(expression.NewSuccessor(expression.NewConstant(alias))),
				),
			)
			any := expression.NewAny(rv.NewBindings(), sat)
			return expression.NewAnd(expr, any), nil
		})

	return rv
}

// Collection

func (this *dynamic) VisitAny(expr *expression.Any) (rv interface{}, err error) {
	if !this.canReplaceBindings(expr) {
		return expr, nil
	}

	rsat := expr.Satisfies().Copy()

	for _, binding := range expr.Bindings() {
		id := expression.NewIdentifier(binding.Variable())
		id.SetBindingVariable(true)
		rsat, _, err = expression.ReplaceExpr(rsat, id, binding.Expression())
		if err != nil {
			return nil, err
		}
	}

	return rsat.Accept(this)
}

func (this *dynamic) VisitAnyEvery(expr *expression.AnyEvery) (rv interface{}, err error) {
	if !this.canReplaceBindings(expr) {
		return expr, nil
	}

	rsat := expr.Satisfies().Copy()

	for _, binding := range expr.Bindings() {
		id := expression.NewIdentifier(binding.Variable())
		id.SetBindingVariable(true)
		rsat, _, err = expression.ReplaceExpr(rsat, id, binding.Expression())
		if err != nil {
			return nil, err
		}
	}

	return rsat.Accept(this)
}

func (this *dynamic) VisitExists(expr *expression.Exists) (interface{}, error) {
	alias := this.fieldName(expr.Operand())
	if alias == "" {
		return expr, nil
	}

	sat := expression.NewAnd(
		expression.NewGT(
			this.NewVariable(),
			expression.EMPTY_ARRAY_EXPR,
		),
		expression.NewLT(
			this.NewVariable(),
			expression.EMPTY_OBJECT_EXPR,
		),
	)
	any := expression.NewAny(this.NewBindings(), sat)
	return expression.NewAnd(expr, any), nil
}

func (this *dynamic) VisitIn(expr *expression.In) (interface{}, error) {
	alias := this.fieldName(expr.First())
	cons, ok := expr.Second().(*expression.ArrayConstruct)

	if alias == "" || !ok {
		return expr, nil
	}

	statics := make([]expression.Expression, len(cons.Operands()))
	for i, op := range cons.Operands() {
		statics[i] = op.Static()
		if statics[i] == nil {
			return expr, nil
		}
	}

	pairs := make([]expression.Expression, len(statics))
	for i, s := range statics {
		pairs[i] = this.NewArray(alias, s)
	}

	sat := expression.NewIn(
		this.NewVariable(),
		expression.NewArrayConstruct(pairs...),
	)
	any := expression.NewAny(this.NewBindings(), sat)
	return expression.NewAnd(expr, any), nil
}

// Comparison

func (this *dynamic) VisitBetween(expr *expression.Between) (interface{}, error) {
	alias := this.fieldName(expr.First())
	low := expr.Second().Static()
	high := expr.Third().Static()

	if alias == "" || low == nil || high == nil {
		return expr, nil
	}

	sat := expression.NewAnd(
		expression.NewGE(
			this.NewVariable(),
			this.NewArray(alias, low),
		),
		expression.NewLE(
			this.NewVariable(),
			this.NewArray(alias, high),
		),
	)
	any := expression.NewAny(this.NewBindings(), sat)
	return expression.NewAnd(expr, any), nil
}

func (this *dynamic) VisitEq(expr *expression.Eq) (interface{}, error) {
	alias := this.fieldName(expr.First())
	static := expr.Second().Static()

	if alias == "" || static == nil {
		alias = this.fieldName(expr.Second())
		static = expr.First().Static()
	}

	if alias == "" || static == nil {
		return expr, nil
	}

	sat := expression.NewEq(
		this.NewVariable(),
		this.NewArray(alias, static),
	)
	any := expression.NewAny(this.NewBindings(), sat)
	return expression.NewAnd(expr, any), nil
}

func (this *dynamic) VisitLE(expr *expression.LE) (interface{}, error) {
	alias := this.fieldName(expr.First())
	static := expr.Second().Static()

	if alias == "" || static == nil {
		alias = this.fieldName(expr.Second())
		static = expr.First().Static()
		if alias != "" && static != nil {
			return this.visitGE(expr, alias, static)
		}
	}

	if alias == "" || static == nil {
		return expr, nil
	}

	sat := expression.NewAnd(
		expression.NewGE(
			this.NewVariable(),
			this.NewArray(alias, false),
		),
		expression.NewLE(
			this.NewVariable(),
			this.NewArray(alias, static),
		),
	)
	any := expression.NewAny(this.NewBindings(), sat)
	return expression.NewAnd(expr, any), nil
}

func (this *dynamic) visitGE(expr *expression.LE, alias string, static expression.Expression) (
	interface{}, error) {

	sat := expression.NewAnd(
		expression.NewGE(
			this.NewVariable(),
			this.NewArray(alias, static),
		),
		expression.NewLT(
			this.NewVariable(),
			this.NewArray(expression.NewSuccessor(expression.NewConstant(alias))),
		),
	)
	any := expression.NewAny(this.NewBindings(), sat)
	return expression.NewAnd(expr, any), nil
}

func (this *dynamic) VisitLike(expr *expression.Like) (interface{}, error) {
	alias := this.fieldName(expr.First())
	static := expr.Second().Static()
	escape := expr.Escape().Static()

	if alias == "" || static == nil {
		return expr, nil
	}

	sat := expression.NewAnd(
		expression.NewGE(
			this.NewVariable(),
			this.NewArray(alias, expression.NewLikePrefix(static, escape)),
		),
		expression.NewLT(
			this.NewVariable(),
			this.NewArray(alias, expression.NewLikeStop(static, escape)),
		),
	)
	any := expression.NewAny(this.NewBindings(), sat)
	return expression.NewAnd(expr, any), nil
}

func (this *dynamic) VisitLT(expr *expression.LT) (interface{}, error) {
	alias := this.fieldName(expr.First())
	static := expr.Second().Static()

	if alias == "" || static == nil {
		alias = this.fieldName(expr.Second())
		static = expr.First().Static()
		if alias != "" && static != nil {
			return this.visitGT(expr, alias, static)
		}
	}

	if alias == "" || static == nil {
		return expr, nil
	}

	sat := expression.NewAnd(
		expression.NewGE(
			this.NewVariable(),
			this.NewArray(alias, false),
		),
		expression.NewLT(
			this.NewVariable(),
			this.NewArray(alias, static),
		),
	)
	any := expression.NewAny(this.NewBindings(), sat)
	return expression.NewAnd(expr, any), nil
}

func (this *dynamic) visitGT(expr *expression.LT, alias string, static expression.Expression) (
	interface{}, error) {

	sat := expression.NewAnd(
		expression.NewGT(
			this.NewVariable(),
			this.NewArray(alias, static),
		),
		expression.NewLT(
			this.NewVariable(),
			this.NewArray(expression.NewSuccessor(expression.NewConstant(alias))),
		),
	)
	any := expression.NewAny(this.NewBindings(), sat)
	return expression.NewAnd(expr, any), nil
}

func (this *dynamic) VisitIsNotMissing(expr *expression.IsNotMissing) (interface{}, error) {
	alias := this.fieldName(expr.Operand())
	if alias == "" {
		return expr, nil
	}

	sat := expression.NewAnd(
		expression.NewGT(
			this.NewVariable(),
			this.NewArray(alias),
		),
		expression.NewLT(
			this.NewVariable(),
			this.NewArray(expression.NewSuccessor(expression.NewConstant(alias))),
		),
	)
	any := expression.NewAny(this.NewBindings(), sat)
	return expression.NewAnd(expr, any), nil
}

func (this *dynamic) VisitIsNotNull(expr *expression.IsNotNull) (interface{}, error) {
	alias := this.fieldName(expr.Operand())
	if alias == "" {
		return expr, nil
	}

	sat := expression.NewAnd(
		expression.NewGE(
			this.NewVariable(),
			this.NewArray(alias, false),
		),
		expression.NewLT(
			this.NewVariable(),
			this.NewArray(expression.NewSuccessor(expression.NewConstant(alias))),
		),
	)
	any := expression.NewAny(this.NewBindings(), sat)
	return expression.NewAnd(expr, any), nil
}

func (this *dynamic) VisitIsNull(expr *expression.IsNull) (interface{}, error) {
	alias := this.fieldName(expr.Operand())
	if alias == "" {
		return expr, nil
	}

	sat := expression.NewAnd(
		expression.NewGT(
			this.NewVariable(),
			this.NewArray(alias),
		),
		expression.NewLT(
			this.NewVariable(),
			this.NewArray(alias, false),
		),
	)
	any := expression.NewAny(this.NewBindings(), sat)
	return expression.NewAnd(expr, any), nil
}

func (this *dynamic) VisitIsValued(expr *expression.IsValued) (interface{}, error) {
	alias := this.fieldName(expr.Operand())
	if alias == "" {
		return expr, nil
	}

	sat := expression.NewAnd(
		expression.NewGE(
			this.NewVariable(),
			this.NewArray(alias, false),
		),
		expression.NewLT(
			this.NewVariable(),
			this.NewArray(expression.NewSuccessor(expression.NewConstant(alias))),
		),
	)
	any := expression.NewAny(this.NewBindings(), sat)
	return expression.NewAnd(expr, any), nil
}

// Logic

func (this *dynamic) VisitAnd(expr *expression.And) (interface{}, error) {
	return expr, expr.MapChildren(this)
}

func (this *dynamic) VisitNot(expr *expression.Not) (interface{}, error) {
	alias := this.fieldName(expr.Operand())
	if alias == "" {
		return expr, nil
	}

	// operand IS NOT NULL
	sat := expression.NewAnd(
		expression.NewGE(
			this.NewVariable(),
			this.NewArray(alias, false),
		),
		expression.NewLT(
			this.NewVariable(),
			this.NewArray(expression.NewSuccessor(expression.NewConstant(alias))),
		),
	)
	any := expression.NewAny(this.NewBindings(), sat)
	return expression.NewAnd(expr, any), nil
}

func (this *dynamic) VisitOr(expr *expression.Or) (interface{}, error) {
	return expr, expr.MapChildren(this)
}

func (this *dynamic) VisitFunction(expr expression.Function) (interface{}, error) {
	switch expr := expr.(type) {
	case *expression.RegexpLike:
		return this.visitRegexpLike(expr)
	default:
		return expr, nil
	}
}

func (this *dynamic) visitRegexpLike(expr *expression.RegexpLike) (interface{}, error) {
	alias := this.fieldName(expr.First())
	static := expr.Second().Static()

	if alias == "" || static == nil {
		return expr, nil
	}

	sat := expression.NewAnd(
		expression.NewGE(
			this.NewVariable(),
			this.NewArray(alias, expression.NewRegexpPrefix(static)),
		),
		expression.NewLT(
			this.NewVariable(),
			this.NewArray(alias, expression.NewRegexpStop(static)),
		),
	)
	any := expression.NewAny(this.NewBindings(), sat)
	return expression.NewAnd(expr, any), nil
}

// Internal

func (this *dynamic) NewVariable() *expression.Identifier {
	return this.variable
}

func (this *dynamic) NewBindings() expression.Bindings {
	binding := expression.NewSimpleBinding(
		this.variable.Identifier(),
		this.pairs,
	)
	return expression.Bindings{binding}
}

func (this *dynamic) NewArray(items ...interface{}) expression.Expression {
	exprs := make([]expression.Expression, len(items))
	for i, item := range items {
		switch item := item.(type) {
		case expression.Expression:
			exprs[i] = item
		default:
			exprs[i] = expression.NewConstant(item)
		}
	}

	return expression.NewArrayConstruct(exprs...)
}

// The field name to look up in PAIRS(), "" if the expression can't use it
func (this *dynamic) fieldName(expr expression.Expression) string {
	if expr == nil {
		return ""
	}

	if _, ok := expr.(*expression.Identifier); ok {
		return ""
	}

	// must be a path of the indexed keyspace
	alias, _, err := expression.PathString(expr)
	if err != nil || !this.aliases[alias] {
		return ""
	}

	// PAIRS() has the names as is, can't look up case insensitive
	if field, ok := expr.(*expression.Field); ok && field.CaseInsensitive() {
		return ""
	}

	return expr.Alias()
}

// PAIRS() has [name, element] only for the direct elements of an array field. The variable can be
// replaced with the binding expression only when it ranges over those. A subquery is not copied, thus
// a replacement would change the one of the statement. After the replacement the elements of the array
// look like the array itself: with v = 1 as c.a = 1, a key on a would only be scanned for a = 1.
func (this *dynamic) canReplaceBindings(pred expression.CollPredicate) bool {
	for _, binding := range pred.Bindings() {
		if binding.Descend() || binding.NameVariable() != "" ||
			this.fieldName(binding.Expression()) == "" ||
			expression.HasSubqueryCorrelatedWith(pred.Satisfies(), binding.Variable()) ||
			rangesOver(pred.Satisfies(), binding.Variable()) {
			return false
		}
		for _, key := range this.otherKeys {
			if key.DependsOn(binding.Expression()) {
				return false
			}
		}
	}

	return true
}

// Is there a nested collection predicate over the variable itself (i.e. array of arrays)
func rangesOver(expr expression.Expression, variable string) bool {
	if pred, ok := expr.(expression.CollPredicate); ok {
		for _, binding := range pred.Bindings() {
			id, ok := binding.Expression().(*expression.Identifier)
			if ok && id.Identifier() == variable {
				return true
			}
		}
	}

	for _, child := range expr.Children() {
		if rangesOver(child, variable) {
			return true
		}
	}

	return false
}
