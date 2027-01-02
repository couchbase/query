//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package algebra_test

import (
	"testing"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/parser/n1ql"
)

// MB-77045: a back tick in the name of a sequence, given in full or with a query context
func TestSequenceNameWithBackTick(t *testing.T) {
	n1ql.SetNamespaces(map[string]interface{}{"default": true})
	const want = "default:b.s.a`b"
	for text, context := range map[string]string{
		"CREATE SEQUENCE b.s.`a``b`":         "",
		"CREATE SEQUENCE default:b.s.`a``b`": "",
		"CREATE SEQUENCE s.`a``b`":           "default:b",
		"CREATE SEQUENCE `a``b`":             "default:b.s",
	} {
		stmt, err := n1ql.ParseStatement2(text, "default", context)
		if err != nil {
			t.Errorf("%s: %v", text, err)
		} else if name := stmt.(*algebra.CreateSequence).Name().SimpleString(); name != want {
			t.Errorf("%s: got %s", text, name)
		}
	}
}

// A dot is part of a name given alone, as it is in NEXTVAL FOR: it isn't a path that is cut at the dot
func TestSequenceNameWithDot(t *testing.T) {
	n1ql.SetNamespaces(map[string]interface{}{"default": true})
	for text, want := range map[string]string{
		"CREATE SEQUENCE `a.b`":             "a.b",
		"CREATE SEQUENCE s.`a.b`":           "",
		"CREATE SEQUENCE b.s.`a.b`":         "a.b",
		"CREATE SEQUENCE default:b.s.`a.b`": "a.b",
		"CREATE SEQUENCE `a``.b`":           "a`.b",
		"CREATE SEQUENCE `b.s.q`":           "q", // the full path
		"CREATE SEQUENCE `default:b.s.q`":   "q",
	} {
		stmt, err := n1ql.ParseStatement2(text, "default", "default:b.s")
		if want == "" {
			if err == nil {
				t.Errorf("%s: expected an error", text)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", text, err)
			continue
		}
		parts := stmt.(*algebra.CreateSequence).Name().Parts()
		if len(parts) != 4 || parts[1] != "b" || parts[2] != "s" || parts[3] != want {
			t.Errorf("%s: got %q", text, parts)
		}
	}
}

// The text of NEXTVAL and PREVVAL, which inline functions are stored as, gives the same sequence when it is parsed
func TestSequenceTextParsedAgain(t *testing.T) {
	n1ql.SetNamespaces(map[string]interface{}{"default": true})
	sequence := func(text, context string) (*expression.SequenceOperation, error) {
		stmt, err := n1ql.ParseStatement2("SELECT RAW "+text, "default", context)
		if err != nil {
			return nil, err
		}
		var so *expression.SequenceOperation
		for _, e := range stmt.(*algebra.Select).Subresult().(*algebra.Subselect).Projection().Expressions() {
			so, _ = e.(*expression.SequenceOperation)
		}
		return so, nil
	}
	for _, name := range []string{"`seq`", "`a``b`", "`my-seq`", "`my seq`", "`select`", "`a.b`", "`a``.b`", "```a``b```", "`1`"} {
		for prefix, context := range map[string]string{"b.s.": "", "default:b.s.": "", "`b.x`.`s-1`.": "", "": "default:`b.x`.s"} {
			for _, op := range []string{"NEXTVAL FOR ", "PREV VALUE FOR "} {
				first, err := sequence(op+prefix+name, context)
				if err != nil || first == nil {
					t.Errorf("%s: %v %v", op+prefix+name, first, err)
					continue
				}
				text := first.String()
				again, err := sequence(text, "")
				if err != nil || again == nil || again.FullName() != first.FullName() || again.String() != text {
					t.Errorf("%s: %s parsed again: %v %v", op+prefix+name, text, again, err)
				}
			}
		}
	}
}
