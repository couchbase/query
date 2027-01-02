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
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/extparams"
	"github.com/couchbase/query/plan"
	base "github.com/couchbase/query/plannerbase"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

// datastore/couchbase finds up to _MAX_FIND_KEYS (16) fields with json.FindKeys: more go through the slower scan
const _MAX_EARLY_PROJECTION = 15
const _MAX_XATTRS = 15

func (this *builder) visitFrom(node *algebra.Subselect, group *algebra.Group,
	projection *algebra.Projection, indexPushDowns *indexPushDowns) error {
	prevInitialProjection := this.initialProjection
	defer func() {
		this.initialProjection = prevInitialProjection
	}()

	count, err := this.fastCount(node)
	if err != nil {
		return err
	}

	if count {
		this.maxParallelism = 1
		this.resetPushDowns()
	} else if node.From() != nil {
		prevFrom := this.from
		this.from = node.From()
		defer func() { this.from = prevFrom }()

		// gather keyspace references
		this.baseKeyspaces = make(map[string]*base.BaseKeyspace, _MAP_KEYSPACE_CAP)
		primaryTerm := this.from.PrimaryTerm()
		keyspaceFinder := newKeyspaceFinder(this.baseKeyspaces, primaryTerm.Alias(), this.arrayId, this.useCBO)
		_, err := node.From().Accept(keyspaceFinder)
		this.recordSubTime("keyspace.metadata", keyspaceFinder.metadataDuration)
		if err != nil {
			return err
		}
		this.pushableOnclause = keyspaceFinder.pushableOnclause
		this.arrayId = keyspaceFinder.arrayId
		this.collectKeyspaceNames()
		this.collectAliases(node)

		node.SetOptimHints(deriveOptimHints(this.baseKeyspaces, node.OptimHints()))
		if node.OptimHints() != nil {
			this.processOptimHints(node.OptimHints())
		}

		primKeyspace, _ := this.baseKeyspaces[primaryTerm.Alias()]
		primKeyspace.SetPrimaryTerm()

		if len(keyspaceFinder.unnestDepends) > 1 {
			// MB-38105 gather all unnest aliases for the primary keyspace
			for a, _ := range keyspaceFinder.unnestDepends {
				if a == primaryTerm.Alias() {
					continue
				}
				keyspace, _ := this.baseKeyspaces[a]
				primKeyspace.AddUnnestAlias(keyspace.Name(), keyspace.Keyspace(),
					len(keyspaceFinder.unnestDepends)-1)
			}

		}

		// Process where clause and pushable on clause
		if this.where != nil {
			err = this.processWhere(this.where)
			if err != nil {
				return err
			}
		}

		if this.pushableOnclause != nil {
			if this.falseWhereClause() {
				this.pushableOnclause = nil
			} else {
				extraExpr, err := this.processPredicate(this.pushableOnclause, true)
				if err != nil {
					return err
				}
				if extraExpr != nil {
					constant := extraExpr.Value()
					if constant != nil {
						if constant.Truth() {
							this.pushableOnclause = nil
						} else {
							// pushable on clause behaves like where clause
							this.unsetTrueWhereClause()
							this.setFalseWhereClause()

						}
					} else {
						this.setBuilderFlag(BUILDER_HAS_EXTRA_FLTR)
					}
				}
			}
		}

		// ANSI OUTER JOIN to INNER JOIN transformation
		if !this.falseWhereClause() {
			unnests := _UNNEST_POOL.Get()
			defer _UNNEST_POOL.Put(unnests)
			unnests = collectInnerUnnests(node.From(), unnests)

			aoj2aij := newAnsijoinOuterToInner(this.baseKeyspaces, this.keyspaceNames, unnests)
			_, err = node.From().Accept(aoj2aij)
			if err != nil {
				return err
			}

			if aoj2aij.pushableOnclause != nil {
				// process on clauses from transformed inner joins
				if this.pushableOnclause != nil {
					this.pushableOnclause = expression.NewAnd(this.pushableOnclause, aoj2aij.pushableOnclause)
				} else {
					this.pushableOnclause = aoj2aij.pushableOnclause
				}

				extraExpr, err := this.processPredicate(aoj2aij.pushableOnclause, true)
				if err != nil {
					return err
				}
				if extraExpr != nil {
					constant := extraExpr.Value()
					if constant == nil {
						this.setBuilderFlag(BUILDER_HAS_EXTRA_FLTR)
					} else if !constant.Truth() {
						// MB-76825: as for the pushable ON-clause above, a constant
						// FALSE ON-clause of a transformed inner join behaves like
						// a FALSE WHERE clause
						this.unsetTrueWhereClause()
						this.setFalseWhereClause()
					}
				}
			}

			if this.useCBO && this.keyspaceUseCBO(primKeyspace.Name()) && len(unnests) > 0 {
				keyspaceNames := make(map[string]string, 1)
				keyspaceNames[primKeyspace.Name()] = primKeyspace.Keyspace()
				for alias, _ := range primKeyspace.GetUnnests() {
					unnestKeyspace, _ := this.baseKeyspaces[alias]
					var unnestExpr expression.Expression
					for _, un := range unnests {
						if un.Alias() == alias {
							unnestExpr = un.Expression()
							for _, fl := range unnestKeyspace.Filters() {
								if !fl.IsSelecDone() {
									sel := getUnnestPredSelec(fl.FltrExpr(), alias, unnestExpr, keyspaceNames,
										this.advisorValidate(), this.context)
									fl.SetSelec(sel)
									fl.SetSelecDone()
								}
							}
						}
					}
					optCheckUnnestRangeExprs(primKeyspace, unnestKeyspace, unnestExpr,
						this.advisorValidate(), this.context)
				}
			}
		}

		if len(this.vectors) > 0 {
			// attach vector search function predicates to individual keyspaces
			for _, v := range this.vectors {
				_, err = this.processPredicate(v, false)
				if err != nil {
					return err
				}
			}
		}

		this.extractKeyspacePredicates(this.where, nil)
		this.initialProjection = projection

		var ops, subOps []plan.Operator
		var coveringOps []plan.CoveringOperator
		var filter expression.Expression
		var hasOrder bool
		var builderCopy *builder

		orderedHint := hasOrderedHint(node.OptimHints())
		if this.useCBO && !this.indexAdvisor && this.context.Optimizer() != nil &&
			!orderedHint && len(this.baseKeyspaces) > 1 &&
			util.IsFeatureEnabled(this.context.FeatureControls(), util.N1QL_JOIN_ENUMERATION) {
			var limit, offset expression.Expression
			var order *algebra.Order
			var distinct algebra.ResultTerms
			if group == nil {
				if indexPushDowns != nil {
					// use limit/offset/order from saved info since they
					// could have been reset in the builder itself
					limit = indexPushDowns.limit
					offset = indexPushDowns.offset
					order = indexPushDowns.order
				}
				if projection != nil && (projection.Distinct() || this.setOpDistinct) {
					distinct = projection.Terms()
				}
			}

			builderCopy = this.Copy()
			optimizer := this.context.Optimizer()
			ops, subOps, coveringOps, filter, hasOrder, err = optimizer.OptimizeQueryBlock(builderCopy, node.From(), limit,
				offset, order, distinct, this.advisorValidate())
			if err != nil {
				return err
			}
			this.inheritSubTimes(builderCopy)
		}

		if len(ops) > 0 || len(subOps) > 0 {
			this.addChildren(ops...)
			this.addSubChildren(subOps...)
			this.coveringScans = append(this.coveringScans, coveringOps...)
			this.filter = filter
			// MB-76825: join enumeration builds the ON-clause of an inner join from the
			// filters of the keyspaces, which do not include terms that do not reference
			// any keyspace (e.g. parameters, CURRENT_USERS(), references to an outer query),
			// nor terms with subqueries or volatile expressions (not evaluated as part of
			// a scan either); for inner joins such terms are evaluated after all joins instead
			constants, err := this.innerOnclauseConstants(node.From(), nil)
			if err != nil {
				return err
			}
			if len(constants) > 0 {
				if this.filter != nil {
					constants = append(expression.Expressions{this.filter}, constants...)
				}
				if len(constants) == 1 {
					this.filter = constants[0]
				} else {
					this.filter = expression.NewAnd(constants...)
				}
			}
			if hasOrder {
				this.setBuilderFlag(BUILDER_PLAN_HAS_ORDER)
				this.maxParallelism = 1 // keep the order
				this.resetProjection()
				this.resetIndexGroupAggs()
				this.resetOffsetLimit()
			} else {
				this.resetPushDowns()
			}
			if this.NoExecute() && len(builderCopy.subqCoveringInfo) > 0 {
				this.inheritSubqCoveringInfo(builderCopy)
			}
		} else {
			// Use FROM clause in index selection
			_, err = node.From().Accept(this)
			if err != nil {
				return err
			}
			// join filter hints are checked/marked after all join/nest/unnest are done
			err = this.MarkJoinFilterHints(this.children, this.subChildren)
			if err != nil {
				return err
			}
			this.CheckBitFilters(this.children, this.subChildren)
		}
		node.AddSubqueryTermHints(this.gatherSubqueryTermHints())
	} else {
		// No FROM clause
		this.resetPushDowns()
		if this.falseWhereClause() {
			// getWhere() has removed the constant FALSE WHERE clause,
			// produce no rows instead of the single row of a DummyScan
			this.addChildren(_EMPTY_PLAN)
		} else {
			cost := OPT_COST_NOT_AVAIL
			cardinality := OPT_CARD_NOT_AVAIL
			size := OPT_SIZE_NOT_AVAIL
			frCost := OPT_COST_NOT_AVAIL
			if this.useCBO {
				cost, cardinality, size, frCost = getDummyScanCost()
			}
			this.addChildren(plan.NewDummyScan(cost, cardinality, size, frCost))
		}
		this.maxParallelism = 1
	}

	return nil
}

func isValidXattrs(names []string) bool {
	return len(names) <= _MAX_XATTRS
}

func (this *builder) collectAliases(node *algebra.Subselect) {
	if this.aliases == nil {
		this.aliases = make(map[string]bool, len(this.baseKeyspaces)+len(node.Let()))
	} else {
		// make a copy since we are changing the map
		aliases := this.aliases
		this.aliases = make(map[string]bool, len(aliases)+len(this.baseKeyspaces)+len(node.Let()))
		maps.Copy(this.aliases, aliases)
	}
	for a, _ := range this.baseKeyspaces {
		this.aliases[a] = true
	}
	for _, b := range node.Let() {
		this.aliases[b.Variable()] = true
	}
}

