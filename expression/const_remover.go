//  Copyright 2022-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

func RemoveConstants(expr Expression) (Expression, error) {
	switch expr := expr.(type) {
	case *And, *Or, *Between:
		// continue below
	case nil:
		return expr, nil
	default:
		val := expr.Value()
		if val != nil {
			if val.Truth() {
				return TRUE_EXPR, nil
			} else {
				return FALSE_EXPR, nil
			}
		}
		return expr, nil
	}

	consRemover := newConstRemover()
	return consRemover.Map(expr.Copy())
}

type constRemover struct {
	MapperBase
}

func newConstRemover() *constRemover {
	rv := &constRemover{}

	rv.SetMapper(rv)
	return rv
}

func (this *constRemover) VisitAnd(expr *And) (interface{}, error) {
	operands := expr.Operands()
	terms := make(Expressions, 0, len(operands))
	for _, op := range operands {
		term, err := this.mapTerm(op)
		if err != nil {
			return MISSING_EXPR, err
		}
		val := term.Value()
		if val != nil {
			if !val.Truth() {
				return FALSE_EXPR, nil
			}
		} else {
			terms = append(terms, term)
		}
	}
	if len(terms) == 0 {
		return TRUE_EXPR, nil
	} else if len(terms) == 1 {
		return terms[0], nil
	}
	return NewAnd(terms...), nil
}

func (this *constRemover) VisitOr(expr *Or) (interface{}, error) {
	operands := expr.Operands()
	terms := make(Expressions, 0, len(operands))
	for _, op := range operands {
		term, err := this.mapTerm(op)
		if err != nil {
			return MISSING_EXPR, err
		}
		val := term.Value()
		if val != nil {
			if val.Truth() {
				return TRUE_EXPR, nil
			}
		} else {
			terms = append(terms, term)
		}
	}
	if len(terms) == 0 {
		return FALSE_EXPR, nil
	} else if len(terms) == 1 {
		return terms[0], nil
	}
	return NewOr(terms...), nil
}

// Only an AND, OR or BETWEEN term is itself a condition: NULL or MISSING is not FALSE in
// any other expression (e.g. under NOT or IS NULL), so do not fold below it
func (this *constRemover) mapTerm(op Expression) (Expression, error) {
	switch op.(type) {
	case *And, *Or, *Between:
		return this.Map(op)
	}
	return op, nil
}

/*
MB-76062: x BETWEEN lo AND hi is (x >= lo) AND (x <= hi), so as a condition it is FALSE if
either comparison is a constant that is not TRUE, as in 0 BETWEEN t.a AND -3. Fold it, as
VisitAnd() folds the comparisons written out, so that the WHERE clause is known to be FALSE
and the plan is an empty ValueScan rather than a scan of every document. Only called where
the BETWEEN is a condition (see mapTerm()): NULL or MISSING is not FALSE anywhere else.
*/
func (this *constRemover) VisitBetween(expr *Between) (interface{}, error) {
	for _, cmp := range []Expression{NewGE(expr.First(), expr.Second()), NewLE(expr.First(), expr.Third())} {
		if val := cmp.Value(); val != nil && !val.Truth() {
			return FALSE_EXPR, nil
		}
	}
	return expr, nil
}
