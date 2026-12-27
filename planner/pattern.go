//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"fmt"
	"regexp"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	base "github.com/couchbase/query/plannerbase"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

func (this *builder) PatternFor(baseKeyspace *base.BaseKeyspace, indexes []datastore.Index,
	formalizer *expression.Formalizer) error {

	pred := baseKeyspace.OrigPred()
	if pred == nil {
		return nil
	}

	suffixes := _PATTERN_INDEX_POOL.Get()
	defer _PATTERN_INDEX_POOL.Put(suffixes)
	tokens := _PATTERN_INDEX_POOL.Get()
	defer _PATTERN_INDEX_POOL.Put(tokens)

	collectPatternIndexes(pred, indexes, formalizer, suffixes, tokens)
	if len(suffixes) == 0 && len(tokens) == 0 {
		return nil
	}

	var err error
	pred = pred.Copy()
	dnf := base.NewDNF(pred, false, true)
	pred, err = dnf.Map(pred)
	if err != nil {
		return err
	}

	pat := newPattern(suffixes, tokens, this.context)
	rv, err := pred.Accept(pat)
	if err != nil {
		return err
	}

	// update filters list in baseKeyspace since new filters are generated above
	baseKeyspaces := base.CopyBaseKeyspaces(this.baseKeyspaces)
	_, err = this.processPredicateBase(rv.(expression.Expression), baseKeyspaces, false)
	if err != nil {
		return err
	}

	newKeyspace, ok := baseKeyspaces[baseKeyspace.Name()]
	if !ok {
		return errors.NewPlanInternalError(fmt.Sprintf("PatternFor: missing baseKeyspace %s", baseKeyspace.Name()))
	}

	err = addUnnestPreds(baseKeyspaces, newKeyspace)
	if err != nil {
		return err
	}

	baseKeyspace.SetFilters(newKeyspace.Filters(), newKeyspace.JoinFilters())
	err = CombineFilters(baseKeyspace, true)
	if err != nil {
		return err
	}

	return nil
}

type pattern struct {
	expression.MapperBase

	suffixes map[string]string
	tokens   map[string]string
	context  *PrepareContext
}

func newPattern(suffixes, tokens map[string]string, context *PrepareContext) *pattern {
	rv := &pattern{
		suffixes: suffixes,
		tokens:   tokens,
		context:  context,
	}

	rv.SetMapper(rv)
	return rv
}

/*
SUFFIXES() doesn't include the empty string, so a SUFFIXES() index doesn't have the documents where the source is an empty string,
and can't be used if the predicate is TRUE for those. The first operand of the predicate here is the empty string.

The value of the pattern may not be known when planning, e.g. a parameter of a statement that is prepared, a WITH alias, or a field
of the outer query in a correlated subquery. The index is still used then, as otherwise no such pattern could use it. If the pattern
turns out to match the empty string, e.g. "%", the documents where the source is an empty string are missed.
*/
func (this *pattern) matchesEmpty(pred expression.Expression) bool {
	if this.context != nil {
		if replaced, err := this.context.ReplaceParameters(pred, false); err == nil {
			pred = replaced
		}
	}
	for _, child := range pred.Children() {
		if child.Value() == nil {
			return false
		}
	}
	rv, err := pred.Evaluate(nil, nil)
	return err != nil || rv.Truth()
}

func (this *pattern) VisitLike(expr *expression.Like) (any, error) {
	source := expr.First()
	variable, ok := this.suffixes[source.String()]
	if !ok {
		return expr, nil
	}

	if this.matchesEmpty(expression.NewLike(expression.EMPTY_STRING_EXPR, expr.Second(), expr.Escape())) {
		return expr, nil
	}

	suffixes := expression.NewSuffixes(source)
	binding := expression.NewSimpleBinding(variable, suffixes)
	suffix := expression.NewLikeSuffix(expr.Second(), expr.Escape())
	sat := expression.NewLike(expression.NewIdentifier(variable), suffix, expr.Escape().Copy())
	any := expression.NewAny(expression.Bindings{binding}, sat)
	return expression.NewAnd(expr, any), nil
}

