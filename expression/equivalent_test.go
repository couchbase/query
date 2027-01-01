//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"testing"

	"github.com/couchbase/query/functions"
)

func TestFieldNameCaseEquivalent(t *testing.T) { // MB-77012
	field := func(name string, ci bool) Expression {
		f := NewField(NewIdentifier("d"), NewFieldName(name, ci))
		f.SetCaseInsensitive(ci)
		return f
	}
	for _, tc := range []struct {
		a, b     Expression
		expected bool
	}{
		{field("city", false), field("city", false), true},
		{field("city", false), field("City", false), false},
		{field("city", true), field("City", true), true},
		{field("city", true), field("city", false), false},
		{field("city", false), field("city", true), false},
	} {
		if tc.a.EquivalentTo(tc.b) != tc.expected {
			t.Errorf("%v, %v: expected %v", tc.a, tc.b, tc.expected)
		}
	}
	names := make(map[string]bool)
	field("city", true).FieldNames(NewIdentifier("d"), names)
	field("city", false).FieldNames(NewIdentifier("d"), names)
	if !names["city"] {
		t.Errorf("expected city to be in any case: %v", names)
	}
}

// d.`city`i and `city`i, which gets the keyspace when it is formalized, are the same
func TestIdentifierCaseEquivalent(t *testing.T) {
	ident := NewIdentifier("city")
	ident.SetCaseInsensitive(true)
	expr, err := NewFormalizer("d", nil).Map(ident)
	if err != nil {
		t.Fatal(err)
	}
	field := NewField(NewIdentifier("d"), NewFieldName("City", true))
	field.SetCaseInsensitive(true)
	if !expr.EquivalentTo(field) || !field.EquivalentTo(expr) {
		t.Errorf("%v is not equivalent to %v", expr, field)
	}
}

func TestSliceEquivalent(t *testing.T) { // MB-77056
	a, one := NewIdentifier("a"), NewConstant(1)
	if NewSlice(a, one).EquivalentTo(NewSliceEnd(a, one)) || NewSliceEnd(a, one).EquivalentTo(NewSlice(a, one)) {
		t.Errorf("a[1:] is equivalent to a[:1]")
	}
	if !NewSlice(a, one).EquivalentTo(NewSlice(a, one)) || !NewSliceEnd(a, one).EquivalentTo(NewSliceEnd(a, one)) {
		t.Errorf("a slice is not equivalent to itself")
	}
}

type testFunctionName struct {
	functions.FunctionName
	key string
}

func (this *testFunctionName) Key() string {
	return this.key
}

func TestUserDefinedFunctionEquivalent(t *testing.T) { // MB-77055
	udf := func(name string, arg interface{}) Expression {
		return NewUserDefinedFunction(&testFunctionName{key: name}, NewConstant(arg))
	}
	if udf("default:month_start", 1).EquivalentTo(udf("default:month_end", 1)) {
		t.Errorf("different functions are equivalent")
	}
	if udf("default:month_start", 1).EquivalentTo(udf("default:month_start", 2)) {
		t.Errorf("calls with different arguments are equivalent")
	}
	if !udf("default:month_start", 1).EquivalentTo(udf("default:month_start", 1)) {
		t.Errorf("the same calls are not equivalent")
	}
}
