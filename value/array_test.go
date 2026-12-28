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

// MB-76664: don't allocate an array that can't be stored in a document
func TestSetIndexLimit(t *testing.T) {
	arr := NewValue([]interface{}{1, 2}).CopyForUpdate()
	for _, index := range []int{1 << 62, 5000000000000, _MAX_ARRAY_LENGTH, _MAX_ARRAY_GAP + 3} {
		if arr.SetIndex(index, 1) == nil {
			t.Errorf("index %d: expected an error", index)
		}
	}
	if l := len(arr.Actual().([]interface{})); l != 2 {
		t.Errorf("array changed, length %d", l)
	}
	for _, index := range []int{1, 2, 3, 1000} {
		if err := arr.SetIndex(index, index); err != nil {
			t.Errorf("index %d: unexpected error %v", index, err)
		}
		if v, ok := arr.Index(index); !ok || !v.EquivalentTo(NewValue(index)) {
			t.Errorf("index %d: found %v", index, v)
		}
	}
	if l := len(arr.Actual().([]interface{})); l != 1001 {
		t.Errorf("unexpected length %d", l)
	}
	if IsArrayIndexTooLarge(_MAX_ARRAY_LENGTH, _MAX_ARRAY_LENGTH+1) {
		t.Errorf("an existing element can always be set")
	}
}
