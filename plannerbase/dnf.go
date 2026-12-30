//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package plannerbase

import (
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

type DNF struct {
	expression.MapperBase
	expr         expression.Expression
	dnfTermCount int
	like         bool
	doDNF        bool
	cond         bool // the expression visited is used directly as a condition
	condChildren bool // the children mapped are used directly as conditions
}

func NewDNF(expr expression.Expression, like bool, doDNF bool) *DNF {
	rv := &DNF{
		expr:         expr,
		like:         like,
		doDNF:        doDNF,
		condChildren: true, // the expression DNF is applied to
	}

	rv.SetMapper(rv)
	return rv
}

/*
Map is called for the expression DNF is applied to, which is used as a condition, and
through MapChildren() for every child. A child is used directly as a condition only if
it is an operand of AND or OR used directly as one. Elsewhere its value is used, and not
only whether it is TRUE, so a transformation that only keeps whether it is TRUE is not
applied there. That includes the operand of NOT: NOT NULL is NULL, but NOT FALSE is
TRUE. It also includes e.g. IS NULL, IS MISSING or = FALSE.
*/
func (this *DNF) Map(expr expression.Expression) (expression.Expression, error) {
	cond, condChildren := this.cond, this.condChildren
	defer func() { this.cond, this.condChildren = cond, condChildren }()

	this.cond = condChildren
	this.condChildren = this.cond && isLogical(expr)
	return this.MapperBase.Map(expr)
}

func isLogical(expr expression.Expression) bool {
	switch expr.(type) {
	case *expression.And, *expression.Or:
		return true
	}
	return false
}

// set condChildren, and return the function that restores it
func (this *DNF) setCondChildren(condChildren bool) func() {
	prev := this.condChildren
	this.condChildren = condChildren
	return func() { this.condChildren = prev }
}

// map the children of exp, put in place of the expression visited
func (this *DNF) mapChildren(exp expression.Expression) error {
	defer this.setCondChildren(this.cond && isLogical(exp))()
	return exp.MapChildren(this)
}

// tell whether expr is the constant TRUE
func isTrue(expr expression.Expression) bool {
	v := expr.Value()
	return v != nil && v.Type() == value.BOOLEAN && v.Truth()
}

// tell whether expr is a constant other than NULL or MISSING
func isValued(expr expression.Expression) bool {
	v := expr.Value()
	return v != nil && v.Type() > value.NULL
}

func (this *DNF) flattenAnd(expr *expression.And) (*expression.And, bool) {
	if this.cond {
		return expression.FlattenAnd(expr)
	}
	return expression.FlattenAndValue(expr)
}

func (this *DNF) flattenOr(expr *expression.Or) (*expression.Or, bool) {
	if this.cond {
		return expression.FlattenOr(expr)
	}
	return expression.FlattenOrValue(expr)
}

func (this *DNF) VisitBetween(expr *expression.Between) (any, error) {
	err := expr.MapChildren(this)
	if err != nil {
		return nil, err
	}

	exp1 := expression.NewGE(expr.First(), expr.Second())
	exp2 := expression.NewLE(expr.First(), expr.Third())
	exp := expression.NewAnd(exp1, exp2)
	exp1.SetExprFlag(expression.EXPR_DERIVED_RANGE1)
	exp2.SetExprFlag(expression.EXPR_DERIVED_RANGE2)
	exp.SetExprFlag(expression.EXPR_DERIVED_RANGE)

	// BETWEEN is not the same as GE AND LE when a bound is NULL or MISSING: e.g.
	// 0 BETWEEN 3 AND MISSING is MISSING, but (0 >= 3) AND (0 <= MISSING) is FALSE.
	// That makes no difference where it is used directly as a condition. Elsewhere
	// (e.g. under NOT) rewrite it only where it is the same:
	//   - if GE or LE is TRUE: TRUE AND x is x for any x
	//   - if both bounds are constants other than NULL or MISSING: then GE and LE are
	//     both NULL or MISSING when the first operand is
	if !this.cond {
		if isTrue(exp1) {
			return exp2, nil
		} else if isTrue(exp2) {
			return exp1, nil
		} else if !isValued(expr.Second()) || !isValued(expr.Third()) {
			return expr, nil
		}
	}

	// MB-76035: fold a constant bound (e.g. 0 BETWEEN 3 AND t.a) right away, otherwise
	// the filter keeps an always-false/true term that only a later DNF pass removes.
	// Only fold a boolean: FALSE AND x is FALSE and TRUE AND x is x for any x, but
	// NULL or MISSING AND x is not FALSE (e.g. under NOT)
	if v := exp1.Value(); v != nil && v.Type() == value.BOOLEAN {
		if !v.Truth() {
			return expression.FALSE_EXPR, nil
		}
		return exp2, nil
	}
	if v := exp2.Value(); v != nil && v.Type() == value.BOOLEAN {
		if !v.Truth() {
			return expression.FALSE_EXPR, nil
		}
		return exp1, nil
	}

	return exp, nil
}

func (this *DNF) VisitLike(expr *expression.Like) (any, error) {
	return this.visitLike(expr)
}

/*
Convert to Disjunctive Normal Form.

Convert ANDs of ORs to ORs of ANDs. For example:

(A OR B) AND C => (A AND C) OR (B AND C)

Also flatten and apply constant folding.
*/
func (this *DNF) VisitAnd(expr *expression.And) (any, error) {
	// Flatten nested ANDs
	var truth bool
	expr, truth = this.flattenAnd(expr)
	if !truth {
		return expression.FALSE_EXPR, nil
	}

	err := expr.MapChildren(this)
	if err != nil {
		return nil, err
	}

	// Flatten nested ANDs, and fold a term that became FALSE (e.g. 0 BETWEEN 3 AND t.a)
	expr, truth = this.flattenAnd(expr)
	if !truth {
		return expression.FALSE_EXPR, nil
	}

	switch len(expr.Operands()) {
	case 0:
		return expression.TRUE_EXPR, nil
	case 1:
		return expr.Operands()[0], nil
	default:
		if this.doDNF {
			// DNF
			return this.applyDNF(expr), nil
		} else {
			return expr, nil
		}
	}
}

/*
Flatten and apply constant folding.
*/
func (this *DNF) VisitOr(expr *expression.Or) (any, error) {
	// Flatten nested ORs
	var truth bool
	expr, truth = this.flattenOr(expr)
	if truth {
		return expression.TRUE_EXPR, nil
	}

	err := expr.MapChildren(this)
	if err != nil {
		return nil, err
	}

	// Flatten nested ORs, and fold a term that became TRUE
	expr, truth = this.flattenOr(expr)
	if truth {
		return expression.TRUE_EXPR, nil
	}

	switch len(expr.Operands()) {
	case 0:
		return expression.FALSE_EXPR, nil
	case 1:
		return expr.Operands()[0], nil
	default:
		return expr, nil
	}
}

/*
Apply DeMorgan's laws and other transformations.
*/
func (this *DNF) VisitNot(expr *expression.Not) (any, error) {
	err := expr.MapChildren(this)
	if err != nil {
		return nil, err
	}

	// fold NOT of a boolean constant, e.g. from NOT (0 BETWEEN 3 AND t.a)
	if v := expr.Operand().Value(); v != nil && v.Type() == value.BOOLEAN {
		if v.Truth() {
			return expression.FALSE_EXPR, nil
		}
		return expression.TRUE_EXPR, nil
	}

	// MB-76031: a LIKE with a literal prefix is rewritten to a range of strings (or an
	// equality) only where it is used as a condition (see visitLike), so the operand of the
	// NOT, which is not, is still a LIKE, also when it comes from below an AND, OR or NOT.
	// LIKE is not TRUE for a value that is not a string, and neither is NOT LIKE: where the
	// NOT is used as a condition, keep the negated range to strings. (The AND is FALSE, not
	// NULL, for a value that is not a string, which is the same as a condition.)
	if like, ok := expr.Operand().(expression.LikeFunction); ok && this.cond && this.like {
		if rng := likeRange(like); rng != nil {
			and := expression.NewAnd(expression.NewNot(rng), expression.NewIsString(like.First()))
			// the AND is in place of the NOT, so its operands are used as conditions
			defer this.setCondChildren(true)()
			return this.VisitAnd(and)
		}
	}

	var exp expression.Expression = expr

	switch operand := expr.Operand().(type) {
	case *expression.Not:
		// the operand is in place of the NOT, and is used as a condition if the NOT is
		// used as one: map it again as one, e.g. to rewrite a BETWEEN
		if this.cond {
			defer this.setCondChildren(true)()
			return this.Map(operand.Operand())
		}
		return operand.Operand(), nil
	case *expression.IsNull:
		return expression.NewIsNotNull(operand.Operand()), nil
	case *expression.IsMissing:
		return expression.NewIsNotMissing(operand.Operand()), nil
	case *expression.IsValued:
		return expression.NewIsNotValued(operand.Operand()), nil
	case *expression.IsNotNull:
		return expression.NewIsNull(operand.Operand()), nil
	case *expression.IsNotMissing:
		return expression.NewIsMissing(operand.Operand()), nil
	case *expression.IsNotValued:
		return expression.NewIsValued(operand.Operand()), nil
	case *expression.And:
		operands := make(expression.Expressions, len(operand.Operands()))
		for i, op := range operand.Operands() {
			operands[i] = expression.NewNot(op)
		}

		// the OR is in place of the NOT, so its operands are used as conditions if
		// the NOT is used as one
		defer this.setCondChildren(this.cond)()
		or := expression.NewOr(operands...)
		return this.VisitOr(or)
	case *expression.Or:
		operands := make(expression.Expressions, len(operand.Operands()))
		for i, op := range operand.Operands() {
			operands[i] = expression.NewNot(op)
		}

		// as for the OR above
		defer this.setCondChildren(this.cond)()
		and := expression.NewAnd(operands...)
		return this.VisitAnd(and)
	case *expression.Between:
		// the BETWEEN is kept (see VisitBetween) when a bound is not a constant other
		// than NULL or MISSING, e.g. a parameter or a field. Used as a condition, NOT
		// BETWEEN is TRUE exactly when both bounds are valued and the first operand is
		// below or above them, which keeps the index ranges of the first operand
		if !this.cond {
			return expr, nil
		}

		first, low, high := operand.First(), operand.Second(), operand.Third()
		or := expression.NewOr(expression.NewLT(first, low), expression.NewLT(high, first))
		defer this.setCondChildren(this.cond)()
		and := expression.NewAnd(or, expression.NewIsValued(low), expression.NewIsValued(high))
		return this.VisitAnd(and)
	case *expression.In:
		second := operand.Second()
		if acons, ok := second.(*expression.ArrayConstruct); ok &&
			len(acons.Operands()) <= util.FullSpanFanout(false) {
			return this.visitNotIn(expr, operand.First(), acons)
		}

		return expr, nil
	case *expression.Eq:
		exp = neRange(operand.First(), operand.Second())
	case *expression.LT:
		exp = expression.NewLE(operand.Second(), operand.First())
	case *expression.LE:
		exp = expression.NewLT(operand.Second(), operand.First())
	default:
		return expr, nil
	}

	return exp, this.mapChildren(exp)
}

/*
ANY, EVERY and ANY AND EVERY use their SATISFIES only for whether it is TRUE, so it is
used directly as a condition, wherever the collection predicate is used (MB-76031: e.g.
NOT LIKE in it is kept to strings, with the index spans of the range). The bindings are
not conditions.
*/
func (this *DNF) VisitAny(expr *expression.Any) (any, error) {
	return this.visitCollPred(expr)
}

func (this *DNF) VisitEvery(expr *expression.Every) (any, error) {
	return this.visitCollPred(expr)
}

func (this *DNF) VisitAnyEvery(expr *expression.AnyEvery) (any, error) {
	return this.visitCollPred(expr)
}

func (this *DNF) visitCollPred(expr expression.CollPredicate) (any, error) {
	restore := this.setCondChildren(false)
	err := expr.Bindings().MapExpressions(this)
	restore()
	if err != nil {
		return nil, err
	}

	defer this.setCondChildren(true)()
	satisfies, err := this.Map(expr.Satisfies())
	if err != nil {
		return nil, err
	}
	expr.SetSatisfies(satisfies)
	return expr, nil
}

/*
Don't transform subqueries
*/
func (this *DNF) VisitSubquery(expr expression.Subquery) (any, error) {
	return expr, nil
}

func (this *DNF) VisitFunction(expr expression.Function) (any, error) {
	err := expr.MapChildren(this)
	if err != nil {
		return nil, err
	}

	var exp expression.Expression

	switch expr := expr.(type) {
	case *expression.RegexpLike:
		return this.visitLike(expr)
	case *expression.IsBoolean:
		exp = expression.NewLE(expr.Operand(), expression.TRUE_EXPR)
	case *expression.IsNumber:
		exp1 := expression.NewGT(expr.Operand(), expression.TRUE_EXPR)
		exp2 := expression.NewLT(expr.Operand(), expression.EMPTY_STRING_EXPR)
		exp1.SetExprFlag(expression.EXPR_DERIVED_RANGE1)
		exp2.SetExprFlag(expression.EXPR_DERIVED_RANGE2)
		exp = expression.NewAnd(exp1, exp2)
		exp.SetExprFlag(expression.EXPR_DERIVED_RANGE)
	case *expression.IsString:
		exp1 := expression.NewGE(expr.Operand(), expression.EMPTY_STRING_EXPR)
		exp2 := expression.NewLT(expr.Operand(), expression.EMPTY_ARRAY_EXPR)
		exp1.SetExprFlag(expression.EXPR_DERIVED_RANGE1)
		exp2.SetExprFlag(expression.EXPR_DERIVED_RANGE2)
		exp = expression.NewAnd(exp1, exp2)
		exp.SetExprFlag(expression.EXPR_DERIVED_RANGE)
	case *expression.IsArray:
		exp1 := expression.NewGE(expr.Operand(), expression.EMPTY_ARRAY_EXPR)
		exp2 := expression.NewLT(expr.Operand(), expression.EMPTY_OBJECT_EXPR)
		exp1.SetExprFlag(expression.EXPR_DERIVED_RANGE1)
		exp2.SetExprFlag(expression.EXPR_DERIVED_RANGE2)
		if expr.HasExprFlag(expression.EXPR_UNNEST_ISARRAY) {
			exp1.SetExprFlag(expression.EXPR_UNNEST_ISARRAY)
			exp2.SetExprFlag(expression.EXPR_UNNEST_ISARRAY)
		}
		exp = expression.NewAnd(exp1, exp2)
		exp.SetExprFlag(expression.EXPR_DERIVED_RANGE)
	case *expression.IsObject:
		exp = expression.NewGE(expr.Operand(), expression.EMPTY_OBJECT_EXPR)
		exp.SetExprFlag(expression.EXPR_DERIVED_FROM_ISOBJECT)
		return exp, nil // Avoid infinite recursion
	default:
		return expr, nil // Avoid infinite recursion
	}

	return exp, nil
}

func (this *DNF) visitNotIn(not *expression.Not, first expression.Expression,
	second *expression.ArrayConstruct) (any, error) {

	// MB-76912: x NOT IN [] is not TRUE: it is MISSING if x is MISSING (and TRUE if x is NULL,
	// since NULL IN [] is FALSE), so as a condition it is x IS NOT MISSING. Elsewhere its value
	// is used, e.g. under another NOT, so it is kept.
	if len(second.Operands()) == 0 {
		if this.cond {
			return expression.NewIsNotMissing(first), nil
		}
		return not, nil
	}

	// leave out duplicate elements (other than volatile ones): the != terms of a NOT IN are
	// not compared with each other when added as filters (see BaseKeyspace.AddFilter())
	// x NOT IN [s1, ..., sn] is rewritten to (x < s1 OR s1 < x) AND ..., see neRange()
	seen := make(map[string]bool, len(second.Operands()))
	neqs := make([]expression.Expression, 0, len(second.Operands()))
	for _, s := range second.Operands() {
		if !s.HasVolatileExpr() {
			k := s.String()
			if seen[k] {
				continue
			}
			seen[k] = true
		}
		neqs = append(neqs, neRange(first, s))
	}

	and := expression.NewAnd(neqs...)
	return this.VisitAnd(and)
}

/*
x != y, and x NOT IN [y], is rewritten to x < y OR y < x, which gives index spans of x (and
of y). It is not TRUE for the same values when x and y are both arrays or both objects: they
are compared element by element (field by field), and x < y and y < x are NULL when a pair
compares as NULL before they differ, while x != y is TRUE when they differ in length (in
their fields) or in a later pair, e.g. [null] != [1, 1], and x NOT IN [y] is TRUE also when
x != y is NULL: IN takes a comparison that is NULL as no match, e.g. [null] NOT IN [["b"]].

Unless x or y is a constant that is not an array or object, the comparisons are marked, so that an
expression with them is taken as derived (see IsDerivedExpr()): it still gives the spans, but
is not used as a filter in place of the expression it is derived from, e.g. one pushed to the
indexer (MB-76149). The comparisons are marked rather than the OR, which can be flattened into
an enclosing OR.
*/
func neRange(x, y expression.Expression) expression.Expression {
	lt1 := expression.NewLT(x, y)
	lt2 := expression.NewLT(y, x)
	if !notArrayOrObject(x) && !notArrayOrObject(y) {
		lt1.SetExprFlag(expression.EXPR_DERIVED_FROM_NE)
		lt2.SetExprFlag(expression.EXPR_DERIVED_FROM_NE)
	}
	or := expression.NewOr(lt1, lt2)
	or.SetExprFlag(expression.EXPR_OR_FROM_NE)
	return or
}

// tell whether expr is a constant that is not an array or object, e.g. a string or number. The
// type a function reports is not relied on, as a marked comparison only costs index filtering.
func notArrayOrObject(expr expression.Expression) bool {
	v := expr.Value()
	return v != nil && v.Type() != value.ARRAY && v.Type() != value.OBJECT
}

/*
Bounded DNF, to avoid exponential worst-case.

Internally apply Disjunctive Normal Form.

Convert ANDs of ORs to ORs of ANDs. For example:

(A OR B) AND C => (A AND C) OR (B AND C)
*/
func (this *DNF) applyDNF(expr *expression.And) expression.Expression {
	if this.dnfTermCount >= _MAX_DNF_COMPLEXITY {
		return expr
	}

	complexity := dnfComplexity(expr, _MAX_DNF_COMPLEXITY-this.dnfTermCount)
	if complexity <= 1 || this.dnfTermCount+complexity > _MAX_DNF_COMPLEXITY {
		return expr
	}

	this.dnfTermCount += complexity

	matrix := _EXPRESSIONS_POOL.Get()
	defer _EXPRESSIONS_POOL.Put(matrix)
	matrix = append(matrix, make(expression.Expressions, 0, len(expr.Operands())))

	var exprs2 expression.Expressions
	for _, term := range expr.Operands() {
		switch term := term.(type) {
		case *expression.Or:
			matrix2 := _EXPRESSIONS_POOL.Get()
			defer _EXPRESSIONS_POOL.Put(matrix2)

			orTerms := term.Operands()
			for _, exprs := range matrix {
				for i, orTerm := range orTerms {
					if i == len(orTerms)-1 {
						exprs2 = exprs
					} else {
						exprs2 = make(expression.Expressions, len(exprs), cap(exprs))
						copy(exprs2, exprs)
					}

					switch orTerm := orTerm.(type) {
					case *expression.And:
						// flatten any nested AND
						for _, t := range orTerm.Operands() {
							exprs2 = append(exprs2, t)
						}
					default:
						exprs2 = append(exprs2, orTerm)
					}

					matrix2 = append(matrix2, exprs2)
				}
			}

			matrix = matrix2
		default:
			for i, _ := range matrix {
				matrix[i] = append(matrix[i], term)
			}
		}
	}

	terms := make(expression.Expressions, 0, len(matrix))
	for _, exprs := range matrix {
		if len(exprs) == 1 {
			terms = append(terms, exprs[0])
		} else {
			terms = append(terms, expression.NewAnd(exprs...))
		}
	}

	return expression.NewOr(terms...)
}

func dnfComplexity(expr *expression.And, max int) int {
	comp := 1
	for _, op := range expr.Operands() {
		switch op := op.(type) {
		case *expression.Or:
			comp *= len(op.Operands())
			if comp > max {
				break
			}
		}
	}

	return comp
}

func (this *DNF) visitLike(expr expression.LikeFunction) (any, error) {
	err := expr.MapChildren(this)
	if err != nil || !this.like {
		return expr, err
	}

	// the range (or equality) is TRUE for the same values as the LIKE, but is FALSE, not
	// NULL, for a value that is not a string: it is put in place of the LIKE only where the
	// LIKE is used as a condition (MB-76031). Elsewhere, e.g. below NOT or IS NULL, the
	// LIKE is kept, and gives the same index spans.
	rng := likeRange(expr)
	if rng == nil || !this.cond {
		return expr, nil
	}
	return rng, nil
}

/*
The range of strings (or the equality) a LIKE with a literal prefix is TRUE for, or nil,
with the LIKE marked as a default LIKE, when it has no literal prefix the range can be
built from.
*/
func likeRange(expr expression.LikeFunction) expression.Expression {
	re := expr.Regexp()
	if re == nil {
		expr.SetExprFlag(expression.EXPR_DEFAULT_LIKE)
		return nil
	}

	prefix, complete := re.LiteralPrefix()
	if complete {
		return expression.NewEq(expr.First(), expression.NewConstant(prefix))
	}

	if prefix == "" {
		expr.SetExprFlag(expression.EXPR_DEFAULT_LIKE)
		return nil
	}

	end, ok := expression.LikePrefixEnd(prefix)
	if !ok {
		expr.SetExprFlag(expression.EXPR_DEFAULT_LIKE)
		return nil
	}

	if _, ok := expr.(*expression.Like); !ok {
		// the . of a REGEXP_LIKE doesn't match a newline, which a string in the range may have
		expr.SetExprFlag(expression.EXPR_DEFAULT_LIKE)
		return nil
	}

	if re.NumSubexp() != 1 || re.String()[len(prefix):] != "(.*)" {
		expr.SetExprFlag(expression.EXPR_DEFAULT_LIKE)
		return nil
	}

	// Now exactSpan = true, so we normalize to comparison
	// operators.

	ge := expression.NewGE(expr.First(), expression.NewConstant(prefix))
	lt := expression.NewLT(expr.First(), expression.NewConstant(end))
	ge.SetExprFlag(expression.EXPR_DERIVED_FROM_LIKE)
	lt.SetExprFlag(expression.EXPR_DERIVED_FROM_LIKE)
	and := expression.NewAnd(ge, lt)
	and.SetExprFlag(expression.EXPR_DERIVED_RANGE)
	return and
}

// no need to do DNF transformation for CASE expressions
func (this *DNF) VisitSearchedCase(expr *expression.SearchedCase) (any, error) {
	return expr, nil
}

func (this *DNF) VisitSimpleCase(expr *expression.SimpleCase) (any, error) {
	return expr, nil
}

const _MAX_DNF_COMPLEXITY = 1024

var _EXPRESSIONS_POOL = util.NewSlicePool[expression.Expressions](_MAX_DNF_COMPLEXITY)
