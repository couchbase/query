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
	"slices"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/plan"
	base "github.com/couchbase/query/plannerbase"
	"github.com/couchbase/query/value"
)

func (this *sarg) VisitAny(pred *expression.Any) (any, error) {
	if this.isVector {
		return nil, nil
	}

	// no spans today: a collection predicate propagates neither NULL nor MISSING; kept in step with
	// sargable through keyPropagates()
	var spans SargSpans
	if propNull, propMissing := keyPropagates(pred, this.key); propNull {
		spans = _VALUED_SPANS
	} else if propMissing {
		spans = _FULL_SPANS
	}

	if base.SubsetOf(pred, this.key) {
		return _SELF_SPANS, nil
	}

	sp := spans
	if !pred.DependsOn(this.key) {
		sp = nil
	}

	all, ok := this.key.(*expression.All)
	if !ok {
		return sp, nil
	}

	arrayId := pred.ArrayId()
	if arrayId <= 0 {
		return nil, errors.NewPlanInternalError(fmt.Sprintf("sarg.VisitAny: unexpected array id (%d) for ANY expression %v", arrayId, pred))
	}

	selec := this.getSelec(pred)

	array, ok := all.Array().(*expression.Array)
	if !ok {
		bindings := pred.Bindings()
		if !matchSimpleArrayKey(bindings, all) {
			return sp, nil
		}

		variable := expression.NewIdentifier(bindings[0].Variable())
		variable.SetBindingVariable(true)
		return anySargFor(pred.Satisfies(), variable, nil, this.index, this.isJoin,
			this.doSelec, this.baseKeyspace, this.keyspaceNames, variable.Alias(), selec,
			true, this.advisorValidate, false, this.isMissing, this.isVector, this.vectorType, this.isInclude,
			this.keyPos, this.aliases, arrayId, this.context)
	}

	if !pred.Bindings().SubsetOf(array.Bindings()) || expression.CapturesOuterName(pred, array.Bindings()) {
		return sp, nil
	}

	satisfies, err := getSatisfies(pred, this.key, array, this.aliases)
	if err != nil {
		return nil, err
	}

	if array.When() != nil && !checkSubset(satisfies, array.When(), this.context) {
		return sp, nil
	}

	// Array Index key can have only single binding
	sp, err = anySargFor(satisfies, array.ValueMapping(), array.When(), this.index, this.isJoin,
		this.doSelec, this.baseKeyspace, this.keyspaceNames, array.Bindings()[0].Variable(),
		selec, true, this.advisorValidate, all.IsDerivedFromFlatten(), this.isMissing,
		this.isVector, this.vectorType, this.isInclude, this.keyPos, this.aliases, arrayId, this.context)
	if err == nil && sp != nil && sp.Exact() && (!pred.Bindings().SameElements(array.Bindings()) ||
		expression.ShadowsName(pred, array.Bindings())) {

		sp.SetExact(false)
	}
	return sp, err
}

// whether the index key (all) holds exactly the values of an ANY or ANY AND EVERY
// predicate (pred) it is sargable for, including nested ANY predicates
func exactArrayKey(pred expression.Expression, all *expression.All, aliases map[string]bool) bool {
	array, ok := all.Array().(*expression.Array)
	if !ok {
		return true
	}

	var bindings expression.Bindings
	switch p := pred.(type) {
	case *expression.Any:
		bindings = p.Bindings()
	case *expression.AnyEvery:
		bindings = p.Bindings()
	default:
		return true
	}
	if !bindings.SubsetOf(array.Bindings()) {
		// the index key is not used for this predicate
		return true
	} else if !bindings.SameElements(array.Bindings()) {
		return false
	}

	nested, ok := array.ValueMapping().(*expression.All)
	if !ok {
		return true
	}
	satisfies, err := getSatisfies(pred, all, array, aliases)
	if err != nil {
		return false
	}
	return exactNestedArrayKey(satisfies, nested, aliases)
}

func exactNestedArrayKey(expr expression.Expression, all *expression.All, aliases map[string]bool) bool {
	switch expr.(type) {
	case *expression.Any, *expression.AnyEvery:
		return exactArrayKey(expr, all, aliases)
	}
	for _, child := range expr.Children() {
		if child != nil && !exactNestedArrayKey(child, all, aliases) {
			return false
		}
	}
	return true
}

