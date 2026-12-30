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
	"math"

	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/value"
)

type Limit struct {
	base
	plan  *plan.Limit
	limit int64
}

func NewLimit(plan *plan.Limit, context *Context) *Limit {
	rv := &Limit{
		plan: plan,
	}

	// MB-27945 limit does not run inside a parallel group
	// serialize only if parallelism is off
	if context.MaxParallelism() == 1 {
		newSerializedBase(&rv.base, context)
	} else {
		newBase(&rv.base, context)
	}
	rv.output = rv
	return rv
}

func (this *Limit) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitLimit(this)
}

func (this *Limit) Copy() Operator {
	rv := &Limit{plan: this.plan, limit: this.limit}
	this.base.copy(&rv.base)
	return rv
}

func (this *Limit) PlanOp() plan.Operator {
	return this.plan
}

func (this *Limit) RunOnce(context *Context, parent value.Value) {
	this.runConsumer(this, context, parent, nil)
}

func (this *Limit) beforeItems(context *Context, parent value.Value) bool {
	lim, err := getLimit(this.plan.Expression(), parent, &this.operatorCtx)
	if err != nil {
		context.Error(err)
		return false
	}

	this.limit = lim
	return true
}

func (this *Limit) processItem(item value.AnnotatedValue, context *Context) bool {
	if this.limit > 1 {
		this.limit--
		return this.sendItem(item)
	} else if this.limit == 1 {
		// MB-72917 once the last item is processed terminate immediately instead
		// of waiting for the next (possibly expensive) input item. We must still
		// report the true outcome of sendItem(): in the inline/serialized
		// execution path our caller's own sendItem() call returns exactly what we
		// return (see serializedSend), so lying here would make the caller think
		// this item was rejected and recycle an item we already handed downstream.
		this.limit--
		sent := this.sendItem(item)
		this.stopped = true
		this.notifyStop()
		return sent
	} else {

		// MB-53235 for serialized operators item management rests with the producer
		if !this.serialized {
			if context.UseRequestQuota() {
				context.ReleaseValueSize(item.Size())
			}
			item.Recycle()
		}
		return false
	}
}

func (this *Limit) MarshalJSON() ([]byte, error) {
	r := this.plan.MarshalBase(func(r map[string]interface{}) {
		this.marshalTimes(r)
	})
	return json.Marshal(r)
}

func getLimit(limit expression.Expression, parent value.Value, context *opContext) (int64, errors.Error) {
	if limit == nil {
		return -1, nil
	}

	val, err := limit.Evaluate(parent, context)
	if err != nil {
		return -1, errors.NewEvaluationError(err, "LIMIT clause")
	}

	if l, ok := exactInt64(val); ok {
		return l, nil
	}

	l := val.ActualForIndex()
	return -1, errors.NewInvalidValueError(fmt.Sprintf("Invalid LIMIT %v of type %T.", l, l))
}

/*
Integer of LIMIT, OFFSET. Number bigger than int64 (ex: limit + offset) is the largest integer.
*/
func exactInt64(val value.Value) (int64, bool) {
	switch n := val.ActualForIndex().(type) {
	case int64:
		return n, true
	case float64:
		if math.Trunc(n) == n {
			if n >= math.MaxInt64 {
				return math.MaxInt64, true
			} else if n <= math.MinInt64 {
				return math.MinInt64, true
			}
			return int64(n), true
		}
	}
	return 0, false
}
