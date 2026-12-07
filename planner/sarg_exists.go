//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/expression"
)

/*
existsSubqueryRequiresKey checks whether a (positive) EXISTS on a correlated subquery can only
be true when the (outer) index key is not MISSING (propMissing) or neither NULL nor MISSING
(propNull), e.g. for an index on l.k:

	EXISTS (SELECT 1 FROM r WHERE r.k = l.k)

A subquery evaluates to an array, never to MISSING or NULL because of an outer reference
(MB-76095), so the generic PropagatesNull()/PropagatesMissing() check does not apply to
EXISTS on a subquery. Instead, EXISTS is true only if the subquery returns at least one row,
and every row of a plain subselect must satisfy its WHERE clause. If that WHERE clause can
only be TRUE when the index key is not NULL/MISSING (not MISSING), see termRequiresKey(), a
NULL or MISSING (MISSING) index key makes the subquery empty and EXISTS false.

This is restricted to (conservative; anything else returns false, false):
  - a subquery correlated with a keyspace referenced by the index key
  - a single subselect (no UNION/INTERSECT/EXCEPT)
  - no aggregates without GROUP BY (e.g. SELECT COUNT(*) always returns one row)
  - the subselect's WHERE clause (ON clauses are not considered)

NOT EXISTS must not use this: sarg/sargable visit NOT via visitDefault(), not VisitExists().
*/
func existsSubqueryRequiresKey(pred *expression.Exists, key expression.Expression) (
	propNull, propMissing bool) {

	subq, ok := pred.Operand().(*algebra.Subquery)
	if !ok || !subq.IsCorrelated() {
		return
	}

	// the subquery must be correlated with a keyspace the index key references
	correlated := make(map[string]string, len(subq.GetCorrelation()))
	for alias, _ := range subq.GetCorrelation() {
		correlated[alias] = alias
	}
	if !expression.HasKeyspaceReferences(key, correlated) {
		return
	}

	sel := subq.Select()
	subselect, ok := sel.Subresult().(*algebra.Subselect)
	if !ok || subselect.Where() == nil {
		return
	}

	// aggregates without GROUP BY produce a row even when no document qualifies
	if group := subselect.Group(); group == nil || len(group.By()) == 0 {
		aggs, _, err := allAggregates(subselect, sel.Order())
		if err != nil || len(aggs) > 0 {
			return
		}
	}

	return termRequiresKey(subselect.Where(), key)
}

/*
termRequiresKey checks whether a predicate can only be TRUE when the index key is not
MISSING (propMissing) or neither NULL nor MISSING (propNull).

AND, OR and NOT are handled explicitly: they don't override PropagatesNull()/
PropagatesMissing(), and the default implementation is wrong for them (e.g. NULL OR TRUE is
TRUE). An AND term requires the key if any operand does; an OR term only if all operands do.
NOT is only considered on a non-logical operand. Other conditional expressions (CASE,
IFMISSING, ...) report false from PropagatesNull()/PropagatesMissing().
*/
func termRequiresKey(term, key expression.Expression) (propNull, propMissing bool) {
	switch term := term.(type) {
	case *expression.And:
		for _, op := range term.Operands() {
			opNull, opMissing := termRequiresKey(op, key)
			if opNull {
				return true, false
			}
			propMissing = propMissing || opMissing
		}
		return
	case *expression.Or:
		propNull, propMissing = true, true
		for _, op := range term.Operands() {
			opNull, opMissing := termRequiresKey(op, key)
			if !opNull && !opMissing {
				return false, false
			}
			propNull = propNull && opNull
		}
		if propNull {
			propMissing = false
		}
		return
	case *expression.Not:
		switch term.Operand().(type) {
		case *expression.And, *expression.Or, *expression.Not:
			return false, false
		}
		return termRequiresKey(term.Operand(), key)
	}

	if term == nil || !term.DependsOn(key) {
		return false, false
	}
	if term.PropagatesNull() {
		return true, false
	}
	return false, term.PropagatesMissing()
}