// Whether each term of the SATISFIES clause only uses the index key, or follows from the WHEN condition
func impliedByArrayCond(pred, key, cond expression.Expression, alias string, context *PrepareContext) (bool, error) {
	pred, err := context.ReplaceParameters(pred, false)
	if err != nil {
		return false, err
	}
	fc := cond.FilterExpressionCovers(make(map[expression.Expression]value.Value, 4))
	keys := expression.Expressions{key}
	if fk, ok := key.(*expression.FlattenKeys); ok {
		keys = fk.Operands()
	}
	return termImpliedByCond(pred, cond, keys, fc), nil
}

func termImpliedByCond(term, cond expression.Expression, keys expression.Expressions,
	fc map[expression.Expression]value.Value) bool {

	switch term.(type) {
	case *expression.And, *expression.Or:
		for _, op := range term.Children() {
			if !termImpliedByCond(op, cond, keys, fc) {
				return false
			}
		}
		return true
	}
	for c, _ := range fc {
		if usesExpr(term, c, keys) {
			return base.SubsetOf(cond, term) || trueForCondValues(term, fc)
		}
	}
	return true
}

// whether expr has c, other than as a part of an index key
func usesExpr(expr, c expression.Expression, keys expression.Expressions) bool {
	if slices.ContainsFunc(keys, expr.EquivalentTo) {
		return false
	}
	if expr.EquivalentTo(c) {
		return true
	}
	for _, child := range expr.Children() {
		if child != nil && usesExpr(child, c, keys) {
			return true
		}
	}
	return false
}

func anySargFor(pred, key, cond expression.Expression, index datastore.Index, isJoin, doSelec bool,
	baseKeyspace *base.BaseKeyspace, keyspaceNames map[string]string, alias string,
	selec float64, any, advisorValidate, flatten, isMissing, isVector bool, vectorType string, isInclude bool, keyPos int,
	aliases map[string]bool, arrayId int, context *PrepareContext) (SargSpans, error) {

	sp, _, err := sargFor(pred, index, key, isJoin, doSelec, baseKeyspace, keyspaceNames,
		advisorValidate, isMissing, true, isVector, vectorType, isInclude, keyPos, aliases, context)
	if err != nil || sp == nil {
		return sp, err
	}

	if sp.HasStatic() {
		sp = sp.Copy()
	}

	// set the arrayId
	// if the arrayId is already set (e.g. nested array key with nested ANY clause)
	// then the call here is a no-op (will not overwrite existing arrayId)
	sp.SetArrayId(arrayId)

	if tsp, ok := sp.(*TermSpans); ok {
		spans := tsp.Spans()
		if selec > 0.0 && len(spans) > 1 {
			// distribute selectivity among multiple spans
			selec /= float64(len(spans))
		}
		for _, span := range spans {
			if len(span.Ranges) == 1 {
				span.Ranges[0].Selec1 = selec
				span.Ranges[0].Selec2 = OPT_SELEC_NOT_AVAIL
				if any {
					span.Ranges[0].SetFlag(plan.RANGE_ARRAY_ANY)
				} else {
					span.Ranges[0].SetFlag(plan.RANGE_ARRAY_ANY_EVERY)
				}
			}
		}
	}

	if !sp.Exact() {
		return sp, nil
	}

	exprs := expression.Expressions{key}
	if cond != nil {
		// the WHEN condition has the value of an expression, but doesn't check another condition on it
		implied, err := impliedByArrayCond(pred, key, cond, alias, context)
		if err != nil {
			return nil, err
		} else if !implied {
			sp.SetExact(false)
			return sp, nil
		}
		fc := make(map[expression.Expression]value.Value, 4)
		fc = cond.FilterExpressionCovers(fc)
		filterCovers := mapFilterCovers(fc, true)
		for c, _ := range filterCovers {
			exprs = append(exprs, c.Covered())
		}
	}

	if err != nil || (!flatten && !expression.IsArrayCovered(pred, alias, exprs)) {
		sp.SetExact(false)
	}

	return sp, nil
}
