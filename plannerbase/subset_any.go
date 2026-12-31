//  Copyright 2016-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package plannerbase

import (
	"github.com/couchbase/query/expression"
)

func (this *subset) VisitAny(expr *expression.Any) (interface{}, error) {
	switch expr2 := this.expr2.(type) {
	case *expression.Any:
		if len(expr.Bindings()) > 1 && !sameElements(expr.Bindings(), expr2.Bindings()) {
			// the elements of the bindings are paired: with WITHIN there can be other pairs than with IN
			return false, nil
		}
		return this.visitCollPredicate(expr, expr2)
	default:
		return this.visitDefault(expr)
	}
}

func (this *subset) visitCollPredicate(expr, expr2 expression.CollPredicate) (
	interface{}, error) {

	if !expr.Bindings().SubsetOf(expr2.Bindings()) || expression.CapturesName(expr, expr2.Bindings()) ||
		(!expr.Bindings().EquivalentTo(expr2.Bindings()) && expression.ShadowsName(expr, expr2.Bindings())) {
		return false, nil
	}

	renamer := expression.NewRenamer(expr.Bindings(), expr2.Bindings())
	satisfies, err := renamer.Map(expr.Satisfies().Copy())
	if err != nil {
		return nil, err
	}

	return SubsetOf(satisfies, expr2.Satisfies()), nil
}
