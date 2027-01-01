//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"testing"

	"github.com/couchbase/query/auth"
)

// The permission for a sequence has its whole name, also with a backtick or a dot in it
func TestSequencePermission(t *testing.T) {
	for target, want := range map[string]string{
		"default:b.s.seq":       "cluster.collection[b:s:seq].n1ql.sequences!execute",
		"default:b.s.a`b":       "cluster.collection[b:s:a`b].n1ql.sequences!execute",
		"default:b.s.`a.b`":     "cluster.collection[b:s:a.b].n1ql.sequences!execute",
		"default:b.s.`a`.b`":    "cluster.collection[b:s:a`.b].n1ql.sequences!execute",
		"default:`b.x`.s.`a.b`": "cluster.collection[b.x:s:a.b].n1ql.sequences!execute",
		"default:`b.x`.s":       "cluster.scope[b.x:s].n1ql.sequences!execute",
		"default:b.s":           "cluster.scope[b:s].n1ql.sequences!execute",
	} {
		pair := auth.PrivilegePair{Target: target, Priv: auth.PRIV_QUERY_USE_SEQUENCES}
		namespace, keyspace, obj := namespaceKeyspaceTypeFromPrivPair(pair)
		got, err := privilegeString(namespace, keyspace, obj, pair.Priv)
		if err != nil || got != want {
			t.Errorf("%s: got %s, %v", target, got, err)
		}
	}
}
