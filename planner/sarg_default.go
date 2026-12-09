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

func (this *sarg) visitDefault(pred expression.Expression) (SargSpans, error) {
	if this.isVector {
		return nil, nil
	} else if base.SubsetOf(pred, this.key) {
		if expression.Equivalent(pred, this.key) {
			return _EXACT_SELF_SPANS, nil
		}
		return _SELF_SPANS, nil
	}

	var spans SargSpans
	if pred.PropagatesNull() {
		spans = _VALUED_SPANS
	} else if pred.PropagatesMissing() {
		spans = _FULL_SPANS
	}

	if spans != nil && pred.DependsOn(this.key) {
		return spans, nil
	}

	return nil, nil
}

/*
Spans for a predicate that depends on the index key without the key being a direct operand,
e.g. "l.k = (l.x IS NULL)" for an index on l.x. Must return spans whenever
sargable.defaultSargable() considers the predicate sargable (it propagates MISSING or NULL),
otherwise the planner fails with "Sargable index not sarged" (MB-76096).

A predicate that propagates MISSING but not NULL (e.g. via IS NULL, since MISSING IS NULL is
MISSING but NULL IS NULL is TRUE) can't be TRUE for a MISSING key, but can be for a NULL key:
use _FULL_SPANS (key IS NOT MISSING), as visitDefault() does.

A predicate that propagates NULL but not MISSING would also get _FULL_SPANS here, which
excludes MISSING keys although such a predicate can be TRUE for one. No expression does that
today (every override of PropagatesMissing() to false also overrides PropagatesNull()); if
one ever does, that case needs spans that include MISSING keys.
*/
func getDependsSpans(pred expression.Expression) (SargSpans, error) {
	propMissing := pred.PropagatesMissing()
	propNull := pred.PropagatesNull()
	if propMissing && propNull {
		return _VALUED_SPANS, nil
	} else if propNull || propMissing {
		return _FULL_SPANS, nil
	}
	return nil, nil
}
