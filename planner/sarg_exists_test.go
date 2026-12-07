//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"testing"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/parser/n1ql"
)

// formalized WHERE clause of "SELECT 1 FROM l WHERE <pred>", and the index key l.k
func parseWhereAndKey(t *testing.T, pred string) (expression.Expression, expression.Expression) {
	stmt, err := n1ql.ParseStatement2("SELECT 1 FROM l WHERE "+pred, "default", "")
	if err != nil {
		t.Fatalf("parse %q: %v", pred, err)
	}
	sel, ok := stmt.(*algebra.Select)
	if !ok {
		t.Fatalf("parse %q: not a SELECT", pred)
	}
	if err = sel.Formalize(); err != nil {
		t.Fatalf("formalize %q: %v", pred, err)
	}
	sub, ok := sel.Subresult().(*algebra.Subselect)
	if !ok || sub.Where() == nil {
		t.Fatalf("parse %q: no WHERE clause", pred)
	}

	// index key, formalized the same way as the WHERE clause
	kstmt, err := n1ql.ParseStatement2("SELECT 1 FROM l WHERE l.k", "default", "")
	if err != nil {
		t.Fatalf("parse key: %v", err)
	}
	ksel := kstmt.(*algebra.Select)
	if err = ksel.Formalize(); err != nil {
		t.Fatalf("formalize key: %v", err)
	}
	return sub.Where(), ksel.Subresult().(*algebra.Subselect).Where()
}

func TestTermRequiresKey(t *testing.T) {
	cases := []struct {
		pred        string
		propNull    bool
		propMissing bool
	}{
		{"l.k = 1", true, false},
		{"l.x = 1", false, false},
		{"l.k = 1 AND l.x = 2", true, false},
		{"l.x = 2 AND (l.k = 1 OR l.k = 2)", true, false},
		{"l.k = 1 OR l.x = 2", false, false},
		{"l.k = 1 OR l.k = 2", true, false},
		{"l.k IS NULL OR l.k = 1", false, true}, // NULL l.k qualifies, MISSING l.k does not
		{"NOT (l.k = 1)", true, false},
		{"NOT (l.k = 1 OR l.x = 2)", false, false},
		{"NOT (NOT (l.k = 1))", false, false},
		{"IFMISSING(l.k, 1) = 2", false, false},
		{"CASE WHEN l.k IS NULL THEN TRUE ELSE l.k = 1 END", false, false},
	}

	for _, c := range cases {
		where, key := parseWhereAndKey(t, c.pred)
		propNull, propMissing := termRequiresKey(where, key)
		if propNull != c.propNull || propMissing != c.propMissing {
			t.Errorf("termRequiresKey(%s): got (%v, %v), expected (%v, %v)",
				c.pred, propNull, propMissing, c.propNull, c.propMissing)
		}
	}
}

func TestExistsSubqueryRequiresKey(t *testing.T) {
	cases := []struct {
		pred        string
		propNull    bool
		propMissing bool
	}{
		{"EXISTS (SELECT 1 FROM r WHERE r.k = l.k)", true, false},
		{"EXISTS (SELECT r.k, COUNT(*) FROM r WHERE r.k = l.k GROUP BY r.k)", true, false},
		{"EXISTS (SELECT 1 FROM r WHERE l.k IS NULL OR r.k = l.k)", false, true},
		// not correlated, or not correlated through the index key
		{"EXISTS (SELECT 1 FROM r WHERE r.k = 1)", false, false},
		{"EXISTS (SELECT 1 FROM r WHERE r.k = l.x)", false, false},
		// rows regardless of the index key
		{"EXISTS (SELECT l.k FROM r)", false, false},
		{"EXISTS (SELECT COUNT(*) FROM r WHERE r.k = l.k)", false, false},
		{"EXISTS (SELECT 1 FROM r WHERE r.k = l.k OR r.k = 1)", false, false},
		{"EXISTS (SELECT 1 FROM r WHERE r.k = 1 AND NOT EXISTS (SELECT 1 FROM s WHERE s.k = l.k))", false, false},
		// conservative: set operations, LET variables
		{"EXISTS (SELECT 1 FROM r WHERE r.k = l.k UNION ALL SELECT 1 FROM r WHERE r.k = l.k)", false, false},
		{"EXISTS (SELECT 1 FROM r LET v = l.k WHERE r.k = v)", false, false},
	}

	for _, c := range cases {
		where, key := parseWhereAndKey(t, c.pred)
		exists, ok := where.(*expression.Exists)
		if !ok {
			t.Fatalf("%s: not an EXISTS expression", c.pred)
		}
		propNull, propMissing := existsSubqueryRequiresKey(exists, key)
		if propNull != c.propNull || propMissing != c.propMissing {
			t.Errorf("existsSubqueryRequiresKey(%s): got (%v, %v), expected (%v, %v)",
				c.pred, propNull, propMissing, c.propNull, c.propMissing)
		}
	}
}
