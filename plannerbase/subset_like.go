//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package plannerbase

import (
	"regexp"
	"strings"

	"github.com/couchbase/query/expression"
)

func (this *subset) visitLike(expr expression.LikeFunction) (any, error) {
	expr2 := this.expr2
	value2 := expr2.Value()
	if value2 != nil {
		return value2.Truth(), nil
	}

	if expr.EquivalentTo(expr2) {
		return true, nil
	}

	re := expr.Regexp()
	if re == nil {
		// Pattern is not a constant
		return this.visitDefault(expr)
	}

	prefix, complete := re.LiteralPrefix()
	if complete {
		eq := expression.NewEq(expr.First(), expression.NewConstant(prefix))
		return eq.Accept(this)
	}

	if prefix == "" {
		return this.visitDefault(expr)
	}

	switch expr2 := expr2.(type) {
	case *expression.Like:
		if _, ok := expr.(*expression.Like); !ok {
			return false, nil
		}
		return likeSubset(expr, expr2, re, prefix)
	case *expression.RegexpLike:
		if _, ok := expr.(*expression.RegexpLike); !ok {
			return false, nil
		}
		return likeSubset(expr, expr2, re, prefix)
	}

	var and expression.Expression
	le := expression.NewLE(expression.NewConstant(prefix), expr.First())
	if end, ok := expression.LikePrefixEnd(prefix); ok {
		and = expression.NewAnd(le, expression.NewLT(
			expr.First(),
			expression.NewConstant(end)))
	} else {
		and = expression.NewAnd(le, expression.NewLT(
			expr.First(),
			expression.EMPTY_ARRAY_EXPR))
	}

	return and.Accept(this)
}

func likeSubset(expr1, expr2 expression.LikeFunction, re1 *regexp.Regexp, prefix1 string) (any, error) {
	// make sure left-hand side matches
	if expr1 == nil || expr2 == nil || re1 == nil || prefix1 == "" || !expr1.First().EquivalentTo(expr2.First()) {
		return false, nil
	}

	re2 := expr2.Regexp()
	if re2 == nil || re1.NumSubexp() != re2.NumSubexp() {
		return false, nil
	}

	prefix2, complete := re2.LiteralPrefix()
	if complete || prefix2 == "" {
		return false, nil
	}

	// make sure prefix of re1 is superset of (i.e. more restrictive) prefix of re2
	len1 := len(prefix1)
	len2 := len(prefix2)
	if len1 < len2 || prefix1[:len2] != prefix2 {
		return false, nil
	}

	// make sure rest of pattern (excluding the prefix) is identical
	sub1, ok1 := strings.CutPrefix(re1.String(), regexp.QuoteMeta(prefix1))
	sub2, ok2 := strings.CutPrefix(re2.String(), regexp.QuoteMeta(prefix2))
	if ok1 != ok2 || sub1 != sub2 {
		return false, nil
	}

	if len1 == len2 {
		return true, nil
	}

	// the rest of the longer prefix has to match the start of the rest of re2: only .* matches any string
	// (and not with a repeat count, which can be 0)
	if !ok1 || !(strings.HasPrefix(sub2, "(.*)") || strings.HasPrefix(sub2, ".*")) || strings.HasPrefix(sub2, "(.*){") {
		return false, nil
	}
	if _, ok := expr2.(*expression.Like); !ok && strings.Contains(prefix1[len2:], "\n") {
		// the . of a REGEXP_LIKE doesn't match a newline
		return false, nil
	}

	return true, nil
}
