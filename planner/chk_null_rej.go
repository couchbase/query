//  Copyright 2018-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/util"
)

/*
 * Check whether an expression is null-rejecting for a particular keyspace.
 *
 * This is used for ANSI OUTER JOIN to ANSI INNER JOIN transformation, where the result
 * of an outer join may contain documents which the subservient side is MISSING (not joined),
 * however, if there exists a predicate in either the WHERE clause or an ON clause of an INNER JOIN
 * that can reject all such result documents, the outer join can be effectively converted to
 * an inner join.
 * Note in NoSQL it should really be called missing-rejecting, however null-rejecting is a
 * well-established term in SQL (since results of outer joins may contain null-extended rows),
 * we'll inherit this term.
 *
 * MB-76797: the result of visiting an expression depends on how it is used:
 *  - as a predicate (e.g. the WHERE clause, an operand of AND/OR), whether it cannot be TRUE
 *    when the keyspace is MISSING
 *  - as a value (an operand of a comparison, arithmetic, NOT, etc., see visitValue()), whether
 *    it is MISSING or NULL when the keyspace is MISSING
 * A predicate such as IS VALUED cannot be TRUE but is FALSE when the keyspace is MISSING, thus
 * e.g. (r.k IS VALUED) = FALSE is TRUE and is not null-rejecting.
 */
func nullRejExpr(chkNullRej *chkNullRej, alias string, expr expression.Expression) bool {
	chkNullRej.alias = alias
	chkNullRej.keyspaceNames = _KEYSPACE_NAMES_POOL.Get()
	defer func() {
		_KEYSPACE_NAMES_POOL.Put(chkNullRej.keyspaceNames)
		chkNullRej.keyspaceNames = nil
	}()
	chkNullRej.keyspaceNames[alias] = ""

	res, err := expr.Accept(chkNullRej)
	if err != nil {
		return false
	}

	return res.(bool)
}

type chkNullRej struct {
	alias         string
	keyspaceNames map[string]string
	value         bool // visiting an expression as a value (see above)
}

func newChkNullRej() *chkNullRej {
	return &chkNullRej{}
}

// Logic

func (this *chkNullRej) VisitAnd(expr *expression.And) (interface{}, error) {
	if this.value {
		// MISSING AND FALSE is FALSE
		return this.visitAllValues(expr.Operands())
	}

	for _, op := range expr.Operands() {
		if op == nil {
			continue
		}

		// make sure the subterm references the keyspace
		if !expression.HasKeyspaceReferences(op, this.keyspaceNames) {
			continue
		}

		res, err := op.Accept(this)
		if err != nil {
			return false, err
		}

		nullRej := res.(bool)
		if nullRej {
			return true, nil
		}
	}

	return false, nil
}

func (this *chkNullRej) VisitOr(expr *expression.Or) (interface{}, error) {
	if this.value {
		// MISSING OR TRUE is TRUE
		return this.visitAllValues(expr.Operands())
	}

	hasRef := false
	for _, op := range expr.Operands() {
		if op == nil {
			continue
		}

		// make sure the subterm references the keyspace
		if !expression.HasKeyspaceReferences(op, this.keyspaceNames) {
			return false, nil
		}

		res, err := op.Accept(this)
		if err != nil {
			return nil, err
		}

		nullRej := res.(bool)
		if !nullRej {
			return false, nil
		}
		hasRef = true
	}

	return hasRef, nil
}

// NOT is MISSING or NULL (thus not TRUE) only if its operand is MISSING or NULL
// (e.g. NOT (r.k IS VALUED) is TRUE when r is MISSING)
func (this *chkNullRej) VisitNot(expr *expression.Not) (interface{}, error) {
	return this.visitOperands(expr.Operand())
}

// visit an expression as a value: whether it is MISSING or NULL when the keyspace is MISSING
func (this *chkNullRej) visitValue(expr expression.Expression) (bool, error) {
	value := this.value
	this.value = true
	defer func() {
		this.value = value
	}()

	res, err := expr.Accept(this)
	if err != nil {
		return false, err
	}
	return res.(bool), nil
}

// the result is MISSING or NULL if any operand that references the keyspace is
// (e.g. comparison, arithmetic)
func (this *chkNullRej) visitOperands(args ...expression.Expression) (interface{}, error) {
	hasRef := false
	for _, arg := range args {
		if !expression.HasKeyspaceReferences(arg, this.keyspaceNames) {
			continue
		}

		nullRej, err := this.visitValue(arg)
		if err != nil {
			return nil, err
		}

		if !nullRej {
			return false, nil
		}
		hasRef = true
	}

	return hasRef, nil
}

