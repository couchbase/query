//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package algebra_test

import (
	"strings"
	"testing"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/parser/n1ql"
)

// MB-76694: a subquery in KEY, VALUE or OPTIONS of INSERT or UPSERT ... SELECT that refers to the
// selected row is correlated; one that does not (here, the one with COUNT) is not, unless the
// result names of the SELECT are not known
func TestInsertSelectSubqueries(t *testing.T) {
	const sel = " SELECT c AS code FROM [1, 2, 3] AS c"
	const count = `"n": (SELECT RAW COUNT(*) FROM [1, 2] AS t)[0]`
	for _, c := range []struct {
		name      string
		stmt      string
		nsubq     int  // number of subqueries, nested ones included
		countCorr bool // whether the subquery with COUNT is correlated
	}{
		{"insert_value", `INSERT INTO b (KEY "d" || TO_STRING(code), VALUE {"x": (SELECT RAW code * 10)[0], ` +
			count + `})` + sel, 2, false},
		{"upsert_value", `UPSERT INTO b (KEY "d" || TO_STRING(code), VALUE {"x": (SELECT RAW code * 10)[0], ` +
			count + `})` + sel, 2, false},
		{"use_keys", `INSERT INTO b (KEY "d" || TO_STRING(code), VALUE {"x": (SELECT RAW r.name FROM b AS r ` +
			`USE KEYS "r" || TO_STRING(code))[0], ` + count + `})` + sel, 2, false},
		{"key", `INSERT INTO b (KEY (SELECT RAW "d" || TO_STRING(code))[0], VALUE {` + count + `})` + sel, 2, false},
		{"options", `INSERT INTO b (KEY "d" || TO_STRING(code), VALUE {` + count + `}, ` +
			`OPTIONS {"xattrs": {"x": (SELECT RAW code)[0]}})` + sel, 2, false},
		{"nested", `INSERT INTO b (KEY "d" || TO_STRING(code), VALUE {"x": (SELECT RAW (SELECT RAW code)[0])[0], ` +
			count + `})` + sel, 3, false},
		{"loop_var", `UPSERT INTO b (KEY "d" || TO_STRING(code), VALUE {"x": ARRAY (SELECT RAW i + code)[0] ` +
			`FOR i IN [5] END, ` + count + `})` + sel, 2, false},
		{"union", `UPSERT INTO b (KEY "d" || TO_STRING(IFMISSING(code, code2)), VALUE {"x": ` +
			`(SELECT RAW code2)[0], ` + count + `})` + sel + ` UNION ALL SELECT c AS code2 FROM [4] AS c`, 2, false},
		{"star", `INSERT INTO b (KEY "d" || TO_STRING(code), VALUE {"x": (SELECT RAW code * 10)[0], ` + count +
			`}) SELECT r.* FROM [{"code": 1}] AS r`, 2, true},
		{"raw", `UPSERT INTO b (KEY "d" || TO_STRING(code), VALUE {"x": (SELECT RAW code * 10)[0], ` + count +
			`}) SELECT RAW r FROM [{"code": 1}] AS r`, 2, true},
		{"nested_star", `UPSERT INTO b (KEY "d" || TO_STRING(code), VALUE {"x": (SELECT RAW (SELECT RAW code)[0])[0], ` +
			count + `}) SELECT r.* FROM [{"code": 1}] AS r`, 3, true},
		{"nested_with_star", `UPSERT INTO b (KEY "d" || TO_STRING(code), VALUE {"x": (WITH w AS ((SELECT RAW code)[0]) ` +
			`SELECT RAW w)[0], ` + count + `}) SELECT r.* FROM [{"code": 1}] AS r`, 3, true},
		{"union_raw", `UPSERT INTO b (KEY "d" || TO_STRING(code), VALUE {"x": (SELECT RAW code * 10)[0], ` + count +
			`})` + sel + ` UNION ALL SELECT RAW {"code": 4}`, 2, true},
	} {
		stmt, err := n1ql.ParseStatement(c.stmt)
		if err != nil {
			t.Fatalf("%v: unexpected error %v", c.name, err)
		}
		var exprs expression.Expressions
		switch s := stmt.(type) {
		case *algebra.Insert:
			exprs = expression.Expressions{s.Key(), s.Value(), s.Options()}
		case *algebra.Upsert:
			exprs = expression.Expressions{s.Key(), s.Value(), s.Options()}
		}
		nonNil := make(expression.Expressions, 0, len(exprs))
		for _, e := range exprs {
			if e != nil {
				nonNil = append(nonNil, e)
			}
		}
		subqueries, err := expression.ListSubqueries(nonNil, true)
		if err != nil {
			t.Fatalf("%v: unexpected error %v", c.name, err)
		}
		if len(subqueries) != c.nsubq {
			t.Fatalf("%v: expected %v subqueries, got %v", c.name, c.nsubq, len(subqueries))
		}
		for _, subq := range subqueries {
			sq := subq.(*algebra.Subquery)
			expected := true
			if strings.Contains(sq.String(), "count(") {
				expected = c.countCorr
			}
			if sq.Select().IsCorrelated() != expected {
				t.Errorf("%v: expected correlated %v for %v", c.name, expected, sq)
			}
		}
	}
}

// MB-76694: in an expression with a subquery, a name must be one the SELECT returns, and the
// subquery cannot use one of those names as an alias, as in a SELECT list
func TestInsertSelectSubqueryErrors(t *testing.T) {
	for _, c := range []struct {
		name string
		stmt string
		err  string
	}{
		{"unknown_name", `UPSERT INTO b (KEY "d" || TO_STRING(code), VALUE {"x": (SELECT RAW foo)[0]}) ` +
			`SELECT c AS code FROM [1] AS c`, "foo"},
		{"alias_clash", `UPSERT INTO b (KEY "d" || TO_STRING(code), VALUE {"n": (SELECT RAW COUNT(1) ` +
			`FROM [1] AS d)[0]}) SELECT d AS code, d FROM [1] AS d`, "d"},
	} {
		_, err := n1ql.ParseStatement(c.stmt)
		if err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%v: expected an error about %v, got %v", c.name, c.err, err)
		}
	}
}
