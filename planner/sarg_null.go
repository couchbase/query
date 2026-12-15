//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"github.com/couchbase/query/expression"
	base "github.com/couchbase/query/plannerbase"
)

func (this *sarg) VisitIsNull(pred *expression.IsNull) (any, error) {
	if this.isVector {
		return nil, nil
	} else if base.SubsetOf(pred, this.key) {
		if expression.Equivalent(pred, this.key) {
			return _EXACT_SELF_SPANS, nil
		}
		return _SELF_SPANS, nil
	}

	if pred.Operand().EquivalentTo(this.key) {
		return _NULL_SPANS, nil
	}

	var spans SargSpans
	if _, propMissing := keyPropagates(pred.Operand(), this.key); propMissing {
		spans = _FULL_SPANS
	}

	// keyPropagates() is false unless it depends on the key
	return spans, nil
}

func (this *sarg) VisitIsNotNull(pred *expression.IsNotNull) (any, error) {
	if this.isVector {
		return nil, nil
	} else if base.SubsetOf(pred, this.key) {
		if expression.Equivalent(pred, this.key) {
			return _EXACT_SELF_SPANS, nil
		}
		return _SELF_SPANS, nil
	}

	if pred.Operand().EquivalentTo(this.key) {
		return _EXACT_VALUED_SPANS, nil
	}

	var spans SargSpans
	if propNull, propMissing := keyPropagates(pred.Operand(), this.key); propNull {
		spans = _VALUED_SPANS
	} else if propMissing {
		spans = _FULL_SPANS
	}

	// keyPropagates() is false unless it depends on the key
	return spans, nil
}