func (this *builder) GetSubPaths(ksTerm *algebra.KeyspaceTerm, keyspace string) (names []string, err error) {
	if this.node != nil {
		_, names = expression.XattrsNames(this.node.Expressions(), keyspace)
		if ok := isValidXattrs(names); !ok {
			return nil, errors.NewPlanInternalError(fmt.Sprintf("Can only retrieve up to %v"+
				" xattrpaths per request", _MAX_XATTRS))
		}
		if len(names) == 0 {
			var exprs expression.Expressions
			switch node := this.node.(type) {
			case *algebra.Update:
				exprs = node.NonMutatedExpressions()
			case *algebra.Merge:
				exprs = node.NonMutatedExpressions()
			default:
				exprs = this.node.Expressions()
			}
			_, names = expression.MetaExpiration(exprs, keyspace)
		} else {
			isSystemXattr := false
			for _, v := range names {
				if v[0] == '_' {
					isSystemXattr = true
					break
				}
			}

			// MB-51136 system xattrs access require system xattrs read privilege
			if isSystemXattr {
				ksTerm.SetExtraPrivilege(auth.PRIV_XATTRS)
			}
		}
	}
	return names, nil
}

func addExternalPrivilages(node *algebra.KeyspaceTerm, keyspace datastore.Keyspace, stmt string) {
	if externalKeyspace, ok := keyspace.(interface {
		ExternalEntry() *extparams.ExternalCollectionEntry
	}); ok {
		ec := externalKeyspace.ExternalEntry()
		node.AddExternalPrivilege(ec.CredentialId, auth.PRIV_CLUSTER_CREDENTIALSTORE_CONSUME, auth.PRIV_PROPS_NONE)
		if ec.CatalogInfo != nil {
			if ec.CatalogInfo.CredentialId != "" {
				node.AddExternalPrivilege(ec.CatalogInfo.CredentialId,
					auth.PRIV_CLUSTER_CREDENTIALSTORE_CONSUME, auth.PRIV_PROPS_NONE)
			}
			switch stmt {
			case "SELECT":
				node.AddExternalPrivilege(ec.CatalogInfo.Name, auth.PRIV_CATALOG_SELECT, auth.PRIV_PROPS_NONE)
			case "UPDATE":
				node.AddExternalPrivilege(ec.CatalogInfo.Name, auth.PRIV_CATALOG_UPDATE, auth.PRIV_PROPS_NONE)
			case "INSERT":
				node.AddExternalPrivilege(ec.CatalogInfo.Name, auth.PRIV_CATALOG_INSERT, auth.PRIV_PROPS_NONE)
			case "DELETE":
				node.AddExternalPrivilege(ec.CatalogInfo.Name, auth.PRIV_CATALOG_DELETE, auth.PRIV_PROPS_NONE)
			}
		}
	}
}

func (this *builder) VisitKeyspaceTerm(node *algebra.KeyspaceTerm) (any, error) {
	node.SetDefaultNamespace(this.namespace)
	keyspace, err := this.getTermKeyspace(node)
	if err != nil {
		return nil, err
	}

	baseKeyspace, ok := this.baseKeyspaces[node.Alias()]
	if !ok {
		return nil, errors.NewPlanInternalError(fmt.Sprintf("VisitKeyspaceTerm: baseKeyspace for %s not found", node.Alias()))
	}

	// Check if this is an external collection
	isExternalCollection := keyspace != nil && keyspace.IsExternalCollection()
	if isExternalCollection {
		if node.Keys() != nil {
			return nil, errors.NewExternalCollectionError("USE KEYS is not supported on external collections")
		}
		// Validate snapshot expressions are static (compile-time constants)
		if node.SnapshotIdExpr() != nil && node.SnapshotIdExpr().Static() == nil {
			return nil, errors.NewExternalCollectionError("SNAPSHOT expression must be a static value")
		}
		if node.SnapshotTimestampExpr() != nil && node.SnapshotTimestampExpr().Static() == nil {
			return nil, errors.NewExternalCollectionError("TIMESTAMP expression must be a static value")
		}
		addExternalPrivilages(node, keyspace, "SELECT")
	} else if node.HasSnapshotOption() {
		// Snapshot options are only valid for external collections
		return nil, errors.NewExternalCollectionError("Snapshot options are only supported on external collections")
	}

	var inCorrSubq bool
	if this.subquery && this.correlated {
		// External collections are not supported in correlated subqueries
		if isExternalCollection {
			return nil, errors.NewExternalCollectionError("External collections are not supported in correlated subqueries")
		}
		node.SetInCorrSubq()
		baseKeyspace.SetInCorrSubq()
		inCorrSubq = true
	}

	var scan plan.Operator
	var extFilter expression.Expression
	// External collections don't support index scans, use ExternalScan
	if isExternalCollection {
		// Get the filter for external collection
		// "join" is passed as "false" to ensure only filters for the external collection are included
		// "inline" is passed in as true to avoid sending UDF to external collection
		filter, _, filterErr := this.getFilter(node.Alias(), false, false, true, nil)
		if filterErr != nil {
			return nil, filterErr
		}
		extFilter = filter
		// Use FieldNames (not GetPathsForAlias) to collect top-level field names
		// referenced by the alias across ALL expressions — including JOIN ON clauses.
		// GetPathsForAlias has a shared-state bug in compound expressions (e.g.
		// EQ(t.address.city, r.city)) where the last-seen alias overwrites the
		// accumulated path, causing nested join fields to be silently dropped.
		// FieldNames matches the base identifier independently at each Field node
		// and always returns the correct top-level field (address, not address.city),
		// which is what we project — the engine navigates into nested fields in memory.
		//
		// CheckEarlyProjection guards against projecting only a subset of fields when
		// the whole document is required: an unprefixed star (SELECT *), a prefixed
		// star (SELECT d.*), or projecting the entire keyspace (SELECT d). In those
		// cases the projection expr is expression.SELF (or the bare keyspace alias),
		// which the field-name collection below would otherwise miss — leaving only
		// the fields referenced by WHERE/JOIN clauses and dropping everything else.
		//
		// A nil initialProjection means we cannot prove the query needs only a subset,
		// so we must NOT prune: leave names empty and read all columns.
		var names []string
		if this.initialProjection != nil && this.initialProjection.CheckEarlyProjection(node.Alias()) {
			ident := expression.NewIdentifier(node.Alias())
			nameMap := make(map[string]bool)
			pathRoots := make(map[string]*pathNode)
			allFields := false
			for _, expr := range this.node.Expressions() {
				if expr.EquivalentTo(ident) {
					allFields = true
					break
				}
				expr.FieldNames(ident, nameMap)
				collectFieldSubPaths(expr, node.Alias(), pathRoots)
			}
			if !allFields && len(nameMap) > 0 {
				names = make([]string, 0, len(nameMap))
				for n := range nameMap {
					// pathRoots survives per-name only when collectFieldSubPaths could
					// resolve every reference to n into a clean Field-chain path (see
					// fieldPathSegments) -- e.g. "attrs.geo.lat" -- so flattening it here
					// is safe: it lets a shredded Iceberg VARIANT column's column-pruning
					// (resolveColumnIndices/collectSubtree in
					// primitives/external/iceberg_scanner.go) read only the requested
					// sub-columns, to whatever depth was actually narrowed. Any bare,
					// ambiguous, or unresolvable reference collapses that node (or the
					// whole name, if pathRoots has no entry at all) back to the field name
					// alone, matching prior behavior exactly.
					if node := pathRoots[n]; node != nil {
						names = append(names, flattenPathNode(n, node)...)
					} else {
						names = append(names, n)
					}
				}
			}
		}
		externalScan := plan.NewExternalScan(keyspace, node, nil, filter,
			node.SnapshotIdExpr(), node.SnapshotTimestampExpr(), this.hasBuilderFlag(BUILDER_NL_INNER),
			OPT_COST_NOT_AVAIL, OPT_CARD_NOT_AVAIL, OPT_SIZE_NOT_AVAIL, OPT_COST_NOT_AVAIL)
		if len(names) > 0 {
			externalScan.SetEarlyProjection(names)
		}
		scan = externalScan
		this.maxParallelism = 1
		this.resetPushDowns()
	} else {
		scan, err = this.selectScan(keyspace, node, false)
	}

	uncovered := len(this.coveringScans) == 0 && this.countScan == nil
	this.appendQueryInfo(scan, keyspace, node, uncovered)

	if err != nil {
		this.processadviseJF(node.Alias())
		return nil, err
	}

	if scan == nil {
		// if a primary join is being performed, or if hash join is being considered,
		// or during join enumeration
		// just return nil, and let the caller consider alternatives:
		//   primary join --> use lookup join instead of nested-loop join
		//   hash join --> use nested-loop join instead of hash join
		//   join enumeration --> if no scan path, wait till join
		if node.IsPrimaryJoin() || this.hasBuilderFlag(BUILDER_UNDER_HASH) || this.joinEnum() {
			return nil, nil
		} else {
			return nil, errors.NewPlanInternalError("VisitKeyspaceTerm: no plan generated")
		}
	}
	this.addChildren(scan)

	useCBO := this.useCBO && this.keyspaceUseCBO(node.Alias()) && !isExternalCollection

	if useCBO {
		err = this.markPlanFlags(scan, node)
		if err != nil {
			return nil, err
		}
	}

	if isExternalCollection {
		// For external collections, ExternalScan handles fetching, subPaths, projection, and filter
		// So skip Fetch operator creation
		if extFilter != nil {
			this.addSubChildren(plan.NewFilter(extFilter, node.Alias(), float64(0), float64(0), int64(0), float64(0)))
		}
	} else if len(this.coveringScans) == 0 && this.countScan == nil {
		err := this.checkEarlyProjection(this.initialProjection)
		if err != nil {
			return nil, err
		}
		names, err := this.GetSubPaths(node, node.Alias())
		if err != nil {
			return nil, err
		}

		cost := scan.Cost()
		cardinality := scan.Cardinality()
		size := scan.Size()
		frCost := scan.FrCost()
		if useCBO && (cost <= 0.0 || cardinality <= 0.0 || size <= 0 || frCost <= 0.0) {
			useCBO = false
		}

		if iscan3, ok := scan.(*plan.IndexScan3); ok {
			if iscan3.HasEarlyOrder() {
				op, err := this.buildEarlyOrder(iscan3, useCBO)
				if err != nil {
					return nil, err
				}
				if useCBO {
					cost, cardinality, size, frCost = op.Cost(), op.Cardinality(), op.Size(), op.FrCost()
					if cost <= 0.0 || cardinality <= 0.0 || size <= 0 || frCost <= 0.0 {
						useCBO = false
					}
				}
			} else if this.partialSortTermCount == 0 {
				if iscan3.HasEarlyOffset() {
					op, err := this.buildEarlyOffset(iscan3, useCBO)
					if err != nil {
						return nil, err
					}
					if useCBO {
						cost, cardinality, size, frCost = op.Cost(), op.Cardinality(), op.Size(), op.FrCost()
						if cost <= 0.0 || cardinality <= 0.0 || size <= 0 || frCost <= 0.0 {
							useCBO = false
						}
					}
				}
				if iscan3.HasEarlyLimit() {
					op, err := this.buildEarlyLimit(iscan3, useCBO, iscan3.HasEarlyOffset())
					if err != nil {
						return nil, err
					}
					if useCBO {
						cost, cardinality, size, frCost = op.Cost(), op.Cardinality(), op.Size(), op.FrCost()
						if cost <= 0.0 || cardinality <= 0.0 || size <= 0 || frCost <= 0.0 {
							useCBO = false
						}
					}
				}
			}
		}

		if useCBO {
			fetchCost, fsize, ffrCost := OPT_COST_NOT_AVAIL, OPT_SIZE_NOT_AVAIL, OPT_COST_NOT_AVAIL
			if keyspace != nil {
				fetchCost, fsize, ffrCost = getFetchCost(keyspace.QualifiedName(), cardinality)
			}
			if fetchCost > 0.0 && fsize > 0 && ffrCost > 0.0 {
				cost += fetchCost
				frCost += ffrCost
				size = fsize
			} else {
				cost = OPT_COST_NOT_AVAIL
				cardinality = OPT_CARD_NOT_AVAIL
				size = OPT_SIZE_NOT_AVAIL
				frCost = OPT_COST_NOT_AVAIL
			}
		}
		fetch := plan.NewFetch(keyspace, node, names, cost, cardinality, size, frCost, this.hasBuilderFlag(BUILDER_NL_INNER))
		if inCorrSubq || this.hasBuilderFlag(BUILDER_JOIN_ON_PRIMARY) {
			// if underlying scan uses Primary Index
			// cache results
			if _, ok := scan.(*plan.PrimaryScan3); ok {
				this.maxParallelism = 1
				fetch.SetCacheResult()
			}
		}
		this.addChildren(fetch)
		if baseKeyspace.HasEarlyProjection() {
			fetch.SetEarlyProjection(baseKeyspace.EarlyProjection())
		}

		if len(this.baseKeyspaces) > 1 {

			filter, _, err := this.getFilter(node.Alias(), false, true, false, nil)
			if err != nil {
				return nil, err
			}

			if filter != nil {
				if useCBO && (cost > 0.0) && (cardinality > 0.0) && (size > 0) && (frCost > 0.0) {
					cost, cardinality, size, frCost = getFilterCost(this.lastOp,
						filter, this.baseKeyspaces, this.keyspaceNames,
						node.Alias(), this.advisorValidate(), this.context)
				}

				// Add filter as a separate Filter operator since Fetch is already
				// heavily loaded. This way the filter evaluation can happen on a
				// separate go thread and can be potentially parallelized
				this.addSubChildren(plan.NewFilter(filter, node.Alias(), cost, cardinality, size, frCost))
			}
		}
	} else if this.countScan == nil && len(this.coveringScans) > 0 &&
		(inCorrSubq || this.hasBuilderFlag(BUILDER_JOIN_ON_PRIMARY)) {

		// if we have a covering index scan on primary index
		// cache results of indexscan3
		if op, ok := scan.(*plan.IndexScan3); ok && op.Index().IsPrimary() {
			if isSpecialSpan(op.Spans(), (plan.RANGE_VALUED_SPAN | plan.RANGE_FULL_SPAN | plan.RANGE_WHOLE_SPAN)) {
				this.maxParallelism = 1
				op.SetCacheResult()
			}
		}
	}

	if !this.joinEnum() && !node.IsAnsiJoinOp() {
		err = this.processKeyspaceDone(node.Alias())
		if err != nil {
			return nil, err
		}
		if useCBO && this.lastOp != nil {
			baseKeyspace.SetCardinality(this.lastOp.Cardinality())
			baseKeyspace.SetSize(this.lastOp.Size())
		}
	}

	return nil, nil
}

