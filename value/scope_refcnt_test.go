//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package value

import (
	"testing"
)

// These tests read RefCnt() of values that are already back in their pools. That is only
// safe because they don't run in parallel with other tests that use the pools.

// newOuterRow builds a row the way Alias and Fetch do (execution/alias.go, base.go
// newEmptyDocumentWithKey): an annotated value wrapping a nested scope. annotatedValue's
// SetField() tracks the element twice (scope and annotated value), which matches the
// nested scope's recycle(-2).
func newOuterRow(parent Value, field string, elem Value) *annotatedValue {
	row := NewAnnotatedValue(NewNestedScopeValue(parent)).(*annotatedValue)
	row.SetField(field, elem)
	elem.Recycle() // tracked as a field now
	return row
}

// CopyForUpdate() shares the parent with a reference, released when the copy is
// recycled: the parent must get back to the pool once everything is recycled
func TestScopeCopyForUpdateParentRefCnt(t *testing.T) {
	parent := NewScopeValue(map[string]any{"p": 1}, nil)
	row := NewScopeValue(map[string]any{"a": 1}, parent)
	if n := parent.RefCnt(); n != 2 {
		t.Fatalf("parent refcnt %d after row creation, want 2", n)
	}
	c := row.CopyForUpdate().(*ScopeValue)
	if n := parent.RefCnt(); n != 3 {
		t.Errorf("parent refcnt %d after CopyForUpdate(), want 3", n)
	}
	if c.Parent() != Value(parent) {
		t.Errorf("CopyForUpdate() does not share the parent")
	}
	if v, ok := c.Field("p"); !ok || v.Actual() != float64(1) {
		t.Errorf("copy cannot see the parent's field: %v %v", v, ok)
	}
	c.Recycle()
	row.Recycle()
	if n := parent.RefCnt(); n != 1 {
		t.Errorf("parent refcnt %d after copy and row recycled, want 1", n)
	}
	parent.Recycle()
	if n := parent.RefCnt(); n != 0 {
		t.Errorf("parent refcnt %d after its own recycle, want 0 (back in the pool)", n)
	}
}

// the parent's elements must stay alive while a CopyForUpdate() of the row uses them,
// also once the row and the parent's creator have let go (recursive recycle), and be
// recycled exactly once when the copy lets go
func TestScopeCopyForUpdateParentContentAlive(t *testing.T) {
	newElem := func() *annotatedValue { return NewAnnotatedValue(map[string]any{"x": 1}).(*annotatedValue) }
	cases := []struct {
		name   string
		parent func(elem *annotatedValue) Value
	}{
		{"outer row parent", func(elem *annotatedValue) Value {
			return newOuterRow(nil, "outer", elem)
		}},
		{"annotated parent with tracked object", func(elem *annotatedValue) Value {
			return NewAnnotatedValue(NewTrackedValue(map[string]any{"outer": elem}))
		}},
	}
	for _, c := range cases {
		elem := newElem()
		parent := c.parent(elem)
		row := NewScopeValue(map[string]any{"a": 1}, parent)
		parent.Recycle() // the creator lets go: the row holds the parent
		cp := row.CopyForUpdate().(*ScopeValue)
		row.Recycle()
		if n := elem.RefCnt(); n <= 0 {
			t.Errorf("%s: parent's element recycled (refcnt %d) while the copy uses it", c.name, n)
		}
		if v, ok := cp.Field("outer"); !ok || v != Value(elem) {
			t.Errorf("%s: copy lost the parent's element: %v %v", c.name, v, ok)
		}
		cp.Recycle()
		if n := elem.RefCnt(); n != 0 {
			t.Errorf("%s: parent's element refcnt %d after the copy is recycled, want 0", c.name, n)
		}
	}
}

