//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package plan

import (
	"fmt"
	"testing"
)

// The plan for a transaction depends on the keyspaces of the statement that it has changed
func TestGetTxPrepared(t *testing.T) {
	keyspaces := make(map[string]bool, 6)
	for i := 0; i < 6; i++ {
		keyspaces[fmt.Sprintf("default:b.s.c%d", i)] = false
	}
	newPrepared := func(typ string) *Prepared {
		p := NewPrepared(nil, nil, keyspaces, nil, nil)
		p.SetType(typ)
		return p
	}
	delta := func(names ...string) map[string]bool {
		rv := make(map[string]bool, len(names))
		for _, n := range names {
			rv["default:b.s."+n] = true
		}
		return rv
	}

	p := newPrepared("SELECT")
	if tx, _ := p.GetTxPrepared(delta("other")); tx != p {
		t.Errorf("no keyspace of the statement changed: expected its own plan")
	}
	tx, hash := p.GetTxPrepared(delta("c1", "c2"))
	if tx != nil {
		t.Fatalf("expected no plan")
	}
	tx12 := newPrepared("SELECT")
	p.SetTxPrepared(tx12, hash)
	if tx, _ = p.GetTxPrepared(delta("c2", "other", "c1")); tx != tx12 {
		t.Errorf("plan for the same keyspaces isn't reused")
	}
	for _, d := range []map[string]bool{delta("c1"), delta("c1", "c2", "c3"), delta("c3")} {
		if tx, _ = p.GetTxPrepared(d); tx != nil {
			t.Errorf("%v: plan for other keyspaces used", d)
		}
	}

	// limited number of plans
	for i := 1; i < 64; i++ {
		var names []string
		for j := 0; j < 6; j++ {
			if i&(1<<uint(j)) != 0 {
				names = append(names, fmt.Sprintf("c%d", j))
			}
		}
		_, hash = p.GetTxPrepared(delta(names...))
		newest := newPrepared("SELECT")
		p.SetTxPrepared(newest, hash)
		if tx, _ = p.GetTxPrepared(delta(names...)); tx != newest {
			t.Errorf("%v: the new plan isn't kept", names)
		}
	}
	if len(p.txPrepareds) != _TX_PREPAREDS {
		t.Errorf("%d plans, expected %d", len(p.txPrepareds), _TX_PREPAREDS)
	}

	// DELETE always has a plan for transactions
	p = newPrepared("DELETE")
	for _, d := range []map[string]bool{delta(), delta("other")} {
		tx, hash = p.GetTxPrepared(d)
		if tx == p || hash == "" {
			t.Errorf("DELETE %v: own plan used", d)
		}
	}
}

func TestRemoveTxPrepared(t *testing.T) {
	prepared := NewPrepared(nil, nil, map[string]bool{"default:a": false}, nil, nil)
	first, second := NewPrepared(nil, nil, nil, nil, nil), NewPrepared(nil, nil, nil, nil, nil)
	delta := map[string]bool{"default:a": true}

	_, hashCode := prepared.GetTxPrepared(delta)
	prepared.SetTxPrepared(first, hashCode)
	prepared.SetTxPrepared(second, hashCode)

	// another request has replaced it
	prepared.RemoveTxPrepared(first, hashCode)
	if p, _ := prepared.GetTxPrepared(delta); p != second {
		t.Errorf("the new plan is gone")
	}
	prepared.RemoveTxPrepared(second, hashCode)
	if p, _ := prepared.GetTxPrepared(delta); p != nil {
		t.Errorf("the plan is still there")
	}
}
