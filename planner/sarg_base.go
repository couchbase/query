//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"reflect"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/expression"
	base "github.com/couchbase/query/plannerbase"
	"github.com/couchbase/query/value"
)

type sarg struct {
	key             expression.Expression
	baseKeyspace    *base.BaseKeyspace
	keyspaceNames   map[string]string
	isJoin          bool
	doSelec         bool
	advisorValidate bool
	constPred       bool
	isMissing       bool
	isArray         bool
	isVector        bool
	isInclude       bool
	vectorType      string
	index           datastore.Index
	keyPos          int
	aliases         map[string]bool
	context         *PrepareContext
}

func newSarg(key expression.Expression, index datastore.Index, baseKeyspace *base.BaseKeyspace,
	keyspaceNames map[string]string, isJoin, doSelec, advisorValidate, isMissing, isArray, isVector bool,
	vectorType string, isInclude bool, keyPos int, aliases map[string]bool, context *PrepareContext) *sarg {
	return &sarg{
		key:             key,
		baseKeyspace:    baseKeyspace,
		keyspaceNames:   keyspaceNames,
		isJoin:          isJoin,
		doSelec:         doSelec,
		advisorValidate: advisorValidate,
		isMissing:       isMissing,
		isArray:         isArray,
		isVector:        isVector,
		isInclude:       isInclude,
		vectorType:      vectorType,
		index:           index,
		keyPos:          keyPos,
		aliases:         aliases,
		context:         context,
	}
}

/*
MB-76084: a comparison with NULL or MISSING is never TRUE, so no index entry satisfies it.
Where the comparison is a condition by itself it is folded before the sarg, but not e.g.
in the SATISFIES clause of an ANY, so a bound that is the constant NULL or MISSING must
give an empty span, not a span that starts or ends at NULL or MISSING.
*/
func nullOrMissingBound(expr expression.Expression) bool {
	if expr == nil {
		return false
	}
	v := expr.Value()
	return v != nil && v.Type() <= value.NULL
}

/*
Comparing a value with an array (object) compares the elements (fields) when the value is an
array (object) too, and is NULL when they compare as NULL before they differ, e.g.
[null, 1] < [1, 1] and [1, null] != [1, 1]. The index collates NULL as the lowest value, so a
range with such a bound covers values the comparison is not TRUE for, and is not exact
(MB-76120), unless the bound is empty. A bound whose type is not known when the query is
planned, e.g. a parameter of a prepared statement, a WITH variable or a field of another
keyspace, is taken as not being an array or object, so that a range with such a bound can
still be exact; when it is an array or object at run time, an aggregate pushed to the index
can still count such values.
*/
func nestedCompareBound(expr expression.Expression) bool {
	if v := expr.Value(); v != nil {
		// an empty array or object has no elements to compare, e.g. the bounds [] and {}
		// of IS ARRAY
		switch a := v.Actual().(type) {
		case []interface{}:
			return len(a) > 0
		case map[string]interface{}:
			return len(a) > 0
		}
		return v.Type() == value.ARRAY || v.Type() == value.OBJECT
	}
	t := expr.Type()
	return t == value.ARRAY || t == value.OBJECT
}

/*
An array (object) equals a value only when all elements (fields) are equal, so it is never
equal to anything when it contains NULL or MISSING at any depth: [1, null] = [1, null] is NULL.
The index matches such a value exactly, so the point span of =, IN or WITHIN with such a
constant must be left out (MB-76120). A value known only at run time, e.g. t.a = $p with
$p = [1, null], or t.a IN $list, still gets an exact point span.
*/
func nullOrMissingInValue(v value.Value) bool {
	if v == nil {
		return false
	}
	switch v.Type() {
	case value.MISSING, value.NULL:
		return true
	case value.ARRAY:
		if a, ok := v.Actual().([]interface{}); ok {
			for _, e := range a {
				if nullOrMissingInValue(value.NewValue(e)) {
					return true
				}
			}
		}
	case value.OBJECT:
		if o, ok := v.Actual().(map[string]interface{}); ok {
			for _, e := range o {
				if nullOrMissingInValue(value.NewValue(e)) {
					return true
				}
			}
		}
	}
	return false
}