func (this *builder) VisitSubqueryTerm(node *algebra.SubqueryTerm) (any, error) {
	alias := node.Alias()
	var err error

	baseKeyspace, ok := this.baseKeyspaces[alias]
	if !ok {
		return nil, errors.NewPlanInternalError(fmt.Sprintf("VisitSubqueryTerm: baseKeyspace for %s not found", alias))
	}

	if !node.IsAnsiJoinOp() && this.falseWhereClause() {
		this.children = make([]plan.Operator, 0, 16)    // top-level children, executed sequentially
		this.subChildren = make([]plan.Operator, 0, 16) // sub-children, executed across data-parallel streams
		this.addChildren(_EMPTY_PLAN, plan.NewAlias(alias, baseKeyspace.IsPrimaryTerm(),
			OPT_COST_NOT_AVAIL, OPT_CARD_NOT_AVAIL, OPT_SIZE_NOT_AVAIL, OPT_COST_NOT_AVAIL))
	} else {
		sa := this.subquery
		this.subquery = true
		var subqUnderJoin, subqInJoinEnum bool
		if this.hasBuilderFlag(BUILDER_NL_INNER) {
			// here we assume that if SubqueryTerm is on right-hand side of a join,
			// we will use hash join if available, i.e. we can perform cover
			// transformation in hash join directly
			subqUnderJoin = this.setSubqUnderJoin()
		} else if this.joinEnum() {
			subqInJoinEnum = this.setSubqInJoinEnum()
		}
		subquery := node.Subquery()
		qp, err := subquery.Accept(this)
		this.subquery = sa
		if this.hasBuilderFlag(BUILDER_NL_INNER) {
			this.restoreSubqUnderJoin(subqUnderJoin)
		} else if this.joinEnum() {
			this.restoreSubqInJoinEnum(subqInJoinEnum)
		}
		if err != nil {
			this.processadviseJF(alias)
			return nil, err
		}

		this.resetPushDowns()

		this.children = make([]plan.Operator, 0, 16)    // top-level children, executed sequentially
		this.subChildren = make([]plan.Operator, 0, 16) // sub-children, executed across data-parallel streams
		selQP := qp.(*plan.QueryPlan)
		selOp := selQP.PlanOp()

		if this.hasBuilderFlag(BUILDER_NL_INNER) {
			// make an ExpressionScan with the subquery as expression
			// also save the subquery plan such that it can be added later to "~subqueries"
			exprScan := plan.NewExpressionScan(algebra.NewSubquery(subquery), alias,
				subquery.IsCorrelated(), true, nil, selOp.Cost(),
				selOp.Cardinality(), selOp.Size(), selOp.FrCost())
			exprScan.SetSubqueryPlan(selOp)
			this.addChildren(exprScan)
		} else {
			this.addChildren(selOp, plan.NewAlias(alias, baseKeyspace.IsPrimaryTerm(),
				selOp.Cost(), selOp.Cardinality(), selOp.Size(), selOp.FrCost()))
		}

		if len(this.baseKeyspaces) > 1 {
			filter, _, err := this.getFilter(alias, false, true, false, nil)
			if err != nil {
				return nil, err
			}

			if filter != nil {
				// use a Filter operator if there are filters on the subquery term
				cost := OPT_COST_NOT_AVAIL
				cardinality := OPT_CARD_NOT_AVAIL
				size := OPT_SIZE_NOT_AVAIL
				frCost := OPT_COST_NOT_AVAIL
				if this.useCBO {
					cost, cardinality, size, frCost = getFilterCost(this.lastOp, filter,
						this.baseKeyspaces, this.keyspaceNames, alias,
						this.advisorValidate(), this.context)
				}
				this.addSubChildren(plan.NewFilter(filter, alias, cost, cardinality, size, frCost))
			}
		}
	}

	if !this.joinEnum() && !node.IsAnsiJoinOp() {
		if !node.HasTransferJoinHint() {
			baseKeyspace.MarkJoinHintError(algebra.JOIN_HINT_FIRST_TERM + alias)
		}
		err = this.processKeyspaceDone(alias)
		if err != nil {
			return nil, err
		}
		if this.useCBO && this.lastOp != nil {
			baseKeyspace.SetCardinality(this.lastOp.Cardinality())
			baseKeyspace.SetSize(this.lastOp.Size())
		}
	}

	return nil, nil
}

func (this *builder) VisitExpressionTerm(node *algebra.ExpressionTerm) (any, error) {
	if node.IsKeyspace() {
		return node.KeyspaceTerm().Accept(this)
	}

	this.resetPushDowns()

	this.children = make([]plan.Operator, 0, 16)    // top-level children, executed sequentially
	this.subChildren = make([]plan.Operator, 0, 16) // sub-children, executed across data-parallel streams

	alias := node.Alias()
	var err error

	if !node.IsAnsiJoinOp() && this.falseWhereClause() {
		this.addChildren(_EMPTY_PLAN)
	} else {
		cost := OPT_COST_NOT_AVAIL
		cardinality := OPT_CARD_NOT_AVAIL
		size := OPT_SIZE_NOT_AVAIL
		frCost := OPT_COST_NOT_AVAIL
		if this.useCBO {
			cost, cardinality, size, frCost = getExpressionScanCost(node.ExpressionTerm())
		}

		var filter expression.Expression
		var selec float64
		if len(this.baseKeyspaces) > 1 {
			filter, selec, err = this.getFilter(alias, false, true, false, nil)
			if err != nil {
				return nil, err
			}

			if this.useCBO && (filter != nil) && (cost > 0.0) && (cardinality > 0.0) &&
				(selec > 0.0) && (size > 0) && (frCost > 0.0) {
				cost, cardinality, size, frCost = getSimpleFilterCost(alias,
					cost, cardinality, selec, size, frCost)
			}
		}

		this.addChildren(plan.NewExpressionScan(node.ExpressionTerm(), alias, node.IsCorrelated(),
			this.hasBuilderFlag(BUILDER_NL_INNER), filter, cost, cardinality, size, frCost))
	}

	if !this.joinEnum() && !node.IsAnsiJoinOp() {
		baseKeyspace, ok := this.baseKeyspaces[alias]
		if !ok {
			return nil, errors.NewPlanInternalError(fmt.Sprintf("VisitExpressionTerm: baseKeyspace for %s not found", alias))
		}
		if !node.HasTransferJoinHint() {
			baseKeyspace.MarkJoinHintError(algebra.JOIN_HINT_FIRST_TERM + alias)
		}
		err = this.processKeyspaceDone(alias)
		if err != nil {
			return nil, err
		}
		if this.useCBO && this.lastOp != nil {
			baseKeyspace.SetCardinality(this.lastOp.Cardinality())
			baseKeyspace.SetSize(this.lastOp.Size())
		}
	}

	return nil, nil
}

