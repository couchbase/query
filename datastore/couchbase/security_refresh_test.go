//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"errors"
	"testing"

	"github.com/couchbase/cbauth"
	"github.com/couchbase/query/datastore"
)

func TestSkipSecurityRefresh(t *testing.T) {
	cfg := func(minVersion uint16) *datastore.ConnectionSecurityConfig {
		return &datastore.ConnectionSecurityConfig{
			CAFile:                  "/missing/ca.pem",
			CertFile:                "/missing/chain.pem",
			KeyFile:                 "/missing/pkey.pem",
			ClusterEncryptionConfig: cbauth.ClusterEncryptionConfig{EncryptData: true},
			TLSConfig:               cbauth.TLSConfig{MinVersion: minVersion, CipherSuites: []uint16{0x1301, 0x1302}},
		}
	}
	tlsErr := errors.New("unable to read certificate")
	s := &store{}

	steps := []struct {
		name string
		err  error
		cfg  *datastore.ConnectionSecurityConfig
		skip bool
	}{
		{"first failure refreshes", tlsErr, cfg(0x0303), false},
		{"same settings fail again: skip", tlsErr, cfg(0x0303), true},
		{"minimum TLS version changed: refresh", tlsErr, cfg(0x0304), false},
		{"changed settings fail again: skip", tlsErr, cfg(0x0304), true},
		{"success refreshes", nil, cfg(0x0304), false},
		{"failure after a success refreshes", tlsErr, cfg(0x0304), false},
	}
	for _, st := range steps {
		if got := s.skipSecurityRefresh(st.err, st.cfg); got != st.skip {
			t.Fatalf("%s: skip %v, want %v", st.name, got, st.skip)
		}
	}
}
