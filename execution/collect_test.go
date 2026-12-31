//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package execution

import (
	"testing"

	"github.com/couchbase/query/value"
)

// MB-77059: the results of a RAW subquery keep integers above 2^53
func TestCollectActual(t *testing.T) {
	big := int64(1234567890123456789)
	for _, c := range []struct{ item, want interface{} }{
		{big, big}, {1.5, 1.5}, {"a", "a"}, {true, true}, {nil, nil},
	} {
		for _, item := range []value.Value{value.NewValue(c.item), value.NewAnnotatedValue(value.NewValue(c.item))} {
			if got := collectActual(item); got != c.want {
				t.Errorf("%v (%T): got %v (%T), want %v", c.item, item, got, got, c.want)
			}
		}
	}
	res := value.NewValue([]interface{}{collectActual(value.NewValue(big))})
	if s := res.String(); s != "[1234567890123456789]" {
		t.Errorf("got %s", s)
	}
}
