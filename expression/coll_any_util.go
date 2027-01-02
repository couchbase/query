//  Copyright 2021-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"fmt"
	"strings"

	"github.com/couchbase/query/value"
)

// Given exprs and arrayKey collect (top level) original and replaced binding varaible ANY expressions.
func GatherAny(exprs Expressions, arrayKey *All, replaceOnly bool) (map[Expression]Expression, error) {

	if arrayKey == nil {
		return nil, nil
	}

	rv := &gatherAny{level: 0,
		arrayKey:        arrayKey,
		anys:            make(map[Expression]Expression, 4),
		replaceOnly:     replaceOnly,
		renamedBindings: false,
	}

	for _, expr := range exprs {
		_, err := expr.Accept(rv)
		if err != nil {
			return nil, err
		}
	}
	if len(rv.anys) > 0 {
		return rv.anys, nil
	}
	return nil, nil
}

type gatherAny struct {
	level           int
	arrayKey        Expression
	anys            map[Expression]Expression
	renamedBindings bool
	replaceOnly     bool // different binding variables
}

// Arithmetic

func (this *gatherAny) VisitAdd(expr *Add) (interface{}, error) {
	return this.visit(expr)
}

func (this *gatherAny) VisitDiv(expr *Div) (interface{}, error) {
	return this.visit(expr)
}

func (this *gatherAny) VisitMod(expr *Mod) (interface{}, error) {
	return this.visit(expr)
}

func (this *gatherAny) VisitMult(expr *Mult) (interface{}, error) {
	return this.visit(expr)
}

func (this *gatherAny) VisitNeg(expr *Neg) (interface{}, error) {
	return this.visit(expr)
}

func (this *gatherAny) VisitSub(expr *Sub) (interface{}, error) {
	return this.visit(expr)
}

// Case

func (this *gatherAny) VisitSearchedCase(expr *SearchedCase) (interface{}, error) {
	return this.visit(expr)
}

func (this *gatherAny) VisitSimpleCase(expr *SimpleCase) (interface{}, error) {
	return this.visit(expr)
}

// Collection

func (this *gatherAny) VisitArray(expr *Array) (interface{}, error) {
	return nil, nil
}

func (this *gatherAny) VisitExists(expr *Exists) (interface{}, error) {
	return nil, nil
}

func (this *gatherAny) VisitFirst(expr *First) (interface{}, error) {
	return nil, nil
}

func (this *gatherAny) VisitObject(expr *Object) (interface{}, error) {
	return nil, nil
}

func (this *gatherAny) VisitIn(expr *In) (interface{}, error) {
	return this.visit(expr)
}

func (this *gatherAny) VisitWithin(expr *Within) (interface{}, error) {
	return nil, nil
}

// Comparison

func (this *gatherAny) VisitBetween(expr *Between) (interface{}, error) {
	return this.visit(expr)
}

func (this *gatherAny) VisitEq(expr *Eq) (interface{}, error) {
	return this.visit(expr)
}

func (this *gatherAny) VisitLE(expr *LE) (interface{}, error) {
	return this.visit(expr)
}

func (this *gatherAny) VisitLike(expr *Like) (interface{}, error) {
	return this.visit(expr)
}

func (this *gatherAny) VisitLT(expr *LT) (interface{}, error) {
	return this.visit(expr)
}

func (this *gatherAny) VisitIsMissing(expr *IsMissing) (interface{}, error) {
	return nil, nil
}

func (this *gatherAny) VisitIsNotMissing(expr *IsNotMissing) (interface{}, error) {
	return nil, nil
}

func (this *gatherAny) VisitIsNotNull(expr *IsNotNull) (interface{}, error) {
	return nil, nil
}

func (this *gatherAny) VisitIsNotValued(expr *IsNotValued) (interface{}, error) {
	return nil, nil
}

func (this *gatherAny) VisitIsNull(expr *IsNull) (interface{}, error) {
	return nil, nil
}