func (this *builder) VisitJoin(node *algebra.Join) (any, error) {
	if algebra.GetKeyspaceTerm(node.PrimaryTerm()) != nil &&
		this.group == nil {
		this.resetProjection()
		this.resetIndexGroupAggs()
		this.resetOffsetLimit()
	} else {
		this.resetPushDowns()
	}

	_, err := node.Left().Accept(this)
	if err != nil {
		return nil, err
	}

	right := node.Right()
	right.SetDefaultNamespace(this.namespace)

	keyspace, err := this.getTermKeyspace(right)
	if err != nil {
		return nil, err
	}

	if keyspace != nil && keyspace.IsExternalCollection() {
		return nil, errors.NewExternalCollectionError("ON KEYS is not supported on external collections")
	}

	subPaths, err := this.GetSubPaths(right, right.Alias())
	if err != nil {
		return nil, err
	}

	err = this.markJoinIndexAllHint(right.Alias())
	if err != nil {
		return nil, err
	}

	cost := OPT_COST_NOT_AVAIL
	cardinality := OPT_CARD_NOT_AVAIL
	size := OPT_SIZE_NOT_AVAIL
	frCost := OPT_COST_NOT_AVAIL
	if this.useCBO && this.keyspaceUseCBO(node.Alias()) {
		rightKeyspace := base.GetKeyspaceName(this.baseKeyspaces, right.Alias())
		cost, cardinality, size, frCost = getLookupJoinCost(this.lastOp, node.Outer(), right,
			rightKeyspace)
	}
	join := plan.NewJoin(keyspace, node, subPaths, cost, cardinality, size, frCost)
	if len(this.subChildren) > 0 {
		this.addChildren(this.addSubchildrenParallel())
	}
	this.addChildren(join)

	err = this.processKeyspaceDone(node.Alias())
	if err != nil {
		return nil, err
	}

	return nil, nil
}

func (this *builder) VisitIndexJoin(node *algebra.IndexJoin) (any, error) {
	this.requirePrimaryKey = true
	if algebra.GetKeyspaceTerm(node.PrimaryTerm()) != nil &&
		this.group == nil {
		this.resetProjection()
		this.resetIndexGroupAggs()
		this.resetOffsetLimit()
	} else {
		this.resetPushDowns()
	}

	_, err := node.Left().Accept(this)
	if err != nil && !this.indexAdvisor {
		return nil, err
	}

	right := node.Right()
	right.SetDefaultNamespace(this.namespace)

	keyspace, err := this.getTermKeyspace(right)
	if err != nil {
		return nil, err
	}

	if keyspace != nil && keyspace.IsExternalCollection() {
		return nil, errors.NewExternalCollectionError("ON KEY is not supported on external collections")
	}

	err = this.markJoinIndexAllHint(right.Alias())
	if err != nil {
		return nil, err
	}

	join, err := this.buildIndexJoin(keyspace, node)
	if err != nil {
		return nil, err
	}

	this.addSubChildren(join)

	err = this.processKeyspaceDone(node.Alias())
	if err != nil {
		return nil, err
	}

	return nil, nil
}

func (this *builder) VisitAnsiJoin(node *algebra.AnsiJoin) (any, error) {
	if algebra.GetKeyspaceTerm(node.PrimaryTerm()) != nil &&
		this.group == nil {
		this.resetProjection()
		this.resetIndexGroupAggs()
		this.resetOffsetLimit()
	} else {
		this.resetPushDowns()
	}

	_, err := node.Left().Accept(this)
	if err != nil && !this.indexAdvisor {
		return nil, err
	}
	join, err := this.buildAnsiJoin(node)
	if err != nil {
		this.processadviseJF(node.Alias())
		return nil, err
	}

	switch join := join.(type) {
	case *plan.NLJoin:
		this.addSubChildren(join)
	case *plan.Join, *plan.HashJoin:
		if len(this.subChildren) > 0 {
			this.addChildren(this.addSubchildrenParallel())
		}
		this.addChildren(join)
	}

	if !this.joinEnum() {
		err = this.processKeyspaceDone(node.Alias())
		if err != nil {
			return nil, err
		}
	}

	return nil, nil
}

func (this *builder) VisitNest(node *algebra.Nest) (any, error) {
	if algebra.GetKeyspaceTerm(node.PrimaryTerm()) != nil && this.group == nil {
		this.resetProjection()
		this.resetIndexGroupAggs()
		if !node.Outer() {
			this.resetOffsetLimit()
		} else {
			this.resetOuterOffsetLimit(node.Alias())
		}
	} else {
		this.resetPushDowns()
	}

	_, err := node.Left().Accept(this)
	if err != nil {
		return nil, err
	}

	right := node.Right()
	right.SetDefaultNamespace(this.namespace)

	keyspace, err := this.getTermKeyspace(right)
	if err != nil {
		return nil, err
	}

	if keyspace != nil && keyspace.IsExternalCollection() {
		return nil, errors.NewExternalCollectionError("ON KEYS is not supported on external collections")
	}

	subPaths, err := this.GetSubPaths(right, right.Alias())
	if err != nil {
		return nil, err
	}

	if len(this.subChildren) > 0 {
		this.addChildren(this.addSubchildrenParallel())
	}

	cost := OPT_COST_NOT_AVAIL
	cardinality := OPT_CARD_NOT_AVAIL
	size := OPT_SIZE_NOT_AVAIL
	frCost := OPT_COST_NOT_AVAIL
	if this.useCBO && this.keyspaceUseCBO(node.Alias()) {
		rightKeyspace := base.GetKeyspaceName(this.baseKeyspaces, right.Alias())
		cost, cardinality, size, frCost = getLookupNestCost(this.lastOp, node.Outer(), right,
			rightKeyspace)
	}
	this.addChildren(plan.NewNest(keyspace, node, subPaths, cost, cardinality, size, frCost))

	err = this.processKeyspaceDone(node.Alias())
	if err != nil {
		return nil, err
	}

	return nil, nil
}

func (this *builder) VisitIndexNest(node *algebra.IndexNest) (any, error) {
	this.requirePrimaryKey = true
	if algebra.GetKeyspaceTerm(node.PrimaryTerm()) != nil && this.group == nil {
		this.resetProjection()
		this.resetIndexGroupAggs()
		if !node.Outer() {
			this.resetOffsetLimit()
		} else {
			this.resetOuterOffsetLimit(node.Alias())
		}
	} else {
		this.resetPushDowns()
	}

	_, err := node.Left().Accept(this)
	if err != nil && !this.indexAdvisor {
		return nil, err
	}

	right := node.Right()
	right.SetDefaultNamespace(this.namespace)

	keyspace, err := this.getTermKeyspace(right)
	if err != nil {
		return nil, err
	}

	if keyspace != nil && keyspace.IsExternalCollection() {
		return nil, errors.NewExternalCollectionError("ON KEY is not supported on external collections")
	}

	nest, err := this.buildIndexNest(keyspace, node)
	if err != nil {
		return nil, err
	}

	this.addSubChildren(nest)

	err = this.processKeyspaceDone(node.Alias())
	if err != nil {
		return nil, err
	}

	return nil, nil
}

func (this *builder) VisitAnsiNest(node *algebra.AnsiNest) (any, error) {
	if algebra.GetKeyspaceTerm(node.PrimaryTerm()) != nil && this.group == nil {
		this.resetProjection()
		this.resetIndexGroupAggs()
		if !node.Outer() {
			this.resetOffsetLimit()
		} else {
			this.resetOuterOffsetLimit(node.Alias())
		}
	} else {
		this.resetPushDowns()
	}

	_, err := node.Left().Accept(this)
	if err != nil && !this.indexAdvisor {
		return nil, err
	}

	nest, err := this.buildAnsiNest(node)
	if err != nil {
		this.processadviseJF(node.Alias())
		return nil, err
	}

	switch nest := nest.(type) {
	case *plan.NLNest:
		this.addSubChildren(nest)
	case *plan.Nest, *plan.HashNest:
		if len(this.subChildren) > 0 {
			this.addChildren(this.addSubchildrenParallel())
		}
		this.addChildren(nest)
	}

	if !this.joinEnum() {
		err = this.processKeyspaceDone(node.Alias())
		if err != nil {
			return nil, err
		}
	}

	return nil, nil
}

func (this *builder) VisitUnnest(node *algebra.Unnest) (any, error) {
	if algebra.GetKeyspaceTerm(node.PrimaryTerm()) == nil {
		this.resetPushDowns()
	}

	if !node.Outer() {
		this.setUnnest()
	} else {
		this.resetOuterOffsetLimit(node.Alias())
		if this.offset != nil {
			// a document can have several rows, OFFSET can't skip documents
			this.limit = offsetPlusLimit(this.offset, this.limit)
			this.resetOffset()
		}
	}

	_, err := node.Left().Accept(this)
	if err != nil {
		this.processadviseJF(node.Alias())
		return nil, err
	}

	_, found := this.coveredUnnests[node]
	if !found {
		err = this.buildUnnest(node)
		if err != nil {
			return nil, err
		}
	}

	if !this.joinEnum() {
		err = this.processKeyspaceDone(node.Alias())
		if err != nil {
			return nil, err
		}
	}

	return nil, nil
}

func (this *builder) buildUnnest(node *algebra.Unnest) error {
	filter, selec, err := this.getFilter(node.Alias(), false, true, false, nil)
	if err != nil {
		return err
	}

	cost := OPT_COST_NOT_AVAIL
	cardinality := OPT_CARD_NOT_AVAIL
	size := OPT_SIZE_NOT_AVAIL
	frCost := OPT_COST_NOT_AVAIL
	if this.useCBO {
		baseKeyspace, _ := this.baseKeyspaces[node.Alias()]
		CombineFilters(baseKeyspace, true)
		cost, cardinality, size, frCost = getUnnestCost(node, this.lastOp,
			this.baseKeyspaces, this.keyspaceNames, this.advisorValidate())
		if (filter != nil) && (cost > 0.0) && (cardinality > 0.0) && (selec > 0.0) &&
			(size > 0) && (frCost > 0.0) {

			var unnestIndexInfo *base.UnnestIndexInfo
			if this.joinEnum() {
				for _, ks := range this.baseKeyspaces {
					if !ks.IsUnnest() {
						unnestIndexInfo = getUnnestIndexInfo(ks, node.Alias())
						if unnestIndexInfo != nil {
							break
						}
					}
				}
			} else {
				primaryTerm := algebra.GetKeyspaceTerm(node.PrimaryTerm())
				if primaryTerm != nil {
					primKeyspace, _ := this.baseKeyspaces[primaryTerm.Alias()]
					unnestIndexInfo = getUnnestIndexInfo(primKeyspace, node.Alias())
				}
			}
			if unnestIndexInfo != nil {
				idxSel := unnestIndexInfo.GetSelec()
				if idxSel > 0.0 {
					selec /= idxSel
				}
			}

			cost, cardinality, size, frCost = getSimpleFilterCost(node.Alias(),
				cost, cardinality, selec, size, frCost)
		}
	}

	// perform covering transformation since unnest filter may reference covered keyspaces
	// (e.g. from a prior join)
	// 'filter' is a copy already (from getFilter()) and no need to copy again before transform
	if filter != nil && len(this.coveringScans) > 0 && !this.SkipCoverTransform() {
		for _, op := range this.coveringScans {
			coverer := expression.NewCoverer(op.Covers(), op.FilterCovers())
			if arrayKey := op.ImplicitArrayKey(); arrayKey != nil {
				filter, _, _, err = this.renameAnyExpression(arrayKey, filter, nil, nil)
			}
			if err == nil {
				filter, _, _, err = this.coverExpression(coverer, filter, nil, nil)
			}
			if err != nil {
				return err
			}
		}
	}

	this.addSubChildren(plan.NewUnnest(node, filter, cost, cardinality, size, frCost))
	this.addChildren(this.addSubchildrenParallel())

	return nil
}

