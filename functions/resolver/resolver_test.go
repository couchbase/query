//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package resolver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/couchbase/query/expression/parser"
	"github.com/couchbase/query/functions/inline"
	"github.com/couchbase/query/parser/n1ql"
)

func init() {
	n1ql.SetNamespaces(map[string]interface{}{"default": nil})
}

// a definition as CREATE FUNCTION stores it for a function in the scope
func inlineDefinition(t *testing.T, text string, scope string, params []string) []byte {
	expr, err := parser.ParseUdfWithContext(text, "default", scope)
	if err != nil {
		t.Fatalf("%v: %v", text, err)
	}
	body, err1 := inline.NewInlineBody(expr, text)
	if err1 == nil {
		err1 = body.SetVarNames(params)
	}
	if err1 != nil {
		t.Fatalf("%v: %v", text, err1)
	}
	object := map[string]interface{}{}
	body.Body(object)
	bytes, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return bytes
}

// MB-77111: a function restored to another scope uses the collections of that scope
func TestMakeBodyForScope(t *testing.T) {
	for _, c := range []struct {
		text    string
		moved   string
		notthis string
	}{
		{"(SELECT RAW COUNT(*) FROM c1 WHERE n < a)[0]", "`bz`.`s9`.`c1`", "`ba`"},
		{"(SELECT RAW x.n FROM c1 x JOIN c2 y ON x.id = y.id WHERE x.n < a)", "`bz`.`s9`.`c2`", "`ba`"},
		{"(SELECT RAW COUNT(*) FROM default:ba.s1.c1 WHERE n < a)[0]", "`ba`.`s1`.`c1`", "`bz`"},
		{"a + 1", "`a` + 1", "`ba`"},
	} {
		def := inlineDefinition(t, c.text, "default:ba.s1", []string{"a"})
		body, err := MakeBodyForScope("f", def, "default", "default:ba.s1", "default:bz.s9")
		if err != nil {
			t.Fatalf("%v: %v", c.text, err)
		}
		if e := inlineExpression(body).(string); !strings.Contains(e, c.moved) || strings.Contains(e, c.notthis) {
			t.Errorf("%v: moved to %v", c.text, e)
		}

		// not moved: as stored
		same, err := MakeBodyForScope("f", def, "default", "default:ba.s1", "default:ba.s1")
		if err != nil {
			t.Fatalf("%v: %v", c.text, err)
		}
		plain, _ := MakeBody("f", def)
		if inlineExpression(same) != inlineExpression(plain) {
			t.Errorf("%v: changed to %v", c.text, inlineExpression(same))
		}
	}
}

// the stored expression is kept if the text can't be used, or doesn't have its meaning
func TestMakeBodyForScopeKeepsExpression(t *testing.T) {
	for _, text := range []string{"(SELECT RAW FROM", "(SELECT RAW 1 FROM c5)", ""} {
		def, _ := json.Marshal(map[string]interface{}{"#language": "inline", "parameters": []string{"a"}, "text": text,
			"expression": "(select raw count(*) from `default`:`ba`.`s1`.`c1`)"})
		body, err := MakeBodyForScope("f", def, "default", "default:ba.s1", "default:bz.s9")
		if err != nil {
			t.Fatalf("%v: %v", text, err)
		}
		if e := inlineExpression(body).(string); !strings.Contains(e, "`ba`.`s1`.`c1`") {
			t.Errorf("%v: got %v", text, e)
		}
	}
}
