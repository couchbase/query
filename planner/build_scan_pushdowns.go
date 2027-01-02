//  Copyright 2017-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"sort"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/plan"
	base "github.com/couchbase/query/plannerbase"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

func (this *builder) indexPushDownProperty(entry *indexEntry, keys,
	unnestFiletrs expression.Expressions, pred, origPred expression.Expression,
	alias string, unnestAliases []string, unnest, covering, allKeyspaces, implicitAny bool) (
	pushDownProperty PushDownProperties) {

	// Check all predicates are part of spans, exact and no false positives possible
	exact := allKeyspaces && !this.hasBuilderFlag(BUILDER_HAS_EXTRA_FLTR) &&
		this.checkExactSpans(entry, pred, origPred, alias, unnestAliases, unnestFiletrs, implicitAny)
	if exact {
		pushDownProperty |= _PUSHDOWN_EXACTSPANS
	}

	// for a covering Bhive index scan, the inline filter is evaluated by the indexer, if the
	// inline filter (plus filters evaluated as exact include spans) contains all filters on
	// the keyspace, ORDER/LIMIT can be pushed down even if the spans are not exact
	inlineAll := !exact && covering && allKeyspaces && !unnest && len(unnestAliases) == 0 &&
		len(unnestFiletrs) == 0 && !implicitAny && this.aggConstraint == nil &&
		!this.hasBuilderFlag(BUILDER_HAS_EXTRA_FLTR) && this.inlineFilterPushDown(entry, alias)
	if inlineAll {
		entry.SetFlags(IE_INLINE_FILTER_ALL, true)
	} else {
		entry.UnsetFlags(IE_INLINE_FILTER_ALL)
	}

	// Covering index check for other pushdowns
	if covering && exact {
		pushDownProperty |= this.indexCoveringPushDownProperty(entry, keys, alias,
			unnestAliases, unnest, implicitAny, pushDownProperty)
	}

	vector := entry.HasFlag(IE_VECTOR_KEY_SARGABLE)
	idxKeys := entry.idxKeys
	var vecExpr expression.Expression
	rerank := false

	// Check Query Order By matches with index key order.
	exactLimitOffset := exact || inlineAll
	if this.order != nil {
		if this.group == nil || isPushDownProperty(pushDownProperty, _PUSHDOWN_FULLGROUPAGGS) {
			if (exact || inlineAll) && vector {
				idxKeys, vecExpr, _ = replaceVectorKey(idxKeys, entry, false)
				allowRerank := false
				if index6, ok := entry.index.(datastore.Index6); ok && index6.AllowRerank() {
					allowRerank = true
				}
				if !allowRerank && vecExpr != nil {
					if ann, annOk := vecExpr.(*expression.ApproxVectorDistance); annOk && ann.HasReRank(true) {
						// assume we need to rerank if value is not known
						rerank = true
					}
				}
			}
			ok, _, partSortCount := this.useIndexOrder(entry, idxKeys, nil, pushDownProperty)
			logging.Debugf("indexPushDownProperty: ok: %v, count: %v", ok, partSortCount)
			if ok {
				pushDownProperty |= _PUSHDOWN_ORDER
			} else {
				exactLimitOffset = false
				if partSortCount > 0 && partSortCount < len(this.order.Terms()) && !indexHasFlattenKeys(entry.index) {
					entry.partialSortTermCount = partSortCount
					pushDownProperty |= _PUSHDOWN_PARTIAL_ORDER
				}
			}
			// for vector index ordering, check (Limit + Offset) <= MaxHeapSize defined
			// by the index.
			// in case Limit/Offset not available, defer to execution time
			if vector && exactLimitOffset && this.limit != nil {
				maxHeapSize := -1
				factor := 1
				if index6, ok := entry.index.(datastore.Index6); ok {
					maxHeapSize = index6.MaxHeapSize()
					if rerank {
						factor = int(index6.RerankFactor())
						if factor <= 0 {
							factor = plan.RERANK_FACTOR
						}
					}
				}
				heapSize := -1
				lv, static := base.GetStaticInt(this.limit)
				if static {
					heapSize = int(lv) * factor
					if this.offset != nil {
						ov, static := base.GetStaticInt(this.offset)
						if static {
							heapSize += int(ov) * factor
						} else {
							heapSize = -1
						}
					}
					if heapSize > 0 && maxHeapSize > 0 && heapSize > maxHeapSize {
						exactLimitOffset = false
					}
				}
			}
		} else {
			exactLimitOffset = false
		}
	} else if this.group != nil && !isPushDownProperty(pushDownProperty, _PUSHDOWN_FULLGROUPAGGS) {
		exactLimitOffset = false
	}

	// Check all predicates are part of spans, exact and no false positives possible
	// (or all predicates are evaluated by the indexer as inline filter, see above)
	if exact || inlineAll {

		// LIMIT Pushdown is possible when
		//        *  Query Order By not present
		//        *  Query Order By matches with Index key order
		//        *  LIMIT is hint to indexer

		if this.limit != nil {
			if exactLimitOffset {
				pushDownProperty |= _PUSHDOWN_LIMIT
				if rerank {
					entry.SetFlags(IE_VECTOR_RERANK, true)
				}
			} else if vector && this.order != nil {
				// if determined above that ORDER can be pushed down but LIMIT cannot,
				// need to unset ORDER pushdown
				entry.SetFlags(IE_VECTOR_KEY_SKIP_ORDER, true)
				if isPushDownProperty(pushDownProperty, _PUSHDOWN_ORDER) {
					pushDownProperty &^= _PUSHDOWN_ORDER
				} else if isPushDownProperty(pushDownProperty, _PUSHDOWN_PARTIAL_ORDER) {
					pushDownProperty &^= _PUSHDOWN_PARTIAL_ORDER
					entry.partialSortTermCount = 0
				}
				_, _, partSortCount := this.useIndexOrder(entry, idxKeys, nil, pushDownProperty)
				if partSortCount > 0 {
					pushDownProperty |= _PUSHDOWN_PARTIAL_ORDER
					entry.partialSortTermCount = partSortCount
				}
			}
		}

		// OFFSET Pushdown is possible when
		//        *  Index API2
		//        *  Offset can be pushed based on spans becasue OFFSET needs to be exact NOT hint to indexer
		//        *  Query Order By not present
		//        *  Query Order By matches with Index key order
		//        *  No aggregates without GROUP BY. OFFSET is for the only result row, index skips the entries

		if this.offset != nil && exact && exactLimitOffset && !rerank &&
			(this.group == nil || len(this.group.By()) > 0) &&
			useIndex2API(entry.index, this.context.IndexApiVersion()) &&
			entry.spans.CanPushDownOffset(entry.index, overlapSpans(pred),
				!unnest && indexHasArrayIndexKey(entry.index)) {
			pushDownProperty |= _PUSHDOWN_OFFSET
		}
	}
	if this.indexAdvisor {
		this.collectPushdownProperty(entry.index, alias, pushDownProperty)
	}
	return pushDownProperty
}