func (this *sarg) getSarg(pred expression.Expression) expression.Expression {
	if pred == nil {
		return nil
	}

	cpred := pred.Static()
	if cpred != nil {
		return cpred
	} else if !this.isJoin {
		if !this.baseKeyspace.IsInCorrSubq() {
			return nil
		} else if expression.HasKeyspaceReferences(pred, this.keyspaceNames) {
			// in correlated subquery, check whether it references any other
			// keyspaces in current query block (joins)
			return nil
		}
	}

	if pred.Indexable() {
		// make sure the expression does NOT reference current keyspace
		keyspaceNames := make(map[string]string, 1+len(this.baseKeyspace.GetUnnests()))
		keyspaceNames[this.baseKeyspace.Name()] = this.baseKeyspace.Keyspace()
		for a, k := range this.baseKeyspace.GetUnnests() {
			keyspaceNames[a] = k
		}
		if !expression.HasKeyspaceReferences(pred, keyspaceNames) {
			return pred.Copy()
		}
	}

	return nil
}

func (this *sarg) getSelec(pred expression.Expression) float64 {
	if !this.doSelec {
		return OPT_SELEC_NOT_AVAIL
	}

	if sel, ok := this.getFilterSelec(pred); ok {
		return sel
	}

	var array bool
	switch pred.(type) {
	case *expression.Any, *expression.AnyEvery, *expression.Every:
		array = true
	}

	// if this is a subterm of an OR, it won't be in filters
	var keyspaces map[string]string
	var err error
	if this.isJoin {
		keyspaces, err = expression.CountKeySpaces(pred, this.keyspaceNames)
		if err != nil {
			return OPT_SELEC_NOT_AVAIL
		}
	} else {
		keyspaces = make(map[string]string, 1)
		keyspaces[this.baseKeyspace.Name()] = this.baseKeyspace.Keyspace()
	}
	sel, arrSel := optExprSelec(keyspaces, pred, this.advisorValidate, this.context)

	if array {
		return arrSel
	}
	return sel
}

// the selectivity of the filter that is equivalent to pred, if there is one
func (this *sarg) getFilterSelec(pred expression.Expression) (float64, bool) {
	var array bool
	switch pred.(type) {
	case *expression.Any, *expression.AnyEvery, *expression.Every:
		array = true
	}

	// a filter of another type is not equivalent, checked first since EquivalentTo() is
	// expensive and this is done for every term of every filter sarged (quadratic in the
	// number of filters, e.g. the != terms of a large NOT IN). pred is a comparison, IN,
	// LIKE or ANY predicate, whose EquivalentTo() only matches the same type, unless pred
	// is constant (value equivalence). Not checked for a Cover, which matches the expression
	// it covers (not expected here)
	predType := reflect.TypeOf(pred)
	checkType := pred.Value() == nil
	if _, ok := pred.(*expression.Cover); ok {
		checkType = false
	}
	for _, fl := range this.baseKeyspace.Filters() {
		if checkType && reflect.TypeOf(fl.FltrExpr()) != predType {
			continue
		}
		if pred.EquivalentTo(fl.FltrExpr()) {
			if array {
				return fl.ArraySelec(), true
			}
			return fl.Selec(), true
		}
	}
	return OPT_SELEC_NOT_AVAIL, false
}

// Arithmetic

func (this *sarg) VisitAdd(pred *expression.Add) (interface{}, error) {
	return this.visitDefault(pred)
}

func (this *sarg) VisitDiv(pred *expression.Div) (interface{}, error) {
	return this.visitDefault(pred)
}

func (this *sarg) VisitMod(pred *expression.Mod) (interface{}, error) {
	return this.visitDefault(pred)
}

func (this *sarg) VisitMult(pred *expression.Mult) (interface{}, error) {
	return this.visitDefault(pred)
}

func (this *sarg) VisitNeg(pred *expression.Neg) (interface{}, error) {
	return this.visitDefault(pred)
}

func (this *sarg) VisitSub(pred *expression.Sub) (interface{}, error) {
	return this.visitDefault(pred)
}

// Case

func (this *sarg) VisitSearchedCase(pred *expression.SearchedCase) (interface{}, error) {
	return this.visitDefault(pred)
}

func (this *sarg) VisitSimpleCase(pred *expression.SimpleCase) (interface{}, error) {
	return this.visitDefault(pred)
}

// Collection

func (this *sarg) VisitArray(pred *expression.Array) (interface{}, error) {
	return this.visitDefault(pred)
}

func (this *sarg) VisitEvery(pred *expression.Every) (interface{}, error) {
	return this.visitDefault(pred)
}

func (this *sarg) VisitExists(pred *expression.Exists) (interface{}, error) {
	if !this.isArray {
		// EXISTS on a correlated subquery (MB-76095), see existsSubqueryRequiresKey()
		propNull, propMissing := existsSubqueryRequiresKey(pred, this.key)
		if propNull {
			return _VALUED_SPANS, nil
		} else if propMissing {
			return _FULL_SPANS, nil
		}
	}
	return this.visitDefault(pred)
}

