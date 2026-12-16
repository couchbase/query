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
	"fmt"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/value"
)

type FinalGroup struct {
	base
	plan     *plan.FinalGroup
	aggNames []string
	groups   map[string]value.AnnotatedValue
}

func NewFinalGroup(plan *plan.FinalGroup, context *Context) *FinalGroup {
	rv := &FinalGroup{
		plan:   plan,
		groups: make(map[string]value.AnnotatedValue),
	}

	newBase(&rv.base, context)
	rv.output = rv
	return rv
}

func (this *FinalGroup) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFinalGroup(this)
}

func (this *FinalGroup) Copy() Operator {
	rv := &FinalGroup{
		plan:   this.plan,
		groups: make(map[string]value.AnnotatedValue),
	}
	this.base.copy(&rv.base)
	return rv
}

func (this *FinalGroup) PlanOp() plan.Operator {
	return this.plan
}

func (this *FinalGroup) RunOnce(context *Context, parent value.Value) {
	this.runConsumer(this, context, parent, this.Release)
}

func (this *FinalGroup) beforeItems(context *Context, parent value.Value) bool {
	if len(this.plan.Aggregates()) > 0 {
		this.aggNames = make([]string, len(this.plan.Aggregates()))
	}
	return true
}

func (this *FinalGroup) processItem(item value.AnnotatedValue, context *Context) bool {
	// Generate the group key
	var gk string
	if len(this.plan.Keys()) > 0 {
		var e error
		gk, e = groupKey(item, this.plan.Keys(), &this.operatorCtx)
		if e != nil {
			context.Fatal(errors.NewEvaluationError(e, "GROUP key"))
			item.Recycle()
			return false
		}
	}

	// Get or seed the group value
	gv := this.groups[gk]
	if gv != nil {
		context.Fatal(errors.NewDuplicateFinalGroupError())
		item.Recycle()
		return false
	}

	gv = item
	this.groups[gk] = gv

	// Compute final aggregates
	aggregates := gv.GetAttachment(value.ATT_AGGREGATES)
	switch aggregates := aggregates.(type) {
	case map[string]value.Value:
		for i, agg := range this.plan.Aggregates() {
			// we can cache agg.String() and reuse it here as the aggregate expression isn't re-evaluated during this processing
			var a string
			if i < len(this.aggNames) {
				a = this.aggNames[i]
			}
			if a == "" {
				a = agg.String()
				if i < len(this.aggNames) {
					this.aggNames[i] = a
				}
			}
			pv := aggregates[a]
			if pv == nil {
				// Log an error and explicitly panic
				// If we attempt to recover from this situation here we'll probably be producing inaccurate results - better to halt
				logging.Severef("Aggregate '%s' not found for FinalGroup in aggregates (<ud>%v</ud>) for group key '<ud>%v</ud>'", a, aggregates, gk)
				panic("Aggregate not found")
			}
			v, e := agg.ComputeFinal(pv, &this.operatorCtx)
			if e != nil {
				context.Fatal(errors.NewGroupUpdateError(e, "Error updating final GROUP value."))
				item.Recycle()
				return false
			}
			// MB-65246 ARRAY_AGG() Don't recycle previous once
			if _, ok := agg.(*algebra.ArrayAgg); !ok && v.Equals(pv) == value.FALSE_VALUE {
				pv.Recycle()
			}
			aggregates[a] = v
		}
		return true
	default:
		context.Fatal(errors.NewInvalidValueError(fmt.Sprintf("Invalid or missing aggregates of type %T.", aggregates)))
		item.Recycle()
		return false
	}
}

func (this *FinalGroup) afterItems(context *Context) {
	if !this.stopped {
		for _, av := range this.groups {
			if !this.sendItem(av) {
				return
			}
		}

		// Mo matching inputs, so send default values
		if len(this.plan.Keys()) == 0 && len(this.groups) == 0 && !this.stopped {
			av := value.NewAnnotatedValue(nil)
			aggregates := make(map[string]value.Value, len(this.plan.Aggregates()))
			av.SetAttachment(value.ATT_AGGREGATES, aggregates)
			for _, agg := range this.plan.Aggregates() {
				aggregates[agg.String()], _ = agg.Default(nil, &this.operatorCtx)
			}

			if context.UseRequestQuota() {
				if err := context.TrackValueSize(av.Size()); err != nil {
					context.Error(err)
					av.Recycle()
					return
				}
			}
			this.sendItem(av)
		}
	}
}

func (this *FinalGroup) MarshalJSON() ([]byte, error) {
	r := this.plan.MarshalBase(func(r map[string]interface{}) {
		this.marshalTimes(r)
	})
	return json.Marshal(r)
}

func (this *FinalGroup) reopen(context *Context) bool {
	this.Release()
	rv := this.baseReopen(context)
	if rv {
		this.groups = make(map[string]value.AnnotatedValue)
		for i := range this.aggNames {
			this.aggNames[i] = ""
		}
	}
	return rv
}

func (this *FinalGroup) Release() {
	if this.groups != nil {
		for k, _ := range this.groups {
			delete(this.groups, k)
		}
		this.groups = nil
	}
	if this.aggNames != nil {
		for i := range this.aggNames {
			this.aggNames[i] = ""
		}
		this.aggNames = nil
	}
}