func (this *builder) indexCoveringPushDownProperty(entry *indexEntry,
	indexKeys expression.Expressions, alias string, unnestAliases []string,
	unnest, implicitAny bool, pushDownProperty PushDownProperties) PushDownProperties {

	// spans needs to be exact
	if !isPushDownProperty(pushDownProperty, _PUSHDOWN_EXACTSPANS) {
		return pushDownProperty
	}

	// Check aggregate pushdowns using API3
	aggProperty, tryApi2 := this.indexAggPushDownProperty(entry, indexKeys, alias,
		unnestAliases, unnest, implicitAny, pushDownProperty)
	pushDownProperty |= aggProperty

	// Exploiting IndexScan for aggregates using API2/API1.
	//          * COUNT(), COUNT(DISTINCT op ), MIN(), MAX(),
	//          * Requires single aggregate in projection
	//          * NO Group By

	if !isPushDownProperty(pushDownProperty, _PUSHDOWN_GROUPAGGS) && !this.joinEnum() &&
		this.oldAggregates && tryApi2 && len(this.aggs) == 1 && len(this.group.By()) == 0 &&
		!indexHasArrayIndexKey(entry.index) {
		for _, ag := range this.aggs {
			switch agg := ag.(type) {

			case *algebra.Count:
				if this.canPushDownCount(entry, agg.Operands()[0], indexKeys, agg.Distinct()) {
					pushDownProperty |= _PUSHDOWN_GROUPAGGS
				}

			case *algebra.Min:
				if this.canPushDownMinMax(entry, agg.Operands()[0], indexKeys, false) {
					pushDownProperty |= _PUSHDOWN_GROUPAGGS
				}

			case *algebra.Max:
				if this.canPushDownMinMax(entry, agg.Operands()[0], indexKeys, true) {
					pushDownProperty |= _PUSHDOWN_GROUPAGGS
				}
			}
		}
	}

	// Check Projection Distinct can be pushdown
	if !isPushDownProperty(pushDownProperty, _PUSHDOWN_DISTINCT) &&
		(this.group == nil || isPushDownProperty(pushDownProperty, _PUSHDOWN_GROUPAGGS)) &&
		this.canPushDownProjectionDistinct(entry, this.projection, entry.keys) {
		pushDownProperty |= _PUSHDOWN_DISTINCT
	}

	return pushDownProperty
}

