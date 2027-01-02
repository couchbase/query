//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package plan

import (
	"encoding/json"
	"testing"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/datastore/mock"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/expression/parser"
	"github.com/couchbase/query/functions/storage"
	_ "github.com/couchbase/query/parser/n1ql"
)

// MB-77081: the plan sent to the other nodes must have the arguments
func TestExecuteFunctionArguments(t *testing.T) {
	store, _ := mock.NewDatastore("mock:")
	datastore.SetDatastore(store)
	name, err := storage.MakeName([]byte(`{"type":"global","namespace":"p0","name":"f"}`))
	if err != nil {
		t.Fatalf("%v", err)
	}
	for _, args := range [][]string{
		nil,
		{"20", "3"},
		{`"tea"`, "$price", "$1", "null", "missing"},
		{"[1, {\"a\": $qty}]", "(select raw 1)", "now_str()"},
	} {
		var exprs expression.Expressions
		for _, a := range args {
			expr, er := parser.Parse(a)
			if er != nil {
				t.Fatalf("%s: %v", a, er)
			}
			exprs = append(exprs, expr)
		}
		body, er := json.Marshal(NewExecuteFunction(algebra.NewExecuteFunction(name, exprs)))
		if er != nil {
			t.Fatalf("%v: %v", args, er)
		}
		op := &ExecuteFunction{}
		if er = json.Unmarshal(body, op); er != nil {
			t.Fatalf("%s: %v", body, er)
		}
		if op.verify(nil) != nil {
			t.Errorf("%s: would be prepared again", body)
		}
		if op.Name().Key() != name.Key() || len(op.Expressions()) != len(exprs) {
			t.Fatalf("%s: got %v%v", body, op.Name().Key(), op.Expressions())
		}
		for i, expr := range exprs {
			if got := op.Expressions()[i].String(); got != expr.String() {
				t.Errorf("argument %d: got %s, expected %s", i, got, expr.String())
			}
		}
	}

	// of a version without the arguments: has to be prepared again, also after it was passed on by this version
	body := []byte(`{"#operator":"ExecuteFunction","identity":{"type":"global","namespace":"p0","name":"f"}}`)
	for i := 0; i < 2; i++ {
		op := &ExecuteFunction{}
		if er := json.Unmarshal(body, op); er != nil {
			t.Fatalf("%s: %v", body, er)
		}
		if op.verify(nil) == nil {
			t.Errorf("%s: would not be prepared again", body)
		}
		body, _ = json.Marshal(op)
	}
}
