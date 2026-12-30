//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"sort"
	"strings"
	"testing"

	"github.com/couchbase/query/parser/n1ql"
)

// MB-76801
func TestSubqueryKeyspaces(t *testing.T) {
	const sub = "(SELECT RAW 1 FROM b.s.a)"
	for q, expected := range map[string]string{
		"SELECT 1 FROM b.s.m m":                                                                     "",
		"SELECT 1 FROM b.s.m m WHERE m.x IN " + sub:                                                 "a",
		"SELECT " + sub + " FROM b.s.m m USE KEYS 'x'":                                              "a",
		"SELECT (SELECT RAW 1 FROM b.s.a USE KEYS 'x')":                                             "",
		"SELECT (SELECT RAW (SELECT RAW 1 FROM b.s.c) FROM b.s.a)":                                  "a,c",
		"SELECT (SELECT RAW 1 FROM (SELECT 1 FROM b.s.a) AS d)":                                     "a",
		"SELECT (SELECT RAW 1 FROM b.s.a a JOIN b.s.c c ON a.x = c.x)":                              "a,c",
		"SELECT (SELECT RAW 1 FROM b.s.a a JOIN b.s.c c ON KEYS a.x)":                               "a",
		"SELECT (SELECT RAW 1 FROM b.s.a a JOIN b.s.c c ON KEY c.x FOR a)":                          "a,c",
		"WITH w AS " + sub + " SELECT RAW w":                                                        "a",
		"SELECT 1 FROM b.s.m m LIMIT " + sub + "[0]":                                                "a",
		"UPDATE b.s.m USE KEYS 'x' SET y = " + sub:                                                  "a",
		"DELETE FROM b.s.m m WHERE m.x IN " + sub:                                                   "a",
		"INSERT INTO b.s.m VALUES ('x', " + sub + ")":                                               "a",
		"MERGE INTO b.s.m m USING b.s.n n USE KEYS " + sub + " ON KEY n.x WHEN MATCHED THEN DELETE": "a",
		"MERGE INTO b.s.m m USING b.s.n n ON m.x = n.x WHEN MATCHED THEN UPDATE SET m.x = " + sub:   "a",
		"EXECUTE FUNCTION f(" + sub + ")":                                                           "a",
	} {
		stmt, err := n1ql.ParseStatement2(q, "default", "")
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		names, err := subqueryKeyspaces(stmt, "default")
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		sort.Strings(names)
		if s := strings.ReplaceAll(strings.Join(names, ","), "default:b.s.", ""); s != expected {
			t.Errorf("%s: keyspaces %q, expected %q", q, s, expected)
		}
	}
}
