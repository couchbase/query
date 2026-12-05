//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package gcagent

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// InitTLS with unreadable certificates must not leave the transaction client unencrypted.
func TestInitTLSFailsClosed(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.pem")

	c := &Client{}
	if err := c.InitTLS(missing, missing, missing, nil, false, "", "", nil); err == nil {
		t.Fatalf("expected an error for unreadable certificates")
	}
	if c.TLSRootCAs() == nil {
		t.Fatalf("client left without TLS: connections would be unencrypted")
	}

	// existing root CAs are kept
	existing := x509.NewCertPool()
	c = &Client{rootCAs: existing}
	if err := c.InitTLS(missing, missing, missing, nil, false, "", "", nil); err == nil {
		t.Fatalf("expected an error for unreadable certificates")
	}
	if c.TLSRootCAs() != existing {
		t.Fatalf("existing root CAs were replaced by a failed InitTLS")
	}
}

// An internal client certificate that cannot be loaded must not leave the transaction client unencrypted.
func TestInitTLSClientCertFailsClosed(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := writeSelfSigned(t, dir)
	missing := filepath.Join(dir, "missing.pem")

	c := &Client{}
	if err := c.InitTLS(certFile, certFile, keyFile, nil, true, missing, missing, nil); err == nil {
		t.Fatalf("expected an error for an unreadable internal client certificate")
	}
	if c.TLSRootCAs() == nil {
		t.Fatalf("client left without TLS: connections would be unencrypted")
	}
}

func writeSelfSigned(t *testing.T, dir string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile := filepath.Join(dir, "cert.pem")
	keyFile := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}
