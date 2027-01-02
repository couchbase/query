//  Copyright 2019-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package inline

import (
	goerrors "errors"
	"strings"
	"sync"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/expression/parser"
	"github.com/couchbase/query/functions"
	functionsBridge "github.com/couchbase/query/functions/bridge"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/rewrite"
	"github.com/couchbase/query/settings"
	"github.com/couchbase/query/value"
)

// Limit of nested inline UDF calls. An inline UDF that calls itself without end would otherwise overflow the stack, which can't be
// recovered from and terminates the process.
const _MAX_LEVELS = 1024

// The stack used by a call depends on how deep the expression of the body is: a body counts as one call for each of these
const _LEVEL_EXPR_DEPTH = 64

type inline struct {
}

type inlineBody struct {
	expr          expression.Expression
	varNames      []string
	text          string
	subqueryPlans *algebra.SubqueryPlans // subquery plans
	mutex         sync.RWMutex           // mutex
	levels        int                    // nested calls that a call counts as
}

func Init() {
	functions.FunctionsNewLanguage(functions.INLINE, &inline{})
}

func (this *inline) CheckAuthorize(name string, fcontext functions.Context) bool {
	if context, contextOk := fcontext.(functionsBridge.InlineUdfContext); contextOk {
		if _, _, ok := context.GetInlineUdf(name); ok {
			return false
		}
	}
	return true
}

// Returns all the queries in the inline UDF body
// If the function body: Is a subquery - return it
// If not: return all subqueries in the function body
func (this *inline) FunctionStatements(name functions.FunctionName, body functions.FunctionBody,
	context functions.Context) (interface{}, errors.Error) {
	if funcBody, ok := body.(*inlineBody); ok {
		// get plans will have all subquery plans and stored as refrence in context subquery plans
		if _, _, err := funcBody.GetPlans(name.Key(), context); err != nil {
			return nil, errors.NewInternalFunctionError(err, name.Name())
		}
	} else {
		return nil, errors.NewInternalFunctionError(goerrors.New("Wrong language being executed"), name.Name())
	}
	return nil, nil
}

func (this *inline) Execute(name functions.FunctionName, body functions.FunctionBody, modifiers functions.Modifier,
	values []value.Value, context functions.Context) (value.Value, errors.Error) {
	funcBody, ok := body.(*inlineBody)
	if !ok {
		return nil, errors.NewInternalFunctionError(goerrors.New("Wrong language being executed"), name.Name())
	}

	levels := context.IncInlineUdfDepth(funcBody.levels)
	defer context.IncInlineUdfDepth(-funcBody.levels)
	if levels-funcBody.levels >= _MAX_LEVELS || context.InlineUdfsStopped() {
		context.StopInlineUdfs()
		return nil, errors.NewFunctionNestedLimitError(name.Name())
	}

	// all subquery plans setup appropriate place
	var val value.Value
	expr, varNames, err := funcBody.GetPlans(name.Key(), context)
	if err == nil {
		var parent map[string]interface{}

		if varNames == nil {
			args := make([]value.Value, len(values))
			for i, _ := range values {
				args[i] = value.NewValue(values[i])
			}
			parent = map[string]interface{}{"args": args}
		} else {
			if len(values) != len(varNames) {
				return nil, errors.NewArgumentsMismatchError(name.Name())
			}
			parent = make(map[string]interface{}, len(values))
			for i, _ := range values {
				parent[varNames[i]] = values[i]
			}
		}

		val, err = expr.Evaluate(value.NewValue(parent), context)
	}
	if err != nil {
		if e, ok := err.(errors.Error); ok && e.Code() == errors.E_TOO_MANY_NESTED_FUNCTIONS {
			// don't add a cause for each level
			return nil, e
		}
		return nil, errors.NewFunctionExecutionError("", name.Name(), err)
	}
	return val, nil
}

func NewInlineBody(expr expression.Expression, text string) (functions.FunctionBody, errors.Error) {
	return &inlineBody{expr: expr, text: strings.TrimSuffix(text, ";"), levels: 1 + exprDepth(expr)/_LEVEL_EXPR_DEPTH}, nil
}

func exprDepth(expr expression.Expression) int {
	if _, ok := expr.(expression.Subquery); ok || expr == nil {
		return 0 // evaluated by other operators
	}
	depth := 0
	for _, child := range expr.Children() {
		if d := exprDepth(child); d > depth {
			depth = d
		}
	}
	return depth + 1
}