func (this *builder) indexAggPushDownProperty(entry *indexEntry, indexKeys expression.Expressions,
	alias string, unnestAliases []string, unnest, implicitAny bool,
	pushDownProperty PushDownProperties) (PushDownProperties, bool) {

	if this.group == nil || !useIndex3API(entry.index, this.context.IndexApiVersion()) ||
		!isPushDownProperty(pushDownProperty, _PUSHDOWN_EXACTSPANS) ||
		isPushDownProperty(pushDownProperty, _PUSHDOWN_GROUPAGGS) ||
		!util.IsFeatureEnabled(this.context.FeatureControls(), util.N1QL_GROUPAGG_PUSHDOWN) {
		return pushDownProperty, !implicitAny
	}

	// buildIndexGroupAggs() only supports these. ORDER, LIMIT must not be pushed when the grouping is not.
	if _, ok := entry.spans.(*TermSpans); !ok || entry.index.Type() == datastore.SEQ_SCAN {
		return pushDownProperty, false
	}

	// Group keys needs to be covered by index keys (including document key)
	for _, gexpr := range this.group.By() {
		// not a constant or a parameter
		if !dependsOnIndexKeys(gexpr, indexKeys) {
			return pushDownProperty, false
		}
		if !isImplicitCovered(gexpr, indexKeys, alias, unnestAliases, implicitAny, entry.arrayKey) {
			return pushDownProperty, false
		}
	}

	groupMatch, maxKeyPos := this.indexGroupLeadingIndexKeysMatch(entry, indexKeys)

	arrayIndexIsOK := isValidAggregateArrayIndex(entry, unnest)

nextagg:
	for _, agg := range this.aggs {
		op := agg.Operands()[0]

		constOp := (op == nil || op.Value() != nil)

		// aggregate expression needs to be covered by index keys (including document key)
		if !constOp {
			if !isImplicitCovered(op, indexKeys, alias, unnestAliases, implicitAny, entry.arrayKey) ||
				!dependsOnIndexKeys(op, indexKeys) {
				return pushDownProperty, false
			}
		}

		switch agg.(type) {
		case *algebra.Min, *algebra.Max:
			continue nextagg
		default:
			// Distinct aggregates argument can be any key in the matched leading keys + 0|1
			// 0 for partition index and 1 for non partition index
			if agg.Distinct() {
				if groupMatch {
					if constOp {
						continue nextagg
					}

					for i, key := range indexKeys {
						if i <= maxKeyPos && op.EquivalentTo(key) {
							continue nextagg
						}
					}
				}

				// Distinct key not matched leading keys + 0+1
				return pushDownProperty, false
			} else {
				// non Unnest IndexScan can only use DISTINCT array index with eqaulity preidicate
				// Unnest IndexScan can only use DISTINCT array with Distinct aggregates

				if !arrayIndexIsOK {
					return pushDownProperty, false
				}
			}
		}
	}

	pushDownProperty |= _PUSHDOWN_GROUPAGGS
	if groupMatch {
		pushDownProperty |= _PUSHDOWN_FULLGROUPAGGS
	}
	return pushDownProperty, false
}

func dependsOnIndexKeys(expr expression.Expression, indexKeys expression.Expressions) bool {
	for _, indexKey := range indexKeys {
		if expr.EquivalentTo(indexKey) || expr.DependsOn(indexKey) {
			return true
		}
	}
	return false
}

func isImplicitCovered(expr expression.Expression, indexKeys expression.Expressions, alias string,
	unnestAliases []string, implicitAny bool, arrayKey *expression.All) bool {
	if !expression.IsCovered(expr, alias, indexKeys, implicitAny) {
		return false
	}
	for _, a := range unnestAliases {
		if !expression.IsCovered(expr, a, indexKeys, implicitAny) {
			return false
		}
	}

	// Check Any clause in the expression.
	// EVERY, ANY AND EVERY will not implicitly cover
	if implicitAny {
		mapAnys, err := expression.GatherAny(expression.Expressions{expr}, arrayKey, false)
		if err != nil || len(mapAnys) > 0 {
			return false
		}
	}

	return true

}

/*
 For array Index to use for  non-MIN,non-MAX aggregates
    For non Unnest Scan
       * Equality predicate on array Index required
       * DISTINCT on the array Index key required
       * ALL is ok if it is leading key. Indexer will consider one row for META().id
 For Unnest Scan ALL index or DISTINCT index with Distinct aggregates can use it
*/

func isValidAggregateArrayIndex(entry *indexEntry, unnest bool) bool {
	if entry.arrayKey == nil || entry.arrayKeyPos < 0 {
		return true
	}
	pos := entry.arrayKeyPos
	all := entry.arrayKey
	noDistinct := entry.arrayKey.NoDistinct()
	noAll := entry.arrayKey.NoAll()
	if unnest {
		return noDistinct
	} else if all.Flatten() && all.FlattenSize() > 1 {
		eq := true
		for i := 0; i < all.FlattenSize(); i++ {
			eq, _ = entry.spans.EquivalenceRangeAt(i + pos)
			if !eq {
				return false
			}
		}
		return eq && (noAll || pos == 0)
	} else {
		eq, _ := entry.spans.EquivalenceRangeAt(pos)
		return eq && (noAll || pos == 0)
	}
	return true
}

