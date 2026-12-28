//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package execution

import (
	"encoding/json"

	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/value"
)

type Unnest struct {
	base
	buildBitFilterBase
	plan           *plan.Unnest
	timeSeries     bool
	timeSeriesData *expression.TimeSeriesData
	aliasMap       map[string]string
	annotated      bool // the current element is an annotated value
}

func NewUnnest(plan *plan.Unnest, context *Context, aliasMap map[string]string) *Unnest {
	rv := &Unnest{
		plan:     plan,
		aliasMap: aliasMap,
	}
	newBase(&rv.base, context)
	_, rv.timeSeries = plan.Term().Expression().(*expression.TimeSeries)
	rv.output = rv
	return rv
}

func (this *Unnest) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitUnnest(this)
}

func (this *Unnest) Copy() Operator {
	rv := &Unnest{plan: this.plan, aliasMap: this.aliasMap}
	this.base.copy(&rv.base)
	rv.timeSeries = this.timeSeries
	return rv
}

func (this *Unnest) PlanOp() plan.Operator {
	return this.plan
}

func (this *Unnest) RunOnce(context *Context, parent value.Value) {
	this.runConsumer(this, context, parent, nil)
}

func (this *Unnest) beforeItems(context *Context, parent value.Value) bool {
	// the options may be different each time a correlated subquery runs
	this.timeSeriesData = nil
	filter := this.plan.Filter()
	if filter != nil {
		filter.EnableInlistHash(&this.operatorCtx)
		SetSearchInfo(this.aliasMap, parent, &this.operatorCtx, filter)
	}
	buildBitFilters := this.plan.GetBuildBitFilters()
	if len(buildBitFilters) > 0 {
		this.createLocalBuildFilters(buildBitFilters)
	}
	return true
}

func (this *Unnest) processItem(item value.AnnotatedValue, context *Context) bool {
	if this.timeSeries {
		return this.processTimeSeriesItem(item, context)
	}

	ev, err := this.plan.Term().Expression().Evaluate(item, &this.operatorCtx)
	if err != nil {
		context.Error(errors.NewEvaluationError(err, "UNNEST path"))
		return false
	}

	// not an array, treat as outer unnest
	if ev.Type() != value.ARRAY {
		return !this.plan.Term().Outer() || this.sendOuterItem(item, item, context)
	}

	idx := 0

	// empty, treat as outer unnest
	act, ok := ev.Index(idx)
	if act.Type() == value.MISSING && !ok {
		return !this.plan.Term().Outer() || this.sendOuterItem(item, item, context)
	}

	filter := this.plan.Filter()
	buildBitFltr := this.hasBuildBitFilter()
	unnestAlias := this.plan.Alias()

	// Attach and send
	var av value.AnnotatedValue
	var actv value.AnnotatedValue
	var baseSize uint64
	useQuota := context.UseRequestQuota()
	if useQuota {
		baseSize = item.Size()
	}

	for {
		// av and actv are reused if filter evaluation fails for an item, and reset to nil
		// if filter evaluation passes (see below when pass == true).
		actv = this.setElement(actv, act, av, unnestAlias)
		actv.SetAttachment(value.ATT_UNNEST_POSITION, idx)

		idx++
		nextAct, isValidIndex := ev.Index(idx)

		if !isValidIndex {
			if av != nil {
				av.Recycle()
			}
			av = item
			av.SetField(unnestAlias, actv)
		} else {
			if av == nil {
				av = value.NewAnnotatedValue(item.Copy())
				av.SetField(unnestAlias, actv)
			}
			// else actv is already set as unnestAlias of av in previous iteration
			// and the new array element is set as value of actv above
		}

		pass := true
		if filter != nil {
			result, err := filter.Evaluate(av, &this.operatorCtx)
			if err != nil {
				context.Error(errors.NewEvaluationError(err, "unnest filter"))
				return false
			}
			pass = result.Truth()
			result = nil
		}

		if pass {
			if buildBitFltr && !this.buildBitFilters(av, &this.operatorCtx) {
				av.Recycle()
				return false
			}

			if useQuota {
				trackSize := av.Size()
				if !isValidIndex {
					// for the last element, we reuse the original item (which is already tracked)
					trackSize -= baseSize
				}
				err := context.TrackValueSize(trackSize)
				if err != nil {
					context.Error(err)
					av.Recycle()
					return false
				}
			}
			if !this.sendItem(av) {
				av.Recycle()
				return false
			} else {
				av = nil
				actv = nil
			}
		}

		// no more
		if !isValidIndex {
			if actv != nil {
				// the array owns act: recycling actv must not release the array's reference
				act.Track()
				actv.Recycle()
			}
			if av != nil {
				if useQuota {
					context.ReleaseValueSize(av.Size())
				}
				av.Recycle()
			}
			break
		}
		act = nextAct
	}

	return true
}