func getUnnestIndexInfo(baseKeyspace *base.BaseKeyspace, alias string) *base.UnnestIndexInfo {
	for _, idxInfo := range baseKeyspace.GetUnnestIndexes() {
		if idxInfo != nil {
			if slices.Contains(idxInfo.GetAliases(), alias) {
				return idxInfo
			}
		}
	}
	return nil
}

func (this *builder) fastCount(node *algebra.Subselect) (bool, error) {
	if node.From() == nil ||
		(node.Where() != nil && (node.Where().Value() == nil || !node.Where().Value().Truth())) ||
		node.Group() != nil {
		return false, nil
	}

	var from *algebra.KeyspaceTerm
	switch other := node.From().(type) {
	case *algebra.KeyspaceTerm:
		from = other
	case *algebra.ExpressionTerm:
		if other.IsKeyspace() {
			from = other.KeyspaceTerm()
		} else {
			return false, nil
		}
	default:
		return false, nil
	}

	if from == nil || from.Keys() != nil {
		return false, nil
	}

	from.SetDefaultNamespace(this.namespace)
	keyspace, err := this.getTermKeyspace(from)
	if err != nil {
		return false, err
	}

	// Scan consistency (e.g. REQUEST_PLUS) only pertains to KV/index consistency;
	// external collections have no index to be consistent with, so it doesn't
	// disqualify them from the fast count-only path.
	if keyspace == nil || !keyspace.IsExternalCollection() {
		cons := this.context.ScanConsistency()
		if cons != "" && cons != datastore.UNBOUNDED && cons != datastore.NOT_SET {
			return false, nil
		}
	}

	for _, term := range node.Projection().Terms() {
		count, ok := term.Expression().(*algebra.Count)
		if !ok || count.Distinct() || count.IsWindowAggregate() || count.Filter() != nil {
			return false, nil
		}

		operand := count.Operands()[0]
		if operand != nil {
			val := operand.Value()
			if val == nil || val.Type() <= value.NULL {
				return false, nil
			}
		}
	}

	baseKeyspace, duration := base.NewBaseKeyspace(from.Alias(), from.Path(), from, 1)
	this.recordSubTime("keyspace.metadata", duration)
	if this.context.HasDeltaKeyspace(baseKeyspace.Keyspace()) {
		return false, nil
	}
	// the plan can't be used once a transaction has changed the keyspace
	this.collectIndexKeyspaceNames(baseKeyspace.Keyspace())

	cost := OPT_COST_NOT_AVAIL
	cardinality := OPT_CARD_NOT_AVAIL
	size := OPT_SIZE_NOT_AVAIL
	frCost := OPT_COST_NOT_AVAIL
	if this.useCBO && this.keyspaceUseCBO(from.Alias()) {
		cost, cardinality, size, frCost = getCountScanCost()
	}

	if keyspace != nil && keyspace.IsExternalCollection() {
		// Correlated subqueries and non-static snapshot expressions are hard errors
		// for external collections; fall back so VisitKeyspaceTerm reports them the
		// same way it would for the general (non-fast-count) plan.
		if (this.subquery && this.correlated) ||
			(from.SnapshotIdExpr() != nil && from.SnapshotIdExpr().Static() == nil) ||
			(from.SnapshotTimestampExpr() != nil && from.SnapshotTimestampExpr().Static() == nil) {
			return false, nil
		}
		addExternalPrivilages(from, keyspace, "SELECT")
		// No predicate reached this far (fastCount already rejected any WHERE clause
		// above), so the datastore can answer COUNT(*) from catalog/manifest metadata
		// instead of reading and converting every row.
		externalScan := plan.NewExternalScan(keyspace, from, nil, nil,
			from.SnapshotIdExpr(), from.SnapshotTimestampExpr(), false,
			cost, cardinality, size, frCost)
		externalScan.SetCountOnly(true)
		this.addChildren(externalScan)
		return true, nil
	}

	this.addChildren(plan.NewCountScan(keyspace, from, cost, cardinality, size, frCost))
	return true, nil
}

// gather terms of the ON-clauses of inner ANSI JOIN/NEST that are not part of the ON-clauses
// generated by join enumeration (see getOnclause() in the optimizer), to be evaluated after all
// joins:
//   - terms that do not reference any keyspace (as returned by the expression classifier,
//     i.e. after any rewrite of the ON-clause)
//   - terms with subqueries or (non-NOW) volatile expressions, except, for ANSI NEST, terms
//     that reference the nested keyspace
func (this *builder) innerOnclauseConstants(term algebra.FromTerm,
	constants expression.Expressions) (expression.Expressions, error) {

	var onclause expression.Expression
	var left algebra.FromTerm
	var nestAlias string
	switch term := term.(type) {
	case *algebra.AnsiJoin:
		left = term.Left()
		if !term.Outer() {
			onclause = term.Onclause()
		}
	case *algebra.AnsiNest:
		left = term.Left()
		if !term.Outer() {
			onclause = term.Onclause()
			nestAlias = term.Alias()
		}
	case interface{ Left() algebra.FromTerm }:
		left = term.Left()
	}

	var err error
	if left != nil {
		constants, err = this.innerOnclauseConstants(left, constants)
		if err != nil {
			return nil, err
		}
	}
	if onclause == nil {
		return constants, nil
	}

	// classify against a copy of the keyspaces (without filters) such that
	// the existing filters are not affected
	baseKeyspaces := base.CopyBaseKeyspaces(this.baseKeyspaces)
	extra, err := ClassifyExprKeyspace(onclause.Copy(), baseKeyspaces, this.keyspaceNames, "",
		true, false, this.advisorValidate(), this.context)
	if err != nil {
		return nil, err
	}
	if extra != nil {
		if val := extra.Value(); val == nil || !val.Truth() {
			constants = append(constants, extra.Copy())
		}
	}

	// a term referencing multiple keyspaces is added (as a separate filter with the same
	// expression) to each of the keyspaces; go through the keyspaces in a fixed order
	aliases := make([]string, 0, len(baseKeyspaces))
	for a := range baseKeyspaces {
		aliases = append(aliases, a)
	}
	sort.Strings(aliases)
	added := make(map[expression.Expression]bool)
	for _, a := range aliases {
		baseKeyspace := baseKeyspaces[a]
		for _, filters := range []base.Filters{baseKeyspace.Filters(), baseKeyspace.JoinFilters()} {
			for _, fl := range filters {
				if fl.IsDerived() || !(fl.HasSubq() || fl.HasNonNowVolatileExpr()) {
					continue
				}
				if nestAlias != "" {
					if _, ok := fl.OrigKeyspaces()[nestAlias]; ok {
						continue
					}
				}
				fltrExpr := fl.FltrExpr()
				if !added[fltrExpr] {
					added[fltrExpr] = true
					constants = append(constants, fltrExpr.Copy())
				}
			}
		}
	}
	return constants, nil
}

func (this *builder) processKeyspaceDone(keyspace string) error {
	var err error
	for _, baseKeyspace := range this.baseKeyspaces {
		if baseKeyspace.PlanDone() {
			continue
		} else if keyspace == baseKeyspace.Name() {
			baseKeyspace.SetPlanDone()
			continue
		}

		err = base.MoveJoinFilters(keyspace, baseKeyspace)
		if err != nil {
			return err
		}
	}

	return nil
}

func (this *builder) resetOrderOffsetLimit() {
	this.resetOrder()
	this.resetLimit()
	this.resetOffset()
}

func (this *builder) resetOffsetLimit() {
	this.resetLimit()
	this.resetOffset()
}

// The scan doesn't know the filters on the alias of a LEFT UNNEST or LEFT NEST, which remove rows after it
func (this *builder) resetOuterOffsetLimit(alias string) {
	if baseKeyspace, ok := this.baseKeyspaces[alias]; ok &&
		len(baseKeyspace.Filters())+len(baseKeyspace.JoinFilters()) > 0 {
		this.resetOffsetLimit()
	}
}

func (this *builder) resetLimit() {
	this.limit = nil
}

func (this *builder) resetOffset() {
	this.offset = nil
}

func (this *builder) resetOrder() {
	this.order = nil
}

func (this *builder) hasOrderOrOffsetOrLimit() bool {
	return this.order != nil || this.offset != nil || this.limit != nil
}

func (this *builder) hasOffsetOrLimit() bool {
	return this.offset != nil || this.limit != nil
}

func (this *builder) resetProjection() {
	this.projection = nil
}

func (this *builder) resetIndexGroupAggs() {
	this.oldAggregates = false
	this.group = nil
	this.aggs = nil
	this.aggConstraint = nil
}

func (this *builder) resetPushDowns() {
	this.resetOrderOffsetLimit()
	this.resetProjection()
	this.resetIndexGroupAggs()
}

func offsetPlusLimit(offset, limit expression.Expression) expression.Expression {
	if offset != nil && limit != nil {
		if offset.Value() == nil {
			offset = expression.NewGreatest(expression.ZERO_EXPR, offset)
		}

		if limit.Value() == nil {
			limit = expression.NewGreatest(expression.ZERO_EXPR, limit)
		}

		return expression.NewAdd(limit, offset)
	} else {
		return limit
	}
}

func expandOffsetLimit(offset, limit expression.Expression, factor int) expression.Expression {
	if offset != nil || limit != nil {
		limit = offsetPlusLimit(offset, limit)
		return expression.NewMult(expression.NewConstant(factor), limit)
	}
	return nil
}