/*
valueEquivalenceRangeAt returns true if the spans at index key position pos are an equality
range on a (non-MISSING) value.

EquivalenceRangeAt() also treats an IS MISSING span (Low: nil, High: NULL, Inclusion: NEITHER)
as an equivalence range (MB-37444). That is intentional and correct where only the planner
relies on it: e.g. useIndexOrder() skips such a key for ORDER BY, since every entry in the
range has the same (MISSING) value and index order is preserved. Do not change those callers.

The indexer, however, only recognizes an equality filter when Low == High with inclusion
BOTH (ScanRequest.hasAllEqualFilters()). Use this check whenever the decision depends on the
indexer treating the index key as an equality filter, e.g. full GROUP BY/aggregate pushdown
(MB-75052) or the MIN/MAX first-row optimization (ScanRequest.processFirstValidAggrOnly()).
*/
func valueEquivalenceRangeAt(spans SargSpans, pos int) bool {
	eq, expr := spans.EquivalenceRangeAt(pos)
	return eq && expr != nil
}

func (this *builder) indexGroupLeadingIndexKeysMatch(entry *indexEntry, indexKeys expression.Expressions) (bool, int) {

	// generate unique group keys.
	groupkeys := make(map[string]bool, len(this.group.By())+1)
	for _, gexpr := range this.group.By() {
		// ignore constants
		if gexpr.Value() != nil {
			continue
		}
		groupkeys[gexpr.String()] = true
	}

	// For Partition index the partition keys needs to be in group keys to use Distinct aggregates
	if len(groupkeys) > 0 {
		for _, pexpr := range entry.partitionKeys {
			if _, ok := groupkeys[pexpr.String()]; !ok {
				return false, 0
			}
		}
	} else if len(entry.partitionKeys) > 0 {
		// no group keys present, every partition key present in the index keys and equivalent span then
		// it resolves single partition. Let apply non-partition index rules.

		idxKeys := make(map[string]int, len(indexKeys))
		for i, iexpr := range indexKeys {
			idxKeys[iexpr.String()] = i
		}
		for _, pexpr := range entry.partitionKeys {
			i, ok := idxKeys[pexpr.String()]
			if !ok {
				return false, 0
			}
			if !valueEquivalenceRangeAt(entry.spans, i) {
				return false, 0
			}
		}
	}

	// Check group keys matching leading keys. If equality predicate that index key can be skipped in group
	// For a secondary index, indexKeys has the document key (META().id) appended after the index keys.
	// The indexer only treats group keys on actual index key positions (KeyPos >= 0) as leading;
	// the appended document key is sent with KeyPos -1 (see buildIndexGroup()), and the indexer
	// rejects full (non-partial) aggregation for it (MB-76030). Don't match beyond the index keys.
	nKeys := len(indexKeys)
	if !entry.index.IsPrimary() && nKeys > len(entry.keys) {
		nKeys = len(entry.keys)
	}
	nMatched := 0
	nGroupMatched := 0
	for nMatched < nKeys {
		if _, ok := groupkeys[indexKeys[nMatched].String()]; ok {
			// index key matched with group key, check duplicate index keys
			duplicate := false
			for k := 0; !duplicate && k <= nMatched-1; k++ {
				if indexKeys[nMatched].EquivalentTo(indexKeys[k]) {
					duplicate = true
				}
			}
			nMatched++
			if !duplicate {
				nGroupMatched++
			}
		} else if valueEquivalenceRangeAt(entry.spans, nMatched) {
			// index key is equality predicate, skip it
			// (IS MISSING span is not considered equality here, see valueEquivalenceRangeAt())
			nMatched++
		} else {
			// not matched break it
			break
		}
	}

	// Check all group keys matched with leading index keys
	return (nGroupMatched == len(groupkeys)), nMatched
}

func (this *builder) checkExactSpans(entry *indexEntry, pred, origPred expression.Expression, alias string,
	unnestAliases []string, unnestFiletrs expression.Expressions, implicitAny bool) bool {
	// spans are not exact
	if !entry.hasExactSpans() || hasUnknownsInSargableArrayKey(entry) || entry.HasFlag(IE_OR_NON_SARG_EXPR) {
		return false
	}
	if pred == nil {
		return this.where == nil
	}

	if usesNonSargFlattenKey(entry, pred, this.aliases) {
		return false
	}

	// check for non sargable key is in predicate
	exprs, _, err := indexCoverExpressions(entry, entry.idxSargKeys, true, pred, nil, alias, this.context)
	if err != nil {
		return false
	}

	if this.aggConstraint != nil {
		exprs = append(exprs, this.aggConstraint)
	}

	if len(unnestFiletrs) > 0 {
		exprs = append(exprs, unnestFiletrs...)
	}

	if !this.exactCovered(entry, pred, alias, exprs, implicitAny) {
		if origPred == nil || !this.exactCovered(entry, origPred, alias, exprs, implicitAny) {
			return false
		}
	}

	for _, a := range unnestAliases {
		if !expression.IsCovered(pred, a, exprs, implicitAny) {
			return false
		}
	}

	// for a Bhive index, include columns are part of exprs above, i.e. filters on include
	// columns that are not evaluated as include spans are evaluated by the indexer as inline
	// filter, which cannot contain certain filters (see inlineFilterExclusionsCovered())
	if index6, ok := entry.index.(datastore.Index6); ok && index6.IsBhive() &&
		!inlineFilterExclusionsCovered(entry, this.baseKeyspaces[alias]) {
		return false
	}

	// all predicates are part of spans, exact and no false positives possible
	return true
}

