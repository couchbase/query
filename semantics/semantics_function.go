//  Copyright 2019-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package semantics

import (
	"fmt"
	"strings"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/expression/search"
)

func (this *SemChecker) VisitFunction(expr expression.Function) (interface{}, error) {
	switch nexpr := expr.(type) {
	case algebra.Aggregate:
		if err := this.visitAggregateFunction(nexpr); err != nil {
			return expr, err
		}
		// includes the FILTER and OVER clauses
		return expr, this.checkSearchPosition(expr.Children()...)
	case *search.Search:
		return expr, this.visitSearchFunction(nexpr)
	case *expression.Advisor:
		if err := this.visitAdvisorFunction(nexpr); err != nil {
			return expr, err
		}
		return expr, this.checkSearchPosition(expr.Children()...)
	case *expression.TimeSeries, *expression.VectorDistance:
		if ve, ok := nexpr.(interface{ ValidOperands() error }); ok {
			err := ve.ValidOperands()
			if err != nil {
				return expr, errors.NewSemanticsWithCauseError(err,
					fmt.Sprintf("%s() function operands are invalid.", strings.ToUpper(nexpr.Name())))
			}
		} else {
			return expr, errors.NewSemanticsInternalError(
				fmt.Sprintf("%s() function does not have ValidOperands() function.",
					strings.ToUpper(nexpr.Name())))
		}
		return expr, this.checkSearchPosition(expr.Children()...)
	case *expression.FlattenKeys:
		if this.stmtType != "CREATE_INDEX" && this.stmtType != "UPDATE_STATISTICS" {
			return expr, errors.NewFlattenKeys(nexpr.String(), nexpr.ErrorContext())
		}
		/*	case *expression.UserDefinedFunction:
			if this.hasSemFlag(_SEM_TRANSACTION) {
				return expr, errors.NewTranFunctionNotSupportedError(nexpr.Name())
			}
		*/
	case *expression.SequenceOperation:
		if !nexpr.IsNameValid() {
			return expr, errors.NewSequenceError(errors.E_SEQUENCE_NAME_PARTS, nexpr.FullName(), nexpr.ErrorContext())
		}
		if this.hasSemFlag(_SEM_WHERE | _SEM_ON) {
			return nil, errors.NewSemanticsError(nil, "Sequence operations are not allowed in WHERE/ON clauses")
		}
	}
	return expr, expr.MapChildren(this)
}

/*
Only checks for SEARCH() outside of WHERE/ON, including in subqueries. For functions whose arguments are not otherwise checked.
*/
func (this *SemChecker) checkSearchPosition(exprs ...expression.Expression) error {
	for _, expr := range exprs {
		var err error
		switch expr := expr.(type) {
		case nil:
			continue
		case *search.Search:
			if !this.hasSemFlag(_SEM_WHERE | _SEM_ON) {
				err = this.visitSearchFunction(expr)
			}
		case *algebra.Subquery:
			err = this.checkSearchPositionSelect(expr.Select())
		default:
			err = this.checkSearchPosition(expr.Children()...)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (this *SemChecker) checkSearchPositionSelect(node *algebra.Select) error {
	saveSemFlag := this.semFlag
	defer func() { this.semFlag = saveSemFlag }()
	this.unsetSemFlag(_SEM_WHERE | _SEM_ON)

	exprs := expression.Expressions{node.Limit(), node.Offset()}
	if node.With() != nil {
		exprs = append(exprs, node.With().Expressions()...)
	}
	if node.Order() != nil {
		exprs = append(exprs, node.Order().Expressions()...)
	}
	if err := this.checkSearchPosition(exprs...); err != nil {
		return err
	}
	return this.checkSearchPositionSubresult(node.Subresult())
}

func (this *SemChecker) checkSearchPositionSubresult(node algebra.Subresult) error {
	switch node := node.(type) {
	case *algebra.Subselect:
		if err := this.checkSearchPositionFrom(node.From()); err != nil {
			return err
		}
		if err := this.checkSearchPositionIn(_SEM_WHERE, node.Where()); err != nil {
			return err
		}

		var exprs expression.Expressions
		if node.Let() != nil {
			exprs = append(exprs, node.Let().Expressions()...)
		}
		if node.Group() != nil {
			exprs = append(exprs, node.Group().Expressions()...)
		}
		exprs = append(exprs, node.Projection().Expressions()...)
		exprs = append(exprs, node.Projection().Exclude()...)
		return this.checkSearchPosition(exprs...)
	case *algebra.SelectTerm:
		return this.checkSearchPositionSelect(node.Select())
	case interface {
		First() algebra.Subresult
		Second() algebra.Subresult
	}:
		if err := this.checkSearchPositionSubresult(node.First()); err != nil {
			return err
		}
		return this.checkSearchPositionSubresult(node.Second())
	}
	return nil
}

func (this *SemChecker) checkSearchPositionFrom(node algebra.FromTerm) error {
	if node == nil {
		return nil
	}

	if join, ok := node.(algebra.JoinTerm); ok {
		if err := this.checkSearchPositionFrom(join.Left()); err != nil {
			return err
		}
	}

	switch node := node.(type) {
	case *algebra.SubqueryTerm:
		return this.checkSearchPositionSelect(node.Subquery())
	case *algebra.Unnest:
		return this.checkSearchPosition(node.Expression())
	case interface {
		Right() algebra.SimpleFromTerm
		Onclause() expression.Expression
	}: // ANSI JOIN, ANSI NEST
		if err := this.checkSearchPositionFrom(node.Right()); err != nil {
			return err
		}
		return this.checkSearchPositionIn(_SEM_ON, node.Onclause())
	case interface{ Right() *algebra.KeyspaceTerm }: // non ANSI JOIN, NEST
		return this.checkSearchPosition(node.Right().Expressions()...)
	default:
		return this.checkSearchPosition(node.Expressions()...)
	}
}

func (this *SemChecker) checkSearchPositionIn(flag uint32, expr expression.Expression) error {
	this.setSemFlag(flag)
	defer this.unsetSemFlag(flag)
	return this.checkSearchPosition(expr)
}

func (this *SemChecker) visitSearchFunction(search *search.Search) (err error) {
	fnName := strings.ToUpper(search.Name()) + "() function"

	if !this.hasSemFlag(_SEM_WHERE | _SEM_ON) {
		return errors.NewSemanticsError(nil,
			fmt.Sprintf("%s is allowed in WHERE/ON clause(s) only.", fnName))
	}

	if err := search.ValidOperands(); err != nil {
		return errors.NewSemanticsError(err, fmt.Sprintf("%s operands are invalid.", fnName))
	}

	return nil
}

func (this *SemChecker) visitAdvisorFunction(advisor *expression.Advisor) (err error) {
	if !this.hasSemFlag(_SEM_ENTERPRISE) {
		return errors.NewEnterpriseFeature("Advisor Function", "semantics.visit_advisor_function")
	}

	if !this.hasSemFlag(_SEM_PROJECTION) {
		return errors.NewAdvisorProjOnly()
	}

	if this.hasSemFlag(_SEM_TRANSACTION) {
		return errors.NewTranFunctionNotSupportedError(advisor.Name())
	}

	this.setSemFlag(_SEM_ADVISOR_FUNC)
	return nil
}

func (this *SemChecker) VisitAll(expr *expression.All) (interface{}, error) {

	if this.stmtType != "CREATE_INDEX" && this.stmtType != "UPDATE_STATISTICS" {
		return expr, errors.NewAllDistinctNotAllowed(expr.String(), expr.ErrorContext())
	}
	return expr, expr.MapChildren(this)
}
