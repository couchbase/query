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

func (this *sarg) VisitIsValued(pred *expression.IsValued) (any, error) {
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

func (this *sarg) VisitIsNotValued(pred *expression.IsNotValued) (any, error) {
	if this.isVector {
		return nil, nil
	} else if base.SubsetOf(pred, this.key) {
		if expression.Equivalent(pred, this.key) {
			return _EXACT_SELF_SPANS, nil
		}
		return _SELF_SPANS, nil
	}

	if pred.Operand().EquivalentTo(this.key) && this.isMissing {
		// MB-38287
		// For array index key requires whole scan because indexer doesn't have info.
		if !this.isArray {
			return _NOT_VALUED_SPANS, nil
		}
		s := _WHOLE_SPANS.Copy()
		s.SetExact(false)
		return s, nil
	}

	// no spans today: IS NOT VALUED propagates neither NULL nor MISSING; kept in step with
	// sargable through keyPropagates()
	var spans SargSpans
	if propNull, propMissing := keyPropagates(pred, this.key); propNull {
		spans = _VALUED_SPANS
	} else if propMissing {
		spans = _FULL_SPANS
	}

	// keyPropagates() is false unless it depends on the key
	return spans, nil
}
