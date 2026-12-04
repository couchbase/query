//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

//go:build enterprise

package http

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// A failed node-to-node TLS setup must not leave the plain HTTP client in place:
// no request, and so no cluster credentials, may reach a peer unencrypted.
func TestSetConnectionSecurityConfigFailsClosed(t *testing.T) {
	var requests, withAuth int32
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		if r.Header.Get("Authorization") != "" {
			atomic.AddInt32(&withAuth, 1)
		}
		w.Write([]byte("{}"))
	}))
	defer peer.Close()

	sr := NewSystemRemoteAccess(nil).(*systemRemoteHttp)
	missing := filepath.Join(t.TempDir(), "no-such-ca.pem")

	// plaintext defaults, then encryption with an unreadable CA file
	if err := sr.SetConnectionSecurityConfig(missing, "", true, false, "", "", nil); err == nil {
		t.Fatalf("expected an error for an unreadable CA file")
	}
	cp := sr.getCommParams()
	if !cp.useSecurePort {
		t.Fatalf("plain HTTP endpoint still selected after a failed TLS setup")
	}
	_, err := sr.doRemoteEndpointOp(peer.URL+"/admin/ping", "GET", "", "ping", "", "", cp, "user", "secret")
	if err == nil {
		t.Fatalf("expected the request to fail")
	}
	if n := atomic.LoadInt32(&requests); n != 0 {
		t.Fatalf("%d request(s) reached the peer (%d with credentials)", n, atomic.LoadInt32(&withAuth))
	}

	// a later successful update replaces the fail-closed client
	if err := sr.SetConnectionSecurityConfig("", "", false, false, "", "", nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cp = sr.getCommParams()
	if cp.useSecurePort {
		t.Fatalf("encryption off should use the plain endpoint")
	}
	if _, err := sr.doRemoteEndpointOp(peer.URL+"/admin/ping", "GET", "", "ping", "", "", cp, "", ""); err != nil {
		t.Fatalf("request with encryption off failed: %v", err)
	}
	if n := atomic.LoadInt32(&requests); n != 1 {
		t.Fatalf("expected 1 request, got %d", n)
	}
}

// A failed refresh keeps TLS parameters that are already in place.
func TestSetConnectionSecurityConfigKeepsExistingTLS(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()

	dir := t.TempDir()
	caFile := filepath.Join(dir, "ca.pem")
	writeCertPEM(t, caFile, ts.Certificate().Raw)

	sr := NewSystemRemoteAccess(nil).(*systemRemoteHttp)
	if err := sr.SetConnectionSecurityConfig(caFile, "", true, false, "", "", nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	good := sr.getCommParams()

	if err := sr.SetConnectionSecurityConfig(filepath.Join(dir, "missing.pem"), "", true, false, "", "", nil); err == nil {
		t.Fatalf("expected an error for an unreadable CA file")
	}
	if sr.getCommParams() != good {
		t.Fatalf("existing TLS parameters were replaced by a failed refresh")
	}
}

// An internal client certificate that cannot be loaded must not leave the plain HTTP client in place.
func TestSetConnectionSecurityConfigClientCertFailsClosed(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()

	dir := t.TempDir()
	caFile := filepath.Join(dir, "ca.pem")
	writeCertPEM(t, caFile, ts.Certificate().Raw)
	missing := filepath.Join(dir, "missing.pem")

	sr := NewSystemRemoteAccess(nil).(*systemRemoteHttp)
	if err := sr.SetConnectionSecurityConfig(caFile, "", true, true, missing, missing, nil); err == nil {
		t.Fatalf("expected an error for an unreadable internal client certificate")
	}
	cp := sr.getCommParams()
	if !cp.useSecurePort {
		t.Fatalf("plain HTTP endpoint still selected after a failed client certificate load")
	}
	if _, ok := cp.client.Transport.(*failClosedTransport); !ok {
		t.Fatalf("expected the fail-closed transport, got %T", cp.client.Transport)
	}
}

func writeCertPEM(t *testing.T, file string, der []byte) {
	t.Helper()
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := pem.Encode(f, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
		t.Fatal(err)
	}
}
