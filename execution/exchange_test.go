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

	"github.com/couchbase/query/plan"
)

func TestExchangeMoveChildren(t *testing.T) {
	var src, dst valueExchange

	newValueExchange(&src, 512)
	src.trackChildren(2)
	newValueExchange(&dst, 1)

	src.move(&dst)

	// children must stay with the source
	if dst.children != nil {
		t.Errorf("destination shares the source's children slice")
	}
	if src.children == nil {
		t.Errorf("source lost its children slice")
	}
	if cap(dst.items) != 512 || cap(src.items) != 1 {
		t.Errorf("items not moved: src cap %d, dst cap %d", cap(src.items), cap(dst.items))
	}
}

func TestExchangeMoveOperators(t *testing.T) {
	context := &Context{maxParallelism: 1}

	union := NewUnionAll(&plan.UnionAll{}, context, NewChannel(context), NewChannel(context))
	stream := NewStream(plan.NewStream(0, 0, 0, 0, true), context)
	sequence := NewSequence(&plan.Sequence{}, context, union, stream)
	if union.valueExchange.children == nil {
		t.Errorf("union lost its children slice")
	}
	if stream.valueExchange.children != nil || sequence.valueExchange.children != nil {
		t.Errorf("sequence operators share the union's children slice")
	}

	union = NewUnionAll(&plan.UnionAll{}, context, NewChannel(context), NewChannel(context))
	parallel := NewParallel(&plan.Parallel{}, context, union)
	if union.valueExchange.children == nil {
		t.Errorf("union lost its children slice")
	}
	if parallel.valueExchange.children != nil {
		t.Errorf("parallel shares the union's children slice")
	}
}
