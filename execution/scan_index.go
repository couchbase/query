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

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/value"
)

type IndexScan struct {
	base
	conn       *datastore.IndexConnection
	scanReport *datastore.IndexScanReport
	plan       *plan.IndexScan
	children   []Operator
	keys       map[string]bool
	pool       bool
}

func NewIndexScan(plan *plan.IndexScan, context *Context) *IndexScan {
	rv := &IndexScan{plan: plan}
	newBase(&rv.base, context)
	rv.phase = INDEX_SCAN
	if p, ok := indexerPhase[plan.Index().Indexer().Name()]; ok {
		rv.phase = p.index
	}
	rv.base.setInline()
	rv.output = rv
	rv.scanReport = datastore.NewIndexScanReport()
	return rv
}

func (this *IndexScan) Accept(visitor Visitor) (any, error) {
	return visitor.VisitIndexScan(this)
}

func (this *IndexScan) Copy() Operator {
	rv := &IndexScan{
		plan: this.plan,
	}
	this.base.copy(&rv.base)
	rv.scanReport = this.scanReport
	return rv
}

func (this *IndexScan) PlanOp() plan.Operator {
	return this.plan
}

func (this *IndexScan) Children() []Operator {
	return this.children
}

func (this *IndexScan) RunOnce(context *Context, parent value.Value) {
	this.once.Do(func() {
		defer context.Recover(&this.base) // Recover from any panic
		active := this.active()
		this.switchPhase(_EXECTIME)
		spans := this.plan.Spans()
		n := len(spans)
		this.SetKeepAlive(n, context)
		this.setExecPhaseWithAgg(this.Phase(), context)
		defer func() { this.switchPhase(_NOTIME) }() // accrue current phase's time

		if !active || !context.assert(n != 0, "Index scan has no spans") {
			this.notify()
			this.fail(context)
			return
		}

		if this.plan.HasDeltaKeyspace() {
			defer func() {
				this.keys, this.pool = this.deltaKeyspaceDone(this.keys, this.pool)
			}()
			this.keys, this.pool = this.scanDeltaKeyspace(this.plan.Keyspace(), parent, this.Phase(), context,
				this.plan.Covers(), this.plan.Term().Alias(), nil, this.scanReport)
		}

		this.children = _INDEX_SCAN_POOL.Get()

		for i, span := range spans {
			scan := newSpanScan(this, span, context)
			scan.SetOutput(this.output)
			scan.SetBit(this.bit)
			this.children = append(this.children, scan)
			this.fork(this.children[i], context, parent)
		}
		this.stashOutput()
	})
}

func (this *IndexScan) MarshalJSON() ([]byte, error) {
	r := this.plan.MarshalBase(func(r map[string]any) {
		this.marshalTimes(r)
	})
	r["~children"] = this.children
	return json.Marshal(r)
}

func (this *IndexScan) accrueTimes(o Operator) {
	if baseAccrueTimes(this, o) {
		return
	}
	copy, _ := o.(*IndexScan)
	childrenAccrueTimes(this.children, copy.children)
}

func (this *IndexScan) SendAction(action opAction) {
	this.baseSendAction(action)
	for _, child := range this.children {
		if child != nil {
			child.SendAction(action)
		}
	}
}

func (this *IndexScan) reopen(context *Context) bool {
	rv := this.baseReopen(context)
	if rv {
		for _, child := range this.children {
			if !child.reopen(context) {
				return false
			}
		}
	}
	return rv
}

func (this *IndexScan) Done() {
	this.baseDone()
	for c, _ := range this.children {
		// we happen to know that there's nothing to be done for the chilren spans
		this.children[c] = nil
	}
	_INDEX_SCAN_POOL.Put(this.children)
	this.children = nil
	this.keys, this.pool = this.deltaKeyspaceDone(this.keys, this.pool)
}

type spanScan struct {
	base
	plan      *plan.IndexScan
	span      *plan.Span
	indexScan *IndexScan
}

func newSpanScan(parent *IndexScan, span *plan.Span, context *Context) *spanScan {
	rv := &spanScan{
		plan:      parent.plan,
		span:      span,
		indexScan: parent,
	}

	newRedirectBase(&rv.base, context)
	rv.newStopChannel()
	rv.parent = parent
	rv.output = parent.output
	return rv
}

func (this *spanScan) Accept(visitor Visitor) (any, error) {
	// we can expect to be visited by post-execution analysis
	if _, ok := visitor.(*execAnalyser); !ok {
		panic(fmt.Sprintf("Internal operator spanScan visited by %T.", visitor))
	}
	return nil, nil
}

func (this *spanScan) Copy() Operator {
	rv := &spanScan{
		plan:      this.plan,
		span:      this.span,
		indexScan: this.indexScan,
	}
	this.base.copy(&rv.base)
	return rv
}

func (this *spanScan) PlanOp() plan.Operator {
	return this.plan
}

