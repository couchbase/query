//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package semantics_test

import (
	"testing"

	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/parser/n1ql"
	"github.com/couchbase/query/semantics"
)

// MB-77034: like APPROX_VECTOR_DISTANCE() itself, its alias can't be sorted in descending order
func TestVectorOrderAlias(t *testing.T) {
	const approx = `SELECT APPROX_VECTOR_DISTANCE(p.vec, [0, 0], "L2") AS d, p.name AS n FROM ks AS p ORDER BY `
	const approxLet = `SELECT APPROX_VECTOR_DISTANCE(p.vec, [0, 0], "L2") AS d FROM ks AS p LET `
	const sparse = `SELECT SPARSE_VECTOR_DISTANCE(p.vec, [[1], [1]]) AS d FROM ks AS p ORDER BY `
	const exact = `SELECT VECTOR_DISTANCE(p.vec, [0, 0], "L2") AS d FROM ks AS p ORDER BY `

	for stmt, code := range map[string]errors.ErrorCode{
		approx + `d LIMIT 2`:             0,
		approx + `n DESC, d LIMIT 2`:     0,
		approx + `d DESC LIMIT 2`:        errors.E_VECTOR_FUNC_ORDER_OPTION,
		approx + `n, d DESC LIMIT 2`:     errors.E_VECTOR_FUNC_ORDER_OPTION,
		approx + `d NULLS FIRST LIMIT 2`: 0,
		approx + `d $dir LIMIT 2`:        errors.E_VECTOR_FUNC_ORDER_CONST,
		approx + `APPROX_VECTOR_DISTANCE(p.vec, [0, 0], "L2") DESC LIMIT 2`: errors.E_VECTOR_FUNC_ORDER_OPTION,
		exact + `d DESC LIMIT 2`:  0,
		sparse + `d LIMIT 2`:      0,
		sparse + `d DESC LIMIT 2`: errors.E_VECTOR_FUNC_ORDER_OPTION,
		sparse + `d $dir LIMIT 2`: errors.E_VECTOR_FUNC_ORDER_CONST,
		sparse + `d DESC`:         0,
		sparse + `SPARSE_VECTOR_DISTANCE(p.vec, [[1], [1]]) DESC LIMIT 2`:                                      errors.E_VECTOR_FUNC_ORDER_OPTION,
		`SELECT p.name FROM ks AS p LET d = SPARSE_VECTOR_DISTANCE(p.vec, [[1], [1]]) ORDER BY d DESC LIMIT 2`: errors.E_VECTOR_FUNC_ORDER_OPTION,
		// not pushed down to the index
		approx + `d DESC`: 0,
		`SELECT APPROX_VECTOR_DISTANCE(p.vec, [0, 0], "L2") AS d FROM ks AS p UNION ALL ` + approx + `d DESC LIMIT 2`: 0,
		// a LET variable is
		`SELECT p.name FROM ks AS p LET d = APPROX_VECTOR_DISTANCE(p.vec, [0, 0], "L2") ORDER BY d DESC LIMIT 2`: errors.E_VECTOR_FUNC_ORDER_OPTION,
		`SELECT p.name FROM ks AS p LET d = APPROX_VECTOR_DISTANCE(p.vec, [0, 0], "L2") ORDER BY d LIMIT 2`:      0,
		`SELECT d AS d FROM ks AS p LET d = APPROX_VECTOR_DISTANCE(p.vec, [0, 0], "L2") ORDER BY d DESC LIMIT 2`: errors.E_VECTOR_FUNC_ORDER_OPTION,
		// more than one step is not
		`SELECT e AS x FROM ks AS p LET d = APPROX_VECTOR_DISTANCE(p.vec, [0, 0], "L2"), e = d ORDER BY x DESC LIMIT 2`: 0,
		`SELECT p.name FROM ks AS p LET d = APPROX_VECTOR_DISTANCE(p.vec, [0, 0], "L2"), e = d ORDER BY e DESC LIMIT 2`: 0,
		`SELECT d AS x FROM ks AS p LET d = APPROX_VECTOR_DISTANCE(p.vec, [0, 0], "L2") ORDER BY x DESC LIMIT 2`:        0,
		// the LET variable e is p.a, not the alias d
		approxLet + `d = p.a, e = d ORDER BY e DESC LIMIT 2`:   0,
		approxLet + `d = p.a, e = d ORDER BY e $dir LIMIT 2`:   0,
		approxLet + `d = p.a, e = p.b ORDER BY d DESC LIMIT 2`: 0,
		approxLet + `c = p.a, e = c ORDER BY d DESC LIMIT 2`:   errors.E_VECTOR_FUNC_ORDER_OPTION,
		`SELECT x.d FROM (` + approx + `d DESC LIMIT 2) AS x`:  errors.E_VECTOR_FUNC_ORDER_OPTION,
	} {
		s, err := n1ql.ParseStatement2(stmt, "default", "")
		if err != nil {
			t.Errorf("%s: %v", stmt, err)
			continue
		}
		_, err = s.Accept(semantics.GetSemChecker(s.Type(), true))
		var got errors.ErrorCode
		if e, ok := err.(errors.Error); ok {
			got = e.Code()
		} else if err != nil {
			t.Errorf("%s: %v", stmt, err)
		}
		if got != code {
			t.Errorf("%s: got error %v (%v), want %v", stmt, got, err, code)
		}
	}
}
