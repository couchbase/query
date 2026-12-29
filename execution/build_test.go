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

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/plan"
)

// The operators of a subquery in FROM keep the keyspace of their alias if the outer query uses the same alias.
func TestAliasMap(t *testing.T) {
	inner := algebra.NewKeyspaceTermFromPath(algebra.NewPathLong("default", "b", "s", "tags"), "c", nil, nil)
	target := algebra.NewKeyspaceRefFromPath(algebra.NewPathLong("default", "b", "s", "contacts"), "c")
	outer := algebra.NewKeyspaceTermFromPath(target.Path(), "c", nil, nil)

	for name, set := range map[string]func(b *builder) error{
		"join": func(b *builder) error {
			b.setAliasMap(outer)
			return nil
		},
		"merge": func(b *builder) error {
			_, err := b.VisitMerge(plan.NewMerge(nil, target, nil, false, false, nil, nil, nil, nil, nil, nil, nil, 0, 0, 0, 0))
			return err
		},
	} {
		b := &builder{context: &Context{}, aliasMap: make(map[string]string, 8)}
		b.setAliasMap(inner)
		used := b.aliasMap // by the operators of the subquery
		if err := set(b); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if used["c"] != inner.PathString() || b.aliasMap["c"] != outer.PathString() {
			t.Errorf("%s: subquery %v, outer %v", name, used, b.aliasMap)
		}
	}
}