// whether all predicates are evaluated by the indexer for a Bhive index scan with vector
// key order (inline filter is only sent to the indexer for such scans, see IndexScan3):
//   - index key spans are exact
//   - the indexer evaluates the inline filter: older indexers ignore the inline filter
//     when include spans are present
//   - the inline filter (plus filters evaluated as exact include spans) contains all
//     filters on the keyspace
func (this *builder) inlineFilterPushDown(entry *indexEntry, alias string) bool {
	if !entry.HasFlag(IE_VECTOR_KEY_SARGABLE) || !entry.exactSpans ||
		hasUnknownsInSargableArrayKey(entry) || entry.HasFlag(IE_OR_NON_SARG_EXPR) {
		return false
	}
	index6, ok := entry.index.(datastore.Index6)
	if !ok || !index6.IsBhive() {
		return false
	}
	if !includeSpansWithoutFilter(entry.index) && len(getIncludeSpans(entry.index, entry.includeSpans)) > 0 {
		return false
	}
	return this.inlineFilterHasAllFilters(entry, alias)
}

// Whether an ANY uses a flattened array index key that the spans don't have a range for, e.g. only name of
// FLATTEN_KEYS(i.name, i.qty) for ANY v ... SATISFIES v.name = "a" AND v.qty IS MISSING END
func usesNonSargFlattenKey(entry *indexEntry, pred expression.Expression, aliases map[string]bool) bool {
	if entry.arrayKey == nil || !entry.arrayKey.Flatten() {
		return false
	}
	array, ok := entry.arrayKey.Array().(*expression.Array)
	if !ok {
		return false
	}
	flatten := entry.arrayKey.FlattenKeys()
	keys := make(expression.Expressions, 0, len(flatten.Operands()))
	for i, op := range flatten.Operands() {
		pos := entry.arrayKeyPos + i
		if pos >= len(entry.sargKeys) || pos >= len(entry.skeys) || !entry.skeys[pos] {
			keys = append(keys, op)
		}
	}
	if len(keys) == 0 {
		return false
	}

	var hasKey func(expr expression.Expression) bool
	hasKey = func(expr expression.Expression) bool {
		for _, key := range keys {
			if expr.EquivalentTo(key) {
				return true
			}
		}
		for _, child := range expr.Children() {
			if child != nil && hasKey(child) {
				return true
			}
		}
		return false
	}
	var uses func(expr expression.Expression) bool
	uses = func(expr expression.Expression) bool {
		if coll, ok := expr.(expression.CollPredicate); ok && coll.Bindings().SubsetOf(array.Bindings()) {
			switch expr.(type) {
			case *expression.Any, *expression.AnyEvery:
				satisfies, err := getSatisfies(expr, entry.arrayKey, array, aliases)
				if err != nil || hasKey(satisfies) {
					return true
				}
			}
		}
		for _, child := range expr.Children() {
			if child != nil && uses(child) {
				return true
			}
		}
		return false
	}
	return uses(pred)
}