func (this *inlineBody) SetVarNames(vars []string) errors.Error {
	this.varNames = vars
	return setVarNames(this.expr, vars)
}

func setVarNames(expr expression.Expression, vars []string) errors.Error {
	var bindings expression.Bindings

	/* We do not have parameter values at this stage, so the binding is
	   done only to identify variables as variables and not formalize them
	   as fields. We use a dummy expression for that.
	   We also have to mark the variable as with aliases, ie predefined
	   values (which is what they are), and have the value descend to
	   children formalizers, so that subqueries is not mistakenly marked
	   as correlated
	*/
	c := expression.NewConstant("")
	if len(vars) == 0 {
		args := expression.NewSimpleBinding("args", c)
		args.SetStatic(true)
		bindings = expression.Bindings{args}
	} else {
		bindings = make(expression.Bindings, len(vars))
		i := 0
		for v, _ := range vars {
			bindings[i] = expression.NewSimpleBinding(vars[v], c)
			bindings[i].SetStatic(true)
			bindings[i].SetFuncVariable(true)
			i++
		}
	}

	f := expression.NewFunctionFormalizer("", nil)
	f.SetFuncVariable(bindings)
	_, err := expr.Accept(f)
	if err != nil {
		return errors.NewInternalFunctionError(err, "")
	}
	return nil
}

func (this *inlineBody) SetStorage(context functions.Context, path []string) errors.Error {
	return nil
}

func (this *inlineBody) Lang() functions.Language {
	return functions.INLINE
}

func (this *inlineBody) Body(object map[string]interface{}) {
	object["#language"] = "inline"
	object["expression"] = this.expr.String()
	if this.varNames != nil {
		vars := make([]value.Value, len(this.varNames))
		for v, _ := range this.varNames {
			vars[v] = value.NewValue(this.varNames[v])
		}
		object["parameters"] = vars
	}
	object["text"] = this.text
}

func (this *inlineBody) Indexable() value.Tristate {
	// a recursive function would be checked without end
	ix := !isRecursive(this.expr, make(map[string]bool)) && this.expr.Indexable()
	if ix {
		return value.TRUE
	} else {
		return value.FALSE
	}
}

// Whether evaluating the expression, other than its subqueries, can call an inline UDF that calls itself.
// seen: the functions already seen, true while their bodies are being checked
func isRecursive(expr expression.Expression, seen map[string]bool) bool {
	if _, ok := expr.(expression.Subquery); ok || expr == nil {
		return false // not indexable
	}
	if udf, ok := expr.(*expression.UserDefinedFunction); ok {
		key := udf.FunctionName().Key()
		if active, found := seen[key]; active {
			return true
		} else if !found {
			if body, ok := functions.Body(udf.FunctionName()).(*inlineBody); ok {
				seen[key] = true
				if isRecursive(body.expr, seen) {
					return true
				}
			}
			seen[key] = false
		}
	}
	for _, child := range expr.Children() {
		if isRecursive(child, seen) {
			return true
		}
	}
	return false
}

// inline only allows selects and all objects are already qualified
// both at the algebra and plan level:
// the subquery plan cache will never have conflicts for the same subquery across two Query Contexts,
// so no need to switch
func (this *inlineBody) SwitchContext() value.Tristate {
	return value.FALSE
}

func (this *inlineBody) IsExternal() bool {
	return false
}

func (this *inlineBody) Privileges() (*auth.Privileges, errors.Error) {
	subqueries, err := expression.ListSubqueries(expression.Expressions{this.expr}, false)
	if err != nil {
		return nil, errors.NewInternalFunctionError(err, "")
	}

	privileges := auth.NewPrivileges()

	for _, s := range subqueries {
		sub := s.(*algebra.Subquery)
		sp, e := sub.Select().Privileges()
		if e != nil {
			return nil, e
		}

		privileges.AddAll(sp)
	}

	privileges.AddAll(this.expr.Privileges())
	return privileges, nil
}

func (this *inlineBody) Test(name functions.FunctionName) errors.Error {
	return nil
}

func (this *inlineBody) Load(name functions.FunctionName) errors.Error {
	return nil
}

func (this *inlineBody) Unload(name functions.FunctionName) {
}

