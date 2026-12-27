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

func (this *subset) VisitEvery(expr *expression.Every) (any, error) {
	switch expr2 := this.expr2.(type) {
	case *expression.Every:
		if !sameElements(expr.Bindings(), expr2.Bindings()) {
			return false, nil
		}
		return this.visitCollPredicate(expr, expr2)
	default:
		// not ANY AND EVERY: EVERY is also TRUE when there are no elements
		return this.visitDefault(expr)
	}
}

// Whether both bindings go over the same elements. SubsetOf() is enough for ANY, which IN implies for WITHIN.
// It isn't for EVERY: WITHIN has more elements, and the condition may not be TRUE for those.
func sameElements(bindings, bindings2 expression.Bindings) bool {
	return bindings.SubsetOf(bindings2) && bindings2.SubsetOf(bindings)
}