// The annotated value for the element act. actv, the one of the previous element, is reused if that one didn't pass the filter,
// it is the unnestAlias of av. The attachments and the value of actv are changed: an element that is an annotated value (ex: a
// row of a RAW subquery) can be in other rows or elements too, use a new one with the same value.
func (this *Unnest) setElement(actv value.AnnotatedValue, act value.Value, av value.AnnotatedValue,
	unnestAlias string) value.AnnotatedValue {

	elem, ok := act.(value.AnnotatedValue)
	if actv != nil && !ok && !this.annotated {
		actv.SetValue(act)
		return actv
	}

	prev := actv
	this.annotated = ok
	if ok {
		actv = value.NewSharedAnnotatedValue(elem)
	} else {
		actv = value.NewAnnotatedValue(act)
	}
	if prev != nil {
		av.SetField(unnestAlias, actv)
		prev.Recycle()
	}
	return actv
}

// MB-76605: for an outer unnest, an item without array elements (the UNNEST expression is
// not an array, or is an empty array) is sent on without the unnest alias. The unnest filter
// comes from the WHERE clause (UNNEST has no ON clause), so it applies to such an item as well,
// with the unnest alias MISSING.
// 'tracked' is the value whose size is tracked against the request quota: the same as 'item',
// except for a time series unnest that strips the time series data from a copy of the document.
func (this *Unnest) sendOuterItem(item, tracked value.AnnotatedValue, context *Context) bool {
	if filter := this.plan.Filter(); filter != nil {
		result, err := filter.Evaluate(item, &this.operatorCtx)
		if err != nil {
			context.Error(errors.NewEvaluationError(err, "unnest filter"))
			return false
		}
		if !result.Truth() {
			if context.UseRequestQuota() {
				context.ReleaseValueSize(tracked.Size())
			}
			item.Recycle()
			return true
		}
	}
	return this.sendItem(item)
}

// Copy what contains the path, up to the keyspace alias, so that the path can be changed in this item only. The copies are
// shallow: the value of the path itself is not copied, unless there is more than fields in the path.
func copyPathParent(path expression.Path, alias string, row value.AnnotatedValue) {
	var item value.Value = row
	if sv, ok := row.GetValue().(*value.ScopeValue); ok && sv.Parent() != nil {
		if _, ok = sv.GetValue().Field(alias); !ok {
			if _, ok = sv.Parent().Field(alias); !ok {
				return
			}
			// The document is from WITH or an outer query. The copy must not be in the row itself, which would add it to
			// SELECT *: put it in a scope between the row and its parent.
			scope := value.NewScopeValue(make(map[string]interface{}, 1), sv.Parent())
			sv.ResetParent(scope)
			scope.Recycle() // only the row refers to it
			item = scope
		}
	}
	if field, ok := path.(*expression.Field); ok && copyPath(field.First(), item) != nil {
		return
	}
	if v, ok := item.Field(alias); ok {
		item.SetField(alias, v.CopyForUpdate())
	}
}

func copyPath(expr expression.Expression, item value.Value) value.Value {
	switch expr := expr.(type) {
	case *expression.Identifier:
		v, ok := item.Field(expr.Identifier())
		if !ok || v.Type() != value.OBJECT {
			return nil
		}
		v = v.Copy()
		if item.SetField(expr.Identifier(), v) != nil {
			return nil
		}
		return v
	case *expression.Field:
		parent := copyPath(expr.First(), item)
		name := expr.Second().Value()
		if parent == nil || name == nil || name.Type() != value.STRING {
			return nil
		}
		v, ok := parent.Field(name.ToString())
		if !ok || v.Type() != value.OBJECT {
			return nil
		}
		v = v.Copy()
		if parent.SetField(name.ToString(), v) != nil {
			return nil
		}
		return v
	default:
		return nil
	}
}

