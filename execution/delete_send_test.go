//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package execution

import (
	"slices"
	"testing"

	"github.com/couchbase/query/value"
)

// DELETE ... RETURNING returns only the documents the keyspace deleted, in the statement's order, whatever the
// order the keyspace returns them in; e.g. not a document another statement deleted since the scan
func TestSendDeleted(t *testing.T) {
	keys := []string{"a", "b", "c", "a"}
	batch := make([]value.AnnotatedValue, len(keys))
	pairs := make(value.Pairs, len(keys))
	for i, k := range keys {
		batch[i] = value.NewAnnotatedValue(map[string]any{"i": i})
		pairs[i] = value.Pair{Name: k}
	}

	for _, c := range []struct {
		name    string
		deleted []string
		sent    []int
	}{
		{"all", []string{"a", "b", "c", "a"}, []int{0, 1, 2, 3}},
		{"none", nil, nil},
		{"subset out of order", []string{"c", "a"}, []int{0, 2}},
		{"duplicate deleted once", []string{"a"}, []int{0}},
		{"unknown name", []string{"z", "b"}, []int{1}},
	} {
		dpairs := make(value.Pairs, len(c.deleted))
		for i, k := range c.deleted {
			dpairs[i] = value.Pair{Name: k}
		}

		var sent, discarded []int
		index := func(item value.AnnotatedValue) int {
			v, _ := item.Field("i")
			return int(value.AsNumberValue(v).Int64())
		}
		ok := sendMutated(batch, pairs, mutatedNames(dpairs),
			func(item value.AnnotatedValue) bool { sent = append(sent, index(item)); return true },
			func(item value.AnnotatedValue) { discarded = append(discarded, index(item)) })

		if !ok || !slices.Equal(sent, c.sent) {
			t.Errorf("%v: sent %v, expected %v", c.name, sent, c.sent)
		}
		if len(sent)+len(discarded) != len(batch) {
			t.Errorf("%v: sent %v and discarded %v, expected every item once", c.name, sent, discarded)
		}
	}

	// a send that fails stops the batch
	n := 0
	if sendMutated(batch, pairs, mutatedNames(pairs), func(value.AnnotatedValue) bool { n++; return false },
		func(value.AnnotatedValue) {}) || n != 1 {
		t.Errorf("a failed send did not stop the batch: %v sends", n)
	}
}
