//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package server

import (
	"strings"
	"testing"

	"github.com/couchbase/query/value"
)

// MB-77038: the audit log has the statement without passwords
func TestEventStatementRedacted(t *testing.T) {
	for _, tc := range []struct{ reqType, statement, expected string }{
		{"CREATE_USER", `CREATE USER u PASSWORD 'pw1' WITH "Name"`, `CREATE USER u PASSWORD '****' WITH "Name"`},
		{"ALTER_USER", `ALTER USER u password "p\"w2;" WITH "Name"`, `ALTER USER u password "****" WITH "Name"`},
		{"ALTER_USER", `ALTER USER u PASSWORD 'p''w3'`, `ALTER USER u PASSWORD '****'`},
		{"ALTER_USER", `ALTER USER u PASSWORD 'p\\' WITH 'it''s'`, `ALTER USER u PASSWORD '****' WITH 'it''s'`},
		{"ALTER_USER", `ALTER USER u PASSWORD $pw WITH "Name"`, `ALTER USER u PASSWORD $pw WITH "Name"`},
		{"PREPARE", `PREPARE p AS ALTER USER u PASSWORD 'pw4'`, `PREPARE p AS ALTER USER u PASSWORD '****'`},
		{"", `CREATE USER u PASSWORD 'pw5' nonsense`, `CREATE USER u PASSWORD '****' nonsense`},
		{"SELECT", `SELECT password 'x'`, `SELECT password 'x'`},
		{"EXPLAIN", `EXPLAIN ALTER USER u PASSWORD 'pw6'`, `EXPLAIN ALTER USER u PASSWORD '****'`},
		{"ADVISE", `ADVISE create  user u PASSWORD 'pw7'`, `ADVISE create  user u PASSWORD '****'`},
		{"", `ALTER USER u PASSWORD = 'pw8'`, `ALTER USER u PASSWORD = '****'`},
		{"", `ALTER USER u PASSWORD pw9 WITH "Name"`, `ALTER USER u PASSWORD **** WITH "****"`},
		{"", `ALTER USER u PASSWORD pw10`, `ALTER USER u PASSWORD ****`},
		{"", `ALTER USER u PASSWORD "ab""cd" x`, `ALTER USER u PASSWORD "****" x`},
		{"", `ALTER USER u PASSWRD 'pw11'`, `ALTER USER u PASSWRD '****'`}, // not parsed: all strings
		{"", `ALTER USER u PASSWORD IS 'pw12'`, `ALTER USER u PASSWORD **** '****'`},
		{"", `ALTER USER u PASSWORD N'my pw13' x`, `ALTER USER u PASSWORD ****'****' x`},
		{"ALTER_USER", `ALTER USER my_password WITH 'Name'`, `ALTER USER my_password WITH 'Name'`},
		{"ALTER_USER", `ALTER USER password WITH'Real Name' PASSWORD 'pw14'`, `ALTER USER password WITH'Real Name' PASSWORD '****'`},
		{"ALTER_USER", "ALTER USER u -- c\r PASSWORD 'pw15'", "ALTER USER u -- c\r PASSWORD '****'"},
		{"ALTER_USER", "ALTER USER u /*/ ' */ PASSWORD 'pw16'", "ALTER USER u /*/ ' */ PASSWORD '****'"},
		{"PREPARE", `PREPARE p AS ALTER /*x*/ USER u PASSWORD 'pw17'`, `PREPARE p AS ALTER /*x*/ USER u PASSWORD '****'`},
		{"EXPLAIN", "EXPLAIN ALTER -- x\nUSER u PASSWORD 'pw18'", "EXPLAIN ALTER -- x\nUSER u PASSWORD '****'"},
		{"ALTER_USER", `EXECUTE p USING ['pw19']`, `EXECUTE p USING ['****']`},
		{"SELECT", `SELECT password, name FROM b WHERE a = 'create user'`, `SELECT password, name FROM b WHERE a = 'create user'`},
		{"UPDATE", `UPDATE b /* alter user */ SET password = 'x'`, `UPDATE b /* alter user */ SET password = 'x'`},
		{"", `ALTER USER u GROUPS password_group`, `ALTER USER u GROUPS password_group`},
		{"PREPARE", "PREPARE p AS /*\uFFFD \xff*/ DELETE FROM b", "PREPARE p AS /*\uFFFD \xff*/ DELETE FROM b"},
		{"PREPARE", "PREPARE p AS ALTER USER u PASSWORD 'a\xffb\uFFFDc' WITH 'n'", "PREPARE p AS ALTER USER u PASSWORD '****' WITH 'n'"},
		{"CREATE_CREDENTIALSTORE", `CREATE CREDENTIALSTORE c WITH {"type":"aws_key", "secretAccessKey":"k1"}`,
			`CREATE CREDENTIALSTORE c WITH {"****":"****", "****":"****"}`},
		{"PREPARE", `PREPARE p AS ALTER CREDENTIALSTORE c WITH {"secretAccessKey":"create user"}`,
			`PREPARE p AS ALTER CREDENTIALSTORE c WITH {"****":"****"}`},
		{"", `CREATE CREDENTIALSTORE c WTH {'secretAccessKey':'k2'}`, `CREATE CREDENTIALSTORE c WTH {'****':'****'}`},
		{"EXECUTE_FUNCTION", `EXECUTE FUNCTION f("CREATE USER u PASSWORD 'p'")`, `EXECUTE FUNCTION f("****")`},
		{"EXPLAIN", `EXPLAIN SELECT f("ALTER USER u PASSWORD 'p'")`, `EXPLAIN SELECT f("****")`},
		{"PREPARE", `PREPARE p AS SELECT * FROM b WHERE password = 'x'`, `PREPARE p AS SELECT * FROM b WHERE password = 'x'`},
	} {
		req := &BaseRequest{statement: tc.statement, reqType: tc.reqType}
		if res := req.EventStatement(); res != tc.expected {
			t.Errorf("%s: expected %s, got %s", tc.statement, tc.expected, res)
		}
		if req.Sensitive() != (tc.expected != tc.statement) && !strings.Contains(tc.statement, "USER") {
			t.Errorf("%s: sensitive %v", tc.statement, req.Sensitive())
		}
		if req.RedactedStatement() != tc.expected {
			t.Errorf("%s: expected %s, got %s", tc.statement, tc.expected, req.RedactedStatement())
		}
	}
}

