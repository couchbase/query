//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package server

import (
	"testing"

	"github.com/couchbase/query/execution"
	"github.com/couchbase/query/value"
)

type otherMethods struct {
	Request
}

type auditRequest struct {
	*BaseRequest
	otherMethods
}

type otherOutput struct {
	execution.Output
}

type auditOutput struct {
	*BaseRequest
	otherOutput
}

func (this *auditRequest) Output() execution.Output {
	return &auditOutput{BaseRequest: this.BaseRequest}
}

// MB-77115: a statement that fails before it has a plan is audited with its own type, which nothing else uses
func TestAuditType(t *testing.T) {
	r := &BaseRequest{}
	if r.EventType() != "" {
		t.Errorf("not parsed: got %v", r.EventType())
	}
	r.SetAuditType("SELECT")
	if r.EventType() != "SELECT" || r.Type() != "" {
		t.Errorf("no plan: got %v, type %v", r.EventType(), r.Type())
	}
	r.SetType("UPDATE") // EXECUTE of a prepared UPDATE
	if r.EventType() != "UPDATE" {
		t.Errorf("planned: got %v", r.EventType())
	}
}

// Statements that fail before they have a plan. EXECUTE has no audit event: it is audited as the prepared statement, if it is found.
func TestAuditTypeOfFailedStatement(t *testing.T) {
	const merge = "MERGE INTO b c USING d ON c.a = d.a WHEN MATCHED THEN DELETE WHERE c.a = NEXT VALUE FOR b.s.q"
	for text, want := range map[string]string{
		"SELEC 1":                 "",             // syntax error
		"CREATE INDEX ix ON b(a)": "CREATE_INDEX", // not allowed in a transaction
		"DROP SEQUENCE b.s.q":     "DROP_SEQUENCE",
		merge:                     "MERGE", // semantic error
		"PREPARE p AS " + merge:   "PREPARE",
		"EXPLAIN " + merge:        "EXPLAIN",
	} {
		base := &BaseRequest{}
		NewBaseRequest(base)
		base.SetStatement(text)
		base.SetNamespace("default")
		base.SetAutoPrepare(value.FALSE)
		base.SetTxId("tx")
		prepared, err := (&Server{}).getPrepared(&auditRequest{BaseRequest: base}, &execution.Context{})
		if err == nil || prepared != nil {
			t.Errorf("%s: expected an error", text)
		}
		if got := base.EventType(); got != want || base.Type() != "" {
			t.Errorf("%s: got %q, type %q, error %v", text, got, base.Type(), err)
		}
	}
}
