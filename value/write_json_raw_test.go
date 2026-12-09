//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package value

import (
	"bytes"
	"math"
	"testing"
)

// boxScalars wraps each raw scalar, map and slice, at every level, in NewValue().
// The old WriteJSON did this per element, so the boxed document gives the expected output.
func boxScalars(e any) any {
	switch e := e.(type) {
	case map[string]any:
		if e == nil {
			return NewValue(e)
		}
		rv := make(map[string]any, len(e))
		for k, v := range e {
			rv[k] = boxScalars(v)
		}
		return NewValue(rv)
	case []any:
		if e == nil {
			return NewValue(e)
		}
		rv := make([]any, len(e))
		for i, v := range e {
			rv[i] = boxScalars(v)
		}
		return NewValue(rv)
	case string, float64, float32, int64, int, bool:
		return NewValue(e)
	}
	return e
}

// rawJSONDoc returns a new document on each call, because some tests change it.
func rawJSONDoc() map[string]any {
	return map[string]any{
		"s":        "plain",
		"esc":      "quote\" back\\ <tag>&amp; \u00e9\u4e2d \t\n\x01",
		"empty":    "",
		"f_int":    float64(1000),
		"f_frac":   0.5,
		"f_neg":    -12.75,
		"f_big":    1e21,
		"f_small":  1.5e-7,
		"f_2_53":   float64(1 << 53),
		"f_huge":   1.8e19,
		"i_max":    int64(math.MaxInt64),
		"i_min":    int64(math.MinInt64),
		"go_int":   -42,
		"f32_int":  float32(8),
		"f32_frac": float32(0.1),
		"t":        true,
		"f":        false,
		"null":     nil,
		"missing":  MISSING_VALUE,
		"val":      NewValue("already a value"),
		"nested":   map[string]any{"a": "x", "b": float64(2), "c": []any{float64(1), "two", true, nil, 3.25}},
		"arr":      []any{"a", float64(7), int64(-1), false, map[string]any{"k": "v"}, []any{}},
		"obj0":     map[string]any{},
		"nilobj":   map[string]any(nil),
		"nilarr":   []any(nil),
		"deep":     []any{[]any{map[string]any{"x": []any{map[string]any{"y": MISSING_VALUE, "z": int64(1)}}}}},
	}
}

