/*
Copyright 2026-Present Couchbase, Inc.

Use of this software is governed by the Business Source License included in
the file licenses/BSL-Couchbase.txt.  As of the Change Date specified in that
file, in accordance with the Business Source License, use of this software will
be governed by the Apache License, Version 2.0, included in the file
licenses/APL2.txt.
*/

package execution

import (
	"testing"

	"github.com/couchbase/query/value"
)

// MB-75716: covered index scans box the primary key once per row and use the
// same value.Value for META().id and the primary key cover.

// Built at run time, not a constant, so the compiler cannot avoid boxing it.
var testPrimaryKey = string([]byte("order::1234"))

const testKeyCover = "(meta(`orders`).`id`)"

var testDocSink value.AnnotatedValue

// coveredRow builds a covered row the way the index scans do.
func coveredRow(b *base, key string) value.AnnotatedValue {
	pk := value.NewValue(key)
	av := b.newEmptyDocumentWithKey(pk, nil, nil)
	av.SetCover(testKeyCover, pk)
	return av
}

// coveredRowBoxedTwice builds a covered row the way the index scans did before
// MB-75716: the raw key for META().id and a second value.Value for the cover.
func coveredRowBoxedTwice(b *base, key string) value.AnnotatedValue {
	av := b.newEmptyDocumentWithKey(key, nil, nil)
	av.SetCover(testKeyCover, value.NewValue(key))
	return av
}

func TestCoveredRowKey(t *testing.T) {
	b := &base{}
	av := coveredRow(b, testPrimaryKey)

	id, ok := av.GetId().(value.Value)
	if !ok {
		t.Fatalf("META().id is %T, want value.Value", av.GetId())
	}
	if id.Type() != value.STRING || id.ToString() != testPrimaryKey {
		t.Errorf("META().id = %v, want %q", id, testPrimaryKey)
	}
	if cover := av.GetCover(testKeyCover); cover == nil || !cover.Equals(id).Truth() {
		t.Errorf("key cover = %v, want %q", cover, testPrimaryKey)
	}

	// META() reads meta.id through GetMetaMap
	if mid := value.NewValue(av.GetMetaMap()["id"]); mid.ToString() != testPrimaryKey {
		t.Errorf("GetMetaMap()[\"id\"] = %v, want %q", mid, testPrimaryKey)
	}

	key, ok := b.getDocumentKey(av, nil)
	if !ok || key != testPrimaryKey {
		t.Errorf("getDocumentKey() = %q, %v, want %q, true", key, ok, testPrimaryKey)
	}
}

func TestCoveredRowAllocs(t *testing.T) {
	b := &base{}
	shared := testing.AllocsPerRun(1000, func() { testDocSink = coveredRow(b, testPrimaryKey) })
	twice := testing.AllocsPerRun(1000, func() { testDocSink = coveredRowBoxedTwice(b, testPrimaryKey) })
	if shared != twice-1 {
		t.Errorf("covered row allocations: shared key %v, key boxed twice %v; "+
			"sharing the key should save exactly 1", shared, twice)
	}
}

func TestGetDocumentKey(t *testing.T) {
	b := &base{}

	// META().id set from a raw string (fetch, primary scans)
	av := b.newEmptyDocumentWithKey(testPrimaryKey, nil, nil)
	if key, ok := b.getDocumentKey(av, nil); !ok || key != testPrimaryKey {
		t.Errorf("raw string id: getDocumentKey() = %q, %v, want %q, true", key, ok, testPrimaryKey)
	}

	// META().id set from a value.Value (covered index scans)
	av = b.newEmptyDocumentWithKey(value.NewValue(testPrimaryKey), nil, nil)
	if key, ok := b.getDocumentKey(av, nil); !ok || key != testPrimaryKey {
		t.Errorf("value.Value id: getDocumentKey() = %q, %v, want %q, true", key, ok, testPrimaryKey)
	}
	allocs := testing.AllocsPerRun(1000, func() { b.getDocumentKey(av, nil) })
	if allocs != 0 {
		t.Errorf("getDocumentKey() with a value.Value id made %v allocations, want 0", allocs)
	}
}
