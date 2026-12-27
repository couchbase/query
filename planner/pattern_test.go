//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package planner

import (
	"regexp"
	"testing"

	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/value"
)

// The condition for a SUFFIXES() index must be TRUE for all of the documents the predicate is TRUE for, and it is on elements
// that SUFFIXES() has.
func TestSuffixesPatterns(t *testing.T) {
	sequences := func(elements []string, max int) []string {
		rv := []string{""}
		for start, n := 0, 0; n < max; n++ {
			end := len(rv)
			for ; start < end; start++ {
				for _, e := range elements {
					rv = append(rv, rv[start]+e)
				}
			}
		}
		return rv
	}

	items := make([]value.Value, 0, 1000)
	for _, s := range sequences([]string{"a", "b", ";", "%", "\\", "\n"}, 4) {
		items = append(items, value.NewValue(map[string]any{"b": s}))
	}

	field := expression.NewIdentifier("b")
	preds := make([]expression.Expression, 0, 2000)
	for _, p := range sequences([]string{"a", "b", ";", ".", ".*", "*", "\\b", "\\B", "|", "^", "$", "(?m)", "\\Q"}, 3) {
		if _, err := regexp.Compile(p); err == nil {
			preds = append(preds, expression.NewRegexpContains(field, expression.NewConstant(p)),
				expression.NewRegexpLike(field, expression.NewConstant(p)))
		}
	}
	for _, p := range sequences([]string{"a", "b", "%", "_", "\\\\", "\\%", "\n"}, 4) {
		preds = append(preds, expression.NewLike(field, expression.NewConstant(p), expression.DEFAULT_ESCAPE_EXPR))
	}
	for _, p := range sequences([]string{"a", "b", "%", "_", "\\"}, 3) {
		preds = append(preds, expression.NewContains(field, expression.NewConstant(p)))
	}

	index := 0
	for _, pred := range preds {
		mapped, err := newPattern(map[string]string{"b": "s", "`b`": "s"}, nil, nil).Map(pred.Copy())
		if err != nil {
			t.Fatalf("%s: %v", pred, err)
		}
		and, ok := mapped.(*expression.And)
		if !ok {
			// not used
			if rv, err := pred.Evaluate(value.NewValue(map[string]any{"b": ""}), nil); err != nil || !rv.Truth() {
				t.Errorf("%s: the index is not used", pred)
			}
			continue
		}
		index++
		for _, item := range items {
			rv, err := pred.Evaluate(item, nil)
			if err != nil {
				t.Fatalf("%s: %v", pred, err)
			}
			if !rv.Truth() {
				continue
			}
			rv, err = and.Operands()[1].Evaluate(item, expression.NewIndexContext())
			if err != nil || !rv.Truth() {
				t.Errorf("%s: not found with %s: %v %v", pred, and.Operands()[1], item, err)
				break
			}
		}
	}
	if index < len(preds)/3 {
		t.Errorf("the index is used for only %d of %d", index, len(preds))
	}
}

// An alternation with a common prefix must not need a scan of all of the index.
func TestSuffixesPatternsAlternation(t *testing.T) {
	field := expression.NewIdentifier("b")
	pattern := expression.NewConstant("abc|abd")
	for _, pred := range []expression.Expression{
		expression.NewRegexpLike(field, pattern), expression.NewRegexpContains(field, pattern),
	} {
		mapped, err := newPattern(map[string]string{"b": "s", "`b`": "s"}, nil, nil).Map(pred.Copy())
		if err != nil {
			t.Fatalf("%s: %v", pred, err)
		}
		any := mapped.(*expression.And).Operands()[1].(*expression.Any)
		suffix := any.Satisfies().(*expression.RegexpLike).Second().Value()
		if suffix == nil {
			t.Fatalf("%s: no suffix: %s", pred, any)
		}
		if prefix, _ := regexp.MustCompile(suffix.ToString()).LiteralPrefix(); prefix != "ab" {
			t.Errorf("%s: suffix %v, prefix %q", pred, suffix, prefix)
		}
	}
}