// MB-76642: whether the predicate is covered such that no false positives are possible.
// An expression covered only by the index condition (the WHERE clause of a partial index,
// e.g. type for WHERE type = "order") has a known value in the index, but a predicate term on it
// is not part of the spans; with exact spans there is no Filter to evaluate such a term
// (e.g. type = "bill"), so the term must be implied by the index condition.
func (this *builder) exactCovered(entry *indexEntry, pred expression.Expression, alias string,
	exprs expression.Expressions, implicitAny bool) bool {

	if !expression.IsCovered(pred, alias, exprs, implicitAny) {
		return false
	}
	if entry.cond == nil {
		return true
	}

	// expressions covered by the index condition only (not index keys)
	fc := make(map[expression.Expression]value.Value, 2)
	fc = entry.cond.FilterExpressionCovers(fc)
	fc = entry.origCond.FilterExpressionCovers(fc)
	// index keys as in indexCoverExpressions(): flattened array keys are represented by
	// the array key, vector keys are not covering keys, include columns are covering
	flatten := entry.arrayKey != nil && entry.arrayKey.Flatten()
	keys := make(expression.Expressions, 0, len(entry.idxSargKeys)+len(entry.includes))
	arrayKeyAdded := false
	for _, key := range entry.idxSargKeys {
		if key.HasAttribute(datastore.IK_VECTORS) {
			continue
		} else if _, ok := key.Expr.(*expression.All); ok && flatten {
			if !arrayKeyAdded {
				keys = append(keys, entry.arrayKey)
				arrayKeyAdded = true
			}
		} else {
			keys = append(keys, key.Expr)
		}
	}
	keys = append(keys, entry.includes...)
	isCondCover := func(expr expression.Expression) bool {
		for _, key := range keys {
			if expr.EquivalentTo(key) {
				return false
			}
		}
		for c, _ := range fc {
			if expr.EquivalentTo(c) {
				return true
			}
		}
		return false
	}

	keyExprs := make(expression.Expressions, 0, len(exprs))
	for _, expr := range exprs {
		if !isCondCover(expr) {
			keyExprs = append(keyExprs, expr)
		}
	}
	if len(keyExprs) == len(exprs) || expression.IsCovered(pred, alias, keyExprs, implicitAny) {
		return true
	}

	terms := expression.Expressions{pred}
	if and, ok := pred.(*expression.And); ok {
		if fand, _ := expression.FlattenAndNoDedup(and); fand != nil {
			terms = fand.Operands()
		}
	}
	for _, term := range terms {
		if expression.IsCovered(term, alias, keyExprs, implicitAny) {
			continue
		}
		if !base.SubsetOf(entry.cond, term) &&
			(entry.origCond == nil || !base.SubsetOf(entry.origCond, term)) &&
			!trueForCondValues(term, fc) {
			return false
		}
	}
	return true
}

// whether a predicate term is a constant TRUE once the expressions of the index condition are
// replaced with their known values, e.g. size + 1 = 8 for an index WHERE size = 7
func trueForCondValues(term expression.Expression, fc map[expression.Expression]value.Value) bool {
	// ReplaceExpr() modifies the expression in place, and Copy() does not copy a subquery
	subqs, err := expression.ListSubqueries(expression.Expressions{term}, false)
	if err != nil || len(subqs) > 0 {
		return false
	}
	term = term.Copy()

	// replace larger expressions first, an expression of the index condition may be part of
	// another one, e.g. WHERE type = "o" AND type || cat = "oA"
	covers := make([]expression.Expression, 0, len(fc))
	for c, _ := range fc {
		covers = append(covers, c)
	}
	sort.Slice(covers, func(i, j int) bool {
		si, sj := covers[i].String(), covers[j].String()
		if len(si) != len(sj) {
			return len(si) > len(sj)
		}
		return si < sj
	})
	for _, c := range covers {
		term, _, err = expression.ReplaceExpr(term, c, expression.NewConstant(fc[c]))
		if err != nil {
			return false
		}
	}
	// Value() may be available with a non-constant operand, e.g. NULL for NULL + c1, although
	// the result is MISSING if c1 is MISSING; make sure the entire term is constant
	if term.StaticNoVariable() == nil {
		return false
	}
	v := term.Value()
	return v != nil && v.Truth()
}

func (this *builder) canPushDownCount(entry *indexEntry, op expression.Expression,
	keys expression.Expressions, distinct bool) bool {

	// COUNT( DISTINCT op) is supported in API2
	if distinct && !useIndex2API(entry.index, this.context.IndexApiVersion()) {
		return false
	}

	// no operand can be push down
	if op == nil {
		return !distinct
	}

	// constant non-MISSING, non-NULL operand can be pushdown
	val := op.Value()
	if val != nil {
		return val.Type() > value.NULL
	}

	// operand needs to be leading key
	if len(keys) == 0 || !op.EquivalentTo(keys[0]) {
		return false
	}

	// Scan should not include NULL or MISSING
	return entry.spans.SkipsLeadingNulls()
}

func (this *builder) canPushDownMinMax(entry *indexEntry, op expression.Expression, keys expression.Expressions,
	max bool) bool {
	// aggregate operand is constant
	if op.Value() != nil {
		return true
	}

	// MAX() pushdown is supported in API2 only
	if max && !useIndex2API(entry.index, this.context.IndexApiVersion()) {
		return false
	}

	// aggregate operand needs to be leading key
	if len(keys) == 0 || !op.EquivalentTo(keys[0]) {
		return false
	}

	// get the index collation of the leading key
	descCollation := indexKeyIsDescCollation(0, entry.idxKeys)
	if max {
		// MAX() can be pushdown when leading index key is DESC collation
		return descCollation && entry.spans.CanUseIndexOrder(false)
	} else {
		// MIN() can be pushdown when leading index key is ASC collation and NULLS are not included
		return !descCollation && entry.spans.CanUseIndexOrder(false) && entry.spans.SkipsLeadingNulls()
	}
}