// the result is MISSING or NULL only if all operands are (e.g. AND, OR)
func (this *chkNullRej) visitAllValues(args expression.Expressions) (interface{}, error) {
	for _, arg := range args {
		if arg == nil || !expression.HasKeyspaceReferences(arg, this.keyspaceNames) {
			return false, nil
		}

		nullRej, err := this.visitValue(arg)
		if err != nil {
			return nil, err
		}

		if !nullRej {
			return false, nil
		}
	}

	return len(args) > 0, nil
}

// Arithmetic

func (this *chkNullRej) VisitAdd(pred *expression.Add) (interface{}, error) {
	return this.visitOperands((pred.Operands())...)
}

func (this *chkNullRej) VisitDiv(pred *expression.Div) (interface{}, error) {
	return this.visitOperands(pred.First(), pred.Second())
}

func (this *chkNullRej) VisitMod(pred *expression.Mod) (interface{}, error) {
	return this.visitOperands(pred.First(), pred.Second())
}

func (this *chkNullRej) VisitMult(pred *expression.Mult) (interface{}, error) {
	return this.visitOperands((pred.Operands())...)
}

func (this *chkNullRej) VisitNeg(pred *expression.Neg) (interface{}, error) {
	return this.visitOperands(pred.Operand())
}

func (this *chkNullRej) VisitSub(pred *expression.Sub) (interface{}, error) {
	return this.visitOperands(pred.First(), pred.Second())
}

// Case

func (this *chkNullRej) VisitSearchedCase(pred *expression.SearchedCase) (interface{}, error) {
	return false, nil
}

func (this *chkNullRej) VisitSimpleCase(pred *expression.SimpleCase) (interface{}, error) {
	return false, nil
}

// Collection

// ANY, EVERY, ANY AND EVERY is MISSING (NULL) if the expression of any of its bindings is
// MISSING (NULL). Otherwise ANY and ANY AND EVERY is TRUE only if SATISFIES is TRUE for some
// elements, however EVERY is TRUE for an empty array. An expression of a binding that references
// the keyspace can still have elements when the keyspace is MISSING (e.g. [r.a, 0],
// IFMISSING(r.a, [])), in which case the binding variable is not necessarily MISSING.
func (this *chkNullRej) visitAnyAndEvery(coll expression.CollPredicate, every bool) (interface{}, error) {
	bindingRefs := false
	for _, binding := range coll.Bindings() {
		if _, ok := this.keyspaceNames[binding.Variable()]; ok {
			// binding variable hides the keyspace
			return false, nil
		} else if _, ok := this.keyspaceNames[binding.NameVariable()]; ok {
			return false, nil
		}

		bexpr := binding.Expression()
		if !expression.HasKeyspaceReferences(bexpr, this.keyspaceNames) {
			continue
		}
		bindingRefs = true

		nullRej, err := this.visitValue(bexpr)
		if err != nil {
			return nil, err
		}
		if nullRej {
			return true, nil
		}
	}

	if this.value || every || bindingRefs {
		return false, nil
	}

	if expression.HasKeyspaceReferences(coll.Satisfies(), this.keyspaceNames) {
		return coll.Satisfies().Accept(this)
	}

	return false, nil
}

func (this *chkNullRej) VisitAny(pred *expression.Any) (interface{}, error) {
	return this.visitAnyAndEvery(pred, false)
}

func (this *chkNullRej) VisitEvery(pred *expression.Every) (interface{}, error) {
	return this.visitAnyAndEvery(pred, true)
}

func (this *chkNullRej) VisitAnyEvery(pred *expression.AnyEvery) (interface{}, error) {
	return this.visitAnyAndEvery(pred, false)
}

func (this *chkNullRej) VisitArray(pred *expression.Array) (interface{}, error) {
	return false, nil
}

func (this *chkNullRej) VisitFirst(pred *expression.First) (interface{}, error) {
	return false, nil
}

func (this *chkNullRej) VisitObject(pred *expression.Object) (interface{}, error) {
	return false, nil
}

func (this *chkNullRej) VisitExists(pred *expression.Exists) (interface{}, error) {
	return this.visitOperands(pred.Operand())
}

/* IN, WITHIN expressions are null rejecting */
func (this *chkNullRej) VisitIn(pred *expression.In) (interface{}, error) {
	return this.visitOperands(pred.First(), pred.Second())
}

func (this *chkNullRej) VisitWithin(pred *expression.Within) (interface{}, error) {
	return this.visitOperands(pred.First(), pred.Second())
}

// Comparison

/* all relational comparison operations are null rejecting */
func (this *chkNullRej) VisitBetween(pred *expression.Between) (interface{}, error) {
	return this.visitOperands(pred.First(), pred.Second())
}

func (this *chkNullRej) VisitEq(pred *expression.Eq) (interface{}, error) {
	return this.visitOperands(pred.First(), pred.Second())
}

func (this *chkNullRej) VisitLE(pred *expression.LE) (interface{}, error) {
	return this.visitOperands(pred.First(), pred.Second())
}