// TestWriteJSONRawScalars checks that raw scalars give the same JSON bytes as the
// same scalars boxed by NewValue().
func TestWriteJSONRawScalars(t *testing.T) {
	raw := objectValue(rawJSONDoc())
	boxed := boxScalars(rawJSONDoc()).(Value)
	orders := [][]string{nil, {"t", "s", "nosuch", "arr", "f_int", "nested", "missing", "esc", "deep", "nilobj"}}
	formats := []struct{ prefix, indent string }{{"", ""}, {"", "  "}, {"\n", "  "}, {"\n", "\t"}}

	for _, order := range orders {
		for _, f := range formats {
			for _, fast := range []bool{false, true} {
				var got, want bytes.Buffer
				if err := raw.WriteJSON(order, &got, f.prefix, f.indent, fast); err != nil {
					t.Fatal(err)
				}
				if err := boxed.WriteJSON(order, &want, f.prefix, f.indent, fast); err != nil {
					t.Fatal(err)
				}
				if got.String() != want.String() {
					t.Errorf("order %v prefix %q indent %q fast %v:\ngot  %s\nwant %s", order, f.prefix, f.indent, fast, got.String(), want.String())
				}
			}
		}
	}

	// arrays, and single-field objects (the fast path)
	for _, doc := range []Value{
		sliceValue(rawJSONDoc()["arr"].([]any)),
		sliceValue([]any{"x", float64(1.25), float64(3), int64(4), true, nil}),
		sliceValue([]any{7, -1, math.MaxInt64, float32(2), float32(0.1), float32(-1.5e20)}),
		objectValue(map[string]any{"only": "one"}),
		objectValue(map[string]any{"only": float64(42)}),
		objectValue(map[string]any{"only": 42}),
		objectValue(map[string]any{"only": float32(42)}),
		objectValue(map[string]any{"only": float32(0.1)}),
		objectValue(map[string]any{"only": MISSING_VALUE}),
		objectValue(map[string]any{"only": map[string]any{"a": []any{"b", 1}}}),
		objectValue(map[string]any{"only": []any{map[string]any{}}}),
		sliceValue([]any{map[string]any{"a": 1}, []any{[]any{}, "c"}, map[string]any(nil), []any(nil)}),
	} {
		boxedDoc := boxScalars(doc.Actual()).(Value)
		for _, f := range formats {
			for _, fast := range []bool{false, true} {
				var got, want bytes.Buffer
				if err := doc.WriteJSON(nil, &got, f.prefix, f.indent, fast); err != nil {
					t.Fatal(err)
				}
				if err := boxedDoc.WriteJSON(nil, &want, f.prefix, f.indent, fast); err != nil {
					t.Fatal(err)
				}
				if got.String() != want.String() {
					t.Errorf("%v prefix %q indent %q fast %v: got %s want %s", doc, f.prefix, f.indent, fast, got.String(), want.String())
				}
			}
		}
	}

	// fixed strings catch a bug that the raw and boxed paths share
	for _, c := range []struct {
		v    any
		want string
	}{
		{map[string]any{"a": float64(1000)}, `{"a":1000}`},
		{map[string]any{"a": 0.5, "b": "x"}, `{"a":0.5,"b":"x"}`},
		{[]any{float64(2), "y", true, nil}, `[2,"y",true,null]`},
		{map[string]any{"a": MISSING_VALUE, "b": int64(3)}, `{"b":3}`},
		{map[string]any{"a": 5, "b": -7}, `{"a":5,"b":-7}`},
		{map[string]any{"a": float32(8), "b": float32(0.5)}, `{"a":8,"b":0.5}`},
		{[]any{1, float32(2), float32(2.5)}, `[1,2,2.5]`},
		{map[string]any{"a": map[string]any{"b": []any{1, "c"}}, "d": []any{map[string]any{"e": MISSING_VALUE}}}, `{"a":{"b":[1,"c"]},"d":[{}]}`},
		{map[string]any{"a": map[string]any(nil), "b": []any(nil)}, `{"a":null,"b":null}`},
		{[]any{map[string]any(nil), []any(nil), []any{}}, `[null,null,[]]`},
	} {
		var b bytes.Buffer
		if err := NewValue(c.v).WriteJSON(nil, &b, "", "", false); err != nil {
			t.Fatal(err)
		}
		if b.String() != c.want {
			t.Errorf("%v: got %s want %s", c.v, b.String(), c.want)
		}
	}
}

func TestWriteJSONRawScalarsNoAlloc(t *testing.T) {
	obj := objectValue(rawJSONDoc())
	order := []string{"s", "esc", "f_frac", "f_int", "f32_frac", "f32_int", "i_max", "go_int", "t", "null", "missing", "nested", "arr", "deep"}
	arr := sliceValue([]any{"plain", 1.5, float64(3), float32(0.1), int64(-4), 70000, true, map[string]any{"k": "v"}, []any{"x", []any{}}})

	var buf bytes.Buffer
	for _, c := range []struct {
		name  string
		v     Value
		order []string
	}{{"object sorted", obj, nil},
		{"object ordered", obj, order},
		{"array", arr, nil}} {
		if n := testing.AllocsPerRun(100, func() {
			buf.Reset()
			if err := c.v.WriteJSON(c.order, &buf, "", "", true); err != nil {
				t.Fatal(err)
			}
		}); n != 0 {
			t.Errorf("%s: %v allocations, want 0", c.name, n)
		}
	}
}

