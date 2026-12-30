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

	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/value"
)

type OrderLimit struct {
	*Order
	offset           *Offset // offset is optional
	limit            *Limit  // limit must present
	fallbackNum      int
	ignoreInput      bool
	numProcessedRows uint64
}

func NewOrderLimit(order *plan.Order, context *Context) (*OrderLimit, error) {
	var rv *OrderLimit

	orderOp, err := NewOrder(order, context, nil)
	if err != nil {
		return nil, err
	}

	if order.Offset() == nil {
		rv = &OrderLimit{
			Order:            orderOp,
			offset:           nil,
			limit:            NewLimit(order.Limit(), context),
			fallbackNum:      plan.OrderFallbackNum(),
			ignoreInput:      false,
			numProcessedRows: 0,
		}
	} else {
		rv = &OrderLimit{
			Order:            orderOp,
			offset:           NewOffset(order.Offset(), context),
			limit:            NewLimit(order.Limit(), context),
			fallbackNum:      plan.OrderFallbackNum(),
			ignoreInput:      false,
			numProcessedRows: 0,
		}
	}

	rv.output = rv
	return rv, nil
}

func (this *OrderLimit) Copy() Operator {
	var rv *OrderLimit

	if this.offset == nil {
		rv = &OrderLimit{
			Order:            this.Order.Copy().(*Order),
			offset:           nil,
			limit:            this.limit.Copy().(*Limit),
			ignoreInput:      this.ignoreInput,
			numProcessedRows: this.numProcessedRows,
		}
	} else {
		rv = &OrderLimit{
			Order:            this.Order.Copy().(*Order),
			offset:           this.offset.Copy().(*Offset),
			limit:            this.limit.Copy().(*Limit),
			ignoreInput:      this.ignoreInput,
			numProcessedRows: this.numProcessedRows,
		}
	}
	return rv
}

func (this *OrderLimit) PlanOp() plan.Operator {
	return this.Order.plan
}

func (this *OrderLimit) RunOnce(context *Context, parent value.Value) {
	this.runConsumer(this, context, parent, this.releaseValues)
}

func (this *OrderLimit) beforeItems(context *Context, parent value.Value) bool {
	// this.Order takes care of the phase operator
	this.Order.setupTerms(parent, context)
	this.numProcessedRows = 0
	this.setupTerms(parent, context)

	offset := int64(0)
	if this.offset != nil {
		// There is an offset in the query.
		if !this.offset.beforeItems(context, parent) {
			return false
		}
		offset = this.offset.offset
	}

	if !this.limit.beforeItems(context, parent) {
		return false
	}
	limit := this.limit.limit

	this.ignoreInput = limit <= 0

	// limit + offset can overflow, LIMIT with the largest integer is used as no limit
	if !this.ignoreInput && offset < int64(this.fallbackNum) && limit < int64(this.fallbackNum)-offset {
		this.values.SetHeapSize(int(limit + offset))
	} else {
		this.values.SetHeapSize(-1)
	}
	return true
}

func (this *OrderLimit) processItem(item value.AnnotatedValue, context *Context) bool {
	this.numProcessedRows++
	if this.ignoreInput {
		if context.UseRequestQuota() {
			context.ReleaseValueSize(item.Size())
		}
		item.Recycle()
		return true
	}
	return this.Order.processItem(item, context)
}

func (this *OrderLimit) afterItems(context *Context) {
	if !this.stopped {
		offset := int64(0)
		if this.offset != nil {
			offset = this.offset.offset
		}
		sortCount := this.numProcessedRows
		if offset < int64(this.values.Length()) {
			earlyOrder := this.plan.IsEarlyOrder()
			useRequestQuota := context.UseRequestQuota()
			err := this.values.Foreach(func(av value.AnnotatedValue) bool {
				if offset == 0 {
					if earlyOrder {
						this.resetCachedValues(av)
					}
					return this.sendItem(av)
				} else {
					if useRequestQuota {
						context.ReleaseValueSize(av.Size())
					}
					av.Recycle()
					offset--
					return !this.stopped
				}
			})
			if err != nil && !this.stopped && this.isRunning() {
				context.Error(err)
			}
			logging.Debuga(func() string { return this.values.Stats() })
		} else {
			this.Order.values.Truncate(
				func(v value.AnnotatedValue) {
					if context.UseRequestQuota() {
						context.ReleaseValueSize(v.Size())
					}
					v.Recycle()
				})
		}
		context.AddPhaseCount(SORT, this.numProcessedRows)
		context.SetSortCount(sortCount)
	}
	if this.offset != nil {
		this.offset.afterItems(context)
	}
	this.limit.afterItems(context)
	this.releaseValues()
	this.terms = nil
}

func (this *OrderLimit) MarshalJSON() ([]byte, error) {
	r := this.plan.MarshalBase(func(r map[string]interface{}) {
		this.marshalTimes(r)
	})
	return json.Marshal(r)
}

func (this *OrderLimit) SendAction(action opAction) {
	this.Order.SendAction(action)
	limit := this.limit
	if limit != nil {
		limit.SendAction(action)
	}
	offset := this.offset
	if offset != nil {
		offset.SendAction(action)
	}
}

func (this *OrderLimit) reopen(context *Context) bool {
	rv := this.Order.reopen(context)
	this.limit.baseReopen(context)
	if this.offset != nil {
		this.offset.reopen(context)
	}
	return rv
}

func (this *OrderLimit) Done() {
	this.Order.Done()
	limit := this.limit
	if limit != nil {
		this.limit = nil
		limit.Done()
	}
	offset := this.offset
	if offset != nil {
		this.offset = nil
		offset.Done()
	}
}