func (this *sarg) VisitFirst(pred *expression.First) (interface{}, error) {
	return this.visitDefault(pred)
}

func (this *sarg) VisitObject(pred *expression.Object) (interface{}, error) {
	return this.visitDefault(pred)
}

// Comparison

func (this *sarg) VisitBetween(pred *expression.Between) (interface{}, error) {
	return this.visitDefault(pred)
}

func (this *sarg) VisitLike(pred *expression.Like) (interface{}, error) {
	return this.visitLike(pred)
}

// Concat
func (this *sarg) VisitConcat(pred *expression.Concat) (interface{}, error) {
	return this.visitDefault(pred)
}

// Constant
func (this *sarg) VisitConstant(pred *expression.Constant) (interface{}, error) {
	val := pred.Value()
	if val == nil || !val.Truth() {
		// mark if it is not a TRUE constant (TRUE constant does not introduce false positives)
		this.constPred = true
	}
	return this.visitDefault(pred)
}

// Identifier
func (this *sarg) VisitIdentifier(pred *expression.Identifier) (interface{}, error) {
	return this.visitDefault(pred)
}

// Construction

func (this *sarg) VisitArrayConstruct(pred *expression.ArrayConstruct) (interface{}, error) {
	return this.visitDefault(pred)
}

func (this *sarg) VisitObjectConstruct(pred *expression.ObjectConstruct) (interface{}, error) {
	return this.visitDefault(pred)
}

// Logic

func (this *sarg) VisitNot(pred *expression.Not) (interface{}, error) {
	return this.visitDefault(pred)
}

// Navigation

func (this *sarg) VisitElement(pred *expression.Element) (interface{}, error) {
	return this.visitDefault(pred)
}

func (this *sarg) VisitField(pred *expression.Field) (interface{}, error) {
	return this.visitDefault(pred)
}

func (this *sarg) VisitFieldName(pred *expression.FieldName) (interface{}, error) {
	return this.visitDefault(pred)
}

func (this *sarg) VisitSlice(pred *expression.Slice) (interface{}, error) {
	return this.visitDefault(pred)
}

// Self
func (this *sarg) VisitSelf(pred *expression.Self) (interface{}, error) {
	return this.visitDefault(pred)
}

// Function
func (this *sarg) VisitFunction(pred expression.Function) (interface{}, error) {
	switch pred := pred.(type) {
	case *expression.RegexpLike:
		return this.visitLike(pred)
	case *expression.ApproxVectorDistance:
		if this.isVector && this.vectorType == datastore.IK_DENSE_VECTOR_NAME {
			if index6, ok := this.index.(datastore.Index6); ok {
				fld := pred.Field()
				if fld.EquivalentTo(this.key) &&
					datastore.CompatibleMetric(index6.VectorDistanceType(), pred.Metric()) {
					rv := _WHOLE_SPANS.Copy().(*TermSpans)
					rv.vecExpr = pred
					rv.vecPos = this.keyPos
					return rv, nil
				}
			}
		}
		return nil, nil
	case *expression.SparseVectorDistance:
		if this.isVector && this.vectorType == datastore.IK_SPARSE_VECTOR_NAME {
			if _, ok := this.index.(datastore.Index6); ok && pred.Field().EquivalentTo(this.key) {
				rv := _WHOLE_SPANS.Copy().(*TermSpans)
				rv.vecExpr = pred
				rv.vecPos = this.keyPos
				return rv, nil
			}
		}
		return nil, nil
	}

	return this.visitDefault(pred)
}

// Subquery
func (this *sarg) VisitSubquery(pred expression.Subquery) (interface{}, error) {
	return this.visitDefault(pred)
}

// InferUnderParenthesis
func (this *sarg) VisitParenInfer(pred expression.ParenInfer) (interface{}, error) {
	return this.visitDefault(pred)
}

// NamedParameter
func (this *sarg) VisitNamedParameter(pred expression.NamedParameter) (interface{}, error) {
	this.constPred = true
	return this.visitDefault(pred)
}

// PositionalParameter
func (this *sarg) VisitPositionalParameter(pred expression.PositionalParameter) (interface{}, error) {
	this.constPred = true
	return this.visitDefault(pred)
}

// Cover
func (this *sarg) VisitCover(pred *expression.Cover) (interface{}, error) {
	return pred.Covered().Accept(this)
}

// All
func (this *sarg) VisitAll(pred *expression.All) (interface{}, error) {
	return pred.Array().Accept(this)
}