func (this *builder) canPushDownProjectionDistinct(entry *indexEntry, projection *algebra.Projection,
	indexKeys expression.Expressions) bool {

	// Only supported in API2
	if projection == nil || !useIndex2API(entry.index, this.context.IndexApiVersion()) || !projection.Distinct() {
		return false
	}

	// Disable distinct pushdown for HASH partition. API3
	if useIndex3API(entry.index, this.context.IndexApiVersion()) {
		partition, err := entry.index.(datastore.Index3).PartitionKeys()
		if err != nil || (partition != nil && partition.Strategy != datastore.NO_PARTITION) {
			return false
		}
	}
	if indexHasVector(entry.index) {
		return false
	}

	hash := _STRING_BOOL_POOL.Get()
	defer _STRING_BOOL_POOL.Put(hash)

	for _, key := range indexKeys {
		hash[key.String()] = true
	}

	// all projections needs to be part of the index keys
	for _, term := range projection.Terms() {
		expr := term.Expression()
		if expr != nil && expr.Value() == nil {
			if _, ok := hash[expr.String()]; !ok {
				return false
			}
		}
	}

	return true
}

// The expression projected under the alias an ORDER BY term is, if it is one. Only a name by itself can be
// a projection alias: Alias() of a path is its last name, but ORDER BY d.a is not ORDER BY the alias a.
func projectionAliasExpr(expr expression.Expression, hashProj map[string]expression.Expression) (
	expression.Expression, bool) {

	if ident, ok := expr.(*expression.Identifier); ok {
		projexpr, projalias := hashProj[ident.Alias()]
		return projexpr, projalias
	}
	return nil, false
}

func (this *builder) entryUseIndexOrder(entry *indexEntry) (bool, plan.IndexKeyOrders, int) {
	return this.useIndexOrder(entry, entry.idxKeys, nil, entry.pushDownProperty)
}

