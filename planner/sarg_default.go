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

	propNull, propMissing := keyPropagates(pred, this.key)
	if propNull {
		return _VALUED_SPANS, nil
	} else if propMissing {
		return _FULL_SPANS, nil
	}

	return nil, nil
}

/*
Spans for a predicate that depends on the index key without the key being a direct operand,
e.g. "l.k = (l.x IS NULL)" for an index on l.x. Must return spans whenever
sargable.defaultSargable() considers the predicate sargable (keyPropagates() finds it
propagates MISSING or NULL),
otherwise the planner fails with "Sargable index not sarged" (MB-76096).

A predicate that propagates MISSING but not NULL (e.g. via IS NULL, since MISSING IS NULL is
MISSING but NULL IS NULL is TRUE) can't be TRUE for a MISSING key, but can be for a NULL key:
use _FULL_SPANS (key IS NOT MISSING), as visitDefault() does.

A predicate that propagates NULL but not MISSING would also get _FULL_SPANS here, which
excludes MISSING keys although such a predicate can be TRUE for one. No expression does that
today (every override of PropagatesMissing() to false also overrides PropagatesNull()); if
one ever does, that case needs spans that include MISSING keys.
*/
func getDependsSpans(pred, key expression.Expression) (SargSpans, error) {
	propNull, propMissing := keyPropagates(pred, key)
	if propMissing && propNull {
		return _VALUED_SPANS, nil
	} else if propNull || propMissing {
		return _FULL_SPANS, nil
	}
	return nil, nil
}

/*
Whether pred is NULL (propNull) or MISSING (propMissing) whenever the index key is, i.e. it
can't be TRUE for such a key.

PropagatesNull() and PropagatesMissing() hold only if every operand, down to the leaves,
propagates. Since MB-76095 a subquery doesn't, so e.g. "k + 1 IN (subquery)" or
"NOT (k IN (subquery))" was not sargable for an index on k, though IN is MISSING (NULL) when
its first operand is, whatever its second operand is.

So follow the paths from the key instead: an expression propagates from the key if one of
its operands does, and the operator itself propagates, which is asked of a copy with every
operand that is not a constant replaced by a placeholder (an identifier, which propagates
both). The operators keep their own rules: a conditional or a collection predicate does not
propagate, nor does a subquery, also one that depends on the key (MB-76095), and IN does not
propagate NULL when its second operand may be an empty collection (MB-76036), as a
placeholder may be. An operand that depends on the key without propagating it, e.g. a
correlated subquery, neither prevents another operand from propagating, nor propagates
itself.

Whatever the default check (pred.PropagatesNull()/PropagatesMissing()) finds is kept, so
this only adds spans.
*/
func keyPropagates(pred, key expression.Expression) (propNull, propMissing bool) {
	if pred == nil || !pred.DependsOn(key) {
		return false, false
	}
	propNull, propMissing = pred.PropagatesNull(), pred.PropagatesMissing()
	if propNull && propMissing {
		return
	}
	keyNull, keyMissing := keyPaths(pred, key, newKeyPlaceholderMapper())
	return propNull || keyNull, propMissing || keyMissing
}

/*
Each expression is visited once, top down: DependsOn() is not asked of each subtree, since it
walks the whole subtree again. A subtree without a path from the key returns false from its
leaves anyway. An expression that overrides DependsOn() to be false although a child depends
on the key (a conditional, which does not propagate either, or SEARCH(), SEARCH_META() and
SEARCH_SCORE(), which may) is excluded by asking DependsOn() of its placeholder operator,
whose operands are only placeholders and constants.
*/
func keyPaths(expr, key expression.Expression, placeholderMapper *keyPlaceholderMapper) (
	propNull, propMissing bool) {
	if expr.EquivalentTo(key) {
		return true, true
	}
	if expr.Value() != nil {
		return false, false
	}
	if _, ok := expr.(expression.Subquery); ok {
		// its children are the expressions of the inner query
		return false, false
	}

	var anyNull, anyMissing bool
	for _, child := range expr.Children() {
		if child == nil {
			continue
		}
		childNull, childMissing := keyPaths(child, key, placeholderMapper)
		anyNull = anyNull || childNull
		anyMissing = anyMissing || childMissing
	}
	if !anyNull && !anyMissing {
		return false, false
	}

	op, err := keyPlaceholderOperator(expr, placeholderMapper)
	if err != nil || !op.DependsOn(placeholderMapper.placeholder) {
		return false, false
	}
	return anyNull && op.PropagatesNull(), anyMissing && op.PropagatesMissing()
}

/*
The operator of expr, with its operands replaced as placeholderMapper does. A function is
built from its constructor, without copying its operands (a deep copy of each level on the
key's path would make keyPaths() quadratic in the nesting depth); any other expression, or a
function without a constructor (a sequence operation), is copied and then mapped.
*/
func keyPlaceholderOperator(expr expression.Expression, placeholderMapper *keyPlaceholderMapper) (
	expression.Expression, error) {
	if fn, ok := expr.(expression.Function); ok && fn.Constructor() != nil {
		operands := fn.Operands()
		placeholders := make(expression.Expressions, len(operands))
		for i, operand := range operands {
			if operand == nil {
				continue
			}
			placeholder, err := placeholderMapper.Map(operand)
			if err != nil {
				return nil, err
			}
			placeholders[i] = placeholder
		}
		op := fn.Constructor()(placeholders...)
		op.BaseCopy(expr)
		return op, nil
	}

	op := expr.Copy()
	if err := op.MapChildren(placeholderMapper); err != nil {
		return nil, err
	}
	return op, nil
}

const _KEY_PLACEHOLDER = "#keyplaceholder"

type keyPlaceholderMapper struct {
	expression.MapperBase
	placeholder expression.Expression // the one placeholder it maps every operand to
}

// replaces an operand that is not a constant by a placeholder, leaving only the operator
func newKeyPlaceholderMapper() *keyPlaceholderMapper {
	rv := &keyPlaceholderMapper{placeholder: expression.NewIdentifier(_KEY_PLACEHOLDER)}
	rv.SetMapper(rv)
	rv.SetMapFunc(func(expr expression.Expression) (expression.Expression, error) {
		if expr.Value() != nil {
			return expr, nil
		}
		// shared: the operator built around it is only asked questions, then dropped
		return rv.placeholder, nil
	})
	return rv
}
