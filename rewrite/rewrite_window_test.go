//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package rewrite_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/parser/n1ql"
	"github.com/couchbase/query/rewrite"
)

// MB-77057: each subselect uses its own WINDOW clause, wherever it is in the statement
func TestNamedWindowScope(t *testing.T) {
	const sum = "SUM(t.v) OVER w"
	const win = " WINDOW w AS (PARTITION BY %s)"
	sub := func(by string) string { return "SELECT RAW " + sum + " FROM ks AS t" + fmt.Sprintf(win, by) }

	for _, c := range []struct {
		stmt string
		want []string // PARTITION BY of the windows in the statement, nil: an error
	}{
		{sub("t.a"), []string{"a"}},
		{sub("t.a") + " ORDER BY " + sum, []string{"a", "a"}},
		{"WITH c AS (" + sub("t.a") + ") SELECT 1 FROM c", []string{"a"}},
		{"WITH c AS (" + sub("t.a") + ") " + sub("t.b"), []string{"a", "b"}},
		{"SELECT 1 FROM (" + sub("t.a") + ") AS x", []string{"a"}},
		{"SELECT " + strings.Replace(sum, "t.", "x.", 1) + " FROM (" + sub("t.a") + ") AS x" + fmt.Sprintf(win, "x.b"),
			[]string{"a", "b"}},
		{"SELECT 1 FROM ks AS y JOIN (" + sub("t.a") + ") AS x ON x.v IN (" + sub("t.b") + ")", []string{"a", "b"}},
		{"SELECT 1 FROM (SELECT 1 FROM (" + sub("t.a") + ") AS x) AS y", []string{"a"}},
		{sub("t.a") + " UNION ALL " + sub("t.b"), []string{"a", "b"}},
		{"SELECT 1 FROM (" + sub("t.a") + " UNION " + sub("t.b") + ") AS x", []string{"a", "b"}},
		{"SELECT 1 FROM ks AS y WHERE y.v IN (" + sub("t.a") + ")", []string{"a"}},
		{"MERGE INTO ks AS k USING (" + sub("t.a") + ") AS s ON META(k).id = s.id WHEN MATCHED THEN DELETE", []string{"a"}},

		// the name is not known in the scope
		{"WITH c AS (SELECT RAW " + sum + " FROM ks AS t) SELECT 1 FROM c", nil},
		{"WITH c AS (SELECT RAW " + sum + " FROM ks AS t) " + sub("t.a"), nil},
		{"SELECT 1 FROM (SELECT RAW " + sum + " FROM ks AS t) AS x" + fmt.Sprintf(win, "x.a"), nil},
		{sub("t.a") + " UNION ALL SELECT RAW " + sum + " FROM ks AS t", nil},
	} {
		stmt, err := n1ql.ParseStatement2(c.stmt, "default", "")
		if err != nil {
			t.Errorf("%s: %v", c.stmt, err)
			continue
		}
		_, err = stmt.Accept(rewrite.NewRewrite(rewrite.REWRITE_PHASE1))
		if (err == nil) != (c.want != nil) {
			t.Errorf("%s: error %v", c.stmt, err)
		}
		if err != nil || c.want == nil {
			continue
		}
		var text string
		switch stmt := stmt.(type) {
		case *algebra.Select:
			text = stmt.String()
		case *algebra.Merge:
			text = stmt.Source().SubqueryTerm().String()
		}
		for _, by := range []string{"a", "b"} {
			n := 0
			for _, w := range c.want {
				if w == by {
					n++
				}
			}
			if got := strings.Count(text, "PARTITION BY (`t`.`"+by+"`)") + strings.Count(text, "PARTITION BY (`x`.`"+by+"`)"); got != n {
				t.Errorf("%s: %d windows by %s, want %d: %s", c.stmt, got, by, n, text)
			}
		}
	}
}

// Each nested subquery is rewritten once: the time must not double with every level
func TestRewriteNestedSubqueries(t *testing.T) {
	const levels = 30
	for name, format := range map[string]string{
		"USE KEYS":      "SELECT RAW t#.a FROM ks AS t# USE KEYS (%s)",
		"UNNEST":        "SELECT RAW u# FROM ks AS t# UNNEST (%s) AS u#",
		"JOIN ON":       "SELECT RAW t#.a FROM ks AS t# JOIN ks AS j# ON t#.a IN (%s)",
		"WITH in FROM":  "SELECT RAW x# FROM (WITH c# AS (%s) SELECT RAW c# FROM c#) AS x#",
		"FROM":          "SELECT RAW x# FROM (%s) AS x#",
		"WHERE in FROM": "SELECT RAW x# FROM (SELECT RAW t#.a FROM ks AS t# WHERE t#.a IN (%s)) AS x#",
		"UNION in FROM": "SELECT RAW x# FROM (SELECT RAW 1 UNION ALL SELECT RAW t#.a FROM ks AS t# WHERE t#.a IN (%s)) AS x#",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			text := "SELECT RAW SUM(t.v) OVER w FROM ks AS t WINDOW w AS (PARTITION BY t.a)"
			for i := 0; i < levels; i++ {
				text = fmt.Sprintf(strings.ReplaceAll(format, "#", strconv.Itoa(i)), text)
			}
			stmt, err := n1ql.ParseStatement2(text, "default", "")
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := stmt.Accept(rewrite.NewRewrite(rewrite.REWRITE_PHASE1))
				done <- err
			}()
			select {
			case err = <-done:
				if err != nil {
					t.Fatal(err)
				}
				if text = stmt.(*algebra.Select).String(); !strings.Contains(text, "PARTITION BY (`t`.`a`)") {
					t.Errorf("the innermost window is not rewritten: %s", text)
				}
			case <-time.After(5 * time.Second):
				t.Errorf("%d levels not rewritten in 5 seconds", levels)
			}
		})
	}
}