func (this *builder) useIndexOrder(entry *indexEntry, keys datastore.IndexKeys, id expression.Expression,
	pushDownProperty PushDownProperties) (bool, plan.IndexKeyOrders, int) {

	// Force the use of sorts on indexes that we know not to be ordered
	// (for now system indexes)
	// for now - if they are of a non descript type, then they aren't sorted
	// when GSI starts implementing other types of indexes (eg bitmap)
	// we will revisit this approach

	if entry.index.Type() == datastore.SYSTEM || /*entry.index.Type() == datastore.SEQ_SCAN ||*/
		!entry.spans.CanUseIndexOrder(useIndex3API(entry.index, this.context.IndexApiVersion())) {
		return false, nil, 0
	}

	logging.Debugf("useIndexOrder: entry: %v, order: %v", entry, this.order.Terms())

	vector := entry.HasFlag(IE_VECTOR_KEY_SARGABLE)
	if vector && isPushDownProperty(pushDownProperty, _PUSHDOWN_ORDER) {
		// for vector index key, only do key replacement if we've previously determined that
		// order can be pushed down, otherwise key replacement needs to be performed by caller
		var err error
		keys, _, err = replaceVectorKey(keys, entry, false)
		if err != nil {
			logging.Debugf("useIndexOrder: replaceVectorKey returns error %v", err)
			return false, nil, 0
		}
	}

	var filters map[string]value.Value
	if entry.cond != nil {
		filters = _FILTER_COVERS_POOL.Get()
		defer _FILTER_COVERS_POOL.Put(filters)
		filters = entry.cond.FilterCovers(filters)
		filters = entry.origCond.FilterCovers(filters)
	}

	var hashProj map[string]expression.Expression

	if this.projection != nil {
		hashProj = make(map[string]expression.Expression, len(this.projection.Terms()))
		for _, term := range this.projection.Terms() {
			if term.Alias() != "" {
				hashProj[term.Alias()] = term.Expression()
			}
		}
	}

	var tspans *TermSpans
	if spans, ok := entry.spans.(*TermSpans); ok {
		tspans = spans
	}

	i := 0
	indexOrder := make(plan.IndexKeyOrders, 0, len(keys))
	partSortTermCount := 0
	vectorOrder := false
	totalLen := len(keys)
	includeLen := 0
	if vector && !entry.HasFlag(IE_VECTOR_KEY_SKIP_ORDER) && this.limit != nil && tspans != nil {
		vectorOrder = true
		includeLen = len(entry.includes)
		totalLen += includeLen
	}

	topK := vector && vectorOrder &&
		(isPushDownProperty(pushDownProperty, _PUSHDOWN_EXACTSPANS) || entry.HasFlag(IE_INLINE_FILTER_ALL))

	// if there are include columns, check and put meta().id key separately
	var idKey *datastore.IndexKey
	if includeLen > 0 && id != nil && len(keys) > 0 && keys[len(keys)-1].Expr.EquivalentTo(id) {
		idKey = keys[len(keys)-1]
		keys = keys[:len(keys)-1]
	}

	// keys can have META().id after the index keys (see buildCoveringScan()). Index entries
	// with equal index keys are in META().id order only within an index partition: the GSI
	// client merges the partitions of an index on the index keys alone, so for a partitioned
	// index META().id after the index keys is not in index order (MB-76119)
	if len(entry.partitionKeys) > 0 && totalLen > (len(entry.keys)+includeLen) {
		totalLen = len(entry.keys) + includeLen
	}

outer:
	for _, orderTerm := range this.order.Terms() {

		// if sort order or nulls order are named/positional parameters or function parameters i.e non constants
		// then we can't use index order
		if (orderTerm.DescendingExpr() != nil &&
			(orderTerm.DescendingExpr().Indexable() == false || orderTerm.DescendingExpr().Value() == nil)) ||
			(orderTerm.NullsPosExpr() != nil &&
				(orderTerm.NullsPosExpr().Indexable() == false || orderTerm.NullsPosExpr().Value() == nil)) {
			return false, indexOrder, partSortTermCount
		}

		orderExpr := orderTerm.Expression()
		if projexpr, projalias := projectionAliasExpr(orderExpr, hashProj); projalias && projexpr != nil {
			orderExpr = projexpr
		}

		// orderTerm is constant
		if orderExpr.StaticNoVariable() != nil {
			partSortTermCount++
			continue
		}

		// non-constant orderTerms are more than index keys
		if i >= totalLen {
			// match with condition EQ terms
			if equalConditionFilter(filters, orderExpr.String()) {
				partSortTermCount++
				continue outer
			}
			// index order gives us partial sorting
			return false, indexOrder, partSortTermCount
		}

		d := orderTerm.Descending(nil, nil)
		nl := orderTerm.NullsLast(nil, nil)
		naturalOrder := false
		if orderTerm.IsVectorTerm() {
			naturalOrder = !d && nl
		} else if d && nl {
			naturalOrder = true
		} else if !d && !nl {
			naturalOrder = true
		}
		for {
			if !topK && i < len(keys) && indexKeyIsDescCollation(i, keys) == d &&
				(naturalOrder || !entry.spans.CanProduceUnknowns(i)) &&
				orderExpr.EquivalentTo(keys[i].Expr) {

				// orderTerm matched with index key
				if vector {
					// check whether vector index key can have order
					if _, ok := keys[i].Expr.(*expression.ApproxVectorDistance); ok && !vectorOrder {
						return false, indexOrder, partSortTermCount
					}
					if _, ok := keys[i].Expr.(*expression.SparseVectorDistance); ok && !vectorOrder {
						return false, indexOrder, partSortTermCount
					}
				}
				indexOrder = append(indexOrder, plan.NewIndexKeyOrders(i, d))
				i++
				partSortTermCount++
				continue outer
			} else if equalConditionFilter(filters, orderExpr.String()) {
				// orderTerm matched with Condition EQ
				partSortTermCount++
				continue outer
			} else if eq, _ := entry.spans.EquivalenceRangeAt(i); eq {
				// orderTerm not yet matched, but can skip equivalence range key, don't add to indexOrder
				i++
				if i < totalLen {
					continue
				}
			} else if topK {
				// when vector key order is present, the indexer uses max heap
				// and can accommodate non-eq ranges or include columns
				// this assume LIMIT can be pushed down, if for whatever reason
				// LIMIT cannot be pushed down, this function will be called
				// a second time with vectorOrder == false
				// Note in case of topK, we don't maintain i (since index keys can be
				// used out-of-order), if i > 0, it means we have leading index keys
				// that has either equalConditionFilter or EquivalentRange (both
				// checked and incremented above)
				pos := indexKeyIncludePos(orderExpr, keys, entry.includes, idKey)
				if pos >= 0 && pos < totalLen {
					valid := true
					for j := i; j < pos; j++ {
						if j >= len(keys) {
							break
						}
						if !tspans.ValidRangeAt(j) {
							valid = false
							break
						}
					}
					if valid {
						indexOrder = append(indexOrder, plan.NewIndexKeyOrders(pos, d))
						partSortTermCount++
						continue outer
					}
				}
			}
			return false, indexOrder, partSortTermCount
		}
	}

	return true, indexOrder, 0 // complete sorting via index
}

func equalConditionFilter(filters map[string]value.Value, str string) bool {
	if filters == nil {
		return false
	}

	v, ok := filters[str]
	return ok && v != nil
}

func indexKeyIsDescCollation(keypos int, indexKeys datastore.IndexKeys) bool {
	return len(indexKeys) > 0 && keypos < len(indexKeys) && indexKeys[keypos].HasAttribute(datastore.IK_DESC)
}

func indexKeyIncludePos(expr expression.Expression, keys datastore.IndexKeys, includes expression.Expressions,
	idKey *datastore.IndexKey) int {
	for i, key := range keys {
		if expr.EquivalentTo(key.Expr) {
			return i
		}
	}
	for i, include := range includes {
		if expr.EquivalentTo(include) {
			return i + len(keys)
		}
	}
	if idKey != nil && expr.EquivalentTo(idKey.Expr) {
		return len(keys) + len(includes)
	}
	return -1
}
