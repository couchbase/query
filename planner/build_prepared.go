//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"time"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/plan"
	base "github.com/couchbase/query/plannerbase"
)

func BuildPrepared(stmt algebra.Statement, store, systemstore datastore.Datastore, namespace string,
	subquery, stream, forceSQBuild bool, context *PrepareContext) (*plan.Prepared, error, map[string]time.Duration) {

	// before planning, which changes the statement
	sqKeyspaces, err := subqueryKeyspaces(stmt, namespace)
	if err != nil {
		return nil, err, nil
	}

	qp, ik, err, subTimes := Build(stmt, store, systemstore, namespace, subquery, stream, forceSQBuild, context)
	if err != nil {
		return nil, err, subTimes
	}
	var subqueryPlans *algebra.SubqueryPlans
	if forceSQBuild && len(qp.Subqueries()) > 0 {
		for sq, op := range qp.Subqueries() {
			// plans for SubqueryTerm under nested-loop join are for explain only
			if qp.IsSubqueryTerm(sq) {
				continue
			}
			if subqueryPlans == nil {
				subqueryPlans = algebra.NewSubqueryPlans()
			}
			subqueryPlans.Set(sq, nil, plan.NewQueryPlan(op), nil, false)
		}
	}

	signature := stmt.Signature()
	var optimHints *algebra.OptimHints
	if stmt.OptimHints() != nil {
		optimHints = stmt.OptimHints().Copy()
	}

	// The subqueries are planned at the first execution, from the statement as the plan has it. If a transaction has changed
	// one of their keyspaces they need another plan, and so the whole statement does: see Prepared.GetTxPrepared()
	for _, ks := range sqKeyspaces {
		if ik == nil {
			ik = make(map[string]bool, len(sqKeyspaces))
		}
		ik[ks] = context.HasDeltaKeyspace(ks)
	}

	prepared := plan.NewPrepared(qp.PlanOp(), signature, ik, optimHints, subqueryPlans)
	prepared.SetTxPlan(len(context.DeltaKeyspaces()) > 0)
	return prepared, nil, subTimes
}

// Names of the keyspaces in the FROM clauses of the subqueries, at any level. Those that are read by key are left out: they
// don't need another plan
func subqueryKeyspaces(stmt algebra.Statement, namespace string) ([]string, error) {
	switch stmt.Type() {
	case "SELECT", "INSERT", "UPSERT", "UPDATE", "DELETE", "MERGE", "EXECUTE_FUNCTION":
	default:
		return nil, nil
	}

	exprs := stmt.Expressions()
	if merge, ok := stmt.(*algebra.Merge); ok {
		// not in the expressions of the statement: MERGE INTO ... USING ks USE KEYS (SELECT ...)
		if from := merge.Source().From(); from != nil {
			exprs = append(exprs[:len(exprs):len(exprs)], from.Expressions()...)
		}
	}

	subqueries, err := expression.ListSubqueries(exprs, true)
	if err != nil {
		return nil, err
	}

	var names []string
	for _, s := range subqueries {
		if subq, ok := s.(*algebra.Subquery); ok {
			names = selectKeyspaces(subq.Select(), namespace, names)
		}
	}
	return names, nil
}

func selectKeyspaces(query *algebra.Select, namespace string, names []string) []string {
	for _, subselect := range query.Subselects() {
		if subselect.From() != nil {
			names = fromKeyspaces(subselect.From(), namespace, names)
		}
	}
	return names
}

func fromKeyspaces(from algebra.FromTerm, namespace string, names []string) []string {
	switch from := from.(type) {
	case *algebra.KeyspaceTerm:
		if from.Path() == nil || from.Path().IsSystem() || from.Keys() != nil {
			return names
		}
		from.SetDefaultNamespace(namespace)
		ks, _ := base.NewBaseKeyspace(from.Alias(), from.Path(), from, 1)
		return append(names, ks.Keyspace())
	case *algebra.ExpressionTerm:
		if from.IsKeyspace() {
			return fromKeyspaces(from.KeyspaceTerm(), namespace, names)
		}
	case *algebra.SubqueryTerm:
		return selectKeyspaces(from.Subquery(), namespace, names)
	case *algebra.AnsiJoin:
		return fromKeyspaces(from.Right(), namespace, fromKeyspaces(from.Left(), namespace, names))
	case *algebra.AnsiNest:
		return fromKeyspaces(from.Right(), namespace, fromKeyspaces(from.Left(), namespace, names))
	case *algebra.IndexJoin:
		return fromKeyspaces(from.Right(), namespace, fromKeyspaces(from.Left(), namespace, names))
	case *algebra.IndexNest:
		return fromKeyspaces(from.Right(), namespace, fromKeyspaces(from.Left(), namespace, names))
	case algebra.JoinTerm: // the right side of the others is read by key
		return fromKeyspaces(from.Left(), namespace, names)
	}
	return names
}