func (this *gatherAny) VisitIsValued(expr *IsValued) (interface{}, error) {
	return nil, nil
}

// Concat
func (this *gatherAny) VisitConcat(expr *Concat) (interface{}, error) {
	return nil, nil
}

// Constant
func (this *gatherAny) VisitConstant(expr *Constant) (interface{}, error) {
	return nil, nil
}

// Identifier
func (this *gatherAny) VisitIdentifier(expr *Identifier) (interface{}, error) {
	return nil, nil
}

// Construction

func (this *gatherAny) VisitArrayConstruct(expr *ArrayConstruct) (interface{}, error) {
	return nil, nil
}

func (this *gatherAny) VisitObjectConstruct(expr *ObjectConstruct) (interface{}, error) {
	return nil, nil
}

func (this *gatherAny) VisitNot(expr *Not) (interface{}, error) {
	return this.visit(expr)
}

// Navigation

func (this *gatherAny) VisitElement(expr *Element) (interface{}, error) {
	return nil, nil
}

func (this *gatherAny) VisitField(expr *Field) (interface{}, error) {
	return nil, nil
}

func (this *gatherAny) VisitFieldName(expr *FieldName) (interface{}, error) {
	return nil, nil
}

func (this *gatherAny) VisitSlice(expr *Slice) (interface{}, error) {
	return nil, nil
}

// Self
func (this *gatherAny) VisitSelf(expr *Self) (interface{}, error) {
	return nil, nil
}

// Function
func (this *gatherAny) VisitFunction(expr Function) (interface{}, error) {
	return this.visit(expr)
}

// Subquery
func (this *gatherAny) VisitSubquery(expr Subquery) (interface{}, error) {
	if this.renamedBindings && expr.IsCorrelated() {
		return nil, fmt.Errorf("binding variables differ and correlated subquery")
	}
	return nil, nil
}

// InferUnderParenthesis
func (this *gatherAny) VisitParenInfer(expr ParenInfer) (interface{}, error) {
	return this.visit(expr)
}

// NamedParameter
func (this *gatherAny) VisitNamedParameter(expr NamedParameter) (interface{}, error) {
	return nil, nil
}

// PositionalParameter
func (this *gatherAny) VisitPositionalParameter(expr PositionalParameter) (interface{}, error) {
	return nil, nil
}

// Cover
func (this *gatherAny) VisitCover(expr *Cover) (interface{}, error) {
	return nil, nil
}

// All
func (this *gatherAny) VisitAll(expr *All) (interface{}, error) {
	return nil, nil
}

// For OR, return the intersection over the children
func (this *gatherAny) VisitOr(expr *Or) (interface{}, error) {
	return this.visit(expr)
}

// For AND, return the union over the children
func (this *gatherAny) VisitAnd(expr *And) (interface{}, error) {
	return this.visit(expr)
}

