//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package execution

import (
	"github.com/couchbase/query/expression"
)

// MB-76686: whether the filter of a scan whose results are cached (and reused when the scan
// is executed again, e.g. on the inner side of a nested-loop join or in a correlated subquery)
// can evaluate differently on another execution, i.e. it references an identifier other than
// the scan's alias and the variables bound in the filter itself (e.g. a field or variable
// of the outer query, through a filter from the ON clause), contains a subquery, or is volatile.
// If so the scan needs to cache its results before the filter, and evaluate the filter for
// the cached results; otherwise it can cache the results that pass the filter.
//
// The filter belongs to the plan, which can be shared by concurrent executions (e.g. of a
// prepared statement), so this only reads the filter (e.g. no Mapper, which sets the children).
func filterNeedsReeval(filter expression.Expression, alias string) bool {
	if filter == nil {
		return false
	}
	if filter.HasVolatileExpr() {
		return true
	}
	return !filterIsConstant(filter, map[string]int{alias: 1})
}

type bindingExpr interface {
	expression.Expression
	Bindings() expression.Bindings
}

// whether expr only references identifiers in local (with a positive count)
func filterIsConstant(expr expression.Expression, local map[string]int) bool {
	switch expr := expr.(type) {
	case *expression.Identifier:
		return local[expr.Identifier()] > 0
	case expression.Subquery:
		return false
	case bindingExpr:
		// ARRAY, FIRST, OBJECT ... FOR, ANY, EVERY ... SATISFIES
		return collIsConstant(expr.Bindings(), expr.Children(), local)
	}
	for _, child := range expr.Children() {
		if child != nil && !filterIsConstant(child, local) {
			return false
		}
	}
	return true
}

// a collection expression (ARRAY/FIRST/OBJECT ... FOR, ANY/EVERY ... SATISFIES): the variables of
// its bindings are in scope for its children, except for the expressions of the bindings themselves,
// for which only the variables of the preceding bindings are
func collIsConstant(bindings expression.Bindings, children expression.Expressions,
	local map[string]int) bool {

	bexprs := make(map[expression.Expression]bool, len(bindings))
	for _, b := range bindings {
		bexprs[b.Expression()] = true
	}

	vars := make([]string, 0, 2*len(bindings))
	defer func() {
		for _, v := range vars {
			local[v]--
		}
	}()
	addVars := func(b *expression.Binding) {
		for _, v := range []string{b.Variable(), b.NameVariable()} {
			if v != "" {
				local[v]++
				vars = append(vars, v)
			}
		}
	}

	// the expressions of the bindings, in order
	for _, b := range bindings {
		if !filterIsConstant(b.Expression(), local) {
			return false
		}
		addVars(b)
	}

	// the other children, with all the variables of the bindings
	for _, child := range children {
		if child != nil && !bexprs[child] && !filterIsConstant(child, local) {
			return false
		}
	}
	return true
}
