//  Copyright 2019-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package plan

import (
	"encoding/json"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/expression/parser"
	"github.com/couchbase/query/functions"
	"github.com/couchbase/query/functions/storage"
)

// Execute function
type ExecuteFunction struct {
	ddl
	name    functions.FunctionName
	exprs   expression.Expressions
	noExprs bool // a plan of an older version, which lacks the arguments
}

func NewExecuteFunction(node *algebra.ExecuteFunction) *ExecuteFunction {
	return &ExecuteFunction{
		name:  node.Name(),
		exprs: node.Expressions(),
	}
}

func (this *ExecuteFunction) Name() functions.FunctionName {
	return this.name
}

func (this *ExecuteFunction) Expressions() expression.Expressions {
	return this.exprs
}

func (this *ExecuteFunction) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitExecuteFunction(this)
}

func (this *ExecuteFunction) New() Operator {
	return &ExecuteFunction{}
}

func (this *ExecuteFunction) MarshalJSON() ([]byte, error) {
	return json.Marshal(this.MarshalBase(nil))
}

func (this *ExecuteFunction) MarshalBase(f func(map[string]interface{})) map[string]interface{} {
	r := map[string]interface{}{"#operator": "ExecuteFunction"}
	identity := make(map[string]interface{})
	this.name.Signature(identity)
	r["identity"] = identity

	// also without arguments, see verify()
	if !this.noExprs {
		exprs := make([]string, len(this.exprs))
		for i, expr := range this.exprs {
			exprs[i] = expression.NewStringer().Visit(expr)
		}
		r["expressions"] = exprs
	}

	if f != nil {
		f(r)
	}
	return r
}

func (this *ExecuteFunction) UnmarshalJSON(bytes []byte) error {
	var _unmarshalled struct {
		_           string          `json:"#operator"`
		Identity    json.RawMessage `json:"identity"`
		Expressions []string        `json:"expressions"`
	}

	err := json.Unmarshal(bytes, &_unmarshalled)
	if err != nil {
		return err
	}

	this.name, err = storage.MakeName(_unmarshalled.Identity)
	if err != nil {
		return err
	}

	this.noExprs = _unmarshalled.Expressions == nil
	if len(_unmarshalled.Expressions) > 0 {
		this.exprs = make(expression.Expressions, len(_unmarshalled.Expressions))
		for i, expr := range _unmarshalled.Expressions {
			this.exprs[i], err = parser.Parse(expr)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// MB-77081: prepare the statement again if the plan is from a version that didn't write the arguments
func (this *ExecuteFunction) verify(prepared *Prepared) errors.Error {
	if this.noExprs {
		return errors.NewPlanVerificationError("The plan doesn't have the arguments of the function", nil)
	}
	return nil
}
