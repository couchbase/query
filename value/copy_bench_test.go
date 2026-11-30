//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package value

import (
	"fmt"
	"strings"
	"testing"
)

var copyBenchDoc = []byte(`{"a":1,"b":"x","c":{"d":2},"CustomerName":"abc","n":1000,"arr":[1,2,3],"zz":true}`)

// a joined row: one entry per keyspace alias, each holding a KV document
func copyBenchRow(aliases int) map[string]any {
	m := make(map[string]any, aliases)
	for i := 0; i < aliases; i++ {
		d := NewAnnotatedValue(NewParsedValue(copyBenchDoc, false))
		d.SetMetaField(META_ID, fmt.Sprintf("k%d", i))
		m[fmt.Sprintf("alias%d", i)] = d
	}
	return m
}

// shallow copy, as done per row by join / unnest
func BenchmarkAnnotatedCopy(b *testing.B) {
	for _, n := range []int{1, 2, 4} {
		av := NewAnnotatedValue(objectValue(copyBenchRow(n)))
		b.Run(fmt.Sprintf("aliases_%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				av.Copy().Recycle()
			}
		})
		av2 := NewAnnotatedValue(objectValue(copyBenchRow(n)))
		av2.SetMetaField(META_ID, "k")
		av2.SetAttachment(ATT_UNNEST_POSITION, 1)
		b.Run(fmt.Sprintf("aliases_%d_meta_att", n), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				av2.Copy().Recycle()
			}
		})
	}
}

func copyForUpdateDoc() []byte {
	var sb strings.Builder
	sb.WriteString(`{`)
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&sb, `"s%d":"str%d","n%d":%d,"f%d":%d.5,"b%d":true,`, i, i, i, 1000+i, i, i, i)
	}
	sb.WriteString(`"nested":{"a":"x","b":12345,"c":[1,2,3,"y"]},"arr":[{"k":"v1","q":300},{"k":"v2","q":400}],"nul":null}`)
	return []byte(sb.String())
}

var copyForUpdateSink Value

// deep copy, as done by UPDATE / MERGE / fetch / project
func BenchmarkCopyForUpdate(b *testing.B) {
	obj := NewValue(NewParsedValue(copyForUpdateDoc(), false).Actual())
	b.Run("object_44_fields", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			copyForUpdateSink = obj.CopyForUpdate()
		}
	})
}

// a deep copy marshals the same as the original, and changing it at any
// level leaves the original untouched
func TestCopyForUpdateIsolation(t *testing.T) {
	orig := NewParsedValue(copyForUpdateDoc(), false)
	want := orig.String()
	obj := NewValue(orig.Actual())
	c := obj.CopyForUpdate()
	if c.String() != want {
		t.Fatalf("copy differs:\n%s\n%s", c.String(), want)
	}

	c.SetField("s0", "changed")
	c.SetField("added", "new")
	nv, _ := c.Field("nested")
	nv.SetField("a", "changed")
	nc, _ := nv.Field("c")
	nc.SetIndex(0, "changed")
	arr, _ := c.Field("arr")
	e0, _ := arr.Index(0)
	e0.SetField("k", "changed")
	arr.SetIndex(1, "changed")

	if got := obj.String(); got != want {
		t.Fatalf("original changed:\n%s\n%s", got, want)
	}
}

// a shallow copy is a separate top-level map sharing the elements
func TestCopyShallow(t *testing.T) {
	row := copyBenchRow(2)
	obj := objectValue(row)
	c := obj.Copy()
	if c.String() != obj.String() {
		t.Fatalf("copy differs")
	}
	c.SetField("alias9", "new")
	if _, ok := obj.Field("alias9"); ok {
		t.Fatalf("original top-level map changed")
	}
	a0, _ := c.Field("alias0")
	if a0 != row["alias0"] {
		t.Fatalf("elements not shared")
	}
	if objectValue(nil).Copy().(copiedObjectValue).objectValue != nil {
		t.Fatalf("nil map copy not nil")
	}
}