func (this *inlineBody) DeleteUdfPrepared(name functions.FunctionName) {
	// MB-75464: the entry and its saved plan stay if this fails
	if err := settings.DeleteUdfPrepared(name.Key()); err != nil {
		logging.Errorf("Error removing prepared entry for inline UDF %s: %v", name.Key(), err)
	}
}

func (this *inlineBody) Expressions() expression.Expressions {
	return expression.Expressions{this.expr}
}

// subquery plans of expression (even no subquery, palns will be empty).

func (this *inlineBody) GetSubqueryPlans(lock bool) (expression.Expression, []string, *algebra.SubqueryPlans) {
	if lock {
		this.mutex.RLock()
		defer this.mutex.RUnlock()
	}
	return this.expr, this.varNames, this.subqueryPlans
}

// Parse the body again, for a copy to plan. The subqueries need the same rewrite as a statement (named windows).
func parseBody(udfExpr expression.Expression) (expression.Expression, error) {
	expr, err := parser.ParseUdf(udfExpr.String())
	if err != nil {
		return nil, err
	}
	return rewrite.NewRewrite(rewrite.REWRITE_PHASE1).Map(expr)
}

// Generate or Setup Plans UDF when expression changed. Copy into local context by refrence once per statement execution.

func (this *inlineBody) GetPlans(udfName string, fcontext functions.Context) (expression.Expression, []string, error) {
	context, contextOk := fcontext.(functionsBridge.InlineUdfContext)
	if contextOk {
		// If UDF name already part of the context use that expression/Plans.
		// Avoids pick new udf body middle any change udf will not be picked up.
		if expr, varNames, ok := context.GetInlineUdf(udfName); ok {
			return expr, varNames, nil
		}
	} else {
		return nil, nil, errors.NewInternalFunctionError(goerrors.New("Inlineudf Context"), udfName)
	}

	var trans bool
	var err1 errors.Error
	var err error
	var expr expression.Expression

	// Get UDF subquery plans
	udfExpr, varNames, subqueryPlans := this.GetSubqueryPlans(true)
	if subqueryPlans != nil {
		expr = subqueryPlans.GetExpression(true)
		// If already present verify it
		err1, trans = context.VerifySubqueryPlans(expr, subqueryPlans, true)
	}
	if subqueryPlans == nil || err1 != nil {
		// If no plans or not valid
		this.mutex.Lock()
		if this.subqueryPlans == nil || subqueryPlans == this.subqueryPlans {
			expr, err = parseBody(udfExpr)
			if err == nil {
				err = setVarNames(expr, varNames)
			}
			if err != nil {
				this.mutex.Unlock()
				return nil, nil, err
			}
			//  Store new plan in UDF
			subqueryPlans = algebra.NewSubqueryPlans()
			err = context.SetupSubqueryPlans(udfName, expr, subqueryPlans, true, true, false)
			if err != nil {
				this.mutex.Unlock()
				return nil, nil, err
			}
			// MB-75515: the plans are for the subqueries of their expression, e.g. that of a plan stability
			// entry (see Prepared.GetUdfSubqPlans()): run that expression
			if planned := subqueryPlans.GetExpression(true); planned != nil {
				expr = planned
			}
			// reverify so that we can handle in transaction context
			// verify in lock so that metadata update will not be done in parallel
			_, trans = context.VerifySubqueryPlans(expr, subqueryPlans, true)
			this.subqueryPlans = subqueryPlans
			this.mutex.Unlock()
		} else {
			subqueryPlans = this.subqueryPlans
			expr = subqueryPlans.GetExpression(true)
			this.mutex.Unlock()
			// reverify so that we can handle in transaction context
			_, trans = context.VerifySubqueryPlans(expr, subqueryPlans, true)
		}
	}
	if trans {
		// In transaction context regenerate algebra tree
		expr, err = parseBody(udfExpr)
		if err == nil {
			err = setVarNames(expr, varNames)
		}
	}
	if err == nil {
		// Setup subquery plans for transaction or copy from UDF to context
		err = context.SetupSubqueryPlans(udfName, expr, subqueryPlans, true, false, trans)
	}
	if err == nil {
		// Store UDF information in the context
		context.SetInlineUdf(udfName, expr, varNames)
	}
	return expr, varNames, err
}
