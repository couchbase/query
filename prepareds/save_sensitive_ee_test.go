//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

//go:build enterprise

package prepareds

import (
	"testing"

	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/settings"
)

// only the statements with a secret are not saved, not those with the words in a string or a comment
func TestPersistSensitive(t *testing.T) {
	for _, tc := range []struct {
		reqType string
		text    string
		saved   bool
	}{
		{"SELECT", `PREPARE SAVE p AS SELECT * FROM b WHERE event = "x"`, true},
		{"SELECT", `PREPARE SAVE p AS SELECT * FROM b WHERE event = "create user"`, true},
		{"DELETE", `PREPARE SAVE p AS DELETE FROM b /* alter user */`, true},
		{"ALTER_USER", `PREPARE SAVE p AS ALTER USER u PASSWORD 'secret'`, false},
		{"CREATE_CREDENTIALSTORE", `PREPARE SAVE p AS CREATE CREDENTIALSTORE c WITH {"key":"secret"}`, false},
		{"EXPLAIN", `PREPARE SAVE p AS EXPLAIN ALTER USER u PASSWORD 'secret'`, false},
		{"SELECT", `PREPARE SAVE p AS SELECT f("ALTER USER u PASSWORD 'secret'")`, false},
		{"", `ALTER USER u PASSWORD 'secret'`, false},
	} {
		fake := stubSavedPlans(t, settings.PS_MODE_OFF)
		prepared := &plan.Prepared{}
		prepared.SetName("p")
		prepared.SetType(tc.reqType)
		prepared.SetText(tc.text)
		prepared.SetPersist(true)
		if err := persistPrepared(prepared); err != nil {
			t.Errorf("%s: error %v", tc.text, err)
		}
		if (len(fake.saves) != 0) != tc.saved {
			t.Errorf("%s: saves %v, expected saved %v", tc.text, fake.saves, tc.saved)
		}
	}
}