func (this *Unnest) processTimeSeriesItem(item value.AnnotatedValue, context *Context) bool {
	texpr, ok := this.plan.Term().Expression().(*expression.TimeSeries)
	if !ok {
		return false
	}
	if this.timeSeriesData == nil {
		operands := texpr.Operands()
		var tsKeep bool
		var tsRanges, tsProject value.Value
		var err error
		tsPaths := texpr.TsPaths()
		// Construct timeseries data once per execution
		if len(operands) > 1 {
			tsPaths, tsKeep, tsRanges, tsProject, err = texpr.GetOptionFields(operands[1], item, &this.operatorCtx)
		}
		if err == nil {
			this.timeSeriesData, err = expression.NewTimeSeriesData(texpr.AliasName(), tsPaths,
				tsKeep, tsRanges, tsProject, &this.operatorCtx)
		}
		if err != nil {
			context.Error(errors.NewEvaluationWithCauseError(err, "timeseries expression"))
			return false
		}
	}

	// Evaluate paths against document
	rv, err := this.timeSeriesData.Evaluate(item, context)
	defer this.timeSeriesData.ResetTsData()
	if err != nil {
		context.Error(errors.NewEvaluationWithCauseError(err, "timeseries expression"))
		return false
	}

	if !this.plan.Term().Outer() || !this.timeSeriesData.AllData() {
		if rv != nil && rv.Type() <= value.NULL {
			return true
		}
	}
	if !this.plan.Term().Outer() {
		if qok, _ := this.timeSeriesData.Qualified(false); !qok {
			return true
		}
	}

	var baseSize uint64
	useQuota := context.UseRequestQuota()
	var nitem value.AnnotatedValue
	if path, ok := this.timeSeriesData.TsDataExpr().(expression.Path); ok && !this.timeSeriesData.TsKeep() {
		// strip of the tsdata path from a copy of the document: other rows may have the same document
		nitem = value.NewAnnotatedValue(item.Copy())
		copyPathParent(path, texpr.AliasName(), nitem)
		path.Unset(nitem, &this.operatorCtx)
		// baseSize remains 0 since we made a copy of the original item
	} else {
		nitem = item
		if useQuota {
			baseSize = item.Size()
		}
	}

	if this.plan.Term().Outer() && this.timeSeriesData.AllData() {
		if rv != nil && rv.Type() <= value.NULL {
			return this.sendOuterItem(nitem, item, context)
		}
	}

	if this.plan.Term().Outer() {
		if qok, qokOuter := this.timeSeriesData.Qualified(true); !qok {
			return !qokOuter || this.sendOuterItem(nitem, item, context)
		}
	}

	// empty, treat as outer unnest
	act, idx, ok := this.timeSeriesData.GetNextValue(0)
	if !ok {
		return !this.plan.Term().Outer() || (idx != 0) || !this.timeSeriesData.AllData() ||
			this.sendOuterItem(nitem, item, context)
	}

	filter := this.plan.Filter()
	buildBitFltr := this.hasBuildBitFilter()
	unnestAlias := this.plan.Alias()

	var nextAct value.Value
	var isValidIndex bool
	var av, actv value.AnnotatedValue

	// iterate of over timeseries data points
	for {
		actv = this.setElement(actv, act, av, unnestAlias)
		actv.SetAttachment(value.ATT_UNNEST_POSITION, idx-1)

		nextAct, idx, isValidIndex = this.timeSeriesData.GetNextValue(idx)

		if !isValidIndex {
			if av != nil {
				av.Recycle()
			}
			av = nitem
			av.SetField(unnestAlias, actv)
		} else {
			if av == nil {
				av = value.NewAnnotatedValue(nitem.Copy())
				av.SetField(unnestAlias, actv)
			}
			// else actv is already set as unnestAlias of av in previous iteration
			// and the new array element is set as value of actv above
		}

		pass := true
		if filter != nil {
			result, err := filter.Evaluate(av, &this.operatorCtx)
			if err != nil {
				context.Error(errors.NewEvaluationWithCauseError(err, "unnest filter"))
				return false
			}
			pass = result.Truth()
			result = nil
		}

		if pass {
			if buildBitFltr && !this.buildBitFilters(av, &this.operatorCtx) {
				av.Recycle()
				return false
			}

			if useQuota {
				trackSize := av.Size()
				if !isValidIndex {
					// for the last element, we reuse the original item (which is already tracked)
					trackSize -= baseSize
				}
				err := context.TrackValueSize(trackSize)
				if err != nil {
					context.Error(err)
					av.Recycle()
					return false
				}
			}
			if !this.sendItem(av) {
				av.Recycle()
				return false
			} else {
				av = nil
				actv = nil
			}
		}

		// no more
		if !isValidIndex {
			if actv != nil {
				// the array owns act: recycling actv must not release the array's reference
				act.Track()
				actv.Recycle()
			}
			if av != nil {
				if useQuota {
					context.ReleaseValueSize(av.Size())
				}
				av.Recycle()
			}
			break
		}
		act = nextAct
	}

	return true
}

func (this *Unnest) afterItems(context *Context) {
	filter := this.plan.Filter()
	if filter != nil {
		filter.ResetMemory(&this.operatorCtx)
	}
	if this.hasBuildBitFilter() {
		this.setBuildBitFilters(this.plan.Alias(), context)
	}
}

func (this *Unnest) MarshalJSON() ([]byte, error) {
	r := this.plan.MarshalBase(func(r map[string]interface{}) {
		this.marshalTimes(r)
	})
	return json.Marshal(r)
}

var _EMPTY_ACTUALS []interface{}
