//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"crypto/tls"
	"path/filepath"
	"testing"
)

// InitTLS with an unreadable CA file must not leave the client unencrypted.
func TestInitTLSFailsClosed(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.pem")

	c := &Client{}
	if err := c.InitTLS(missing, "", "", false, nil); err == nil {
		t.Fatalf("expected an error for an unreadable CA file")
	}
	if c.tlsConfig == nil {
		t.Fatalf("client left without a TLS configuration: connections would be unencrypted")
	}
	if c.tlsConfig.RootCAs == nil || c.tlsConfig.InsecureSkipVerify {
		t.Fatalf("fail-closed TLS configuration must trust no CA")
	}

	// an existing configuration is kept
	existing := &tls.Config{}
	c = &Client{tlsConfig: existing}
	if err := c.InitTLS(missing, "", "", false, nil); err == nil {
		t.Fatalf("expected an error for an unreadable CA file")
	}
	if c.tlsConfig != existing {
		t.Fatalf("existing TLS configuration was replaced by a failed InitTLS")
	}
	c.ClearTLS()
}
