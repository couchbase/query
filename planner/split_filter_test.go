//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"fmt"
	"strings"
	"testing"

	"github.com/couchbase/query/parser/n1ql"
	base "github.com/couchbase/query/plannerbase"
)

// MB-75808: a predicate split into several filters (e.g. NOT IN into one != per element)
// appears once, as the original predicate, in the filter built for an index scan, not followed
// by the filters split from it; unless the original predicate cannot be used there (it has a
// subquery, UDF or volatile expression from another term), or the filter carrying it is not
// used, in which case the terms split from it are used instead (UDFs are covered by the
// vector_search integration tests: a UDF cannot be resolved here)
//
// counts of "<" in the expected filters: each != term of a NOT IN is (x < c) OR (c < x)
func TestSplitFilterForIndex(t *testing.T) {
	notInList := make([]string, 20)
	for i := range notInList {
		notInList[i] = fmt.Sprintf("%d", 1000+i)
	}
	notIn := "ifmissingornull(d.c1, -1) NOT IN [" + strings.Join(notInList, ",") + "]"

	cases := []struct {
		where          string
		nFilter        int            // filters on the keyspace after classification
		counts         map[string]int // expected number of occurrences in the index filter
		inline         map[string]int // different counts expected in an inline filter (Bhive index)
		noInlineFilter bool           // no inline filter expected
	}{
		{where: notIn, nFilter: 20, counts: map[string]int{"not (ifmissingornull": 1, "<": 0}},
		{where: notIn + " AND d.c2 = 5", nFilter: 21,
			counts: map[string]int{"not (ifmissingornull": 1, "= 5": 1, "<": 0}},
		{where: "NOT (d.c1 = 1 OR d.c2 = 2)", nFilter: 2, counts: map[string]int{"not": 1, "<": 0}},
		// BETWEEN keeps using its derived range filters as before
		{where: "d.c3 BETWEEN 1 AND 5", nFilter: 2, counts: map[string]int{"between": 1, "<": 0}},

		// the original predicate has a volatile expression from another term: use the != terms
		// instead, and leave out the volatile term (as before); in an inline filter the term
		// carrying the original predicate is left out as well, since the original predicate
		// cannot be evaluated by the indexer (see inlineFilterEvaluable())
		{where: "NOT (d.c1 IN [1, 2] OR d.c2 > RANDOM())", nFilter: 3,
			counts: map[string]int{"random": 0, "not": 0, "<": 4}, inline: map[string]int{"<": 2}},
		// same with a subquery
		{where: "NOT (d.c1 IN [1, 2] OR d.c2 IN (SELECT RAW 1))", nFilter: 3,
			counts: map[string]int{"select": 0, "not": 0, "<": 4}, inline: map[string]int{"<": 2}},

		// same for a derived range term: d.c1 >= 1 carries the whole BETWEEN, which has the
		// volatile expression of the other term, use d.c1 >= 1 itself
		// (in an inline filter both terms are left out, see above)
		{where: "d.c1 BETWEEN 1 AND RANDOM()", nFilter: 2,
			counts: map[string]int{"random": 0, "between": 0, "1 <= (`d`.`c1`)": 1}, noInlineFilter: true},

		// the filter carrying the original predicate is left out (volatile), the other
		// terms split from it are used
		{where: "NOT (d.c2 > RANDOM() OR d.c1 IN [1, 2])", nFilter: 3,
			counts: map[string]int{"random": 0, "not": 0, "<": 4}},
	}

	for _, c := range cases {
		for _, inline := range []bool{false, true} {
			expr, err := n1ql.ParseExpression(c.where)
			if err != nil {
				t.Fatalf("%s: parse: %v", c.where, err)
			}
			bk, _ := base.NewBaseKeyspace("d", nil, nil, 1)
			baseKeyspaces := map[string]*base.BaseKeyspace{"d": bk}
			keyspaceNames := map[string]string{"d": "default"}
			context := &PrepareContext{}

			if _, err = ClassifyExpr(expr, baseKeyspaces, keyspaceNames, false, false, false, context); err != nil {
				t.Fatalf("%s: classify: %v", c.where, err)
			}
			if n := len(bk.Filters()); n != c.nFilter {
				t.Errorf("%s: %d filters, expected %d", c.where, n, c.nFilter)
			}

			// an inline filter (Bhive index) does not allow NOW functions
			b := &builder{baseKeyspaces: baseKeyspaces, context: context}
			filter, _, err := b.getFilterForIndex("d", false, !inline, inline, nil, nil)
			if err != nil {
				t.Fatalf("%s (inline %v): getFilterForIndex: %v", c.where, inline, err)
			}
			if inline && c.noInlineFilter {
				if filter != nil {
					t.Errorf("%s (inline %v): filter %s, expected none", c.where, inline, filter)
				}
				continue
			} else if filter == nil {
				t.Fatalf("%s (inline %v): no filter", c.where, inline)
			}
			s := strings.ToLower(filter.String())
			for w, n := range c.counts {
				if inline {
					if in, ok := c.inline[w]; ok {
						n = in
					}
				}
				if got := strings.Count(s, w); got != n {
					t.Errorf("%s (inline %v): filter %s contains %q %d times, expected %d",
						c.where, inline, s, w, got, n)
				}
			}
		}
	}
}
