//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

/*
Whether expr is always MISSING if operand is MISSING. PropagatesMissing() is not enough for this: many functions check an optional
argument late, and return NULL or a value although it is MISSING, e.g. TO_NUMBER(1, MISSING).
*/
func MissingWithOperand(expr, operand Expression) bool {
	if expr.EquivalentTo(operand) {
		return true
	}

	if !expr.PropagatesMissing() {
		return false
	}

	children := expr.Children()
	switch expr := expr.(type) {
	case *Add, *Sub, *Mult, *Div, *Mod, *Neg, *Concat:
		for _, child := range children {
			if MissingWithOperand(child, operand) {
				return true
			}
		}
		return false
	case *Field, *Element, *Slice:
		// the first operand
	case *FlattenKeys:
		return false
	case Function:
		if _, ok := _FUNCTIONS[expr.Name()]; !ok {
			// e.g. user-defined function
			return false
		}
	default:
		return false
	}

	return len(children) > 0 && MissingWithOperand(children[0], operand)
}
