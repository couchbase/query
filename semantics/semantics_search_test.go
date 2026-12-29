//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package semantics_test

import (
	"strings"
	"testing"

	"github.com/couchbase/query/parser/n1ql"
	"github.com/couchbase/query/semantics"
)

// SEARCH() is a condition: it is only allowed in WHERE and ON, also of a subquery, and not as the key of a document.
func TestSearchPosition(t *testing.T) {
	const sub = `(SELECT RAW META(x).id FROM ks AS x WHERE SEARCH(x, "a:b"))`
	const merge = `MERGE INTO ks AS c USING src AS o `
	const matched = `ON META(c).id = o.k WHEN MATCHED THEN `
	const notMatched = `ON META(c).id = o.k WHEN NOT MATCHED THEN INSERT `

	for stmt, allowed := range map[string]bool{
		`SELECT 1 FROM src AS o JOIN ks AS c USE KEYS SEARCH(o, "a:b") ON c.x = o.x`: false,
		`SELECT 1 FROM ks AS c USE KEYS ` + sub:                                      true,
		`SELECT 1 FROM src AS o JOIN ks AS c ON KEYS SEARCH(o, "a:b")`:               false,
		`SELECT 1 FROM src AS o JOIN ks AS c ON KEYS ` + sub:                         true,
		`DELETE FROM ks AS c USE KEYS ` + sub:                                        true,
		`DELETE FROM ks AS c USE KEYS "k" WHERE SEARCH(c, "a:b")`:                    true,

		merge + `ON KEY SEARCH(o, "a:b") WHEN MATCHED THEN DELETE`:                                                     false,
		merge + `ON KEY o.k WHEN MATCHED THEN DELETE WHERE SEARCH(c, "a:b")`:                                           true,
		merge + `ON KEY ` + sub + `[0] WHEN MATCHED THEN DELETE`:                                                       true,
		merge + `ON META(c).id = o.k AND SEARCH(o, "a:b") WHEN MATCHED THEN DELETE`:                                    true,
		merge + notMatched + `(KEY SEARCH(o, "a:b"), VALUE o)`:                                                         false,
		merge + notMatched + `(KEY ` + sub + `[0], VALUE o)`:                                                           true,
		merge + notMatched + `(KEY o.k, VALUE {"a": SEARCH(o, "a:b")})`:                                                false,
		merge + notMatched + `(KEY o.k, VALUE o, OPTIONS {"a": SEARCH(o, "a:b")})`:                                     false,
		merge + notMatched + `(KEY o.k, VALUE o) WHERE SEARCH(o, "a:b")`:                                               true,
		merge + matched + `UPDATE SET c.a = SEARCH(c, "a:b")`:                                                          false,
		merge + matched + `UPDATE SET c.a = ` + sub + ` WHERE SEARCH(c, "a:b")`:                                        true,
		merge + matched + `DELETE WHERE NOT SEARCH(c, "a:b") LIMIT 1 RETURNING META(c).id`:                             true,
		merge + matched + `DELETE RETURNING SEARCH(c, "a:b")`:                                                          false,
		merge + `ON META(c).id = o.k LET z = SEARCH(c, "a:b") WHEN MATCHED THEN DELETE WHERE z`:                        false,
		merge + `ON META(c).id = o.k LET z = ` + sub + ` WHEN MATCHED THEN DELETE WHERE SEARCH(c, "a:b") AND c.x IN z`: true,
	} {
		s, err := n1ql.ParseStatement2(stmt, "default", "")
		if err != nil {
			t.Errorf("%s: %v", stmt, err)
			continue
		}
		_, err = s.Accept(semantics.GetSemChecker(s.Type(), false))
		if allowed && err != nil {
			t.Errorf("%s: %v", stmt, err)
		} else if !allowed && (err == nil || !strings.Contains(err.Error(), "allowed in WHERE/ON clause(s) only")) {
			t.Errorf("%s: not rejected: %v", stmt, err)
		}
	}
}

// MERGE has the same checks as the other statements, in all of its clauses.
func TestMergeSemantics(t *testing.T) {
	const merge = `MERGE INTO ks AS c USING src AS o ON META(c).id = o.k `
	const cnt = `(SELECT RAW COUNT(1) FROM ks AS x)[0]`

	for stmt, expected := range map[string]string{
		merge + `WHEN MATCHED THEN UPDATE SET c.a = COUNT(1)`:                            "allowed in SELECT only",
		merge + `WHEN MATCHED THEN UPDATE SET c.a = ` + cnt:                              "",
		merge + `WHEN MATCHED THEN DELETE WHERE c.a = NEXT VALUE FOR b.s.sq`:             "not allowed in WHERE/ON",
		merge + `WHEN MATCHED THEN UPDATE SET c.a = NEXT VALUE FOR b.s.sq WHERE c.b = 1`: "",
		merge + `WHEN NOT MATCHED THEN INSERT (KEY NEXT VALUE FOR b.s.sq, VALUE o)`:      "",
		merge + `WHEN NOT MATCHED THEN INSERT (KEY o.k, VALUE o) WHERE SUM(o.a) > 1`:     "allowed in SELECT only",
		merge + `WHEN MATCHED THEN UPDATE UNSET c.a WHERE c.b > ` + cnt + ` LIMIT 1 + 1`: "",
		merge + `WHEN MATCHED THEN DELETE RETURNING ADVISOR("SELECT 1")`:                 "Advisor",
	} {
		s, err := n1ql.ParseStatement2(stmt, "default", "")
		if err != nil {
			t.Errorf("%s: %v", stmt, err)
			continue
		}
		_, err = s.Accept(semantics.GetSemChecker(s.Type(), false))
		if (expected == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), expected)) {
			t.Errorf("%s: expected error %q, actual %v", stmt, expected, err)
		}
	}
}