func (this *builder) getIndexFilter(entry *indexEntry, alias string, arrayKey *expression.All,
	unnestAliases []string, covers expression.Covers, filterCovers map[*expression.Cover]value.Value) (
	expression.Expression, float64, float64, int64, float64, error) {

	var err error
	index := entry.index
	cost, cardinality, size, frCost := entry.cost, entry.cardinality, entry.size, entry.frCost
	baseKeyspace, _ := this.baseKeyspaces[alias]

	// cannot do early filtering on subservient side of outer join
	if baseKeyspace.Outerlevel() > 0 {
		return nil, cost, cardinality, size, frCost, nil
	}

	var filter expression.Expression
	var selec float64
	var spans, includeSpans plan.Spans2
	if entry.spans != nil {
		// since we call this function only from covering index scans,
		// we expect only TermSpans
		if termSpans, ok := entry.spans.(*TermSpans); ok {
			spans = termSpans.Spans()
		}
	}
	if entry.includeSpans != nil {
		if termIncludes, ok := entry.includeSpans.(*TermSpans); ok {
			includeSpans = termIncludes.Spans()
		}
	}

	// inline means whether the filter is used as pushed inline filters to the indexer
	// (filters on include columns)
	inline := false

	// allowNow means whether the volatile date functions that start with Now
	// can be used as index filters (they can if the filter is evaluated at the qurery service)
	// for Bhive indexes since the index filters (on include columns) are pushed to the indexer
	// for evaluation, we do not want to allow Now functions
	allowNow := true

	if index6, ok := index.(datastore.Index6); ok && index6.IsBhive() {
		allowNow = false
		inline = true
	}

	if this.useCBO && (len(spans)+len(includeSpans)) > 0 {
		// mark index filters for seletivity calculation
		markIndexFlags(index, spans, includeSpans, nil, baseKeyspace)
	}

	filter, selec, err = this.getFilterForIndex(alias, false, allowNow, inline, nil, entry)
	if err != nil {
		return nil, OPT_COST_NOT_AVAIL, OPT_CARD_NOT_AVAIL, OPT_SIZE_NOT_AVAIL, OPT_COST_NOT_AVAIL, err
	}
	if this.useCBO && entry.HasFlag(IE_INLINE_FILTER_COST) && selec > 0.0 {
		// selectivity of the inline filter is already accounted for in the index scan cost
		// (with LIMIT pushed down, see inlineFilterSelec()), only add the evaluation cost
		selec = 1.0
	}
	for _, u := range unnestAliases {
		unFltr, unSelec, unErr := this.getFilter(u, false, allowNow, inline, nil)
		if unErr != nil {
			return nil, OPT_COST_NOT_AVAIL, OPT_CARD_NOT_AVAIL, OPT_SIZE_NOT_AVAIL, OPT_COST_NOT_AVAIL, unErr
		}
		if unFltr != nil {
			if filter == nil {
				filter = unFltr
				selec = unSelec
			} else {
				filter = expression.NewAnd(filter, unFltr)
				if selec > 0.0 && unSelec > 0.0 {
					selec = selec * unSelec
				} else {
					selec = OPT_SELEC_NOT_AVAIL
				}
			}
		}
	}

	// OK to always do cover transformation since 'filter' should be a copy
	if filter != nil && (len(covers) > 0 || len(filterCovers) > 0) {
		coverer := expression.NewCoverer(covers, filterCovers)
		filter, err = expression.RenameAnyExpr(filter, arrayKey)
		if err == nil && inline {
			// filterCovers are not sent to the indexer, replace any remaining reference
			// to filter covers in inline filters with the corresponding values
			for c, v := range filterCovers {
				filter, _, err = expression.ReplaceExpr(filter, c.Covered(), expression.NewConstant(v))
				if err != nil {
					break
				}
			}
		}
		if err == nil {
			filter, err = coverer.Map(filter)
		}
		if err != nil {
			return nil, OPT_COST_NOT_AVAIL, OPT_CARD_NOT_AVAIL, OPT_SIZE_NOT_AVAIL, OPT_COST_NOT_AVAIL, err
		}
	}

	if this.useCBO {
		// clear the index flags marked above (temporary marking)
		baseKeyspace.Filters().ClearIndexFlag()
	}

	if this.useCBO && (filter != nil) && (cost > 0.0) && (cardinality > 0.0) && (selec > 0.0) &&
		(size > 0) && (frCost > 0.0) {
		cost, cardinality, size, frCost = getSimpleFilterCost(alias,
			cost, cardinality, selec, size, frCost)
	}
	return filter, cost, cardinality, size, frCost, nil
}

func (this *builder) getFilter(alias string, join, allowNow, inline bool, onclause expression.Expression) (
	expression.Expression, float64, error) {

	return this.getFilterForIndex(alias, join, allowNow, inline, onclause, nil)
}

// get filters for an index scan (entry is nil when not called for an index scan)
func (this *builder) getFilterForIndex(alias string, join, allowNow, inline bool, onclause expression.Expression,
	entry *indexEntry) (expression.Expression, float64, error) {

	filters, selec, allFilters, err := this.getFiltersForIndex(alias, join, allowNow, inline, onclause, entry)
	if err != nil {
		return nil, OPT_SELEC_NOT_AVAIL, err
	}

	if inline && entry != nil && !allFilters {
		entry.UnsetFlags(IE_INLINE_FILTER_ALL)
	}

	// filters split from an original predicate that is used below are implied by it
	// (e.g. the != terms of a NOT IN), leave them out (MB-75808)
	origGroups := getOrigGroups(filters, inline, allowNow)

	terms := make(expression.Expressions, 0, len(filters))
	for _, fl := range filters {
		fltr := fl.FltrExpr()
		origFltr := fl.OrigExpr()
		if origFltr != nil && fl.OrigExprExcluded(inline, allowNow) {
			// the original predicate has a subquery, UDF or volatile expression from
			// another term split from it, use this filter's own term instead (the
			// original predicate stays in this.filter)
			terms = append(terms, fltr.Copy())
			continue
		}

		if origFltr == nil && origGroups[fl.OrigGroup()] {
			continue
		} else if origFltr != nil {
			terms = append(terms, origFltr.Copy())
			if this.filter != nil {
				this.filter, err = expression.RemoveExpr(this.filter, origFltr)
				if err != nil {
					return nil, OPT_SELEC_NOT_AVAIL, err
				}
			}
		} else if !base.IsDerivedExpr(fltr) {
			terms = append(terms, fltr.Copy())
		}
	}

	var filter expression.Expression
	if len(terms) == 1 {
		filter = terms[0]
	} else if len(terms) > 1 {
		filter = expression.NewAnd(terms...)
	}

	return filter, selec, nil
}

// origGroups of the filters that carry their original predicate, if it can be used
// in the index filter (see Filter.OrigExprExcluded())
func getOrigGroups(filters base.Filters, inline, allowNow bool) map[uint64]bool {
	var origGroups map[uint64]bool
	for _, fl := range filters {
		if fl.OrigGroup() != 0 && fl.OrigExpr() != nil && !fl.OrigExprExcluded(inline, allowNow) {
			if origGroups == nil {
				origGroups = make(map[uint64]bool)
			}
			origGroups[fl.OrigGroup()] = true
		}
	}
	return origGroups
}

// get the filters used by getFilterForIndex() without side effect, together with their
// selectivity (filters marked by markIndexFlags() are not included in the selectivity),
// and whether all filters on the keyspace are included (or not needed, see below)
func (this *builder) getFiltersForIndex(alias string, join, allowNow, inline bool, onclause expression.Expression,
	entry *indexEntry) (base.Filters, float64, bool, error) {

	// for inline filters (pushed to the indexer), skip filters that are implied by the
	// index condition of a partial index: these are already guaranteed by the index,
	// and the index condition fields may not be available in the indexer
	var cond, origCond expression.Expression
	if entry != nil && inline {
		cond, origCond = entry.cond, entry.origCond
	}

	baseKeyspace, _ := this.baseKeyspaces[alias]
	unnest := baseKeyspace.IsUnnest()

	// cannot do early filtering on subservient side of outer join
	outer := baseKeyspace.Outerlevel() > 0
	if outer && !(join || unnest) {
		return nil, OPT_SELEC_NOT_AVAIL, false, nil
	}

	external := baseKeyspace.IsExternalCollection()
	filters := baseKeyspace.Filters()
	rv := make(base.Filters, 0, len(filters))
	selec := OPT_SELEC_NOT_AVAIL
	doSelec := false
	if this.useCBO && this.keyspaceUseCBO(alias) {
		doSelec = true
		selec = float64(1.0)
	}

	skipExactIncludes := false
	var idInclude expression.Expression
	if inline && entry != nil {
		skipExactIncludes, idInclude = getSkipExactIncludes(entry)
	}

	// whether the inline filter contains all filters on the keyspace (filters evaluated
	// as exact include spans, filters implied by index condition, and derived filters
	// without original expression are not needed in the inline filter)
	allFilters := true

	for _, fl := range filters {
		// unnest filters can only be evaluated after the UNNEST operation
		// subquery filters are not pushed down
		// volatile expressions returns FALSE for EquivalentTo (see FunctionBase.EquivalentTo)
		// (if allowNow is true, then allow the volatile date functions starting with Now)
		// derived IS NOT NULL filter for outer keyspace
		if fl.IsUnnest() || fl.HasSubq() || (outer && fl.IsDerived()) ||
			(!allowNow && fl.HasVolatileExpr()) || (allowNow && fl.HasNonNowVolatileExpr()) ||
			(inline && fl.HasUdf()) {
			allFilters = false
			continue
		}
		if skipExactIncludes && skipExactInclude(entry, fl, idInclude) {
			continue
		}
		if inline && inlineFilterExcluded(fl) {
			allFilters = false
			continue
		}

		if join {
			if !fl.IsPostjoinFilter(onclause, outer) {
				allFilters = false
				continue
			} else if external && fl.IsJoin() {
				// this should not be necessary (join set to false for external collections)
				// but should be safe to do
				allFilters = false
				continue
			}
		} else {
			if !unnest && fl.IsJoin() {
				allFilters = false
				continue
			} else if base.IgnoreFilter(fl) {
				allFilters = false
				continue
			}
		}

		if cond != nil {
			implied, err := this.impliedByIndexCond(fl.FltrExpr(), fl.OrigExpr(), cond, origCond)
			if err != nil {
				return nil, OPT_SELEC_NOT_AVAIL, false, err
			} else if implied {
				continue
			}
		}

		rv = append(rv, fl)

		if doSelec && !fl.HasPlanFlags() {
			if fl.Selec() > 0.0 {
				selec *= fl.Selec()
			} else {
				doSelec = false
				selec = OPT_SELEC_NOT_AVAIL
			}
		}
	}

	return rv, selec, allFilters, nil
}

