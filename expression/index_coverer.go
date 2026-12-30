//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"github.com/couchbase/query/value"
)

type Coverer struct {
	MapperBase

	covers       []*Cover
	filterCovers map[*Cover]value.Value
}

func NewCoverer(covers []*Cover, filterCovers map[*Cover]value.Value) *Coverer {
	rv := &Coverer{
		covers:       covers,
		filterCovers: filterCovers,
	}

	rv.mapFunc = func(expr Expression) (Expression, error) {
		for _, c := range covers {
			if c.Covered().EquivalentTo(expr) {
				return c, nil
			}
		}

		for c, _ := range filterCovers {
			if c.Covered().EquivalentTo(expr) {
				return c, nil
			}
		}

		return expr, expr.MapChildren(rv)
	}

	rv.mapper = rv
	return rv
}

func NewSimpleCoverer(covers []*Cover, filterCovers map[*Cover]value.Value) *Coverer {
	// skip covers for GROUPBY/AGGREGATES
	for i := range covers {
		if covers[i].HasExprFlag(EXPR_IS_GROUP_COVER | EXPR_IS_AGG_COVER) {
			covers = covers[:i]
			break
		}
	}
	return NewCoverer(covers, filterCovers)
}

func (this *Coverer) CoverExpr(expr Expression) (Expression, error) {
	if expr != nil {
		return this.Map(expr)
	}
	return expr, nil

}

func (this *Coverer) Covers() []*Cover {
	return this.covers
}

func (this *Coverer) FilterCovers() map[*Cover]value.Value {
	return this.filterCovers
}

// Constant

func (this *Coverer) VisitConstant(expr *Constant) (interface{}, error) {
	return expr, nil
}

// Parameters

func (this *Coverer) VisitNamedParameter(expr NamedParameter) (interface{}, error) {
	return expr, nil
}

func (this *Coverer) VisitPositionalParameter(expr PositionalParameter) (interface{}, error) {
	return expr, nil
}

// Subquery

func (this *Coverer) VisitSubquery(expr Subquery) (interface{}, error) {
	coverer := this.ForSubquery(expr.IsCorrelated(), expr.GetCorrelation())
	if coverer == nil {
		return expr, nil
	}
	return expr, expr.MapChildren(coverer)
}

// The coverer for the expressions of a subquery, nil if it doesn't need one: only with the covers of keyspaces that the
// subquery is correlated with. It can have another keyspace with the same alias as one of the others:
//
//	FROM p USE KEYS (SELECT RAW c.pid FROM c) JOIN c ON KEY c.pid FOR p
//	FROM (SELECT c.pid FROM c) AS s JOIN c ON c.pid = s.pid
func (this *Coverer) ForSubquery(correlated bool, correlation map[string]uint32) *Coverer {
	if !correlated {
		return nil
	} else if len(correlation) == 0 {
		return this
	}

	covers := make([]*Cover, 0, len(this.covers))
	for _, c := range this.covers {
		if refersTo(c, correlation) {
			covers = append(covers, c)
		}
	}
	filterCovers := make(map[*Cover]value.Value, len(this.filterCovers))
	for c, v := range this.filterCovers {
		if refersTo(c, correlation) {
			filterCovers[c] = v
		}
	}

	if len(covers) == len(this.covers) && len(filterCovers) == len(this.filterCovers) {
		return this
	} else if len(covers) == 0 && len(filterCovers) == 0 {
		return nil
	}
	return NewCoverer(covers, filterCovers)
}

// Whether the expression has one of the identifiers, or has no identifier
func refersTo(expr Expression, names map[string]uint32) bool {
	found, any := false, false
	var visit func(expr Expression)
	visit = func(expr Expression) {
		switch expr := expr.(type) {
		case *Identifier:
			any = true
			if _, ok := names[expr.Identifier()]; ok {
				found = true
			}
		case *Cover:
			visit(expr.Covered())
		default:
			for _, child := range expr.Children() {
				visit(child)
			}
		}
	}
	visit(expr)
	return found || !any
}

// Cover
func (this *Coverer) VisitCover(expr *Cover) (interface{}, error) {
	return expr, nil
}