func (this *chkNullRej) VisitLike(pred *expression.Like) (interface{}, error) {
	return this.visitOperands(pred.First(), pred.Second())
}

func (this *chkNullRej) VisitLT(pred *expression.LT) (interface{}, error) {
	return this.visitOperands(pred.First(), pred.Second())
}

func (this *chkNullRej) VisitIsMissing(pred *expression.IsMissing) (interface{}, error) {
	return false, nil
}

/* IS NOT MISSING is null rejecting */
func (this *chkNullRej) VisitIsNotMissing(pred *expression.IsNotMissing) (interface{}, error) {
	if this.value {
		// FALSE when the keyspace is MISSING
		return false, nil
	}
	return this.visitOperands(pred.Operand())
}

/* IS NOT NULL is null rejecting */
func (this *chkNullRej) VisitIsNotNull(pred *expression.IsNotNull) (interface{}, error) {
	if this.value {
		// FALSE when the keyspace is MISSING
		return false, nil
	}
	return this.visitOperands(pred.Operand())
}

func (this *chkNullRej) VisitIsNotValued(pred *expression.IsNotValued) (interface{}, error) {
	return false, nil
}

func (this *chkNullRej) VisitIsNull(pred *expression.IsNull) (interface{}, error) {
	return false, nil
}

/* IS VALUED is null rejecting */
func (this *chkNullRej) VisitIsValued(pred *expression.IsValued) (interface{}, error) {
	if this.value {
		// FALSE when the keyspace is MISSING
		return false, nil
	}
	return this.visitOperands(pred.Operand())
}

// Concat
func (this *chkNullRej) VisitConcat(pred *expression.Concat) (interface{}, error) {
	return this.visitOperands((pred.Operands())...)
}

// Constant
func (this *chkNullRej) VisitConstant(pred *expression.Constant) (interface{}, error) {
	return false, nil
}

// Identifier
func (this *chkNullRej) VisitIdentifier(pred *expression.Identifier) (interface{}, error) {
	_, ok := this.keyspaceNames[pred.Identifier()]
	return ok, nil
}

// Construction

func (this *chkNullRej) VisitArrayConstruct(pred *expression.ArrayConstruct) (interface{}, error) {
	return false, nil
}

func (this *chkNullRej) VisitObjectConstruct(pred *expression.ObjectConstruct) (interface{}, error) {
	return false, nil
}

// Navigation

// MISSING[i] and NULL[i] are MISSING
func (this *chkNullRej) VisitElement(pred *expression.Element) (interface{}, error) {
	return this.visitOperands(pred.First())
}

func (this *chkNullRej) VisitField(pred *expression.Field) (interface{}, error) {
	return this.visitOperands(pred.First())
}

func (this *chkNullRej) VisitFieldName(pred *expression.FieldName) (interface{}, error) {
	return false, nil
}

// MISSING[i:j] is MISSING, NULL[i:j] is NULL
func (this *chkNullRej) VisitSlice(pred *expression.Slice) (interface{}, error) {
	return this.visitOperands(pred.Operands()[0])
}

// Self
func (this *chkNullRej) VisitSelf(pred *expression.Self) (interface{}, error) {
	return false, nil
}

// Function
func (this *chkNullRej) VisitFunction(pred expression.Function) (interface{}, error) {
	operands := pred.Operands()
	switch pred.(type) {
	case *expression.Meta:
		if len(operands) == 1 {
			if id, ok := operands[0].(*expression.Identifier); ok &&
				id.Identifier() == this.alias {
				return true, nil
			}
		}
	case *expression.Split, *expression.ObjectValues, *expression.ArrayDistinct:
		// MISSING (NULL) when the first operand is MISSING (NULL)
		// (not e.g. TOKENS(), which returns an array for NULL, or ENCODE_JSON())
		if len(operands) > 0 {
			return this.visitOperands(operands[0])
		}
	}
	return false, nil
}

// Subquery
func (this *chkNullRej) VisitSubquery(pred expression.Subquery) (interface{}, error) {
	return false, nil
}

// InferUnderParenthesis
func (this *chkNullRej) VisitParenInfer(pred expression.ParenInfer) (interface{}, error) {
	return false, nil
}

// NamedParameter
func (this *chkNullRej) VisitNamedParameter(pred expression.NamedParameter) (interface{}, error) {
	return false, nil
}

// PositionalParameter
func (this *chkNullRej) VisitPositionalParameter(pred expression.PositionalParameter) (interface{}, error) {
	return false, nil
}

// Cover
func (this *chkNullRej) VisitCover(pred *expression.Cover) (interface{}, error) {
	return false, nil
}

// All
func (this *chkNullRej) VisitAll(pred *expression.All) (interface{}, error) {
	return false, nil
}

var _KEYSPACE_NAMES_POOL = util.NewStringStringPool(16)