// selectivity of the inline filter of a Bhive index scan, for costing the index scan with
// LIMIT pushed down: the indexer applies the inline filter before LIMIT (similar to include
// spans), thus more index entries need to be scanned to produce LIMIT entries; returns
// OPT_SELEC_NOT_AVAIL if the indexer does not apply the inline filter (older indexers ignore
// the inline filter when include spans are present)
// same as getIndexFilter(), filters used in index spans or include spans (marked by
// markIndexFlags()) are not included, since their selectivity is already accounted for
// in the index scan cost; derived filters without original expression are not part of the
// inline filter (see getFilterForIndex()), thus not included either
func (this *builder) inlineFilterSelec(entry *indexEntry, alias string) float64 {
	index6, ok := entry.index.(datastore.Index6)
	if !ok || !index6.IsBhive() || !entry.HasFlag(IE_VECTOR_KEY_SARGABLE) ||
		(!includeSpansWithoutFilter(entry.index) && len(getIncludeSpans(entry.index, entry.includeSpans)) > 0) {
		return OPT_SELEC_NOT_AVAIL
	}
	baseKeyspace, ok := this.baseKeyspaces[alias]
	if !ok || baseKeyspace.Outerlevel() > 0 {
		return OPT_SELEC_NOT_AVAIL
	}
	termSpans, ok := entry.spans.(*TermSpans)
	if !ok {
		return OPT_SELEC_NOT_AVAIL
	}

	spans := termSpans.Spans()
	var includeSpans plan.Spans2
	if termIncludes, ok := entry.includeSpans.(*TermSpans); ok {
		includeSpans = termIncludes.Spans()
	}
	if len(spans)+len(includeSpans) > 0 {
		// mark index filters for seletivity calculation (temporary marking)
		markIndexFlags(entry.index, spans, includeSpans, nil, baseKeyspace)
		defer baseKeyspace.Filters().ClearIndexFlag()
	}

	filters, _, _, err := this.getFiltersForIndex(alias, false, false, true, nil, entry)
	if err != nil {
		return OPT_SELEC_NOT_AVAIL
	}
	selec := 1.0
	for _, fl := range filters {
		if fl.HasPlanFlags() || (fl.OrigExpr() == nil && base.IsDerivedExpr(fl.FltrExpr())) {
			continue
		}
		if fl.Selec() <= 0.0 {
			return OPT_SELEC_NOT_AVAIL
		}
		selec *= fl.Selec()
	}
	return selec
}

// filters used to generate exact include spans of a Bhive index are evaluated by the indexer
// already, they can be skipped from inline filter if the indexer supports include spans without
// inline filter and include spans are actually sent to the indexer (see getIncludeSpans())
// meta().id is treated as the last include column of a Bhive index during planning, but
// any range on meta().id is removed from the include spans sent to the indexer, thus filters
// on meta().id cannot be skipped, return the meta().id include expression for such check
func getSkipExactIncludes(entry *indexEntry) (bool, expression.Expression) {
	if len(entry.exactIncludeFilters) == 0 {
		return false, nil
	}
	index6, ok := entry.index.(datastore.Index6)
	if !ok || !includeSpansWithoutFilter(entry.index) || len(getIncludeSpans(entry.index, entry.includeSpans)) == 0 {
		return false, nil
	}
	var idInclude expression.Expression
	if nIncludes := len(index6.Include()); includesId(entry.index) && len(entry.sargIncludes) > nIncludes {
		idInclude = entry.sargIncludes[nIncludes]
	}
	return true, idInclude
}

func skipExactInclude(entry *indexEntry, fl *base.Filter, idInclude expression.Expression) bool {
	_, ok := entry.exactIncludeFilters[fl]
	return ok && (idInclude == nil || !fl.FltrExpr().DependsOn(idInclude))
}

// whether the inline filter of a Bhive index (see getFilterForIndex()), together with the
// filters evaluated as exact include spans, contains all filters on the keyspace
// this is needed for ORDER/LIMIT pushdown, which is determined before getFilterForIndex()
// is called, thus the checks in getFilterForIndex() are duplicated here (inline is true,
// join and allowNow are false), and the two need to be kept in sync
func (this *builder) inlineFilterHasAllFilters(entry *indexEntry, alias string) bool {
	baseKeyspace, ok := this.baseKeyspaces[alias]
	if !ok || baseKeyspace.Outerlevel() > 0 || baseKeyspace.IsUnnest() {
		return false
	}

	skipExactIncludes, idInclude := getSkipExactIncludes(entry)
	for _, fl := range baseKeyspace.Filters() {
		if fl.IsUnnest() || fl.HasSubq() || fl.HasVolatileExpr() || fl.HasUdf() {
			return false
		}
		if skipExactIncludes && skipExactInclude(entry, fl, idInclude) {
			continue
		}
		if inlineFilterExcluded(fl) || fl.IsJoin() || base.IgnoreFilter(fl) {
			return false
		}
	}
	return true
}

// whether a filter is excluded from the inline filter of a Bhive index
// (see getFilterForIndex() and getIndexFilters())
func inlineFilterExcluded(fl *base.Filter) bool {
	return fl.HasSubq() || fl.HasVolatileExpr() || fl.HasUdf() || !inlineFilterEvaluable(fl)
}

// whether filters excluded from the inline filter of a Bhive index (see inlineFilterExcluded())
// are evaluated by the index scan, as needed for exact spans:
//   - if include spans are sent to the indexer, such a filter can only be evaluated through
//     the include spans (older indexers do not evaluate the inline filter when include spans
//     are present), thus it must only reference include columns that have ranges in all
//     include spans (exactness of the include spans themselves is checked separately)
//   - otherwise the indexer applies the inline filter, which does not contain such a filter,
//     thus it must not reference the keyspace (i.e. it is constant for the query)
//
// filters with volatile expressions or subqueries are never evaluated by the index scan
func inlineFilterExclusionsCovered(entry *indexEntry, baseKeyspace *base.BaseKeyspace) bool {
	if baseKeyspace == nil {
		return false
	}
	var spanIncludes expression.Expressions
	if includeSpans := getIncludeSpans(entry.index, entry.includeSpans); len(includeSpans) > 0 {
		spanIncludes = includesWithRanges(entry, includeSpans)
	}
	alias := baseKeyspace.Name()
	for _, fl := range baseKeyspace.Filters() {
		if !inlineFilterExcluded(fl) {
			continue
		}
		if fl.HasSubq() || fl.HasVolatileExpr() {
			return false
		}
		if !expression.IsCovered(fl.FltrExpr(), alias, spanIncludes, false) &&
			(fl.OrigExpr() == nil || !expression.IsCovered(fl.OrigExpr(), alias, spanIncludes, false)) {
			return false
		}
	}
	return true
}

// include columns that have (non-whole) ranges in all include spans
func includesWithRanges(entry *indexEntry, includeSpans plan.Spans2) expression.Expressions {
	var rv expression.Expressions
	for i, include := range entry.includes {
		hasRange := true
		for _, span := range includeSpans {
			if i >= len(span.Ranges) || span.Ranges[i].HasFlag(plan.RANGE_WHOLE_SPAN|plan.RANGE_FULL_SPAN) {
				hasRange = false
				break
			}
		}
		if hasRange {
			rv = append(rv, include)
		}
	}
	return rv
}

// whether a filter can be evaluated by the indexer as part of the inline filter
// the indexer evaluates the inline filter with its own (index) context, thus non-indexable
// expressions, e.g. functions that depend on the query context such as CURRENT_USER(),
// NODE_NAME(), DS_VERSION(), cannot be included in the inline filter
// query parameters are replaced with values before the inline filter is sent to the
// indexer (see IndexScan3), thus they are allowed
func inlineFilterEvaluable(fl *base.Filter) bool {
	expr := fl.OrigExpr()
	if expr == nil {
		expr = fl.FltrExpr()
	}
	if expr.Indexable() {
		return true
	}
	// query parameters are not indexable, replace them with NULL constants before checking
	// (on a copy since mapping is done in place)
	paramReplacer := expression.NewParamReplacer()
	expr, err := paramReplacer.Map(expr.Copy())
	return err == nil && expr.Indexable()
}

func (this *builder) adjustForHashFilters(alias string, onclause expression.Expression,
	selec float64) float64 {

	baseKeyspace, _ := this.baseKeyspaces[alias]
	outer := baseKeyspace.Outerlevel() > 0

	for _, fl := range baseKeyspace.Filters() {
		if fl.HasHJFlag() && (fl.Selec() > 0.0) && fl.IsPostjoinFilter(onclause, outer) {
			selec /= fl.Selec()
		}
	}

	return selec
}

func (this *builder) adjustForIndexFilters(alias string, onclause expression.Expression,
	selec float64) float64 {

	baseKeyspace, _ := this.baseKeyspaces[alias]
	outer := baseKeyspace.Outerlevel() > 0

	for _, fl := range baseKeyspace.Filters() {
		if fl.HasIndexFlag() && (fl.Selec() > 0.0) && fl.IsPostjoinFilter(onclause, outer) {
			selec /= fl.Selec()
		}
	}

	return selec
}

