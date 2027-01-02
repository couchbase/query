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
	"github.com/couchbase/query/expression/parser"
	"github.com/couchbase/query/parser/n1ql"
)

// MB-77057, MB-77075, MB-77079: the text of a subquery (inline function, encoded plan) gives the same subquery again
func TestSubqueryTextParsedAgain(t *testing.T) {
	n1ql.SetNamespaces(map[string]interface{}{"default": true})
	for _, text := range []string{
		"(SELECT RAW f.name FROM ks AS f WHERE f.access.`CORP\\\\ravi` IS NOT MISSING)",
		"(SELECT RAW f.name FROM ks AS f WHERE f.access.`CORP\\\\meera`i IS NOT MISSING)",
		"(SELECT `a\\\\n``b`.`x``` AS `c``d\\\\` FROM ks AS `a\\\\n``b` LET `l``1` = 1 GROUP BY `a\\\\n``b`.y AS `g\\\\t`)",
		"(SELECT ARRAY `v``1` FOR `n\\\\1`:`v``1` IN f.a END FROM ks AS f)",
		"(SELECT RAW COUNT(*) FROM ks AS s USE INDEX (`#primary`, `ix-2` USING GSI))",
		"(SELECT RAW SUM(`in-stock`.qty) FROM (SELECT s.qty FROM ks AS s) AS `in-stock`)",
		"(SELECT RAW SUM(t.v) OVER `my win` FROM ks AS t WINDOW `my win` AS (PARTITION BY t.a))",
		"(SELECT RAW g FROM ks AS s GROUP BY s.a GROUP AS `my g`)",
		"(SELECT RAW 1 FROM ks AS s JOIN ks2 AS `o``1` ON KEY `o``1`.k FOR s)",
		"(SELECT RAW 1 FROM ks AS `s``1` NEST ks2 AS o ON KEY o.k FOR `s``1`)",
		"(SELECT RAW NEXT VALUE FOR `my-b`.`s.1`.`a``b`)",
		"(WITH `w``1` AS (SELECT 1 AS n) SELECT RAW x.n FROM `w``1` AS x)",
		"(WITH `w-1` AS (SELECT 1 AS n) SELECT RAW x.n FROM `w-1` AS x)",
	} {
		expr, err := parser.ParseUdf(text)
		if err != nil {
			t.Errorf("%s: %v", text, err)
			continue
		}
		var last string
		for i := 0; i < 3; i++ {
			s := expr.String()
			if i > 0 && s != last {
				t.Errorf("%s: text changed from %s to %s", text, last, s)
			}
			last = s
			if expr, err = parser.ParseUdf(s); err != nil {
				t.Errorf("%s: %s: %v", text, s, err)
				break
			}
		}
	}
}

func TestQuoteName(t *testing.T) {
	for name, want := range map[string]string{"a": "`a`", "a`b": "`a``b`", "CORP\\ravi": "`CORP\\\\ravi`", "\\`": "`\\\\```"} {
		if got := expression.QuoteName(name); got != want {
			t.Errorf("%q: got %s, want %s", name, got, want)
		}
		expr, err := parser.Parse(expression.QuoteName(name))
		if err != nil {
			t.Errorf("%q: %v", name, err)
		} else if id, ok := expr.(*expression.Identifier); !ok || id.Identifier() != name {
			t.Errorf("%q: parsed as %v", name, expr)
		}
	}
}
