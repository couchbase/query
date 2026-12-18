//  Copyright 2016-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/plan"
	base "github.com/couchbase/query/plannerbase"
	"github.com/couchbase/query/util"
)

func (this *sarg) VisitIn(pred *expression.In) (interface{}, error) {
	if this.isVector {
		return nil, nil
	} else if base.SubsetOf(pred, this.key) {
		if expression.Equivalent(pred, this.key) {
			return _EXACT_SELF_SPANS, nil
		}
		return _SELF_SPANS, nil
	}

	if !pred.First().EquivalentTo(this.key) {
		if pred.DependsOn(this.key) {
			return getDependsSpans(pred)
		} else {
			return nil, nil
		}
	}

	var array expression.Expressions

	origPred := pred
	replaced, err := this.context.ReplaceParameters(pred, false)
	if err != nil {
		return nil, err
	}
	if repIn, ok := replaced.(*expression.In); ok {
		pred = repIn
	}

	selec := OPT_SELEC_NOT_AVAIL
	defSelec := OPT_SELEC_NOT_AVAIL
	var keyspaces map[string]string
	if this.doSelec {
		// MB-76392: find the IN filter by the predicate as written: with its parameters
		// replaced, it is no longer equivalent to the filter, and its selectivity computed
		// anew finds no histogram on an UNNEST variable (see below) and is near zero
		var ok bool
		if origPred != pred {
			selec, ok = this.getFilterSelec(origPred)
		}
		if !ok {
			selec = this.getSelec(pred)
		}
		defSelec = optDefInSelec(this.baseKeyspace.Keyspace(), this.baseKeyspace.Name(),
			this.key, this.advisorValidate)
		if !this.isJoin {
			keyspaces = make(map[string]string, 1)
			keyspaces[this.baseKeyspace.Name()] = this.baseKeyspace.Keyspace()
		}
	}

	// MB-76392: the selectivity of a span generated below may not be available when
	// the IN filter's own selectivity is, e.g. for an IN filter on an UNNEST variable
	// (its selectivity comes from the array index key of the UNNEST expression, see
	// getUnnestPredSelec(), while a new expression on the UNNEST variable finds no
	// histogram); fall back to the IN filter's selectivity in that case
	inSelec := selec

	first := pred.First()
	second := pred.Second()
	aval := second.Value()
	if aval != nil {
		vals, ok := aval.Actual().([]interface{})
		if !ok || len(vals) == 0 {
			return _EMPTY_SPANS, nil
		}

		// De-dup and Sort before generating spans for EXPLAIN stability
		vals = expression.SortValArr(vals)

		if len(vals) > util.FullSpanFanout(this.isInclude) {
			// for long IN-list, instead of generating individual spans, just use
			// array_min()/array_max() as span and evaluate the IN-list after
			// the index scan
			minVal := expression.NewConstant(vals[0])
			maxVal := expression.NewConstant(vals[len(vals)-1])
			if this.doSelec {
				expr1 := expression.NewLE(minVal, first)
				expr2 := expression.NewLE(first, maxVal)
				exprAnd := expression.NewAnd(expr1, expr2)
				if this.isJoin {
					// for join filter each element of the IN-list may be different
					keyspaces, err = expression.CountKeySpaces(exprAnd, this.keyspaceNames)
					if err != nil {
						return nil, err
					}
				}
				selec, _ = optExprSelec(keyspaces, exprAnd, this.advisorValidate, this.context)
				if selec <= 0.0 && inSelec > 0.0 {
					// the range may include values not in the IN-list, so this
					// underestimates; it keeps the index costable
					selec = inSelec
				}
			}
			range2 := plan.NewRange2(minVal, maxVal, datastore.BOTH, selec, OPT_SELEC_NOT_AVAIL, 0)
			span := plan.NewSpan2(nil, plan.Ranges2{range2}, false)
			return NewTermSpans(span), nil
		} else {
			array = make(expression.Expressions, len(vals))
			for i, val := range vals {
				array[i] = expression.NewConstant(val)
			}
		}
	}

	if array == nil {
		arrayMinMax := false
		dynamicIn := false
		var arrayKey expression.Expression
		if acons, ok := second.(*expression.ArrayConstruct); ok {
			array = acons.Operands()
			if len(array) > util.FullSpanFanout(this.isInclude) {
				// for long IN-list, instead of generating individual spans, just use
				// array_min()/array_max() as span and evaluate the IN-list after
				// the index scan
				arrayMinMax = true
				arrayKey = second
				if this.doSelec {
					selec = defSelec
					if selec <= 0.0 && inSelec > 0.0 {
						selec = inSelec
					}
				}
			}
		} else {
			static := this.getSarg(second)
			if static == nil {
				return _VALUED_SPANS, nil
			}

			arrayMinMax = true
			arrayKey = static
			if !this.isInclude {
				dynamicIn = true
			}
		}
		if arrayMinMax {
			if dynamicIn {
				// arrayKey may alias a node from the (possibly cached and
				// shared) replaced predicate; copy before mutating it in
				// place so other holders of the shared expression are
				// unaffected.
				arrayKey = arrayKey.Copy()
				arrayKey.SetExprFlag(expression.EXPR_DYNAMIC_IN)
			}
			range2 := plan.NewRange2(expression.NewArrayMin(arrayKey), expression.NewArrayMax(arrayKey),
				datastore.BOTH, selec, OPT_SELEC_NOT_AVAIL, 0)
			span := plan.NewSpan2(nil, plan.Ranges2{range2}, false)
			return NewTermSpans(span), nil

		}
	}

	if len(array) == 0 {
		return _EMPTY_SPANS, nil
	}

	// collect the elements that generate spans first, so that the selectivity
	// of the IN filter can be divided among them
	statics := make(expression.Expressions, 0, len(array))
	for _, elem := range array {
		static := this.getSarg(elem)
		if static == nil {
			return _VALUED_SPANS, nil
		}

		// NULL, MISSING, or an array or object that contains them, is never equal
		if nullOrMissingInValue(static.Value()) {
			continue
		}

		statics = append(statics, static)
	}

	if len(statics) == 0 {
		return _EMPTY_SPANS, nil
	}

	// MB-76392: when an element's own selectivity is not available, give it an equal
	// share of the IN filter's selectivity (the selectivities of an IN-list's spans
	// are summed when costing the index). If only some elements have their own
	// selectivity (from a histogram), the sum mixes the two sources; it is an
	// estimate either way
	spans := make(plan.Spans2, 0, len(statics))
	for _, static := range statics {
		selec = OPT_SELEC_NOT_AVAIL
		if this.doSelec {
			newExpr := expression.NewEq(first, static)
			if this.isJoin {
				// for join filter each element of the IN-list may be different
				keyspaces, err = expression.CountKeySpaces(newExpr, this.keyspaceNames)
				if err != nil {
					return nil, err
				}
			}
			selec, _ = optExprSelec(keyspaces, newExpr, this.advisorValidate, this.context)
			if selec <= 0.0 && inSelec > 0.0 {
				selec = inSelec / float64(len(statics))
			}
		}
		range2 := plan.NewRange2(static, static, datastore.BOTH, selec, OPT_SELEC_NOT_AVAIL, 0)
		range2.SetFlag(plan.RANGE_FROM_IN_EXPR)
		// set exact to true to allow query parameters, join fields, etc to be able
		// to use covering index scan (static != nil, which is checked above)
		span := plan.NewSpan2(nil, plan.Ranges2{range2}, true)
		spans = append(spans, span)
	}

	return NewTermSpans(spans...), nil
}
