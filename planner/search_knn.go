//  Copyright 2026-Present Couchbase, Inc.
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
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/expression/search"
	"github.com/couchbase/query/plan"
	base "github.com/couchbase/query/plannerbase"
)

/*
SEARCH() functions with a vector search (KNN) in a plan.

A filter evaluates SEARCH() on one document at a time. For a vector search this is true for every document that has a vector,
because a single document is always one of the k nearest. So the search index must have done it, and the filter only repeats it.
*/
type knnSearches struct {
	context *PrepareContext
	filters map[string]map[string]bool // text of the queries by alias of the keyspace
	scans   map[string]map[string]bool
	err     error
}

// Each query block has its own searches: the alias can have another meaning in another block
type knnBlock struct {
	filters map[string]map[string]bool
	scans   map[string]map[string]bool
}

func (this *knnSearches) open() *knnBlock {
	rv := &knnBlock{this.filters, this.scans}
	this.filters, this.scans = nil, nil
	return rv
}

// End of the block: continue with the one around it
func (this *knnSearches) close(outer *knnBlock) {
	this.check()
	this.filters, this.scans = outer.filters, outer.scans
}

// Not the end of the block, only of a part of it
func (this *knnSearches) join(outer *knnBlock) {
	this.filters = mergeQueries(outer.filters, this.filters)
	this.scans = mergeQueries(outer.scans, this.scans)
}

func mergeQueries(to, from map[string]map[string]bool) map[string]map[string]bool {
	if len(to) == 0 {
		return from
	}
	for alias, queries := range from {
		if to[alias] == nil {
			to[alias] = queries
			continue
		}
		for query, _ := range queries {
			to[alias][query] = true
		}
	}
	return to
}

func (this *knnSearches) addFilters(exprs ...expression.Expression) {
	for _, expr := range exprs {
		if expr == nil {
			continue
		} else if s, ok := expr.(*search.Search); ok {
			if query := this.query(s.Query()); search.HasKnn(query) {
				if this.filters == nil {
					this.filters = make(map[string]map[string]bool)
				}
				addQuery(this.filters, s.KeyspaceAlias(), query)
			}
		} else if _, ok := expr.(*algebra.Subquery); !ok {
			this.addFilters(expr.Children()...)
		}
	}
}

func (this *knnSearches) addScan(scan *plan.IndexFtsSearch) {
	if query := this.query(scan.SearchInfo().Query()); search.HasKnn(query) {
		if this.scans == nil {
			this.scans = make(map[string]map[string]bool)
		}
		alias := scan.Term().Alias()
		addQuery(this.scans, alias, query)
		if scan.HasDeltaKeyspace() && this.err == nil {
			this.err = errors.NewKnnTransaction(alias)
		}
	}
}

// The predicate for the index has the values of the parameters, the filter may not
func (this *knnSearches) query(query expression.Expression) expression.Expression {
	if q, err := base.ReplaceParameters(query, this.context.NamedArgs(), this.context.PositionalArgs()); err == nil && q != nil {
		query = q
	}
	return query
}

func addQuery(queries map[string]map[string]bool, alias string, query expression.Expression) {
	if v := query.Value(); v != nil {
		query = expression.NewConstant(v)
	}
	if queries[alias] == nil {
		queries[alias] = make(map[string]bool)
	}
	queries[alias][query.String()] = true
}

func (this *knnSearches) check() error {
	if this.err != nil {
		return this.err
	}
	aliases := make([]string, 0, len(this.filters))
	for alias, queries := range this.filters {
		if len(queries) > len(this.scans[alias]) {
			aliases = append(aliases, alias)
		}
	}
	if len(aliases) > 0 {
		sort.Strings(aliases)
		this.err = errors.NewKnnSearchNotIndexed(aliases[0])
	}
	return this.err
}

/*
Vector searches in an OR, planned as a UnionScan with a scan for each term.

The filter after the fetch repeats the predicate on the documents of all scans, and there a vector search is always true:

	SEARCH(t, <knn>) OR (t.a = 1 AND t.b = 2)

If the second term only uses an index on t.b, its scan also returns documents with another t.a, and the filter doesn't remove
them. So the scan of a term must do the vector searches of the other terms itself, or evaluate all of its own term.
*/
type knnOr struct {
	alias string
	all   map[string]bool   // text of the vector searches of all terms
	terms []map[string]bool // those that must be true for the term: done by its scan
	exact []bool            // only references the keyspace: an index can evaluate all of it
	bad   bool              // vector search that isn't done by a scan, e.g. under NOT
}

func newKnnOr(this *builder, alias string, terms expression.Expressions) *knnOr {
	rv := &knnOr{alias: alias, all: make(map[string]bool)}
	for _, term := range terms {
		scanned := &knnSearches{context: this.context}
		other := &knnSearches{context: this.context}
		splitKnn(term, scanned, other)
		rv.terms = append(rv.terms, scanned.filters[alias])
		for query, _ := range scanned.filters[alias] {
			rv.all[query] = true
		}
		rv.bad = rv.bad || len(other.filters[alias]) > 0

		keyspaces, err := expression.CountKeySpaces(term, this.keyspaceNames)
		_, ok := keyspaces[alias]
		rv.exact = append(rv.exact, err == nil && ok && len(keyspaces) == 1)
	}
	return rv
}

// Separate the vector searches that must be true for the term
func splitKnn(expr expression.Expression, scanned, other *knnSearches) {
	switch expr := expr.(type) {
	case *expression.And:
		for _, op := range expr.Operands() {
			splitKnn(op, scanned, other)
		}
	case *search.Search:
		scanned.addFilters(expr)
	default:
		other.addFilters(expr)
	}
}

// exact: the scan of the term evaluates all predicates on the keyspace
func (this *knnOr) check(term int, exact bool) error {
	if this.bad {
		return errors.NewKnnSearchOr(this.alias)
	} else if !exact || !this.exact[term] {
		for query, _ := range this.all {
			if !this.terms[term][query] {
				return errors.NewKnnSearchOr(this.alias)
			}
		}
	}
	return nil
}

/*
The inner side of a nested-loop join doesn't use a search index: it would repeat the search for each document of the outer side.
A lookup join doesn't use an index at all. So only a hash join can do a vector search on its right side.
*/
func (this *builder) hasKnnSearch(alias string, onclause expression.Expression) bool {
	searches := &knnSearches{context: this.context}
	searches.addFilters(onclause)
	if baseKeyspace, ok := this.baseKeyspaces[alias]; ok {
		for _, fl := range baseKeyspace.Filters() {
			searches.addFilters(fl.FltrExpr())
		}
	}
	return len(searches.filters[alias]) > 0
}

// Only a hash join (or nest) is possible, see hasKnnSearch(). Is there one? A nested-loop hint can't be followed
func (this *builder) checkKnnHashJoin(alias, op string, hasHash bool, hashErr error,
	preferNL, inferJoinHint, indexHintError bool, baseKeyspace, leftBaseKeyspace *base.BaseKeyspace) error {

	if !hasHash {
		if hashErr != nil {
			return hashErr
		} else if this.joinEnum() {
			return errors.NewNoAnsiJoinError(alias, op)
		}
		return errors.NewKnnSearchNotIndexed(alias)
	}
	if preferNL {
		if inferJoinHint {
			leftBaseKeyspace.SetJoinHintError()
		} else {
			baseKeyspace.SetJoinHintError()
		}
	}
	if indexHintError {
		baseKeyspace.SetIndexHintError()
	}
	return nil
}
