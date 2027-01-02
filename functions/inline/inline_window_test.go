//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package inline

import (
	"strings"
	"testing"

	"github.com/couchbase/query/expression/parser"
	_ "github.com/couchbase/query/parser/n1ql"
)

// MB-77057: the text of a body, which is stored and parsed again, keeps the names of windows; its plan uses their definition
func TestParseBodyNamedWindow(t *testing.T) {
	for _, body := range []string{
		"(SELECT RAW SUM(t.v) OVER `my win` FROM ks AS t WINDOW `my win` AS (PARTITION BY t.a))",
		"(SELECT RAW SUM(t.v) OVER (w ORDER BY t.b) FROM ks AS t WINDOW w AS (PARTITION BY t.a))",
		"(SELECT RAW SUM(t.v) OVER w FROM ks AS t WINDOW w2 AS (PARTITION BY t.a), w AS (w2))",
	} {
		expr, err := parser.ParseUdf(body)
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		got, err := parseBody(expr)
		if err != nil {
			t.Errorf("%s: %v (%s)", body, err, expr)
		} else if s := got.String(); !strings.Contains(s, "PARTITION BY") || strings.Contains(s, "WINDOW") {
			t.Errorf("%s: window not resolved: %s", body, s)
		}
	}
	expr, err := parser.ParseUdf("(SELECT RAW SUM(t.v) OVER w FROM ks AS t)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = parseBody(expr); err == nil {
		t.Errorf("no error for an unknown window")
	}
}
