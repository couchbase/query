//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package execution

import (
	"sort"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

type joinBase struct {
	base
	joinBatch    []value.AnnotatedJoinPair
	joinKeyCount int
	mk           missingKeys
	delta        *joinDelta
}

func newJoinBase(joinBase *joinBase, context *Context) {
	newBase(&joinBase.base, context)
}

func (this *joinBase) copy(joinBase *joinBase) {
	this.base.copy(&joinBase.base)
}

func (this *joinBase) allocateBatch(context *Context, size int) {
	if size <= PipelineBatchSize() {
		this.joinBatch = getJoinBatchPool().Get()
	} else {
		this.joinBatch = make(value.AnnotatedJoinPairs, 0, size)
	}
}

func (this *joinBase) releaseBatch(context *Context) {
	getJoinBatchPool().Put(this.joinBatch)
	this.joinBatch = nil
	this.joinKeyCount = 0
}

func (this *joinBase) resetBatch(context *Context) {
	if this.joinBatch != nil {
		for i := range this.joinBatch {
			this.joinBatch[i] = value.AnnotatedJoinPair{}
		}
		this.joinBatch = this.joinBatch[:0]
	}
	this.joinKeyCount = 0
}

func (this *joinBase) joinEnbatch(item value.AnnotatedJoinPair, b batcher, context *Context) bool {
	if (len(item.Keys)+this.joinKeyCount > cap(this.joinBatch)) || len(this.joinBatch) >= cap(this.joinBatch) {
		if !b.flushBatch(context) {
			return false
		}
	}

	if this.joinBatch == nil {
		this.allocateBatch(context, cap(this.joinBatch))
	}

	this.joinBatch = append(this.joinBatch, item)
	this.joinKeyCount += len(item.Keys)
	return true
}

func (this *joinBase) joinFetch(keyspace datastore.Keyspace, subPaths []string, projection []string, keyCount map[string]int,
	pairMap map[string]value.AnnotatedValue, context *Context) bool {

	fetchKeys := _STRING_POOL.Get()
	defer _STRING_POOL.Put(fetchKeys)

	for _, item := range this.joinBatch {
		for _, key := range item.Keys {
			v, ok := keyCount[key]
			if !ok {
				fetchKeys = append(fetchKeys, key)
				v = 0
			}
			keyCount[key] = v + 1
		}
	}

	this.switchPhase(_SERVTIME)
	errs := keyspace.Fetch(fetchKeys, pairMap, context, subPaths, projection, !context.IsFeatureEnabled(util.N1QL_FULL_GET))
	this.switchPhase(_EXECTIME)

	fetchOk := true
	for _, err := range errs {
		context.Error(err)
		if err.IsFatal() {
			fetchOk = false
		}
	}

	if context.UseRequestQuota() {
		var size uint64

		for _, val := range pairMap {
			size += val.Size()
		}
		err := context.TrackValueSize(size)
		if err != nil {
			context.Error(err)
			fetchOk = false
		}
	}

	return fetchOk
}

func (this *joinBase) joinEntries(keyCount map[string]int, pairMap map[string]value.AnnotatedValue,
	outer bool, onFilter expression.Expression, alias string, context *opContext) bool {

	useQuota := context.UseRequestQuota()
	for _, item := range this.joinBatch {
		foundKeys := 0
		if len(pairMap) > 0 {
			for _, key := range item.Keys {
				_, ok := pairMap[key]
				if ok {
					foundKeys++
				}
			}
		}

		matched := false
		if foundKeys != 0 {
			for _, key := range item.Keys {
				var alreadyAccountedForSize uint64

				pv, ok := pairMap[key]
				if !ok {
					continue
				}

				var joined value.AnnotatedValue
				if foundKeys > 1 || (outer && onFilter != nil) {
					joined = value.NewAnnotatedValue(item.Value.Copy())
				} else {
					joined = item.Value
					if useQuota {
						alreadyAccountedForSize += joined.Size()
					}
				}
				foundKeys--

				var av value.AnnotatedValue
				if keyCount[key] > 1 {
					av = value.NewAnnotatedValue(pv.Copy())
				} else {
					av = pv
					if useQuota {
						alreadyAccountedForSize += av.Size()
					}
				}
				keyCount[key]--

				joined.SetField(alias, av)

				if onFilter != nil {
					result, err := onFilter.Evaluate(joined, context)
					if err != nil {
						context.Error(errors.NewEvaluationError(err, "lookup join filter"))
						return false
					}
					if !result.Truth() {
						continue
					}
				}

				if useQuota {
					err := context.TrackValueSize(joined.RecalculateSize() - alreadyAccountedForSize)
					if err != nil {
						context.Error(err)
						return false
					}
				}

				matched = true
				if !this.sendItem(joined) {
					return false
				}
			}
		}
		if !matched {
			if outer {
				if !this.sendItem(item.Value) {
					return false
				}
			} else if useQuota {
				context.ReleaseValueSize(item.Value.Size())
			}
		}
	}

	return true
}

func (this *joinBase) nestEntries(keyCount map[string]int, pairMap map[string]value.AnnotatedValue,
	outer bool, onFilter expression.Expression, alias string, context *opContext) bool {

	useQuota := context.UseRequestQuota()
	for _, item := range this.joinBatch {
		var alreadyAccountedForSize uint64

		av := item.Value
		nvs := make([]interface{}, 0, len(item.Keys))
		if len(pairMap) > 0 {
			for _, key := range item.Keys {
				pv, ok := pairMap[key]
				if !ok {
					continue
				}

				var jv value.AnnotatedValue
				if keyCount[key] > 1 {
					jv = value.NewAnnotatedValue(pv.Copy())
				} else {
					jv = pv
					if useQuota {
						alreadyAccountedForSize += jv.Size()
					}
				}
				keyCount[key]--

				if onFilter != nil {
					// the filter refers to the document by its alias, and to the outer keyspaces
					joined := value.NewAnnotatedValue(av.Copy())
					joined.SetField(alias, jv)
					result, err := onFilter.Evaluate(joined, context)
					if err != nil {
						context.Error(errors.NewEvaluationError(err, "lookup nest filter"))
						return false
					}
					if !result.Truth() {
						continue
					}
				}
				nvs = append(nvs, jv)
			}
		}

		if len(nvs) != 0 {
			if useQuota {
				alreadyAccountedForSize += av.Size()
				av.SetField(alias, nvs)
				err := context.TrackValueSize(av.RecalculateSize() - alreadyAccountedForSize)
				if err != nil {
					context.Error(err)
					av.Recycle()
					return false
				}
			} else {
				av.SetField(alias, nvs)
			}
			if !this.sendItem(av) {
				return false
			}
		} else if outer {
			if len(item.Keys) != 0 {
				// non missing keys
				if useQuota {
					alreadyAccountedForSize = av.Size()
					av.SetField(alias, value.EMPTY_ARRAY_VALUE)
					err := context.TrackValueSize(av.RecalculateSize() - alreadyAccountedForSize)
					if err != nil {
						context.Error(err)
						av.Recycle()
						return false
					}
				} else {
					av.SetField(alias, value.EMPTY_ARRAY_VALUE)
				}
			}
			if !this.sendItem(av) {
				return false
			}
		} else if useQuota {
			context.ReleaseValueSize(item.Value.Size())
		}
	}

	return true
}

// What the transaction has changed in the inner keyspace of an index join or nest
type joinDelta struct {
	changed map[string]bool     // keys changed or deleted: the index entries of these are out of date
	keys    map[string][]string // keys of the changed documents by their value of the join expression
}

// The index doesn't have the changes of the transaction: get the changed documents and evaluate the join expression on them
func (this *joinBase) loadJoinDelta(keyspace datastore.Keyspace, alias string, joinKeys expression.Expression,
	context *Context) bool {

	this.delta = nil

	conn := datastore.NewIndexConnection(context)
	defer conn.Dispose()
	defer conn.SendStop()

	go context.datastore.TransactionDeltaKeyScan(keyspace.QualifiedName(), conn)

	delta := &joinDelta{changed: make(map[string]bool), keys: make(map[string][]string)}
	var keys []string
	for {
		entry, ok := this.getItemEntry(conn)
		if !ok {
			return false
		}
		if entry == nil {
			break
		}
		delta.changed[entry.PrimaryKey] = true
		if entry.MetaData == nil { // not deleted
			keys = append(keys, entry.PrimaryKey)
		}
	}
	sort.Strings(keys)

	batchSize := PipelineBatchSize()
	for len(keys) > 0 {
		if !this.isRunning() {
			return false
		}
		n := len(keys)
		if n > batchSize {
			n = batchSize
		}
		docs := make(map[string]value.AnnotatedValue, n)
		this.switchPhase(_SERVTIME)
		errs := keyspace.Fetch(keys[:n], docs, context, nil, nil, false)
		this.switchPhase(_EXECTIME)
		for _, err := range errs {
			context.Error(err)
			if err.IsFatal() {
				return false
			}
		}
		for _, key := range keys[:n] {
			doc, ok := docs[key]
			if !ok {
				continue
			}
			item := value.NewAnnotatedValue(map[string]interface{}{alias: doc})
			val, err := joinKeys.Evaluate(item, &this.operatorCtx)
			if err != nil {
				context.Error(errors.NewEvaluationError(err, "index join key"))
				return false
			}
			if val.Type() == value.STRING {
				id := val.ToString()
				delta.keys[id] = append(delta.keys[id], key)
			}
		}
		keys = keys[n:]
	}

	this.delta = delta
	return true
}

// Keys of the documents that join with the id
func (this *joinBase) joinDocKeys(id string, entries []*datastore.IndexEntry) []string {
	var deltaKeys []string
	if this.delta != nil {
		deltaKeys = this.delta.keys[id]
	}
	if len(entries)+len(deltaKeys) == 0 {
		return nil
	}
	keys := make([]string, 0, len(entries)+len(deltaKeys))
	for _, entry := range entries {
		if this.delta == nil || !this.delta.changed[entry.PrimaryKey] {
			keys = append(keys, entry.PrimaryKey)
		}
	}
	return append(keys, deltaKeys...)
}

func (this *joinBase) reopen(context *Context) bool {
	rv := this.baseReopen(context)
	if this.batch != nil {
		this.releaseBatch(context)
	}
	return rv
}

func (this *joinBase) validateKeys(pairMap map[string]value.AnnotatedValue) {
	if !this.mk.validate {
		return
	}
	for _, item := range this.joinBatch {
		for _, key := range item.Keys {
			if _, ok := pairMap[key]; !ok {
				this.mk.add(key)
			}
		}
	}
}

var _STRING_KEYCOUNT_POOL = util.NewStringIntPool(_MAP_POOL_CAP)
