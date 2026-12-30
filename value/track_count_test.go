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
	"testing"
)

func refCnt(v Value) int32 {
	return v.(AnnotatedValue).RefCnt()
}

// The elements have one reference while the array or object is tracked, no matter how many times
func TestTrackCount(t *testing.T) {
	check := func(what string, v Value, want int32) {
		t.Helper()
		if got := refCnt(v); got != want {
			t.Errorf("%s: reference count is %d, want %d", what, got, want)
		}
	}

	// the new array has a reference for each element, the object only when it is tracked
	x, y := NewAnnotatedValue(1), NewAnnotatedValue(2)
	arr := NewTrackedValue([]interface{}{x})
	obj := NewTrackedValue(map[string]interface{}{"a": arr, "y": y})
	check("new array", x, 2)
	check("new object", y, 1)
	for i := 0; i < 3; i++ {
		obj.Track()
	}
	arr.Track()
	check("tracked, nested", x, 3)
	check("tracked", y, 2)
	for i := 0; i < 2; i++ {
		obj.Recycle()
	}
	check("still tracked, nested", x, 3)
	check("still tracked", y, 2)
	obj.Recycle()
	check("array still tracked", x, 3)
	check("last recycle", y, 1)
	arr.Recycle()
	check("last recycle, nested", x, 2)

	// recycled by its creator, and tracked again before that
	z := NewAnnotatedValue(3)
	proj := NewTrackedValue(make(map[string]interface{}, 1))
	proj.SetField("z", z)
	check("set field", z, 2)
	proj.Track()
	check("set field, tracked", z, 3)
	proj.Recycle()
	proj.Recycle()
	check("recycled by the creator", z, 1)
	proj.Track()
	check("tracked after that", z, 2)

	// other references of a new array
	u, v := NewAnnotatedValue(4), NewAnnotatedValue(5)
	arr = NewTrackedValue([]interface{}{u})
	arr.Track()
	app, _ := arr.Append([]interface{}{v})
	app.Track()
	arr.Recycle()
	check("append", u, 3)
	check("append, new element", v, 3)
	app.Recycle()
	check("append, recycled", u, 2)
	check("append, new element recycled", v, 2)
	sl, _ := app.Slice(1, 2)
	check("slice", u, 2)
	check("slice, element in it", v, 3)
	sl.Track()
	check("slice tracked", v, 4)
}

// The count is kept when the value is spilled to disk
func TestTrackCountSpill(t *testing.T) {
	for _, val := range []Value{
		NewTrackedValue([]interface{}{NewAnnotatedValue(1)}),
		NewTrackedValue(map[string]interface{}{"a": NewAnnotatedValue(1)}),
	} {
		val.Track()
		val.Track()
		var file bytes.Buffer
		buf := make([]byte, 128)
		if err := writeSpillValue(&file, val, buf); err != nil {
			t.Fatal(err)
		}
		v, err := readSpillValue(nil, &file, buf)
		if err != nil {
			t.Fatal(err)
		}
		read := v.(Value)
		var elem Value
		if read.Type() == ARRAY {
			elem, _ = read.Index(0)
		} else {
			elem, _ = read.Field("a")
		}
		want := refCnt(elem)
		read.Recycle()
		if got := refCnt(elem); got != want {
			t.Errorf("%v: reference count is %d after the first recycle, want %d", read, got, want)
		}
		read.Recycle()
		if got := refCnt(elem); got != want-1 {
			t.Errorf("%v: reference count is %d after the last recycle, want %d", read, got, want-1)
		}
		if file.Len() != 0 {
			t.Errorf("%v: %d bytes left", read, file.Len())
		}
	}
}

// Elements can be added and removed while the array or object is tracked
func TestTrackCountFields(t *testing.T) {
	for _, kind := range []Type{OBJECT, ARRAY} {
		var val Value
		var set func(v Value)
		x, y, z := NewAnnotatedValue(1), NewAnnotatedValue(2), NewAnnotatedValue(3)
		if kind == OBJECT {
			val = NewTrackedValue(map[string]interface{}{"a": x})
			val.SetField("b", y)
			set = func(v Value) { val.SetField("b", v) }
		} else {
			val = NewTrackedValue([]interface{}{x, y})
			set = func(v Value) { val.SetIndex(1, v) }
		}
		check := func(what string, v Value, want int32) {
			t.Helper()
			if got := refCnt(v); got != want {
				t.Errorf("%v %s: reference count is %d, want %d", kind, what, got, want)
			}
		}

		val.Track()
		val.Track()
		check("tracked", y, 3)
		set(MISSING_VALUE)
		check("removed", y, 2)
		set(z)
		check("added", z, 2)
		val.Recycle()
		check("added, still tracked", z, 2)
		val.Recycle()
		// the value has its own reference, it must not be released
		check("added, last recycle", z, 1)
		check("removed, last recycle", y, 2)

		// changing a copy has no effect on the original
		before := refCnt(x)
		c := val.CopyForUpdate()
		if kind == OBJECT {
			c.UnsetField("a")
		} else {
			c.SetIndex(0, MISSING_VALUE)
		}
		check("removed from a copy", x, before)
	}
}

// Track() of a value nested in others is not repeated for each level
func BenchmarkTrackNested(b *testing.B) {
	var v Value = NewAnnotatedValue(1)
	for i := 0; i < 8; i++ {
		v = NewTrackedValue([]interface{}{v, v, map[string]interface{}{"a": i}})
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		v.Track()
		v.Recycle()
	}
}
