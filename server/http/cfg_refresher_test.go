//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package http

import (
	"errors"
	"testing"

	"github.com/couchbase/cbauth"
)

// A failed refresh's change flags are added to the next call until a call succeeds.
func TestCfgRefresherCarriesFailedFlags(t *testing.T) {
	const certs = cbauth.CFG_CHANGE_CERTS_TLSCONFIG
	const encryption = cbauth.CFG_CHANGE_CLUSTER_ENCRYPTION

	var got []uint64
	fail := true
	r := &cfgRefresher{apply: func(c uint64) error {
		got = append(got, c)
		if fail {
			return errors.New("refresh failed")
		}
		return nil
	}}

	steps := []struct {
		in, want uint64
		fail     bool
	}{
		{certs, certs, true},                    // fails
		{encryption, certs | encryption, true},  // retry with other flags: both, fails again
		{encryption, certs | encryption, false}, // both, succeeds
		{encryption, encryption, false},         // nothing carried after a success
	}
	for i, s := range steps {
		fail = s.fail
		err := r.refresh(s.in)
		if (err != nil) != s.fail {
			t.Fatalf("step %d: error %v, expected failure %v", i, err, s.fail)
		}
		if got[i] != s.want {
			t.Fatalf("step %d: apply got flags %#x, want %#x", i, got[i], s.want)
		}
	}
}
