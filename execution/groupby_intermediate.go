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

// Grouping of groups. Recursable.
type IntermediateGroup struct {
	base
	plan     *plan.IntermediateGroup
	aggNames []string
	groups   map[string]value.AnnotatedValue
}

func NewIntermediateGroup(plan *plan.IntermediateGroup, context *Context) *IntermediateGroup {
	rv := &IntermediateGroup{
		plan:   plan,
		groups: make(map[string]value.AnnotatedValue),
	}

	newBase(&rv.base, context)
	rv.output = rv
	return rv
}

func (this *IntermediateGroup) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitIntermediateGroup(this)
}

func (this *IntermediateGroup) Copy() Operator {
	rv := &IntermediateGroup{
		plan:   this.plan,
		groups: make(map[string]value.AnnotatedValue),
	}
	this.base.copy(&rv.base)
	return rv
}

func (this *IntermediateGroup) PlanOp() plan.Operator {
	return this.plan
}

func (this *IntermediateGroup) RunOnce(context *Context, parent value.Value) {
	this.runConsumer(this, context, parent, this.Release)
}

func (this *IntermediateGroup) beforeItems(context *Context, parent value.Value) bool {
	if len(this.plan.Aggregates()) > 0 {
		this.aggNames = make([]string, len(this.plan.Aggregates()))
	}
	return true
}

func (this *IntermediateGroup) processItem(item value.AnnotatedValue, context *Context) bool {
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
	if gv == nil {
		// avoid recycling of seeding values
		gv = item
		this.groups[gk] = gv
		return true
	}

	// Cumulate aggregates
	part, ok := item.GetAttachment(value.ATT_AGGREGATES).(map[string]value.Value)
	if !ok {
		context.Fatal(errors.NewInvalidValueError(fmt.Sprintf("Invalid partial aggregates %v of type %T", part, part)))
		item.Recycle()
		return false
	}

	if context.UseRequestQuota() {
		context.ReleaseValueSize(item.Size())
	}

	cumulative := gv.GetAttachment(value.ATT_AGGREGATES).(map[string]value.Value)
	if !ok {
		context.Fatal(errors.NewInvalidValueError(
			fmt.Sprintf("Invalid cumulative aggregates %v of type %T", cumulative, cumulative)))
		return false
	}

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
		pv := cumulative[a]
		if pv == nil {
			// Log an error and explicitly panic
			// If we attempt to recover from this situation here we'll probably be producing inaccurate results - better to halt
			logging.Severef("Aggregate '%s' not found for IntermediateGroup in aggregates (<ud>%v</ud>) for group key '<ud>%v</ud>'",
				a, cumulative, gk)
			panic("Aggregate not found")
		}
		v, e := agg.CumulateIntermediate(part[a], pv, &this.operatorCtx)
		if e != nil {
			context.Fatal(errors.NewGroupUpdateError(e, "Error updating intermediate GROUP value."))
			return false
		}
		// MB-65246 ARRAY_AGG() Don't recycle previous once
		if _, ok := agg.(*algebra.ArrayAgg); !ok && v.Equals(pv) == value.FALSE_VALUE {
			pv.Recycle()
		}
		cumulative[a] = v
	}

	// If Group As clause is present, append all the items in the Group As array to the existing entry's Group As array
	if this.plan.GroupAs() != "" {
		groupAsv1, ok1 := item.Field(this.plan.GroupAs())
		groupAsv2, ok2 := gv.Field(this.plan.GroupAs())

		if !ok1 || !ok2 {
			context.Fatal(errors.NewExecutionInternalError("No GROUP AS field in item"))
			return false
		}

		act1, _ := groupAsv1.Actual().([]interface{})
		act2, _ := groupAsv2.Actual().([]interface{})
		act := append(act2, act1...)
		gv.SetField(this.plan.GroupAs(), value.NewValue(act))
	}
	item.Recycle()

	return true
}

func (this *IntermediateGroup) afterItems(context *Context) {
	if !this.stopped {
		for _, av := range this.groups {
			if !this.sendItem(av) {
				return
			}
		}
	}
}

func (this *IntermediateGroup) MarshalJSON() ([]byte, error) {
	r := this.plan.MarshalBase(func(r map[string]interface{}) {
		this.marshalTimes(r)
	})
	return json.Marshal(r)
}

func (this *IntermediateGroup) reopen(context *Context) bool {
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

func (this *IntermediateGroup) Release() {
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