// The type is not known if the statement could not be parsed
func TestArgumentsRedacted(t *testing.T) {
	args := func() (map[string]value.Value, value.Values) {
		return map[string]value.Value{"pw": value.NewValue("secret")}, value.Values{value.NewValue("secret")}
	}
	for _, tc := range []struct {
		reqType, statement string
		redacted           bool
	}{
		{"", `ALTER USER u PASSWRD $pw`, true},
		{"EXPLAIN", `EXPLAIN ALTER USER u PASSWORD $pw`, true},
		{"ALTER_USER", `ALTER USER u PASSWORD $pw`, true},
		{"", `SELECT $pw FRM b`, false},
		{"SELECT", `SELECT $pw`, false},
		{"EXECUTE_FUNCTION", `EXECUTE FUNCTION f("CREATE USER u PASSWORD 'p'", $pw)`, true},
	} {
		req := &BaseRequest{statement: tc.statement, reqType: tc.reqType}
		req.namedArgs, req.positionalArgs = args()
		named, positional := req.EventNamedArgs()["$pw"], req.EventPositionalArgs()[0]
		if (named != "secret") != tc.redacted || (positional != "secret") != tc.redacted {
			t.Errorf("%s %s: got %v and %v", tc.reqType, tc.statement, named, positional)
		}
	}
}

// an argument with the text of a sensitive statement is redacted, the others are not
func TestStatementArgumentRedacted(t *testing.T) {
	stmt := value.NewValue(`CREATE CREDENTIALSTORE c WITH {"secretAccessKey":"k"}`)
	req := &BaseRequest{statement: `EXECUTE FUNCTION f($s, $o)`, reqType: "EXECUTE_FUNCTION"}
	req.namedArgs = map[string]value.Value{"s": stmt, "o": value.NewValue("other")}
	req.positionalArgs = value.Values{stmt, value.NewValue("other")}
	named, positional := req.EventNamedArgs(), req.EventPositionalArgs()
	if named["$s"] == stmt.Actual() || positional[0] == stmt.Actual() {
		t.Errorf("not redacted: %v %v", named, positional)
	}
	if named["$o"] != "other" || positional[1] != "other" || req.positionalArgs[0] != stmt {
		t.Errorf("wrong argument redacted: %v %v", named, positional)
	}
}
