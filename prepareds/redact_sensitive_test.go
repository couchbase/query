//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package prepareds

import (
	"fmt"
	"strings"
	"testing"
)

// the secrets are in the text, the plan and the encoded plan
func TestRedactSensitive(t *testing.T) {
	for _, tc := range []struct {
		reqType   string
		text      string
		sensitive bool
	}{
		{"CREATE_CREDENTIALSTORE", `PREPARE p AS CREATE CREDENTIALSTORE c WITH {"key":"secret"}`, true},
		{"ALTER_USER", `PREPARE p AS ALTER USER u PASSWORD 'secret'`, true},
		{"SELECT", `PREPARE p AS SELECT 'secret'`, false},
		// the words are in a string or a comment
		{"SELECT", `PREPARE p AS SELECT * FROM b WHERE event = "create user"`, false},
		{"UPDATE", `PREPARE p AS UPDATE b SET a = 1 /* alter user */`, false},
		// a statement with its secret in a string
		{"SELECT", `PREPARE p AS SELECT f("ALTER USER u PASSWORD 'secret'")`, true},
		{"SELECT", `PREPARE p AS SELECT f('create credentialstore c with {"key":"secret"}')`, true},
		{"SELECT", `PREPARE p AS SELECT f("ALTER USER u\nPASSWORD 'secret'")`, true},
		{"SELECT", `PREPARE p AS SELECT f("x;\nALTER\nUSER u PASSWORD\n'secret'")`, true},
		{"SELECT", `PREPARE p AS SELECT f("ALTER USER u PASSWORD /* c */ 'secret'")`, true},
		{"SELECT", `PREPARE p AS SELECT f("ALTER USER u PASSWORD \u0027secret\u0027")`, true},
		{"SELECT", `PREPARE p AS SELECT f("ALTER USER u PASSWORD $1", "secret")`, true},
		{"SELECT", `PREPARE p AS SELECT f("CREATE CREDENTIALSTORE c WITH $1", ["secret"])`, true},
		{"CREATE_FUNCTION", `PREPARE p AS CREATE FUNCTION f() LANGUAGE JAVASCRIPT AS ` +
			`"function f() {\n ALTER USER u\nPASSWORD 'secret';}"`, true},
		{"EXECUTE_FUNCTION", `PREPARE p AS EXECUTE FUNCTION f("ALTER USER u PASSWORD 'secret'")`, true},
		{"EXPLAIN", `PREPARE p AS EXPLAIN SELECT f("ALTER USER u PASSWORD 'secret'")`, true},
		// from a node of an older version
		{"", `PREPARE p AS ALTER USER u PASSWORD 'secret'`, true},
		{"", `PREPARE p AS SELECT 'secret'`, false},
	} {
		doc := map[string]any{"name": "p", "statement": tc.text, "sanitized_statement": "secret", "encoded_plan": "secret",
			"plan": map[string]any{"with": "secret"}, "txPlans": "secret", "subqueryPlans": "secret"}
		RedactSensitive(doc, tc.reqType, tc.text, false)
		if strings.Contains(fmt.Sprint(doc), "secret") == tc.sensitive {
			t.Errorf("%s: got %v", tc.text, doc)
		}
	}
}
