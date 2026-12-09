//  Copyright 2020-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

/*
Flatten nested ORs, leave out duplicate terms and fold constant terms. The OR is taken as
a condition: a NULL or MISSING constant term is left out, as if it were FALSE.
*/
func FlattenOr(or *Or) (*Or, bool) {
	return flattenOr(or, false)
}

/*
Flatten nested ANDs, leave out duplicate terms and fold constant terms. The AND is taken as
a condition: a NULL or MISSING constant term makes it FALSE.
*/
func FlattenAnd(and *And) (*And, bool) {
	return flattenAnd(and, false)
}

/*
As FlattenOr, for an OR whose value is used (e.g. under IS NULL) and not only whether it
is TRUE: only a boolean constant term is folded, a NULL or MISSING one is kept.
*/
func FlattenOrValue(or *Or) (*Or, bool) {
	return flattenOr(or, true)
}

/*
As FlattenAnd, for an AND whose value is used (e.g. under IS NULL) and not only whether it
is TRUE: only a boolean constant term is folded, a NULL or MISSING one is kept.
*/
func FlattenAndValue(and *And) (*And, bool) {
	return flattenAnd(and, true)
}

func flattenOr(or *Or, keepUnknown bool) (*Or, bool) {
	length, flatten, truth := orLength(or, keepUnknown)
	if !flatten || truth {
		return or, truth
	}

	buffer := make(Expressions, 0, length)
	terms := _STRING_BOOL_POOL.Get()
	buffer = orTerms(or, buffer, terms, keepUnknown)
	_STRING_BOOL_POOL.Put(terms)

	return NewOr(buffer...), false
}

func flattenAnd(and *And, keepUnknown bool) (*And, bool) {
	length, flatten, truth := andLength(and, keepUnknown)
	if !flatten || !truth {
		return and, truth
	}

	buffer := make(Expressions, 0, length)
	terms := _STRING_BOOL_POOL.Get()
	buffer = andTerms(and, buffer, terms)
	_STRING_BOOL_POOL.Put(terms)

	return NewAnd(buffer...), true
}

func FlattenOrNoDedup(or *Or) (*Or, bool) {
	length, flatten, truth := orLength(or, false)
	if !flatten || truth {
		return or, truth
	}

	buffer := make(Expressions, 0, length)
	buffer = orTerms(or, buffer, nil, false)

	return NewOr(buffer...), false
}

func FlattenAndNoDedup(and *And) (*And, bool) {
	length, flatten, truth := andLength(and, false)
	if !flatten || !truth {
		return and, truth
	}

	buffer := make(Expressions, 0, length)
	buffer = andTerms(and, buffer, nil)

	return NewAnd(buffer...), true
}

// isUnknown tells whether a constant term is NULL or MISSING (or anything else not boolean)
// that is kept when keepUnknown is set
func isUnknown(val value.Value, keepUnknown bool) bool {
	return keepUnknown && val.Type() != value.BOOLEAN
}

func orLength(or *Or, keepUnknown bool) (length int, flatten, truth bool) {
	l := 0
	for _, op := range or.Operands() {
		switch op := op.(type) {
		case *Or:
			l, _, truth = orLength(op, keepUnknown)
			if truth {
				return
			}
			length += l
			flatten = true
		default:
			val := op.Value()
			if val != nil && !isUnknown(val, keepUnknown) {
				if val.Truth() {
					truth = true
					return
				}
				flatten = true
			} else {
				length++
			}
		}
	}

	return
}

func andLength(and *And, keepUnknown bool) (length int, flatten, truth bool) {
	truth = true
	l := 0
	for _, op := range and.Operands() {
		switch op := op.(type) {
		case *And:
			l, _, truth = andLength(op, keepUnknown)
			if !truth {
				return
			}
			length += l
			flatten = true
		default:
			val := op.Value()
			if val != nil && !isUnknown(val, keepUnknown) {
				if !val.Truth() {
					truth = false
					return
				}
				flatten = true
			} else {
				length++
			}
		}
	}

	return
}

// andTerms needs no keepUnknown: it keeps a NULL or MISSING term, since andLength has
// already returned FALSE for one unless it is to be kept
func orTerms(or *Or, buffer Expressions, terms map[string]bool, keepUnknown bool) Expressions {
	for _, op := range or.Operands() {
		switch op := op.(type) {
		case *Or:
			buffer = orTerms(op, buffer, terms, keepUnknown)
		default:
			val := op.Value()
			if val == nil || val.Truth() || isUnknown(val, keepUnknown) {
				if terms == nil {
					buffer = append(buffer, op)
				} else {
					str := op.String()
					if _, found := terms[str]; !found {
						terms[str] = true
						buffer = append(buffer, op)
					}
				}
			}
		}
	}

	return buffer
}

func andTerms(and *And, buffer Expressions, terms map[string]bool) Expressions {
	for _, op := range and.Operands() {
		switch op := op.(type) {
		case *And:
			buffer = andTerms(op, buffer, terms)
		default:
			val := op.Value()
			if val == nil || !val.Truth() {
				if terms == nil {
					buffer = append(buffer, op)
				} else {
					str := op.String()
					if _, found := terms[str]; !found {
						terms[str] = true
						buffer = append(buffer, op)
					}
				}
			}
		}
	}

	return buffer
}

var _STRING_BOOL_POOL = util.NewMapPool[string, bool](32)