func (this *builder) buildEarlyOrder(iscan3 *plan.IndexScan3, useCBO bool) (plan.Operator, error) {
	if this.order == nil || this.limit == nil {
		return nil, errors.NewPlanInternalError("buildEarlyOrder: early order without expected order and/or limit information")
	}
	earlyOrderExprs := iscan3.EarlyOrderExprs()
	if len(this.order.Terms()) != len(earlyOrderExprs) {
		return nil, errors.NewPlanInternalError("buildEarlyOrder: early order expressions mismatch")
	}

	cost := iscan3.Cost()
	cardinality := iscan3.Cardinality()
	size := iscan3.Size()
	frCost := iscan3.FrCost()
	if useCBO && (cost <= 0.0 || cardinality <= 0.0 || size <= 0 || frCost <= 0.0) {
		useCBO = false
	}

	var newTerms algebra.SortTerms
	if this.SkipCoverTransform() {
		newTerms = this.order.Terms().Copy()
	} else {
		// make a copy of this.order and change expressions to _index_key exprs
		coverer := expression.NewCoverer(iscan3.IndexKeys(), iscan3.IndexConditions())
		newTerms = make(algebra.SortTerms, len(this.order.Terms()))
		for i, term := range this.order.Terms() {
			newExpr, err := coverer.Map(earlyOrderExprs[i].Copy())
			if err != nil {
				return nil, err
			}
			newTerm := algebra.NewSortTerm(newExpr, term.DescendingExpr(), term.NullsPosExpr())
			newTerms[i] = newTerm
		}
	}
	order := algebra.NewOrder(newTerms)
	// no need for any cost information for Limit/Offset inside Order
	var limit *plan.Limit
	var offset *plan.Offset
	if iscan3.HasEarlyLimit() {
		limit = plan.NewLimit(this.limit, OPT_COST_NOT_AVAIL, OPT_CARD_NOT_AVAIL, OPT_SIZE_NOT_AVAIL, OPT_COST_NOT_AVAIL)
		if this.offset != nil && iscan3.HasEarlyOffset() {
			offset = plan.NewOffset(this.offset, OPT_COST_NOT_AVAIL, OPT_CARD_NOT_AVAIL, OPT_SIZE_NOT_AVAIL, OPT_COST_NOT_AVAIL)
		}
		if useCBO {
			var nlimit, noffset int64
			if this.limit != nil {
				nlimit, _ = base.GetStaticInt(this.limit)
			}
			if this.offset != nil && iscan3.HasEarlyOffset() {
				noffset, _ = base.GetStaticInt(this.offset)
			}
			scost, scard, ssize, sfrCost := getSortCost(size, len(this.order.Terms()), cardinality, nlimit, noffset)
			if scost > 0.0 && scard > 0.0 && ssize > 0.0 && sfrCost > 0.0 {
				cost += scost
				cardinality = scard
				size = ssize
				frCost += sfrCost
			} else {
				useCBO = false
				cost, cardinality, size, frCost = OPT_COST_NOT_AVAIL, OPT_CARD_NOT_AVAIL, OPT_SIZE_NOT_AVAIL, OPT_COST_NOT_AVAIL
			}
		}
	}

	orderOp := plan.NewOrder(order, this.partialSortTermCount, offset, limit, cost, cardinality, size, frCost, true, true)
	orderOp.SetEarlyOrder()
	this.addChildren(orderOp)
	this.setBuilderFlag(BUILDER_HAS_EARLY_ORDER)

	this.maxParallelism = 1

	if iscan3.HasEarlyOffset() && offset == nil {
		offsetOp, err := this.buildEarlyOffset(orderOp, useCBO)
		this.resetLimit()
		return offsetOp, err
	}

	if offset == nil {
		this.resetOffsetLimit()
	} else {
		this.resetLimit()
	}
	return orderOp, nil
}

func (this *builder) buildEarlyLimit(lastOp plan.Operator, useCBO, offsetHandled bool) (
	plan.Operator, error) {

	if this.limit == nil {
		return nil, errors.NewPlanInternalError("buildEarlyLimit: early limit without expected limit information")
	}
	cost, cardinality, size, frCost := lastOp.Cost(), lastOp.Cardinality(), lastOp.Size(), lastOp.FrCost()
	if useCBO {
		nlimit, _ := base.GetStaticInt(this.limit)
		if this.offset != nil && !offsetHandled {
			noffset, _ := base.GetStaticInt(this.offset)
			if noffset > 0 {
				nlimit += noffset
			}
		}
		cost, cardinality, size, frCost = getLimitCost(lastOp, nlimit, -1)
	}
	limitOp := plan.NewLimit(this.limit, cost, cardinality, size, frCost)
	this.addChildren(limitOp)
	return limitOp, nil
}

func (this *builder) buildEarlyOffset(lastOp plan.Operator, useCBO bool) (
	plan.Operator, error) {

	if this.offset == nil {
		return nil, errors.NewPlanInternalError("buildEarlyOffset: early offset without expected offset information")
	}
	cost, cardinality, size, frCost := lastOp.Cost(), lastOp.Cardinality(), lastOp.Size(), lastOp.FrCost()
	if useCBO {
		noffset, _ := base.GetStaticInt(this.offset)
		cost, cardinality, size, frCost = getOffsetCost(lastOp, noffset)
	}
	offsetOp := plan.NewOffset(this.offset, cost, cardinality, size, frCost)
	this.addChildren(offsetOp)
	return offsetOp, nil
}

func (this *builder) checkEarlyProjection(projection *algebra.Projection) error {
	if this.cover == nil {
		// only for SELECT statements, and covering has not been turned off
		return nil
	}
	for _, keyspace := range this.baseKeyspaces {
		if ksTerm, ok := keyspace.Node().(*algebra.KeyspaceTerm); ok {
			// only KeyspaceTerm

			// Currently early projection is supported for:
			//  - primary term, which includes:
			//     - single keyspace query
			//     - primary (first) term in legacy join/nest query
			//     - primary (first) term in ANSI join/nest query
			//  - ANSI JOIN term
			//     - right-hand side of ANSI join
			//
			// Note that this excludes:
			//  - right-hand side of legacy join/nest
			//  - right-hand side of ANSI nest (full document required)
			//  - right-hand side of unnest (not a keyspaceTerm, excluded above)

			if !keyspace.IsPrimaryTerm() && !ksTerm.IsAnsiJoin() {
				continue
			}

			xattrs, err := this.GetSubPaths(ksTerm, ksTerm.Alias())
			if err != nil {
				return err
			}
			if len(xattrs) > 0 {
				// cannot mix early projection with subdoc api currently
				continue
			}

			if projection.CheckEarlyProjection(ksTerm.Alias()) {
				ident := expression.NewIdentifier(keyspace.Name())
				names := make(map[string]bool)
				keyspaceOnly := false
				for _, expr := range this.node.Expressions() {
					if expr.EquivalentTo(ident) {
						keyspaceOnly = true
						break
					}
					expr.FieldNames(ident, names)
				}

				if keyspaceOnly || len(names) == 0 || len(names) > _MAX_EARLY_PROJECTION {
					continue
				}

				// make sure the projected fields can "cover" the query
				coverExprs := make(expression.Expressions, 0, len(names)+1)

				// disable early projection when:
				// 1. field is caseinsensitive : eg. `key`i
				// 2. top-level field in a nested-field is case-sensentive: eg. `key`i.`key2`
				skipEarlyProjection := false
				for n, caseinsensitive := range names {
					if caseinsensitive {
						skipEarlyProjection = true
						break
					}
					coverExprs = append(coverExprs, expression.NewField(ident, expression.NewFieldName(n, false)))
				}

				if skipEarlyProjection {
					continue
				}

				coverExprs = append(coverExprs, expression.NewField(expression.NewMeta(ident),
					expression.NewFieldName("id", false)))

				cover := true
				for _, expr := range this.getExprsToCover() {
					if !expression.IsCovered(expr, keyspace.Name(), coverExprs, false) {
						cover = false
						break
					}
				}

				if cover {
					keyspace.SetEarlyProjection(names)
				}
			}
		}
	}

	return nil
}

// pathNode is one node of a tree recording which dotted sub-paths of a
// top-level field a query actually touches, to arbitrary depth (e.g.
// "attrs.geo.lat"). whole=true means "this node's entire subtree is needed" --
// set for a bare reference at this depth, or a fully-specified terminal
// segment; children holds narrower requests one level down. A node ends up
// with exactly one of the two meaningfully set: setting whole clears any
// children (a bare/wider reference dominates any narrower one collected
// elsewhere), and children is only populated on a node that isn't whole.
//
// This exact shape is duplicated (not shared via import) in
// primitives/external/iceberg_scanner.go, which builds an equivalent tree by
// parsing the flattened dotted-path strings this one produces back apart --
// the two sides only agree on shape and flattening format, never on a Go type.
type pathNode struct {
	whole    bool
	children map[string]*pathNode
}

// insertPath records that segments (e.g. ["attrs", "geo", "lat"]) was
// referenced, narrowing the tree rooted at roots accordingly.
func insertPath(roots map[string]*pathNode, segments []string) {
	top := segments[0]
	node := roots[top]
	if node == nil {
		node = &pathNode{}
		roots[top] = node
	}
	if len(segments) == 1 {
		node.whole = true
		node.children = nil
		return
	}
	if node.whole {
		return // already whole; a narrower reference elsewhere can't undo that
	}
	if node.children == nil {
		node.children = make(map[string]*pathNode)
	}
	insertPath(node.children, segments[1:])
}

// flattenPathNode walks node back into the dotted-path string format
// SetEarlyProjection expects: prefix alone whenever node is whole or has no
// further children (nothing more specific is known beyond this point), else
// one entry per child, recursively.
func flattenPathNode(prefix string, node *pathNode) []string {
	if node.whole || len(node.children) == 0 {
		return []string{prefix}
	}
	var out []string
	for name, child := range node.children {
		out = append(out, flattenPathNode(prefix+"."+name, child)...)
	}
	return out
}

// collectFieldSubPaths walks expr looking for Field chains rooted at ident
// (e.g. ident.attrs, ident.attrs.geo.lat) and records each one, to whatever
// depth it resolves to, in the tree rooted at roots (keyed by top-level field
// name). See pathNode for how a node's whole/children state combines across
// multiple references to the same field.
//
// This only concerns candidate sub-column pruning for external-collection scans
// (see the external-scan block above and resolveColumnIndices/collectSubtree in
// primitives/external/iceberg_scanner.go); it does not change what FieldNames
// itself collects.
func collectFieldSubPaths(expr expression.Expression, alias string, roots map[string]*pathNode) {
	if field, ok := expr.(*expression.Field); ok {
		if segments, matched := fieldPathSegments(field, alias); matched {
			insertPath(roots, segments)
			return
		}
	}

	for _, child := range expr.Children() {
		collectFieldSubPaths(child, alias, roots)
	}
}

// fieldPathSegments returns the dotted path segments of a Field chain relative to
// alias (e.g. for d.attrs.color it returns ["attrs", "color"]) when expr resolves to
// such a chain rooted at alias. It reuses expression.PathString -- the same
// alias/path extraction primitives/external/iceberg.go's n1qlFieldPath already
// relies on for predicate pushdown -- rather than a bespoke walk, so both stay
// consistent on backtick-quoted and case-insensitive segments. matched is false
// when expr isn't a path rooted at alias at all (a different alias, or something
// PathString can't turn into a path, e.g. an array index or a non-constant
// sub-expression), letting the caller fall back to a normal child-by-child walk.
func fieldPathSegments(expr expression.Expression, alias string) (segments []string, matched bool) {
	exprAlias, path, err := expression.PathString(expr)
	if err != nil || path == "" || exprAlias != alias {
		return nil, false
	}
	// PathString wraps each segment in backticks (e.g. `attrs`.`color`); strip them
	// the same way n1qlFieldPath does, keeping "." as the segment separator.
	path = strings.ReplaceAll(path, "`", "")
	if strings.ContainsAny(path, "[]") {
		// An array-index term (e.g. d.attrs[0].color) got folded into the path --
		// PathString still resolved it, but "attrs[0]" isn't a real top-level field
		// name that anything downstream (extractTopLevelParents, resolveColumnIndices)
		// would recognize. Reject rather than emit a segment nothing will ever match,
		// even though the caller's separate FieldNames-based collection of the real
		// top-level name still safely falls back to a whole-field read either way.
		return nil, false
	}
	return strings.Split(path, "."), true
}