func (this *pattern) VisitFunction(expr expression.Function) (any, error) {
	switch expr := expr.(type) {
	case *expression.Contains:
		return this.visitContains(expr)
	case *expression.ContainsToken:
		return this.visitContainsToken(expr)
	case *expression.ContainsTokenLike:
		return this.visitContainsTokenLike(expr)
	case *expression.ContainsTokenRegexp:
		return this.visitContainsTokenRegexp(expr)
	case *expression.RegexpContains:
		return this.visitRegexpContains(expr)
	case *expression.RegexpLike:
		return this.visitRegexpLike(expr)
	default:
		return expr, nil
	}
}

func (this *pattern) visitContains(expr *expression.Contains) (any, error) {
	source := expr.First()
	variable, ok := this.suffixes[source.String()]
	if !ok {
		return expr, nil
	}

	if this.matchesEmpty(expression.NewContains(expression.EMPTY_STRING_EXPR, expr.Second())) {
		return expr, nil
	}

	suffixes := expression.NewSuffixes(source)
	binding := expression.NewSimpleBinding(variable, suffixes)
	// a \ is the escape character of LIKE; a % or _ can stay as it matches itself too
	backslash := expression.NewConstant("\\")
	escaped := expression.NewReplace(expr.Second(), backslash, expression.NewConstant("\\\\"))
	suffix := expression.NewConcat(escaped, expression.NewConstant("%"))
	sat := expression.NewLike(expression.NewIdentifier(variable), suffix, expression.DEFAULT_ESCAPE_EXPR)
	any := expression.NewAny(expression.Bindings{binding}, sat)
	return expression.NewAnd(expr, any), nil
}

func (this *pattern) visitContainsToken(expr *expression.ContainsToken) (any, error) {
	operands := expr.Operands()
	source := operands[0]
	variable, ok := this.tokens[source.String()]
	if !ok {
		return expr, nil
	}

	var tokens expression.Expression
	if len(operands) > 2 {
		tokens = expression.NewTokens(source, operands[2])
	} else {
		tokens = expression.NewTokens(source)
	}

	binding := expression.NewSimpleBinding(variable, tokens)
	sat := expression.NewEq(expression.NewIdentifier(variable), operands[1])
	any := expression.NewAny(expression.Bindings{binding}, sat)
	return expression.NewAnd(expr, any), nil
}

func (this *pattern) visitContainsTokenLike(expr *expression.ContainsTokenLike) (any, error) {
	operands := expr.Operands()
	source := operands[0]
	variable, ok := this.tokens[source.String()]
	if !ok {
		return expr, nil
	}

	var tokens expression.Expression
	if len(operands) > 2 {
		tokens = expression.NewTokens(source, operands[2])
	} else {
		tokens = expression.NewTokens(source)
	}

	binding := expression.NewSimpleBinding(variable, tokens)
	sat := expression.NewLike(expression.NewIdentifier(variable), operands[1], expression.DEFAULT_ESCAPE_EXPR)
	any := expression.NewAny(expression.Bindings{binding}, sat)
	return expression.NewAnd(expr, any), nil
}

func (this *pattern) visitContainsTokenRegexp(expr *expression.ContainsTokenRegexp) (any, error) {
	operands := expr.Operands()
	source := operands[0]
	variable, ok := this.tokens[source.String()]
	if !ok {
		return expr, nil
	}

	var tokens expression.Expression
	if len(operands) > 2 {
		tokens = expression.NewTokens(source, operands[2])
	} else {
		tokens = expression.NewTokens(source)
	}

	binding := expression.NewSimpleBinding(variable, tokens)
	sat := expression.NewRegexpLike(expression.NewIdentifier(variable), operands[1])
	any := expression.NewAny(expression.Bindings{binding}, sat)
	return expression.NewAnd(expr, any), nil
}

func (this *pattern) visitRegexpContains(expr *expression.RegexpContains) (any, error) {
	source := expr.First()
	variable, ok := this.suffixes[source.String()]
	if !ok {
		return expr, nil
	}

	if this.matchesEmpty(expression.NewRegexpContains(expression.EMPTY_STRING_EXPR, expr.Second())) {
		return expr, nil
	}

	suffixes := expression.NewSuffixes(source)
	binding := expression.NewSimpleBinding(variable, suffixes)
	// what is before the match can matter for \b and \B: use the suffix of the pattern that matches all of the string
	all := expression.NewConstant("(?s:.*)")
	var suffix expression.Expression
	if group := regexpGroup(expr.Second().Value()); group != nil {
		suffix = expression.NewRegexpSuffix(expression.NewConcat(all, group, all))
	} else {
		suffix = expression.NewRegexpSuffix(expression.NewConcat(all, expr.Second(), all))
	}
	sat := expression.NewRegexpLike(expression.NewIdentifier(variable), suffix)
	any := expression.NewAny(expression.Bindings{binding}, sat)
	return expression.NewAnd(expr, any), nil
}