func BenchmarkObjectWriteJSONRawScalars(b *testing.B) {
	// one scalar for each case of writeJSONOf (both outcomes of the float check)
	scalars := []struct {
		name string
		v    any
	}{
		{"string", "customer value"},
		{"float64_int", float64(1000)},
		{"float64_frac", 1000.25},
		{"float32_int", float32(1000)},
		{"float32_frac", float32(1000.25)},
		{"int64", int64(-1000)},
		{"int", 1000},
		{"bool", true},
	}

	// containers with different element types, for the map and slice cases of writeJSONOf
	maps := []struct {
		name string
		v    map[string]any
	}{
		{"scalars", map[string]any{"s": "customer value", "f": 1000.25, "i": int64(-1000), "b": true}},
		{"nested_map", map[string]any{"m": map[string]any{"a": "x", "b": float64(2)}}},
		{"nested_slice", map[string]any{"a": []any{"x", float64(1), false}}},
		{"empty", map[string]any{}},
	}
	slices := []struct {
		name string
		v    []any
	}{
		{"scalars", []any{"customer value", 1000.25, int64(-1000), true}},
		{"nested_map", []any{map[string]any{"a": "x", "b": float64(2)}}},
		{"nested_slice", []any{[]any{"x", float64(1), false}}},
		{"empty", []any{}},
	}

	raw := make(map[string]any)
	vals := make(map[string]any)
	var scalarOrder []string
	for _, s := range scalars {
		raw[s.name], vals[s.name] = s.v, NewValue(s.v)
		scalarOrder = append(scalarOrder, s.name)
	}

	rawMaps, valMaps := make(map[string]any), make(map[string]any)
	var mapOrder []string
	for _, m := range maps {
		rawMaps[m.name], valMaps[m.name] = m.v, NewValue(m.v)
		mapOrder = append(mapOrder, m.name)
	}

	rawSlices, valSlices := make(map[string]any), make(map[string]any)
	var sliceOrder []string
	for _, s := range slices {
		rawSlices[s.name], valSlices[s.name] = s.v, NewValue(s.v)
		sliceOrder = append(sliceOrder, s.name)
	}

	type benchCase struct {
		name  string
		v     Value
		order []string
	}
	cases := []benchCase{
		{"raw_scalar_fields_sorted", objectValue(raw), nil},
		{"raw_scalar_fields_ordered", objectValue(raw), scalarOrder},
		{"value_scalar_fields_sorted", objectValue(vals), nil},
		{"value_scalar_fields_ordered", objectValue(vals), scalarOrder},
		{"raw_map_fields_sorted", objectValue(rawMaps), nil},
		{"raw_map_fields_ordered", objectValue(rawMaps), mapOrder},
		{"value_map_fields_sorted", objectValue(valMaps), nil},
		{"value_map_fields_ordered", objectValue(valMaps), mapOrder},
		{"raw_slice_fields_sorted", objectValue(rawSlices), nil},
		{"raw_slice_fields_ordered", objectValue(rawSlices), sliceOrder},
		{"value_slice_fields_sorted", objectValue(valSlices), nil},
		{"value_slice_fields_ordered", objectValue(valSlices), sliceOrder},
	}
	// each type on its own: the array path and the single-field fast path
	type element struct {
		name string
		v    any
	}
	var elements []element
	for _, s := range scalars {
		elements = append(elements, element{"scalar_" + s.name, s.v})
	}
	for _, m := range maps {
		elements = append(elements, element{"map_" + m.name, m.v})
	}
	for _, s := range slices {
		elements = append(elements, element{"slice_" + s.name, s.v})
	}
	for _, e := range elements {
		arr := make([]any, 10)
		for i := range arr {
			arr[i] = e.v
		}
		cases = append(cases,
			benchCase{"raw_array_10_" + e.name, sliceValue(arr), nil},
			benchCase{"raw_single_field_" + e.name, objectValue(map[string]any{"only": e.v}), nil})
	}

	var buf bytes.Buffer
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				buf.Reset()
				c.v.WriteJSON(c.order, &buf, "", "", true)
			}
		})
	}
}