// a row created from a scope inherits the covers of its outer row (InheritCovers()): its
// covers have the outer row's covers as parent, and annotatedValue.CopyForUpdate() copies
// them, so the outer covers must stay balanced too
func TestScopeCopyForUpdateCoversParentRefCnt(t *testing.T) {
	outer := NewAnnotatedValue(NewNestedScopeValue(nil)).(*annotatedValue)
	outer.SetCover("c0", NewValue(1)) // a covering scan on the outer keyspace
	oc := outer.Covers().(*ScopeValue)
	inner := NewAnnotatedValue(NewScopeValue(map[string]any{}, outer)).(*annotatedValue)
	if ic, ok := inner.Covers().(*ScopeValue); !ok || ic.Parent() != Value(oc) {
		t.Fatalf("inner row's covers do not have the outer row's covers as parent")
	}
	before := oc.RefCnt()
	c := inner.CopyForUpdate() // e.g. OBJECT_PUT(self, ...) on the inner row
	if n := oc.RefCnt(); n != before+1 {
		t.Errorf("outer covers refcnt %d after CopyForUpdate(), want %d (shared)", n, before+1)
	}
	c.Recycle()
	if n := oc.RefCnt(); n != before {
		t.Errorf("outer covers refcnt %d after the copy is recycled, want %d", n, before)
	}
	inner.Recycle()
	outer.Recycle()
}

// Copy() of a nested scope shares the elements: recycling the source must not
// recycle them, and the source keeps its objectValue (Map() works)
func TestScopeNestedCopySharesContent(t *testing.T) {
	av := NewAnnotatedValue(map[string]any{"x": 1}).(*annotatedValue)
	row := newOuterRow(nil, "d", av)
	src := row.GetValue().(*ScopeValue)
	before := av.RefCnt()

	c := src.Copy().(*ScopeValue)
	if _, ok := src.Value.(objectValue); !ok {
		t.Fatalf("Copy() changed the source's value type to %T", src.Value)
	}
	_ = src.Map()
	row.Recycle()
	if n := av.RefCnt(); n != before {
		t.Errorf("shared element refcnt %d after source recycle, want %d", n, before)
	}
	if v, ok := c.Field("d"); !ok || v != Value(av) {
		t.Errorf("copy lost the shared element: %v %v", v, ok)
	}
	c.Recycle()

	// without a copy the elements are recycled, exactly once
	av2 := NewAnnotatedValue(map[string]any{"x": 1}).(*annotatedValue)
	row2 := newOuterRow(nil, "d", av2)
	row2.Recycle()
	if n := av2.RefCnt(); n != 0 {
		t.Errorf("element refcnt %d after recycle of an uncopied scope, want 0", n)
	}
}

// Copy() of the same (parent) scope from many goroutines: run with -race. Clean on its
// own and with the rest of the package. If scopes recycled earlier in the same test binary
// had filled more than half of util.LocklessPool's slots (1024 of 2048), -race would also
// report the pool's intentionally non-atomic counters in scopePool.Get().
func TestScopeCopyConcurrent(t *testing.T) {
	parent := NewNestedScopeValue(nil)
	parent.SetField("outer", NewAnnotatedValue(map[string]any{"o": 1}))
	const workers = 16
	done := make(chan struct{}, workers)
	for range workers {
		go func() {
			for range 200 {
				c := parent.Copy()
				if _, ok := c.Field("outer"); !ok {
					t.Error("copy lost a field")
				}
				// no Recycle(): util.LocklessPool's unsynchronized counters would
				// be reported by the race detector, hiding what this test checks
			}
			done <- struct{}{}
		}()
	}
	for range workers {
		<-done
	}
}

// per-row CopyForUpdate() of a row with an outer scope (e.g. OBJECT_PUT(self, ...) or a
// LET on a shared row in a correlated subquery), and Copy() of a nested scope
func BenchmarkScopeCopy(b *testing.B) {
	doc := NewAnnotatedValue(map[string]any{"a": 1, "b": "x"})
	b.Run("copy_for_update_with_parent", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			parent := NewScopeValue(map[string]any{"p": 1}, nil)
			row := NewScopeValue(map[string]any{"d": doc}, parent)
			parent.Recycle() // the row holds the parent now
			c := row.CopyForUpdate()
			c.Recycle()
			row.Recycle()
		}
	})
	b.Run("nested_copy", func(b *testing.B) {
		src := NewNestedScopeValue(nil)
		src.SetField("d", doc)
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			src.Copy().Recycle()
		}
	})
}
