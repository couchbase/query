//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"fmt"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/plan"
	base "github.com/couchbase/query/plannerbase"
	"github.com/couchbase/query/value"
)

func (this *builder) buildIndexJoin(keyspace datastore.Keyspace,
	node *algebra.IndexJoin) (op *plan.IndexJoin, err error) {

	index, covers, filterCovers, err := this.buildJoinScan(keyspace, node.Right(), "join")

	if err != nil {
		return nil, err
	}

	subPaths, err := this.GetSubPaths(node.Right(), node.Right().Alias())
	if err != nil {
		return nil, err
	}

	cost, cardinality, size, frCost := OPT_COST_NOT_AVAIL, OPT_CARD_NOT_AVAIL, OPT_SIZE_NOT_AVAIL, OPT_COST_NOT_AVAIL
	if this.useCBO && this.keyspaceUseCBO(node.Alias()) {
		rightKeyspace := base.GetKeyspaceName(this.baseKeyspaces, node.Alias())
		cost, cardinality, size, frCost = getIndexJoinCost(this.lastOp, node.Outer(), node.Right(),
			rightKeyspace, covers != nil, index,
			this.context.RequestId(), this.advisorValidate(), this.context)
	}
	scan := plan.NewIndexJoin(keyspace, node, index, subPaths, covers, filterCovers, cost, cardinality, size, frCost,
		this.joinDeltaKeyspace(node.Right()))
	if covers != nil {
		this.coveringScans = append(this.coveringScans, scan)
	}

	this.extractIndexJoin(index, keyspace, node.Right(), covers != nil, cost, cardinality)

	return scan, nil
}

func (this *builder) buildIndexNest(keyspace datastore.Keyspace,
	node *algebra.IndexNest) (op *plan.IndexNest, err error) {

	index, _, _, err := this.buildJoinScan(keyspace, node.Right(), "nest")
	if err != nil {
		return nil, err
	}

	subPaths, err := this.GetSubPaths(node.Right(), node.Right().Alias())
	if err != nil {
		return nil, err
	}

	cost := OPT_COST_NOT_AVAIL
	cardinality := OPT_CARD_NOT_AVAIL
	size := OPT_SIZE_NOT_AVAIL
	frCost := OPT_COST_NOT_AVAIL
	if this.useCBO && this.keyspaceUseCBO(node.Alias()) {
		rightKeyspace := base.GetKeyspaceName(this.baseKeyspaces, node.Alias())
		cost, cardinality, size, frCost = getIndexNestCost(this.lastOp, node.Outer(), node.Right(),
			rightKeyspace, index, this.context.RequestId(), this.advisorValidate(), this.context)
	}

	this.extractIndexJoin(index, keyspace, node.Right(), false, cost, cardinality)

	return plan.NewIndexNest(keyspace, node, index, subPaths, cost, cardinality, size, frCost,
		this.joinDeltaKeyspace(node.Right())), nil
}

// Has the transaction changed the keyspace? The index doesn't have the changes
func (this *builder) joinDeltaKeyspace(node *algebra.KeyspaceTerm) bool {
	name := base.GetKeyspaceName(this.baseKeyspaces, node.Alias())
	this.collectIndexKeyspaceNames(name)
	return this.context.HasDeltaKeyspace(name)
}