func (this *gatherAny) visit(expr Expression) (interface{}, error) {
	for _, op := range expr.Children() {
		_, err := op.Accept(this)
		if err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (this *gatherAny) VisitAnyEvery(expr *AnyEvery) (interface{}, error) {
	return nil, nil
}

func (this *gatherAny) VisitEvery(expr *Every) (interface{}, error) {
	return nil, nil
}

func (this *gatherAny) VisitAny(expr *Any) (interface{}, error) {
	all, ok := this.arrayKey.(*All)
	if !ok {
		return nil, nil
	}

	array, ok := all.Array().(*Array)
	if !ok || !equivalentBindingsWithExpression(expr.Bindings(), array.Bindings(), nil, nil) {
		return nil, nil
	}

	cnflict, renamedBindings, nExpr := renameBindings(expr, all, (this.level == 0))
	any, ok := nExpr.(*Any)
	if cnflict || !ok {
		return nil, fmt.Errorf("Binding variable conflict")
	}
	rv := &gatherAny{level: this.level + 1,
		arrayKey:        array.valueMapping,
		replaceOnly:     this.replaceOnly,
		renamedBindings: renamedBindings,
	}
	if _, err := any.Satisfies().Accept(rv); err != nil {
		return nil, err
	}
	if this.level == 0 && (!this.replaceOnly || !expr.EquivalentTo(any)) {
		this.anys[expr.Copy()] = any
	}
	return nil, nil
}

/*
ImplicitAnyFilterSafe reports whether pred can be evaluated against a single
element of arrayKey (one entry of a FLATTEN_KEYS index) and still give the same
answer as evaluating it against the whole array, after the DISTINCT scan
collapses a document's entries.

An ANY over arrayKey is element-safe only when it is reachable from pred
through AND/OR alone, and at most one operand of each AND holds such an ANY:

	ANY x AND ANY y   ->  needs one element satisfying both   (not safe)
	ANY x OR ANY y    ->  same as one element satisfying either (safe)
	NOT ANY x         ->  true for any element failing x        (not safe)

For nested array keys, the same rule is applied to the ANY's SATISFIES clause
against the inner array key.

Nothing else in pred may have the flattened keys of arrayKey, see UsesArrayKeyVariable.
*/
func ImplicitAnyFilterSafe(pred Expression, arrayKey *All) bool {
	if pred == nil || arrayKey == nil {
		return true
	}
	safe, _ := implicitAnySafe(pred, arrayKey)
	return safe
}

/*
HasImplicitAny reports whether expr holds an ANY over arrayKey. Such an ANY
outside a filter (projection, LET, GROUP BY, ...) yields a per-array value and
cannot be computed from a single index entry.
*/
func HasImplicitAny(expr Expression, arrayKey *All) bool {
	if expr == nil || arrayKey == nil {
		return false
	}
	if any, ok := expr.(*Any); ok && isImplicitAny(any, arrayKey) {
		return true
	}
	for _, child := range expr.Children() {
		if HasImplicitAny(child, arrayKey) {
			return true
		}
	}
	return false
}

func isImplicitAny(any *Any, arrayKey *All) bool {
	array, ok := arrayKey.Array().(*Array)
	return ok && equivalentBindingsWithExpression(any.Bindings(), array.Bindings(), nil, nil)
}

// returns (safe, holds an ANY over arrayKey)
func implicitAnySafe(expr Expression, arrayKey *All) (bool, bool) {
	switch expr := expr.(type) {
	case *And:
		found := false
		for _, op := range expr.Operands() {
			safe, has := implicitAnySafe(op, arrayKey)
			if !safe || (has && found) {
				return false, true
			}
			found = found || has
		}
		return true, found
	case *Or:
		found := false
		for _, op := range expr.Operands() {
			safe, has := implicitAnySafe(op, arrayKey)
			if !safe {
				return false, true
			}
			found = found || has
		}
		return true, found
	case *Any:
		if isImplicitAny(expr, arrayKey) {
			array, _ := arrayKey.Array().(*Array)
			if CapturesName(expr, array.Bindings()) {
				return false, true
			}
			// the subquery isn't renamed, and can use more of the element than the index has
			if HasSubqueryCorrelatedWith(expr.Satisfies(), appendVariables(nil, expr.Bindings())...) {
				return false, true
			}
			cnflict, _, nExpr := renameBindings(expr, arrayKey, true)
			any, ok := nExpr.(*Any)
			if cnflict || !ok || redefinesBindings(any.Satisfies(), array.Bindings()) {
				return false, true
			}
			inner, ok := array.valueMapping.(*All)
			if !ok {
				return true, true
			}
			safe, _ := implicitAnySafe(any.Satisfies(), inner)
			return safe, true
		}
	}
	if HasImplicitAny(expr, arrayKey) || UsesArrayKeyVariable(expr, arrayKey) {
		return false, true
	}
	return true, false
}

/*
UsesArrayKeyVariable reports whether expr has an expression that an implicit cover
would replace although it isn't part of an ANY over arrayKey. The flattened keys,
such as i.name, and the WHEN conditions are replaced by the values of the index entry
wherever they appear in the query, also if i is the variable of another array, a WITH
or LET variable, or an alias in a subquery (MB-77091). The array is replaced by [true].
Other uses of the name, such as i.color, are not replaced.
*/
func UsesArrayKeyVariable(expr Expression, arrayKey *All) bool {
	if expr == nil || arrayKey == nil {
		return false
	}
	var names []string
	var terms, arrays Expressions
	for all := arrayKey; all != nil; {
		array, ok := all.Array().(*Array)
		if !ok {
			break
		}
		names = appendVariables(names, array.Bindings())
		for _, b := range array.Bindings() {
			arrays = append(arrays, b.Expression())
		}
		if array.When() != nil {
			for e, _ := range array.When().FilterExpressionCovers(make(map[Expression]value.Value, 4)) {
				terms = append(terms, e)
			}
		}
		all = nil
		switch mapping := array.valueMapping.(type) {
		case *All:
			all = mapping
		case *FlattenKeys:
			terms = append(terms, mapping.Operands()...)
		default:
			terms = append(terms, mapping)
		}
	}

	replaced := arrays
	for _, term := range terms {
		// a term without a variable has the same value everywhere
		if usesName(term, names) {
			replaced = append(replaced, term)
		}
	}
	return hasTerm(expr, replaced, names)
}

func hasTerm(expr Expression, terms Expressions, names []string) bool {
	for _, term := range terms {
		if expr.EquivalentTo(term) {
			return true
		}
	}
	switch e := expr.(type) {
	case *IsNotMissing, *IsNotNull, *IsValued:
		// [true] gives the right answer for the array of the index key
		for _, term := range terms {
			if e.Children()[0].EquivalentTo(term) && !usesName(term, names) {
				return false
			}
		}
	case Subquery:
		// see Coverer.ForSubquery(): only what the subquery is correlated with is replaced
		if !e.IsCorrelated() {
			return false
		}
		if correlation := e.GetCorrelation(); len(correlation) > 0 {
			correlated := make(Expressions, 0, len(terms))
			for _, term := range terms {
				if refersTo(term, correlation) {
					correlated = append(correlated, term)
				}
			}
			terms = correlated
		}
	}
	for _, child := range expr.Children() {
		if child != nil && hasTerm(child, terms, names) {
			return true
		}
	}
	return false
}

// Whether expr has a subquery that is correlated with one of the names
func HasSubqueryCorrelatedWith(expr Expression, names ...string) bool {
	if subq, ok := expr.(Subquery); ok {
		return correlatedWith(subq, names)
	}
	for _, child := range expr.Children() {
		if child != nil && HasSubqueryCorrelatedWith(child, names...) {
			return true
		}
	}
	return false
}

func correlatedWith(subq Subquery, names []string) bool {
	if !subq.IsCorrelated() {
		return false
	}
	correlation := subq.GetCorrelation()
	if len(correlation) == 0 {
		return true
	}
	for _, n := range names {
		if _, ok := correlation[n]; ok {
			return true
		}
	}
	return false
}

func appendVariables(names []string, bindings Bindings) []string {
	for _, b := range bindings {
		names = append(names, b.variable)
		if b.nameVariable != "" {
			names = append(names, b.nameVariable)
		}
	}
	return names
}

func isName(ident *Identifier, names []string) bool {
	for _, n := range names {
		if ident.identifier == n || (ident.caseInsensitive && strings.EqualFold(ident.identifier, n)) {
			return true
		}
	}
	return false
}

func usesName(expr Expression, names []string) bool {
	switch expr := expr.(type) {
	case *Identifier:
		return isName(expr, names)
	case Subquery:
		return correlatedWith(expr, names)
	}
	for _, child := range expr.Children() {
		if child != nil && usesName(child, names) {
			return true
		}
	}
	return false
}

// Whether the SATISFIES clause uses a name of bindings that isn't a variable of the predicate, such as
// a WITH variable: it would get another meaning when the variables of the predicate are renamed
func CapturesName(pred CollPredicate, bindings Bindings) bool {
	names := capturableNames(pred.Bindings(), bindings)
	return len(names) > 0 && usesName(pred.Satisfies(), names)
}

// Whether a nested expression in the SATISFIES clause has its own variable with a name of bindings
func ShadowsName(pred CollPredicate, bindings Bindings) bool {
	return shadowsName(pred.Satisfies(), appendVariables(nil, bindings))
}

func shadowsName(expr Expression, names []string) bool {
	if coll, ok := expr.(interface{ Bindings() Bindings }); ok && len(otherNames(names, coll.Bindings())) < len(names) {
		return true
	}
	for _, child := range expr.Children() {
		if child != nil && shadowsName(child, names) {
			return true
		}
	}
	return false
}

// the names that aren't a variable of bindings
func otherNames(names []string, bindings Bindings) []string {
	var rv []string
	own := appendVariables(nil, bindings)
outer:
	for _, n := range names {
		for _, o := range own {
			if n == o {
				continue outer
			}
		}
		rv = append(rv, n)
	}
	return rv
}

// the variables of bindings that aren't the same variable in own: ANY v:u has another v than FOR n:v
func capturableNames(own, bindings Bindings) []string {
	var rv []string
	for i, b := range bindings {
		if i >= len(own) || own[i].variable != b.variable {
			rv = append(rv, b.variable)
		}
		if b.nameVariable != "" && (i >= len(own) || own[i].nameVariable != b.nameVariable) {
			rv = append(rv, b.nameVariable)
		}
	}
	return rv
}

// Like CapturesName, but a nested expression can have its own variable with such a name. The index can be
// used then, but doesn't answer the predicate (see ShadowsName).
func CapturesOuterName(pred CollPredicate, bindings Bindings) bool {
	return usesOuterName(pred.Satisfies(), capturableNames(pred.Bindings(), bindings))
}

func usesOuterName(expr Expression, names []string) bool {
	if len(names) == 0 {
		return false
	}
	if coll, ok := expr.(interface{ Bindings() Bindings }); ok {
		for _, b := range coll.Bindings() {
			if usesOuterName(b.expr, names) {
				return true
			}
		}
		names = otherNames(names, coll.Bindings())
		if len(names) == 0 {
			return false
		}
	}
	switch expr := expr.(type) {
	case *Identifier:
		return isName(expr, names)
	case Subquery:
		return correlatedWith(expr, names)
	}
	for _, child := range expr.Children() {
		if child != nil && usesOuterName(child, names) {
			return true
		}
	}
	return false
}

// Whether expr (part of the SATISFIES clause of an ANY with these bindings) gives another meaning
// to one of the variables, or uses the whole array, which an index entry doesn't have.
func redefinesBindings(expr Expression, bindings Bindings) bool {
	names := appendVariables(nil, bindings)
	var redefines func(expr Expression) bool
	redefines = func(expr Expression) bool {
		if ident, ok := expr.(*Identifier); ok {
			return ident.IsKeyspaceAlias() && isName(ident, names)
		}
		for _, b := range bindings {
			if _, ok := b.expr.(*Identifier); !ok && expr.EquivalentTo(b.expr) {
				return true
			}
		}
		if coll, ok := expr.(interface{ Bindings() Bindings }); ok {
			for _, n := range appendVariables(nil, coll.Bindings()) {
				for _, name := range names {
					if n == name {
						return true
					}
				}
			}
		}
		for _, child := range expr.Children() {
			if child != nil && redefines(child) {
				return true
			}
		}
		return false
	}
	return redefines(expr)
}