/*
The pattern as a group, so that all of an alternation is between what is added before and after it. This needs the value: it
is not valid after a \Q without \E.
*/
func regexpGroup(pattern value.Value) expression.Expression {
	if pattern == nil || pattern.Type() != value.STRING {
		return nil
	}
	s := pattern.ToString()
	if _, err := regexp.Compile(s); err != nil {
		return nil
	}
	group := "(?:" + s + ")"
	if _, err := regexp.Compile(group); err != nil {
		return nil
	}
	return expression.NewConstant(group)
}

func (this *pattern) visitRegexpLike(expr *expression.RegexpLike) (any, error) {
	source := expr.First()
	variable, ok := this.suffixes[source.String()]
	if !ok {
		return expr, nil
	}

	if this.matchesEmpty(expression.NewRegexpLike(expression.EMPTY_STRING_EXPR, expr.Second())) {
		return expr, nil
	}

	suffixes := expression.NewSuffixes(source)
	binding := expression.NewSimpleBinding(variable, suffixes)
	suffix := expression.NewRegexpSuffix(expr.Second())
	sat := expression.NewRegexpLike(expression.NewIdentifier(variable), suffix)
	any := expression.NewAny(expression.Bindings{binding}, sat)
	return expression.NewAnd(expr, any), nil
}

func collectPatternIndexes(pred expression.Expression, indexes []datastore.Index,
	formalizer *expression.Formalizer, suffixes, tokens map[string]string) {

	var err error
outer:
	for _, index := range indexes {
		cond := index.Condition()
		if cond != nil {
			cond = cond.Copy()

			formalizer.SetIndexScope()
			cond, err = formalizer.Map(cond)
			formalizer.ClearIndexScope()
			if err != nil {
				continue
			}

			dnf := base.NewDNF(cond, true, true)
			cond, err = dnf.Map(cond)
			if err != nil {
				return
			}

			if !base.SubsetOf(pred, cond) {
				continue
			}
		}

		for _, key := range index.RangeKey() {
			if all, ok := key.(*expression.All); ok && !all.Flatten() {
				sufVar := _DEFAULT_SUFFIXES_VARIABLE
				suf, _ := all.Array().(*expression.Suffixes)

				tokVar := _DEFAULT_SUFFIXES_VARIABLE
				tok, _ := all.Array().(*expression.Tokens)

				if array, ok := all.Array().(*expression.Array); ok && len(array.Bindings()) == 1 {
					binding := array.Bindings()[0]

					if variable, ok := array.ValueMapping().(*expression.Identifier); ok &&
						variable.Identifier() == binding.Variable() {

						if suf, ok = binding.Expression().(*expression.Suffixes); ok {
							sufVar = binding.Variable()
						}

						if tok, ok = binding.Expression().(*expression.Tokens); ok {
							tokVar = binding.Variable()
						}
					}
				}

				if suf != nil {
					op := suf.Operand().Copy()
					formalizer.SetIndexScope()
					op, err = formalizer.Map(op)
					formalizer.ClearIndexScope()
					if err != nil {
						continue outer
					}

					suffixes[op.String()] = sufVar
					continue outer
				}

				if tok != nil {
					op := tok.Operands()[0].Copy()
					formalizer.SetIndexScope()
					op, err = formalizer.Map(op)
					formalizer.ClearIndexScope()
					if err != nil {
						continue outer
					}

					tokens[op.String()] = tokVar
					continue outer
				}
			}
		}
	}
}

var _PATTERN_INDEX_POOL = util.NewMapPool[string, string](64)
var _DEFAULT_SUFFIXES_VARIABLE = "s"
var _DEFAULT_TOKENS_VARIABLE = "t"
