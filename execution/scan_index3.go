//  Copyright 2017-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package execution

import (
	"math"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/plannerbase"
	"github.com/couchbase/query/sort"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

type IndexScan3 struct {
	base
	buildBitFilterBase
	probeBitFilterBase
	conn       *datastore.IndexConnection
	plan       *plan.IndexScan3
	keys       map[string]bool
	pool       bool
	results    []*datastore.IndexEntry
	scanReport *datastore.IndexScanReport
}

func NewIndexScan3(plan *plan.IndexScan3, context *Context) *IndexScan3 {
	rv := &IndexScan3{plan: plan}
	newBase(&rv.base, context)
	rv.phase = INDEX_SCAN
	if plan.IndexVector() != nil {
		if index6, ok := plan.Index().(datastore.Index6); ok {
			if index6.IsBhive() {
				rv.phase = INDEX_SCAN_HVI
			} else {
				rv.phase = INDEX_SCAN_CVI
			}
		}
	} else if p, ok := indexerPhase[plan.Index().Indexer().Name()]; ok {
		rv.phase = p.index
	}
	rv.scanReport = datastore.NewIndexScanReport()
	rv.output = rv
	return rv
}

func (this *IndexScan3) Accept(visitor Visitor) (any, error) {
	return visitor.VisitIndexScan3(this)
}

func (this *IndexScan3) Copy() Operator {
	rv := &IndexScan3{}
	rv.plan = this.plan
	this.base.copy(&rv.base)
	rv.scanReport = this.scanReport
	return rv
}

func (this *IndexScan3) PlanOp() plan.Operator {
	return this.plan
}

type scanDesc struct {
	scan               *IndexScan3
	context            *Context
	parent             value.Value
	indexVector        *datastore.IndexVector
	inlineFilter       string
	indexPartitionSets datastore.IndexPartitionSets
}

func scanFork(p any) {
	d := p.(scanDesc)
	d.scan.scan(d.context, d.scan.conn, d.parent, d.indexVector, d.inlineFilter, d.indexPartitionSets)
}

func (this *IndexScan3) RunOnce(context *Context, parent value.Value) {
	this.once.Do(func() {
		defer context.Recover(&this.base) // Recover from any panic
		active := this.active()
		this.switchPhase(_EXECTIME)
		this.setExecPhaseWithAgg(this.Phase(), context)
		defer this.cleanup(context)
		if !active {
			return
		}

		// use cached results if available
		cacheResult := this.plan.HasCacheResult()
		hasCache := cacheResult && this.results != nil

		var results []*datastore.IndexEntry
		if cacheResult && !hasCache {
			results = make([]*datastore.IndexEntry, 0, _MAX_RESULT_CACHE_SIZE)
		}

		if !hasCache {
			encryptionKey, err := datastore.BackfillEncryptionKey(this.plan.Index(), context)
			if err != nil {
				context.Error(errors.NewEncryptionError(errors.E_ENCRYPTION, err))
				return
			}
			this.conn = datastore.NewIndexConnection(context)
			this.conn.SetIndexScanReport(this.scanReport)
			this.conn.SetSkipNewKeys(this.plan.SkipNewKeys())
			this.conn.SetEncryptionKey(encryptionKey)
			defer this.conn.Dispose() // Dispose of the connection
			defer this.conn.WaitScanReport(context.ScanReportWait())
			defer this.conn.SendStop() // Notify index that I have stopped
		}

		filter := this.plan.Filter()
		if filter != nil {
			filter.EnableInlistHash(&this.operatorCtx)
			defer filter.ResetMemory(&this.operatorCtx)
		}

		alias := this.plan.Term().Alias()

		var buildBitFltr, probeBitFltr bool
		buildBitFilters := this.plan.GetBuildBitFilters()
		if len(buildBitFilters) > 0 {
			this.createLocalBuildFilters(buildBitFilters)
			buildBitFltr = this.hasBuildBitFilter()
			defer this.setBuildBitFilters(alias, context)
		}
		probeBitFilters := this.plan.GetProbeBitFilters()
		if len(probeBitFilters) > 0 {
			err := this.getLocalProbeFilters(probeBitFilters, context)
			if err != nil {
				context.Error(err)
				return
			}
			probeBitFltr = this.hasProbeBitFilter()
			defer this.clearProbeBitFilters(context)
		}

		if this.plan.HasDeltaKeyspace() {
			defer func() {
				this.keys, this.pool = this.deltaKeyspaceDone(this.keys, this.pool)
			}()

			// Without a fetch the changed documents need what is done below for the index entries. With a
			// fetch the filter is evaluated on the document: here only the document key is known.
			deltaOk := true
			var process func(value.AnnotatedValue) (bool, bool)
			if this.plan.Covering() && (filter != nil || buildBitFltr) {
				process = func(av value.AnnotatedValue) (bool, bool) {
					if filter != nil {
						result, err := filter.Evaluate(av, &this.operatorCtx)
						if err != nil {
							context.Error(errors.NewEvaluationError(err, "filter"))
							deltaOk = false
							return false, false
						}
						if !result.Truth() {
							return false, true
						}
					}
					if buildBitFltr && !this.buildBitFilters(av, &this.operatorCtx) {
						deltaOk = false
						return false, false
					}
					return true, true
				}
			}
			this.keys, this.pool = this.scanDeltaKeyspace(this.plan.Keyspace(), parent,
				this.Phase(), context, this.plan.Covers(), alias, process, this.scanReport)
			if !deltaOk {
				return
			}
		}

		var squareRoot bool
		vectorPos := -1
		fltrPushed := false
		if !hasCache {
			var er errors.Error
			var indexVector *datastore.IndexVector
			var inlineFilter string
			if this.plan.IndexVector() != nil {
				index6, ok := this.plan.Index().(datastore.Index6)
				if !ok {
					context.Error(errors.NewExecutionInternalError("Vector index not Index6"))
					return
				}

				planIndexVector := this.plan.IndexVector()
				indexVector = &datastore.IndexVector{
					IndexKeyPos: planIndexVector.IndexKeyPos,
				}
				er = getIndexVector(planIndexVector, indexVector, parent,
					index6.VectorDimension(), &this.operatorCtx)
				if er != nil {
					context.Error(er)
					return
				}
				squareRoot = planIndexVector.SquareRoot
				vectorPos = planIndexVector.IndexKeyPos
				if filter != nil && index6.IsBhive() {
					if len(context.namedArgs) > 0 || len(context.positionalArgs) > 0 {
						fltrExpr, err := plannerbase.ReplaceParameters(filter,
							context.namedArgs, context.positionalArgs)
						if err != nil {
							context.Error(errors.NewEvaluationWithCauseError(err, "replace query parameters"))
							return
						}
						inlineFilter = fltrExpr.String()
					} else {
						inlineFilter = filter.String()
					}
					fltrPushed = len(this.plan.IncludeSpans()) == 0
				}
			}
			var indexPartitionSets datastore.IndexPartitionSets
			planIndexPartitionSets := this.plan.IndexPartitionSets()
			if len(planIndexPartitionSets) > 0 {
				indexPartitionSets, er = getIndexPartitionSets(planIndexPartitionSets,
					parent, &this.operatorCtx)
				if er != nil {
					context.Error(er)
					return
				}
			}
			util.Fork(scanFork, scanDesc{this, context, parent, indexVector, inlineFilter, indexPartitionSets})
		}

		ok := true
		var docs uint64 = 0

		var countDocs = func() {
			if docs > 0 {
				context.AddPhaseCountWithAgg(this.Phase(), docs)
			}
		}
		defer countDocs()

		// at runtime treat Covers() and IndexKeys() the same way
		covers := this.plan.AllCovers()
		lcovers := len(covers)
		fullCover := this.plan.Covering()

		var entryKeys []int
		proj := this.plan.Projection()
		if proj != nil {
			entryKeys = proj.EntryKeys
		}

		// for right hand side of nested-loop join we don't want to include values
		// from the left hand side of the join in the returned scope value, however
		// we do want to include the "original" parent value, i.e. correlation value,
		// function arguments, WITH clause, etc.
		scope_value := parent
		if this.plan.IsUnderNL() {
			if val, ok := scope_value.(value.AnnotatedValue); ok {
				scope_value = val.GetParent()
			} else {
				scope_value = nil
			}
		}

		cacheIndex := 0
		for ok {
			var entry *datastore.IndexEntry
			var cont bool
			if hasCache {
				if cacheIndex < len(this.results) {
					entry = this.results[cacheIndex].Copy()
					cacheIndex++
				}
				cont = true
			} else {
				entry, cont = this.getItemEntry(this.conn)
			}
			if cont {
				if entry != nil {
					this.addInDocs(1)
					if _, sok := this.keys[entry.PrimaryKey]; !sok {
						// one box for the key, shared by META().id and the key cover
						pk := value.NewValue(entry.PrimaryKey)
						av := this.newEmptyDocumentWithKey(pk, scope_value, context)
						if lcovers > 0 {

							for c, v := range this.plan.AllFilterCovers() {
								av.SetCover(c.Text(), v)
							}

							// Matches planner.builder.buildCoveringScan()
							for i, ek := range entry.EntryKey {
								if proj == nil || i < len(entryKeys) {
									// keyPos is the index key position; i is the position
									// in covers, which for non-covering scans follows the
									// order of entryKeys
									keyPos := i
									if i < len(entryKeys) {
										keyPos = entryKeys[i]
										if fullCover {
											i = keyPos
										}
									}

									if i < lcovers {
										if squareRoot && keyPos == vectorPos {
											var dv value.Value
											if ek.Type() == value.NUMBER {
												ef := value.AsNumberValue(ek).Float64()
												if ef >= 0.0 {
													dv = value.NewValue(math.Sqrt(ef))
												} else {
													dv = value.NULL_VALUE
												}
											} else {
												dv = value.NULL_VALUE
											}
											av.SetCover(covers[i].Text(), dv)
										} else {
											av.SetCover(covers[i].Text(), ek)
										}
									}
								}
							}

							// Matches planner.builder.buildCoveringScan()
							if proj == nil || proj.PrimaryKey {
								av.SetCover(covers[len(covers)-1].Text(),
									pk)
							}

							av.SetField(alias, av)

							// for vector index 'filter' is pushed to the indexer
							// as 'inlineFilter' if there is no include spans (see above)
							if filter != nil && !fltrPushed {
								result, err := filter.Evaluate(av, &this.operatorCtx)
								if err != nil {
									context.Error(errors.NewEvaluationError(err, "filter"))
									return
								}
								if !result.Truth() {
									av.Recycle()
									continue
								}
							}
							if buildBitFltr && !this.buildBitFilters(av, &this.operatorCtx) {
								return
							}
							if probeBitFltr {
								ok1, pass := this.probeBitFilters(av, &this.operatorCtx)
								if !ok1 {
									return
								} else if !pass {
									av.Recycle()
									continue
								}
							}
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

						if cacheResult && !hasCache {
							if len(results) >= _MAX_RESULT_CACHE_SIZE {
								if this.plan.IsUnderNL() {
									context.Error(errors.NewNLInnerPrimaryDocsExceeded(alias, _MAX_RESULT_CACHE_SIZE))
								} else {
									context.Error(errors.NewSubqueryNumDocsExceeded(alias, _MAX_RESULT_CACHE_SIZE))
								}
								return
							}
							results = append(results, entry.Copy())
						}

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
		if cacheResult && !hasCache {
			this.results, results = results, nil
		}
	})
}

func (this *IndexScan3) scan(context *Context, conn *datastore.IndexConnection, parent value.Value,
	indexVector *datastore.IndexVector, inlineFilter string, indexPartitionSets datastore.IndexPartitionSets) {

	defer context.Recover(nil) // Recover from any panic

	qplan := this.plan
	index3 := qplan.Index()

	// for nested-loop join we need to pass in values from left-hand-side (outer) of the join
	// for span evaluation

	groupAggs := qplan.GroupAggs()
	dspans, empty, err := evalSpan3(qplan.Spans(), parent, qplan.HasDynamicInSpan(), &this.operatorCtx)

	// empty span with Index aggregation is present and no group by requies produce default row.
	// Therefore, do IndexScan

	if err != nil || (empty && (groupAggs == nil || len(groupAggs.Group) > 0)) {
		if err != nil {
			context.Error(errors.NewEvaluationError(err, "span"))
		}
		conn.Sender().Close()
		return
	}

	var inclSpans datastore.Spans2
	if len(qplan.IncludeSpans()) > 0 {
		// there is no dynamic in capability in include spans, thus evalSpan2 is sufficient
		inclSpans, empty, err = evalSpan2(qplan.IncludeSpans(), parent, &this.operatorCtx)
		if err != nil || (empty && (groupAggs == nil || len(groupAggs.Group) > 0)) {
			if err != nil {
				context.Error(errors.NewEvaluationError(err, "include span"))
			}
			conn.Sender().Close()
			return
		}
	}
	if context.reqLoggingEnabled {
		context.Debugf("'%s':'%s' has %v Spans", qplan.Term().Alias(), index3.Name(), len(dspans))
	}

	offset := evalScanOffset(qplan.Offset(), parent, qplan.Covering(), &this.operatorCtx)
	limit := evalScanLimit(qplan.Limit(), parent, math.MaxInt64, qplan.Covering(), &this.operatorCtx)

	if index6, ok := index3.(datastore.Index6); ok && indexVector != nil {
		maxHeap := int64(0)
		if qplan.Limit() != nil && limit >= 0 && limit < math.MaxInt64 {
			maxHeap += limit
		}
		if qplan.Offset() != nil && offset >= 0 {
			maxHeap += offset
		}
		if maxHeap > int64(index6.MaxHeapSize()) {
			context.Error(errors.NewMaxHeapSizeExceeded(int(maxHeap), index6.MaxHeapSize(), index6.Name()))
			conn.Sender().Close()
			return
		}
	}
	scanVector := context.ScanVectorSource().ScanVector(qplan.Term().Namespace(), qplan.Term().Path().Bucket())

	indexProjection, indexOrder, indexGroupAggs := planToScanMapping(index3, qplan.Projection(),
		qplan.OrderTerms(), qplan.GroupAggs(), qplan.Covers())

	if index6, ok := index3.(datastore.Index6); ok && indexVector != nil {
		index6.Scan6(context.RequestId(), dspans, inclSpans, qplan.Reverse(), qplan.Distinct(),
			indexProjection, offset, limit, indexGroupAggs, indexOrder,
			qplan.IndexKeyNames(), inlineFilter, indexVector, indexPartitionSets,
			context.ScanConsistency(), scanVector, conn)
	} else {
		index3.Scan3(context.RequestId(), dspans, qplan.Reverse(), qplan.Distinct(),
			indexProjection, offset, limit, indexGroupAggs, indexOrder,
			context.ScanConsistency(), scanVector, conn)
	}
}

func evalSpan3(pspans plan.Spans2, parent value.Value, hasDynamicInSpan bool, context *opContext) (
	datastore.Spans2, bool, error) {
	spans := pspans
	if hasDynamicInSpan {
		numspans := len(pspans)
		minPos := 0
		maxPos := 0
		for _, ps := range pspans {
			for i, rg := range ps.Ranges {
				if !rg.IsDynamicIn() {
					continue
				}

				av, empty, err := evalOne(rg.GetDynamicInExpr(), context, parent)
				if err != nil {
					return nil, false, err
				}
				if !empty && av.Type() == value.ARRAY {
					arr := av.ActualForIndex().([]any)
					set := value.NewSet(len(arr), true, false)
					set.AddAll(arr)
					arr = set.Actuals()
					sort.Sort(value.NewSorter(value.NewValue(arr)))
					newlength := numspans + (maxPos-minPos+1)*(len(arr)-1)
					if newlength <= util.FullSpanFanout(false) {
						ospans := spans
						spans = make(plan.Spans2, 0, newlength)
						add := 0
						for j, sp := range ospans {
							if j >= minPos && j <= maxPos {
								for _, v := range arr {
									spn := sp.Copy()
									nrg := spn.Ranges[i]
									nrg.Low = expression.NewConstant(v)
									nrg.High = nrg.Low
									nrg.Inclusion = datastore.BOTH
									spans = append(spans, spn)
								}
								add = add + len(arr) - 1
							} else {
								spans = append(spans, sp)
							}
						}
						numspans = len(spans)
						maxPos = maxPos + add
					}
				}
			}
			minPos = maxPos + 1
			maxPos = minPos
		}
	}

	return evalSpan2(spans, parent, context)
}

func planToScanMapping(index datastore.Index, proj *plan.IndexProjection, indexOrderTerms plan.IndexKeyOrders,
	groupAggs *plan.IndexGroupAggregates, covers expression.Covers) (indexProjection *datastore.IndexProjection,
	indexOrder datastore.IndexKeyOrders, indexGroupAggs *datastore.IndexGroupAggregates) {

	if proj != nil {
		indexProjection = &datastore.IndexProjection{EntryKeys: proj.EntryKeys, PrimaryKey: proj.PrimaryKey}
	}

	if len(indexOrderTerms) > 0 {
		indexOrder = make(datastore.IndexKeyOrders, 0, len(indexOrderTerms))
		for _, o := range indexOrderTerms {
			indexOrder = append(indexOrder, &datastore.IndexKeyOrder{KeyPos: o.KeyPos, Desc: o.Desc})
		}
	}

	if groupAggs != nil {
		var group datastore.IndexGroupKeys
		var aggs datastore.IndexAggregates

		if len(groupAggs.Group) > 0 {
			group = make(datastore.IndexGroupKeys, 0, len(groupAggs.Group))
			for _, g := range groupAggs.Group {
				group = append(group, &datastore.IndexGroupKey{EntryKeyId: g.EntryKeyId,
					KeyPos: g.KeyPos, Expr: g.Expr})
			}
		}

		if len(groupAggs.Aggregates) > 0 {
			aggs = make(datastore.IndexAggregates, 0, len(groupAggs.Aggregates))
			for _, a := range groupAggs.Aggregates {
				aggs = append(aggs, &datastore.IndexAggregate{Operation: a.Operation,
					EntryKeyId: a.EntryKeyId, KeyPos: a.KeyPos, Expr: a.Expr,
					Distinct: a.Distinct})
			}
		}

		indexGroupAggs = &datastore.IndexGroupAggregates{Name: groupAggs.Name, Group: group,
			Aggregates: aggs, DependsOnIndexKeys: groupAggs.DependsOnIndexKeys,
			IndexKeyNames: getIndexKeyNames(index, covers), OneForPrimaryKey: groupAggs.DistinctDocid,
			AllowPartialAggr: groupAggs.Partial}
	}

	return
}

func (this *IndexScan3) MarshalJSON() ([]byte, error) {
	r := this.plan.MarshalBase(func(r map[string]any) {
		this.marshalTimes(r)
	})
	return this.marshalIndexScanReport(r, this.scanReport)
}

// send a stop/pause
func (this *IndexScan3) SendAction(action opAction) {
	this.connSendAction(this.conn, action)
}

func (this *IndexScan3) Done() {
	this.baseDone()
	this.keys, this.pool = this.deltaKeyspaceDone(this.keys, this.pool)
	if this.plan.HasCacheResult() && this.results != nil {
		this.results = nil
	}
}

func getIndexKeyNames(index datastore.Index, covers expression.Covers) []string {
	pos := 0
	names := make([]string, 0, len(covers))
	for _, key := range index.RangeKey() {
		if all, ok := key.(*expression.All); ok && all.Flatten() {
			for _, _ = range all.FlattenKeys().Operands() {
				names = append(names, covers[pos].Text())
				pos++
			}
		} else {
			names = append(names, covers[pos].Text())
			pos++
		}
	}
	names = append(names, covers[pos].Text()) // include META().id
	return names
}