func (this *spanScan) RunOnce(context *Context, parent value.Value) {
	this.once.Do(func() {
		defer context.Recover(&this.base) // Recover from any panic
		active := this.active()
		defer this.close(context)
		this.switchPhase(_EXECTIME)
		this.addExecPhaseWithAgg(this.Phase(), context) // we have already added the scan operator in the primary scan
		defer func() { this.switchPhase(_NOTIME) }()    // accrue current phase's time
		defer this.notify()                             // Notify that I have stopped
		if !active {
			return
		}

		encryptionKey, err := datastore.BackfillEncryptionKey(this.plan.Index(), context)
		if err != nil {
			context.Error(errors.NewEncryptionError(errors.E_ENCRYPTION, err))
			return
		}

		this.conn = datastore.NewIndexConnection(context)
		this.conn.SetIndexScanReport(this.indexScan.scanReport)
		this.conn.SetEncryptionKey(encryptionKey)
		defer this.conn.Dispose() // Dispose of the connection
		defer this.conn.WaitScanReport(context.ScanReportWait())
		defer this.conn.SendStop() // Notify index that I have stopped

		go this.scan(context, this.conn, parent)

		ok := true
		var docs uint64 = 0

		var countDocs = func() {
			if docs > 0 {
				context.AddPhaseCountWithAgg(this.Phase(), docs)
			}
		}
		defer countDocs()

		// for right hand side of nested-loop join we don't want to include parent values
		// in the returned scope_value
		scope_value := parent
		if this.plan.IsUnderNL() {
			scope_value = nil
		}

		for ok {
			entry, cont := this.getItemEntry(this.conn)
			if cont {
				if entry != nil {
					if _, sok := this.indexScan.keys[entry.PrimaryKey]; !sok {
						this.addInDocs(1)

						// one box for the key, shared by META().id and the key cover
						pk := value.NewValue(entry.PrimaryKey)
						av := this.newEmptyDocumentWithKey(pk, scope_value, context)
						covers := this.plan.Covers()
						if len(covers) > 0 {
							for c, v := range this.plan.FilterCovers() {
								av.SetCover(c.Text(), v)
							}

							// Matches planner.builder.buildCoveringScan()
							for i, ek := range entry.EntryKey {
								av.SetCover(covers[i].Text(), ek)
							}

							// Matches planner.builder.buildCoveringScan()
							av.SetCover(covers[len(covers)-1].Text(),
								pk)

							av.SetField(this.plan.Term().Alias(), av)
						}
						if context.UseRequestQuota() {
							err := context.TrackValueSize(av.Size())
							if err != nil {
								context.Error(err)
								av.Recycle()
								ok = false
								break
							}
						}

						av.SetBit(this.bit)
						ok = this.sendItem(av)
						docs++
						if docs > _PHASE_UPDATE_COUNT {
							context.AddPhaseCountWithAgg(this.Phase(), docs)
							docs = 0
						}
					}
				} else {
					ok = false
				}
			} else {
				return
			}
		}
	})
}

func (this *spanScan) scan(context *Context, conn *datastore.IndexConnection, parent value.Value) {
	defer context.Recover(nil) // Recover from any panic

	// for nested-loop join we need to pass in values from left-hand-side (outer) of the join
	// for span evaluation
	dspan, empty, err := evalSpan(this.span, parent, &this.operatorCtx)
	if err != nil || empty {
		if err != nil {
			context.Error(errors.NewEvaluationError(err, "span"))
		}
		conn.Sender().Close()
		return
	}

	limit := evalScanLimit(this.plan.Limit(), parent, math.MaxInt64, this.plan.Covering(), &this.operatorCtx)

	keyspaceTerm := this.plan.Term()
	scanVector := context.ScanVectorSource().ScanVector(keyspaceTerm.Namespace(), keyspaceTerm.Path().Bucket())
	this.plan.Index().Scan(context.RequestId(), dspan, this.plan.Distinct(), limit,
		context.ScanConsistency(), scanVector, conn)
}

func evalSpan(ps *plan.Span, parent value.Value, context *opContext) (*datastore.Span, bool, error) {
	var err error
	var empty bool

	ds := &datastore.Span{}

	ds.Seek, empty, err = eval(ps.Seek, context, nil)
	if err != nil || empty {
		return nil, empty, err
	}

	ds.Range.Low, empty, err = eval(ps.Range.Low, context, parent)
	if err != nil || empty {
		return nil, empty, err
	}

	ds.Range.High, empty, err = eval(ps.Range.High, context, parent)
	if err != nil || empty {
		return nil, empty, err
	}

	ds.Range.Inclusion = ps.Range.Inclusion
	return ds, empty, nil
}

func (this *spanScan) MarshalJSON() ([]byte, error) {
	r := this.plan.MarshalBase(func(r map[string]any) {
		this.marshalTimes(r)
	})
	return this.marshalIndexScanReport(r, this.indexScan.scanReport)
}

// send a stop/pause
func (this *spanScan) SendAction(action opAction) {
	this.connSendAction(this.conn, action)
}
