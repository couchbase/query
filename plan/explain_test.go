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
)

// MB-76409: EXPLAIN output carries the type of the statement being explained
func TestExplainStatementType(t *testing.T) {
	// returns the marshalled EXPLAIN output and the same output decoded
	explainOutput := func(t *testing.T, e *Explain) ([]byte, map[string]interface{}) {
		b, err := e.MarshalJSON()
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var m map[string]interface{}
		if err = json.Unmarshal(b, &m); err != nil {
			t.Fatalf("unmarshal output %s: %v", b, err)
		}
		return b, m
	}

	for _, stmtType := range []string{"SELECT", "UPDATE", "CREATE_INDEX"} {
		t.Run(stmtType, func(t *testing.T) {
			e := NewExplain(NewQueryPlan(NewDiscard(-1, -1, -1, -1)), "statement text", nil, stmtType)
			b, m := explainOutput(t, e)
			if m["statementType"] != stmtType {
				t.Errorf("statementType: expected %q, got %v", stmtType, m["statementType"])
			}
			if m["text"] != "statement text" {
				t.Errorf("text: expected %q, got %v", "statement text", m["text"])
			}

			// UnmarshalJSON keeps the statement type
			var e2 Explain
			if err := e2.UnmarshalJSON(b); err != nil {
				t.Fatalf("UnmarshalJSON(%s): %v", b, err)
			}
			if e2.stmtType != stmtType {
				t.Errorf("after UnmarshalJSON: expected %q, got %q", stmtType, e2.stmtType)
			}
			if _, m2 := explainOutput(t, &e2); m2["statementType"] != stmtType {
				t.Errorf("re-marshalled statementType: expected %q, got %v", stmtType, m2["statementType"])
			}
		})
	}

	// no type, no field
	e := NewExplain(NewQueryPlan(NewDiscard(-1, -1, -1, -1)), "statement text", nil, "")
	_, m := explainOutput(t, e)
	if v, ok := m["statementType"]; ok {
		t.Errorf("empty statement type: expected no statementType, got %v", v)
	}
}
