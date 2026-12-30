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
	"time"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

type IndexJoin struct {
	joinBase
	sync.Mutex
	conn       *datastore.IndexConnection
	scanReport *datastore.IndexScanReport
	plan       *plan.IndexJoin
	joinTime   time.Duration
}

func NewIndexJoin(plan *plan.IndexJoin, context *Context) *IndexJoin {
	rv := &IndexJoin{
		plan: plan,
	}

	newJoinBase(&rv.joinBase, context)
	rv.execPhase = INDEX_JOIN
	rv.output = rv
	rv.scanReport = datastore.NewIndexScanReport()
	rv.mk.validate = plan.Term().ValidateKeys()
	return rv
}

func (this *IndexJoin) Accept(visitor Visitor) (any, error) {
	return visitor.VisitIndexJoin(this)
}

func (this *IndexJoin) Copy() Operator {
	rv := &IndexJoin{
		plan: this.plan,
	}
	this.joinBase.copy(&rv.joinBase)
	rv.scanReport = this.scanReport
	rv.mk.validate = this.mk.validate
	return rv
}

func (this *IndexJoin) PlanOp() plan.Operator {
	return this.plan
}

func (this *IndexJoin) RunOnce(context *Context, parent value.Value) {
	this.runConsumer(this, context, parent, nil)
}

func (this *IndexJoin) processItem(item value.AnnotatedValue, context *Context) bool {
	defer this.switchPhase(_EXECTIME)
	idv, e := this.plan.IdExpr().Evaluate(item, &this.operatorCtx)
	if e != nil {
		context.Error(errors.NewEvaluationError(e, fmt.Sprintf("JOIN FOR %s", this.plan.For())))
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
			entry, cont := this.getItemEntry(this.conn)
			if cont {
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

	if this.plan.Covering() {
		return this.joinCoveredEntries(item, entries, context)
	} else {
		var doc value.AnnotatedJoinPair

		doc.Value = item
		if idv.Type() == value.STRING {
			doc.Keys = this.joinDocKeys(id, entries)
		}

		return this.joinEnbatch(doc, this, context)
	}
}

func (this *IndexJoin) scan(id string, context *Context,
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

func (this *IndexJoin) joinCoveredEntries(item value.AnnotatedValue,
	entries []*datastore.IndexEntry, context *Context) (ok bool) {
	if len(entries) == 0 {
		return !this.plan.Outer() || this.sendItem(item)
	}

	t := util.Now()
	defer func() {
		this.joinTime += util.Since(t)
	}()

	covers := this.plan.Covers()
	filterCovers := this.plan.FilterCovers()

	useQuota := context.UseRequestQuota()
	for j, entry := range entries {
		var joined value.AnnotatedValue
		var alreadyAccountedForSize uint64

		if j < len(entries)-1 {
			joined = item.Copy().(value.AnnotatedValue)
		} else {
			joined = item
			if useQuota {
				alreadyAccountedForSize = joined.Size()
			}
		}

		// FIXME covers size
		for c, v := range filterCovers {
			joined.SetCover(c.Text(), v)
		}

		for i, ek := range entry.EntryKey {
			joined.SetCover(covers[i].Text(), ek)
		}

		// one box for the key, shared by the key cover and META().id of the joined side
		pk := value.NewValue(entry.PrimaryKey)
		joined.SetCover(covers[len(covers)-1].Text(),
			pk)

		// For chained INDEX JOIN's
		jv := this.setDocumentKey(pk, value.NewAnnotatedValue(nil), 0, context)
		joined.SetField(this.plan.Term().Alias(), jv)

		if useQuota {
			err := context.TrackValueSize(joined.RecalculateSize() - alreadyAccountedForSize)
			if err != nil {
				context.Error(err)
				joined.Recycle()
				return false
			}
		}
		if !this.sendItem(joined) {
			return false
		}
	}

	return true
}

func (this *IndexJoin) beforeItems(context *Context, item value.Value) bool {
	this.mk.reset()
	return !this.plan.HasDeltaKeyspace() || this.loadJoinDelta(this.plan.Keyspace(), this.plan.Term().Alias(),
		this.plan.Term().JoinKeys(), context)
}

func (this *IndexJoin) afterItems(context *Context) {
	this.delta = nil
	if len(this.plan.Covers()) == 0 {
		this.flushBatch(context)
	}
	this.mk.report(context, this.plan.Keyspace().Name)
}

func (this *IndexJoin) flushBatch(context *Context) bool {
	defer this.releaseBatch(context)

	if len(this.joinBatch) == 0 || !this.isRunning() || this.stopped {
		return true
	}

	timer := util.Now()

	keyCount := _STRING_KEYCOUNT_POOL.Get()
	pairMap := _STRING_ANNOTATED_POOL.Get()

	defer _STRING_KEYCOUNT_POOL.Put(keyCount)
	defer _STRING_ANNOTATED_POOL.Put(pairMap)
	defer func() {
		this.joinTime += util.Since(timer)
	}()

	fetchOk := this.joinFetch(this.plan.Keyspace(), this.plan.SubPaths(), nil, keyCount, pairMap, context)

	this.validateKeys(pairMap)

	return fetchOk && this.joinEntries(keyCount, pairMap, this.plan.Outer(), nil, this.plan.Term().Alias(), &this.operatorCtx)
}

func (this *IndexJoin) MarshalJSON() ([]byte, error) {
	r := this.plan.MarshalBase(func(r map[string]any) {
		this.marshalTimes(r)
	})
	return this.marshalIndexScanReport(r, this.scanReport)
}

// send a stop
func (this *IndexJoin) SendAction(action opAction) {
	this.baseSendAction(action)
	this.Lock()
	if this.conn != nil {
		this.conn.SendStop()
	}
	this.Unlock()
}
