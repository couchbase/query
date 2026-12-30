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

	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/parser/n1ql"
)

// MB-76798: IS NOT NULL is derived for a term of a join filter only if the join filter is never
// TRUE when the term is NULL or MISSING: for an OR, an arm with IS NOT MISSING does not count,
// since NULL IS NOT MISSING is TRUE.
func TestGetTermsJoinOr(t *testing.T) {
	cases := []struct {
		pred    string
		mode    int
		hasTerm bool
	}{
		{"r.k = l.k", _TERMS_JOIN, true},
		{"r.k = l.k OR r.k IS NOT MISSING", _TERMS_JOIN, false},
		{"r.k = l.k OR (r.k IS NOT MISSING AND l.b = 3)", _TERMS_JOIN, false},
		{"r.k < l.k OR (r.k IS NOT MISSING AND l.b = 3)", _TERMS_JOIN, false},
		{"r.k IN [l.k] OR (r.k IS NOT MISSING AND l.b = 3)", _TERMS_JOIN, false},
		{"r.k = l.k OR r.k IS NOT NULL", _TERMS_JOIN, true},
		{"r.k = l.k OR r.k IS VALUED", _TERMS_JOIN, true},
		{"r.k = l.k OR (r.k IS NOT NULL AND l.b = 3)", _TERMS_JOIN, true},
		{"r.k = l.k OR (r.k = 1 OR r.k IS NOT MISSING)", _TERMS_JOIN, false},
		{"r.k IS NOT NULL", _TERMS_JOIN, false},
		// a filter only needs to reference the term
		{"r.k = 1 OR r.k IS NOT MISSING", _TERMS_FILTER, true},
		{"r.k IS NOT MISSING", _TERMS_FILTER, true},
	}

	key, err := n1ql.ParseExpression("r.k")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		pred, err := n1ql.ParseExpression(c.pred)
		if err != nil {
			t.Fatal(err)
		}
		terms := make(map[string]expression.Expression)
		getTerms(pred, terms, c.mode)
		if _, ok := terms[key.String()]; ok != c.hasTerm {
			t.Errorf("%s (mode %d): term r.k %v, want %v (terms %v)", c.pred, c.mode, ok, c.hasTerm, terms)
		}
	}
}
