//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"fmt"
	"sync"
	"testing"

	"github.com/couchbase/query/value"
)

// MB-76529: a plan or an inline function is shared, so REDACT() is evaluated by several streams and requests at the same time,
// each with its own document and options.
func TestRedactConcurrent(t *testing.T) {
	doc := map[string]any{"name": "Asha", "ssn": "123-45-6789", "o": map[string]any{"card": "4111-1111"}}
	expr := NewRedact(NewIdentifier("d"), NewIdentifier("o1"), NewIdentifier("o2"))
	items := []value.Value{
		value.NewValue(map[string]any{"d": doc,
			"o1": map[string]any{"pattern": "ssn"}, "o2": map[string]any{"pattern": "card"}}),
		value.NewValue(map[string]any{"d": doc,
			"o1": map[string]any{"pattern": "name"}, "o2": map[string]any{"pattern": "ssn", "omit": true}}),
	}
	expected := []value.Value{
		value.NewValue(map[string]any{"name": "Asha", "ssn": "xxx-xx-xxxx",
			"o": map[string]any{"card": "xxxx-xxxx"}}),
		value.NewValue(map[string]any{"name": "xxxx", "o": map[string]any{"card": "4111-1111"}}),
	}

	const streams = 8
	errs := make([]string, streams)
	var wg sync.WaitGroup
	for s := 0; s < streams; s++ {
		wg.Add(1)
		go func(s int) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					errs[s] = fmt.Sprintf("panic: %v", r)
				}
			}()
			n := s % len(items)
			for i := 0; i < 2000; i++ {
				rv, err := expr.Evaluate(items[n], nil)
				if err != nil {
					errs[s] = err.Error()
					return
				} else if !rv.EquivalentTo(expected[n]) {
					errs[s] = fmt.Sprintf("expected %v, actual %v", expected[n], rv)
					return
				}
			}
		}(s)
	}
	wg.Wait()
	for s, e := range errs {
		if e != "" {
			t.Errorf("stream %d: %s", s, e)
		}
	}
}

// U+0130 has a lower case that a case-insensitive regular expression doesn't match
func TestRedactIgnoreCase(t *testing.T) {
	for _, names := range [][]string{{"S\u0130C\u0130L", "sicil"}, {"S\u0130C\u0130L", "S\u0130C\u0130L"}, {"sicil", "S\u0130C\u0130L"}, {"\u212Aey", "key"}} {
		for _, regex := range []bool{true, false} {
			doc := NewConstant(value.NewValue(map[string]any{names[0]: "123", "other": "123"}))
			options := NewConstant(value.NewValue(map[string]any{"pattern": names[1], "ignorecase": true, "regex": regex}))
			rv, err := NewRedact(doc, options).Evaluate(nil, nil)
			if err != nil || !rv.EquivalentTo(value.NewValue(map[string]any{names[0]: "xxx", "other": "123"})) {
				t.Errorf("name %s, pattern %s: actual %v %v", names[0], names[1], rv, err)
			}
		}
	}
}

// The document must not be returned in clear text because of the options.
func TestRedactPattern(t *testing.T) {
	doc := NewConstant(value.NewValue(map[string]any{"Name": "Asha", "ssn": "123-45-6789"}))
	all := map[string]any{"Name": "xxxx", "ssn": "xxx-xx-xxxx"}
	for _, c := range []struct {
		options  map[string]any
		expected any
	}{
		{map[string]any{"pattern": "^\\D+$"}, all},
		{map[string]any{"pattern": "^\\D+$", "ignorecase": true}, all},
		{map[string]any{"pattern": "^\\S+$", "ignorecase": true}, all},
		{map[string]any{"pattern": "NAME", "ignorecase": true}, map[string]any{"Name": "xxxx", "ssn": "123-45-6789"}},
		{map[string]any{"pattern": "name"}, map[string]any{"Name": "Asha", "ssn": "123-45-6789"}},
		{map[string]any{"pattern": "a.e", "ignorecase": true, "regex": false},
			map[string]any{"Name": "Asha", "ssn": "123-45-6789"}},
		{map[string]any{"pattern": nil}, nil},
		{map[string]any{"pattern": 5}, nil},
		{map[string]any{}, all},
	} {
		rv, err := NewRedact(doc, NewConstant(value.NewValue(c.options))).Evaluate(nil, nil)
		if err != nil || !rv.EquivalentTo(value.NewValue(c.expected)) {
			t.Errorf("%v: expected %v, actual %v %v", c.options, c.expected, rv, err)
		}
	}
}

// MB-63937
func TestRedactExactAlternatives(t *testing.T) {
	doc := map[string]interface{}{"Name": "a", "zz": "bb", "Named": "cc", "ssn": "555"}
	for _, test := range []struct{ pattern, expect string }{
		{`Name|zz`, `{"Name":"x","Named":"cc","ssn":"555","zz":"xx"}`},
		{`^Name|^zz$`, `{"Name":"x","Named":"cc","ssn":"555","zz":"xx"}`},
		{`Name`, `{"Name":"x","Named":"cc","ssn":"555","zz":"bb"}`},
		{`q|s.n|r`, `{"Name":"a","Named":"cc","ssn":"xxx","zz":"bb"}`},
	} {
		options := NewConstant(map[string]interface{}{"pattern": test.pattern, "exact": true})
		v, err := NewRedact(NewConstant(doc), options).Evaluate(nil, NewIndexContext())
		if err != nil {
			t.Fatalf("%s: %v", test.pattern, err)
		}
		if v.String() != test.expect {
			t.Errorf("%s: got %s, expected %s", test.pattern, v.String(), test.expect)
		}
	}
}
