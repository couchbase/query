//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package gcagent

import (
	"crypto/x509"
	"path/filepath"
	"testing"
)

// InitTLS with unreadable certificates must not leave the transaction client unencrypted.
func TestInitTLSFailsClosed(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.pem")

	c := &Client{}
	if err := c.InitTLS(missing, missing, missing, nil); err == nil {
		t.Fatalf("expected an error for unreadable certificates")
	}
	if c.TLSRootCAs() == nil {
		t.Fatalf("client left without TLS: connections would be unencrypted")
	}

	// existing root CAs are kept
	existing := x509.NewCertPool()
	c = &Client{rootCAs: existing}
	if err := c.InitTLS(missing, missing, missing, nil); err == nil {
		t.Fatalf("expected an error for unreadable certificates")
	}
	if c.TLSRootCAs() != existing {
		t.Fatalf("existing root CAs were replaced by a failed InitTLS")
	}
}
