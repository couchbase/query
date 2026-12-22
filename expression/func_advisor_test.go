// Copyright 2026-Present Couchbase, Inc.
//
// Use of this software is governed by the Business Source License included in
// the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in
// that file, in accordance with the Business Source License, use of this
// software will be governed by the Apache License, Version 2.0, included in
// the file licenses/APL2.txt.

package expression

import (
	"testing"

	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/tenant"
	"github.com/couchbase/query/value"
)

// advisorPrivilegeCase is an ADVISOR() argument with the privileges the plan must require for it (MB-76462).
// A call that may manage a session needs system read, including one whose argument is only known at run time,
// and every call needs the privileges of its argument.
type advisorPrivilegeCase struct {
	name    string
	arg     Expression
	session bool             // system read, except on serverless
	privs   []auth.Privilege // the argument's own privileges
}

// nilPrivilegesExpr reports no privilege list at all, as (INFER <expression>) does from morpheus on.
type nilPrivilegesExpr struct {
	*Identifier
}

func (this *nilPrivilegesExpr) Privileges() *auth.Privileges { return nil }

// subqueryStub stands in for a subquery, which is in the algebra package.
type subqueryStub struct {
	*Identifier
}

func (this *subqueryStub) Formalize(parent *Formalizer) error { return nil }
func (this *subqueryStub) GetCorrelation() map[string]uint32  { return nil }

func advisorPrivilegeCases() []advisorPrivilegeCase {
	start := NewConstant(value.NewValue(map[string]interface{}{"action": "start"}))
	stmt := NewConstant(value.NewValue("SELECT 1"))
	// stands in for $a, $1 and LET variables: no value and no type until run time
	variable := NewIdentifier("x")
	curl := NewCurl(NewConstant(value.NewValue("http://127.0.0.1:9/")))
	nextval := NewSequenceNext("default")
	for _, s := range []string{"b", "s", "seq1"} {
		nextval.AddPart(s)
	}

	return []advisorPrivilegeCase{
		{"constant session", start, true, nil},
		{"constant statement", stmt, false, nil},
		{"constant statements", NewConstant(value.NewValue([]interface{}{"SELECT 1"})), false, nil},
		{"constant object without action", NewConstant(value.NewValue(map[string]interface{}{"statement": "SELECT 1"})), false, nil},
		{"variable", variable, true, nil},
		{"object with a variable", NewObjectConstruct(map[Expression]Expression{
			NewConstant(value.NewValue("action")): variable}), true, nil},
		{"NVL of a string and a session", NewNVL(NewLower(variable), start), true, nil},
		{"CASE of a statement and a session", NewSearchedCase(WhenTerms{{When: variable, Then: stmt}}, start), true, nil},
		// a function of a variable counts as a session whatever type it declares: these declare STRING or ARRAY
		{"LOWER of a variable", NewLower(variable), true, nil},
		{"CASE of statements", NewSearchedCase(WhenTerms{{When: variable, Then: stmt}}, nil), true, nil},
		{"BASE64_DECODE of a variable", NewBase64Decode(variable), true, nil},
		{"OBJECT_FIELD of a variable", NewObjectField(variable, NewConstant(value.NewValue("a"))), true, nil},
		{"OBJECT_FILTER of a variable", NewObjectFilter(variable,
			NewConstant(value.NewValue(map[string]interface{}{"names": "action"}))), true, nil},
		{"array constructor", NewArrayConstruct(variable), false, nil},
		{"subquery", &subqueryStub{variable}, false, nil},
		{"CURL", curl, true, []auth.Privilege{auth.PRIV_QUERY_EXTERNAL_ACCESS}},
		{"array with CURL", NewArrayConstruct(curl), false, []auth.Privilege{auth.PRIV_QUERY_EXTERNAL_ACCESS}},
		{"array with NEXTVAL", NewArrayConstruct(nextval), false, []auth.Privilege{auth.PRIV_QUERY_USE_SEQUENCES}},
		{"argument with no privilege list", &nilPrivilegesExpr{variable}, true, nil},
	}
}

func checkAdvisorPrivileges(t *testing.T, name string, privs *auth.Privileges, want []auth.Privilege) {
	t.Helper()
	got := make(map[auth.Privilege]bool, privs.Num())
	for _, p := range privs.List {
		got[p.Priv] = true
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("%s: privileges %v do not include %v", name, privs.List, w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("%s: privileges %v, want only %v", name, privs.List, want)
	}
}

func TestAdvisorPrivileges(t *testing.T) {
	for _, c := range advisorPrivilegeCases() {
		want := c.privs
		if c.session {
			want = append([]auth.Privilege{auth.PRIV_SYSTEM_READ}, want...)
		}
		checkAdvisorPrivileges(t, c.name, NewAdvisor(c.arg).Privileges(), want)
	}
}

func TestAdvisorPrivilegesServerless(t *testing.T) {
	tenant.Init(true)
	defer tenant.Init(false)
	if !tenant.IsServerless() {
		t.Skip("serverless needs an enterprise build")
	}

	// sessions need no extra privilege on serverless, but the argument's own privileges are still required
	for _, c := range advisorPrivilegeCases() {
		checkAdvisorPrivileges(t, c.name, NewAdvisor(c.arg).Privileges(), c.privs)
	}
}
