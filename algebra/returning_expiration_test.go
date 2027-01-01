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

	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/parser/n1ql"
)

// MB-77042: the expiration is fetched when only RETURNING uses it
func TestReturningExpirationFetched(t *testing.T) {
	const merge = "MERGE INTO ks AS k USING src AS s ON META(k).id = s.id WHEN MATCHED THEN UPDATE SET k.a = 1"
	for text, want := range map[string]bool{
		"UPDATE ks AS k SET k.a = 1 RETURNING META(k).expiration": true,
		"UPDATE ks AS k SET k.a = 1 RETURNING META(k)":            true,
		"UPDATE ks AS k SET k.a = 1 RETURNING META(k).id":         false,
		"UPDATE ks AS k SET META(k).expiration = 10":              false,
		merge + " RETURNING META(k).expiration":                   true,
		merge + " RETURNING k.a":                                  false,
	} {
		stmt, err := n1ql.ParseStatement2(text, "default", "")
		if err != nil {
			t.Errorf("%s: %v", text, err)
			continue
		}
		exprs := stmt.(interface {
			NonMutatedExpressions() expression.Expressions
		}).NonMutatedExpressions()
		if got, _ := expression.MetaExpiration(exprs, "k"); got != want {
			t.Errorf("%s: expiration fetched: %v", text, got)
		}
	}
}
