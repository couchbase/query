//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package execution

import (
	"fmt"
	"math"
	"sync"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

type IndexNest struct {
	joinBase
	sync.Mutex
	conn       *datastore.IndexConnection
	scanReport *datastore.IndexScanReport
	plan       *plan.IndexNest
}

func NewIndexNest(plan *plan.IndexNest, context *Context) *IndexNest {
	rv := &IndexNest{
		plan: plan,
	}

	newJoinBase(&rv.joinBase, context)
	rv.execPhase = INDEX_NEST
	rv.output = rv
	rv.scanReport = datastore.NewIndexScanReport()
	rv.mk.validate = plan.Term().ValidateKeys()
	return rv
}

func (this *IndexNest) Accept(visitor Visitor) (any, error) {
	return visitor.VisitIndexNest(this)
}

func (this *IndexNest) Copy() Operator {
	rv := &IndexNest{
		plan: this.plan,
	}
	this.joinBase.copy(&rv.joinBase)
	rv.scanReport = this.scanReport
	rv.mk.validate = this.mk.validate
	return rv
}

func (this *IndexNest) PlanOp() plan.Operator {
	return this.plan
}

func (this *IndexNest) RunOnce(context *Context, parent value.Value) {
	this.runConsumer(this, context, parent, nil)
}

func (this *IndexNest) processItem(item value.AnnotatedValue, context *Context) bool {
	defer this.switchPhase(_EXECTIME)
	idv, e := this.plan.IdExpr().Evaluate(item, &this.operatorCtx)
	if e != nil {
		context.Error(errors.NewEvaluationError(e, fmt.Sprintf("NEST FOR %s", this.plan.For())))
		return false
	}

	entries := _INDEX_ENTRY_POOL.Get()
	defer _INDEX_ENTRY_POOL.Put(entries)

	var id string
	if idv.Type() == value.STRING {
		encryptionKey, err := datastore.BackfillEncryptionKey(this.plan.Index(), context)
		if err != nil {
			context.Error(errors.NewEncryptionError(errors.E_ENCRYPTION, err))
			return false
		}

		var wg sync.WaitGroup
		defer wg.Wait()

		id = idv.Actual().(string)
		this.Lock()
		this.conn = datastore.NewIndexConnection(context)
		this.conn.SetIndexScanReport(this.scanReport)
		this.conn.SetEncryptionKey(encryptionKey)
		defer func() {
			this.Lock()
			this.conn = nil
			this.Unlock()
		}()
		defer this.conn.Dispose() // Dispose of the connection
		defer this.conn.WaitScanReport(context.ScanReportWait())
		defer this.conn.SendStop() // Notify index that I have stopped
		this.Unlock()

		wg.Add(1)
		go this.scan(id, context, this.conn, &wg)

		for {
			entry, ok := this.getItemEntry(this.conn)
			if ok {
				if entry != nil {
					this.addInDocs(1)
					entries = append(entries, entry)
				} else {
					this.mk.add(id)
					break
				}
			} else {
				return false
			}
		}
	}

	var doc value.AnnotatedJoinPair

	doc.Value = item
	if idv.Type() == value.STRING {
		doc.Keys = this.joinDocKeys(id, entries)
	}

	return this.joinEnbatch(doc, this, context)
}

func (this *IndexNest) scan(id string, context *Context,
	conn *datastore.IndexConnection, wg *sync.WaitGroup) {
	span := &datastore.Span{}
	span.Range.Inclusion = datastore.BOTH
	span.Range.Low = value.Values{value.NewValue(id)}
	span.Range.High = span.Range.Low

	consistency := context.ScanConsistency()
	if consistency == datastore.AT_PLUS {
		consistency = datastore.SCAN_PLUS
	}

	this.plan.Index().Scan(context.RequestId(), span, false,
		math.MaxInt64, consistency, nil, conn)
	wg.Done()
}

func (this *IndexNest) beforeItems(context *Context, item value.Value) bool {
	this.mk.reset()
	return !this.plan.HasDeltaKeyspace() || this.loadJoinDelta(this.plan.Keyspace(), this.plan.Term().Alias(),
		this.plan.Term().JoinKeys(), context)
}

func (this *IndexNest) afterItems(context *Context) {
	this.delta = nil
	this.flushBatch(context)
	this.mk.report(context, this.plan.Keyspace().Name)
}

func (this *IndexNest) flushBatch(context *Context) bool {
	defer this.releaseBatch(context)

	if len(this.joinBatch) == 0 || !this.isRunning() || this.stopped {
		return true
	}

	keyCount := _STRING_KEYCOUNT_POOL.Get()
	pairMap := _STRING_ANNOTATED_POOL.Get()

	defer _STRING_KEYCOUNT_POOL.Put(keyCount)
	defer _STRING_ANNOTATED_POOL.Put(pairMap)

	fetchOk := this.joinFetch(this.plan.Keyspace(), this.plan.SubPaths(), nil, keyCount, pairMap, context)

	this.validateKeys(pairMap)

	return fetchOk && this.nestEntries(keyCount, pairMap, this.plan.Outer(), nil, this.plan.Term().Alias(), &this.operatorCtx)
}

func (this *IndexNest) MarshalJSON() ([]byte, error) {
	r := this.plan.MarshalBase(func(r map[string]any) {
		this.marshalTimes(r)
	})
	return this.marshalIndexScanReport(r, this.scanReport)
}

// send a stop
func (this *IndexNest) SendAction(action opAction) {
	this.baseSendAction(action)
	this.Lock()
	if this.conn != nil {
		this.conn.SendStop()
	}
	this.Unlock()
}

var _INDEX_ENTRY_POOL = util.NewSlicePool[*datastore.IndexEntry](16)
