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

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/expression/search"
	base "github.com/couchbase/query/plannerbase"
	"github.com/couchbase/query/value"
)

type testFTSIndex struct {
	datastore.FTSIndex
}

func (this *testFTSIndex) Pageable(order []string, offset, limit int64, query, options expression.Expression) bool {
	return true
}

// MB-76715: ORDER BY, LIMIT given to a search index only if collation and nulls position are known and the index can do it
func TestSearchOrder(t *testing.T) {
	option := func(s string) expression.Expression {
		switch s {
		case "":
			return nil
		case "$p":
			return algebra.NewNamedParameter("p")
		}
		return expression.NewConstant(s)
	}
	keyspace := expression.NewIdentifier("t")
	field := expression.NewField(keyspace, expression.NewFieldName("name", false))
	entry := &indexEntry{index: &testFTSIndex{},
		sargKeys: expression.Expressions{search.NewSearch(keyspace, expression.NewConstant("apple"))}}

	for _, test := range []struct {
		descending, nullsPos, arg string
		score                     string // order of SEARCH_SCORE(), none if empty
		flex                      bool   // order of a field is in the request
		flexDescending            bool
	}{
		{"", "", "", "score ASC", true, false},
		{"asc", "", "", "score ASC", true, false},
		{"desc", "", "", "score DESC", true, true},
		{"", "last", "", "score ASC", true, false},
		{"desc", "LAST", "", "score DESC", true, true},
		{"", "first", "", "score ASC", false, false},
		{"desc", "first", "", "score DESC", false, false},

		{"$p", "", "", "", false, false},
		{"", "$p", "", "", false, false},
		{"$p", "last", "", "", false, false},
		{"$p", "", "desc", "score DESC", true, true},
		{"$p", "", "asc", "score ASC", true, false},
		{"desc", "$p", "last", "score DESC", true, true},
		{"", "$p", "first", "score ASC", false, false},
	} {
		name := "direction " + test.descending + " nulls " + test.nullsPos + " $p " + test.arg
		newBuilder := func(expr expression.Expression) *builder {
			b := &builder{context: &PrepareContext{}, baseKeyspaces: map[string]*base.BaseKeyspace{"t": nil}}
			if test.arg != "" {
				b.context.SetNamedArgs(map[string]value.Value{"p": value.NewValue(test.arg)})
			}
			b.order = algebra.NewOrder(algebra.SortTerms{
				algebra.NewSortTerm(expr, option(test.descending), option(test.nullsPos))})
			return b
		}

		_, orders, err := newBuilder(search.NewSearchScore(entry.sargKeys[0].(*search.Search).IndexMetaField())).searchPagination([]*indexEntry{entry}, nil, "t")
		if err != nil || len(orders) > 1 || (len(orders) == 1) != (test.score != "") ||
			(len(orders) == 1 && orders[0] != test.score) {
			t.Errorf("score, %s: expected %q, actual %q %v", name, test.score, orders, err)
		}

		request := newBuilder(field).buildFTSFlexRequest("t", field, nil, nil)
		if request.CheckPageable != test.flex || (len(request.Order) == 1) != test.flex ||
			(test.flex && request.Order[0].Descending != test.flexDescending) {
			t.Errorf("flex, %s: expected %v, actual %v %v", name, test.flex, request.CheckPageable, request.Order)
		}

		// META().id is always there: position of NULLS has no effect
		metaId := expression.NewField(expression.NewMeta(keyspace), expression.NewFieldName("id", false))
		request = newBuilder(metaId).buildFTSFlexRequest("t", field, nil, nil)
		if request.CheckPageable != (test.score != "") {
			t.Errorf("flex, META().id, %s: expected %v, actual %v", name, test.score != "", request.CheckPageable)
		}

		// ORDER BY t: whole document, also when it is the alias of the projection
		b := newBuilder(keyspace)
		if request := b.buildFTSFlexRequest("t", field, nil, nil); request.CheckPageable {
			t.Errorf("flex, keyspace, %s: order must not be in the request", name)
		}
		b.projection = algebra.NewProjection(false, algebra.ResultTerms{algebra.NewResultTerm(keyspace, false, "t")}, nil)
		if request := b.buildFTSFlexRequest("t", field, nil, nil); request.CheckPageable {
			t.Errorf("flex, alias of keyspace, %s: order must not be in the request", name)
		}

		// join: ORDER BY, LIMIT are for the result of the join
		b = newBuilder(field)
		b.baseKeyspaces["u"] = nil
		if request := b.buildFTSFlexRequest("t", field, nil, nil); request.CheckPageable {
			t.Errorf("flex, join, %s: order must not be in the request", name)
		}
	}
}