func (this *builder) buildJoinScan(keyspace datastore.Keyspace, node *algebra.KeyspaceTerm, op string) (
	datastore.Index, expression.Covers, map[*expression.Cover]value.Value, error) {

	formalizer := expression.NewSelfFormalizer(node.Alias(), nil)
	allindexes, err, duration := allIndexes(keyspace, nil, nil, false, this.context)
	if nil != allindexes {
		defer _INDEX_POOL.Put(allindexes)
	}
	this.recordSubTime("index.metadata", duration)
	if err != nil && !this.indexAdvisor {
		return nil, nil, nil, err
	}

	onkey := node.JoinKeys()
	indexes := _INDEX_POOL.Get()
	defer _INDEX_POOL.Put(indexes)
	for _, index := range allindexes {
		if indexHasArrayIndexKey(index) {
			continue
		}
		keys := index.RangeKey()
		if len(keys) == 0 {
			continue
		}

		formalizer.SetIndexScope()
		key, err := formalizer.Map(keys[0].Copy())
		formalizer.ClearIndexScope()
		if err != nil {
			return nil, nil, nil, err
		}

		dnf := base.NewDNF(key, true, true)
		key, err = dnf.Map(key)
		if err != nil {
			return nil, nil, nil, err
		}

		if onkey.EquivalentTo(key) {
			indexes = append(indexes, index)
		}
	}

	if len(indexes) == 0 && !this.indexAdvisor {
		return nil, nil, nil, errors.NewNoIndexJoinError(node.Alias(), op)
	}

	var pred expression.Expression
	pred = expression.NewIsNotNull(node.JoinKeys().Copy())
	dnf := base.NewDNF(pred, true, true)
	pred, err = dnf.Map(pred)
	if err != nil {
		return nil, nil, nil, err
	}

	subset := pred
	baseKeyspace, ok := this.baseKeyspaces[node.Alias()]
	if ok {
		err = CombineFilters(baseKeyspace, false)
		if err != nil {
			return nil, nil, nil, err
		}

		if baseKeyspace.DnfPred() != nil {
			subset = expression.NewAnd(subset, baseKeyspace.DnfPred().Copy())
			dnf = base.NewDNF(subset, true, true)
			subset, err = dnf.Map(subset)
			if err != nil {
				return nil, nil, nil, err
			}
		}
	} else {
		return nil, nil, nil, errors.NewPlanInternalError(fmt.Sprintf("buildJoinScan: keyspace %s not found", node.Alias()))
	}

	this.collectPredicates(nil, keyspace, node, subset, false, false)
	if err != nil || len(indexes) == 0 {
		return nil, nil, nil, errors.NewNoIndexJoinError(node.Alias(), op)
	}

	primaryKey := expression.Expressions{
		expression.NewField(
			expression.NewMeta(expression.NewConstant(node.Alias())),
			expression.NewFieldName("id", false)),
	}

	subset, err = this.context.ReplaceParameters(subset, false)
	if err != nil {
		return nil, nil, nil, err
	}

	sargables, _, _, err := this.sargableIndexes(indexes, pred, subset, nil, primaryKey, formalizer, nil, false, baseKeyspace)
	if err != nil {
		return nil, nil, nil, err
	}

	minimals := this.minimalIndexes(sargables, false, pred, node)
	if len(minimals) == 0 {
		return nil, nil, nil, errors.NewNoIndexJoinError(node.Alias(), op)
	}

	return this.buildCoveringJoinScan(minimals, node, op, pred)
}

func (this *builder) buildCoveringJoinScan(secondaries map[datastore.Index]*indexEntry,
	node *algebra.KeyspaceTerm, op string, pred expression.Expression) (
	datastore.Index, expression.Covers, map[*expression.Cover]value.Value, error) {

	// the documents changed by the transaction are fetched, so the join can't be covered
	if this.cover != nil && op == "join" && !this.joinDeltaKeyspace(node) {
		alias := node.Alias()
		id := expression.NewField(
			expression.NewMeta(expression.NewIdentifier(alias)),
			expression.NewFieldName("id", false))

		exprs := this.getExprsToCover()

	outer:
		for index, entry := range secondaries {
			keys := entry.idxKeys
			if !index.IsPrimary() {
				keys = append(keys, &datastore.IndexKey{id, datastore.IK_NONE})
			}

			// Include covering expression from index WHERE clause
			coveringExprs, filterCovers, err := indexCoverExpressions(entry, keys, true,
				nil, nil, alias, this.context)
			if err != nil {
				return nil, nil, nil, err
			}

			for _, expr := range exprs {
				if !expression.IsCovered(expr, alias, coveringExprs, false) {
					continue outer
				}
			}

			covers := make(expression.Covers, 0, len(keys))
			for _, key := range keys {
				covers = append(covers, expression.NewCover(key.Expr))
			}

			return index, covers, filterCovers, nil
		}
	}

	secondaries = this.minimalIndexes(secondaries, true, pred, node)

	if this.useCBO && this.keyspaceUseCBO(node.Alias()) {
		var bestIndex datastore.Index
		for index, _ := range secondaries {
			if bestIndex == nil || (secondaries[index].cost < secondaries[bestIndex].cost) {
				bestIndex = index
			}
		}
		if bestIndex != nil {
			return bestIndex, nil, nil, nil
		}
	} else {
		for index, _ := range secondaries {
			return index, nil, nil, nil
		}
	}

	return nil, nil, nil, errors.NewNoIndexJoinError(node.Alias(), op)
}
