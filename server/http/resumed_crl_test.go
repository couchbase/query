//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package http

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/couchbase/cbauth"
)

func testCert(t *testing.T, cn string, serial int64, isCA bool, parent *x509.Certificate,
	parentKey *ecdsa.PrivateKey) (*x509.Certificate, *ecdsa.PrivateKey) {

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		BasicConstraintsValid: true,
		IsCA:                  isCA,
	}
	if isCA {
		tmpl.KeyUsage = x509.KeyUsageCertSign
	} else {
		tmpl.KeyUsage = x509.KeyUsageDigitalSignature
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}
		tmpl.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
	}
	if parent == nil {
		parent, parentKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key
}

type resumeServer struct {
	addr      string
	cfg       atomic.Pointer[tls.Config] // swapped like HttpEndpoint.tlsConfig
	revoked   atomic.Bool
	fullCalls atomic.Int32 // CRL checks from VerifyPeerCertificate (full handshakes)
	resCalls  atomic.Int32 // CRL checks from VerifyConnection (resumed handshakes)
}

// startResumeServer mirrors ListenTLS: an outer listener config that hands out the
// current inner config from GetConfigForClient, so session tickets are encrypted with
// the outer config's keys and survive inner config rebuilds.
func startResumeServer(t *testing.T) *resumeServer {
	rs := &resumeServer{}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			return rs.cfg.Load(), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	rs.addr = ln.Addr().String()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				// ping/pong: the client's read also consumes the TLS 1.3 session ticket
				var b [1]byte
				if n, _ := c.Read(b[:]); n == 1 {
					c.Write(b[:])
				}
			}()
		}
	}()
	return rs
}

func (rs *resumeServer) validator(counter *atomic.Int32, revokedCert []byte) crlValidator {
	return func(rawCerts [][]byte, _ [][]*x509.Certificate, scope cbauth.CRLScope) error {
		counter.Add(1)
		if scope != cbauth.CRLScopeClientAuth {
			return errors.New("unexpected CRL scope")
		}
		if rs.revoked.Load() && len(rawCerts) > 0 && bytes.Equal(rawCerts[0], revokedCert) {
			return errors.New("certificate revoked")
		}
		return nil
	}
}

// setConfig builds a fresh inner config, as ListenTLS does on every TLS refresh.
func (rs *resumeServer) setConfig(ver uint16, srv tls.Certificate, clientCAs *x509.CertPool, revokedCert []byte) {
	full := rs.validator(&rs.fullCalls, revokedCert)
	rs.cfg.Store(&tls.Config{
		Certificates: []tls.Certificate{srv},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    clientCAs,
		MinVersion:   ver,
		MaxVersion:   ver,
		VerifyPeerCertificate: func(raw [][]byte, chains [][]*x509.Certificate) error {
			return full(raw, chains, cbauth.CRLScopeClientAuth)
		},
		VerifyConnection: resumedCRLCheck(rs.validator(&rs.resCalls, revokedCert)),
	})
}

func resumeDial(addr string, cfg *tls.Config) (bool, error) {
	c, err := tls.Dial("tcp", addr, cfg)
	if err != nil {
		return false, err
	}
	defer c.Close()
	var b [1]byte
	if _, err := c.Write(b[:]); err != nil {
		return c.ConnectionState().DidResume, err
	}
	// the reply can arrive together with close_notify (n == 1, err == io.EOF)
	if n, err := c.Read(b[:]); n != 1 {
		return c.ConnectionState().DidResume, err
	}
	return c.ConnectionState().DidResume, nil
}

// MB-75748: a client certificate revoked after its TLS session was cached must not
// be accepted on a resumed handshake, and a session whose chain is no longer rooted
// in the current ClientCAs must not resume either.
func TestResumedSessionCRLCheck(t *testing.T) {
	ca, caKey := testCert(t, "ca", 1, true, nil, nil)
	srvCert, srvKey := testCert(t, "server", 2, false, ca, caKey)
	cliCert, cliKey := testCert(t, "client", 3, false, ca, caKey)
	ca2, _ := testCert(t, "ca2", 4, true, nil, nil)

	pool := x509.NewCertPool()
	pool.AddCert(ca)
	pool2 := x509.NewCertPool()
	pool2.AddCert(ca2)
	srv := tls.Certificate{Certificate: [][]byte{srvCert.Raw}, PrivateKey: srvKey}

	for _, ver := range []uint16{tls.VersionTLS12, tls.VersionTLS13} {
		for _, rotate := range []bool{false, true} {
			t.Run(fmt.Sprintf("tls%x/rotate=%v", ver, rotate), func(t *testing.T) {
				rs := startResumeServer(t)
				rs.setConfig(ver, srv, pool, cliCert.Raw)
				cliCfg := &tls.Config{
					Certificates:       []tls.Certificate{{Certificate: [][]byte{cliCert.Raw}, PrivateKey: cliKey}},
					RootCAs:            pool,
					ClientSessionCache: tls.NewLRUClientSessionCache(4),
					MinVersion:         ver,
					MaxVersion:         ver,
				}

				if _, err := resumeDial(rs.addr, cliCfg); err != nil {
					t.Fatalf("initial handshake: %v", err)
				}
				if resumed, err := resumeDial(rs.addr, cliCfg); err != nil || !resumed {
					t.Fatalf("expected resumption, resumed=%v err=%v", resumed, err)
				}
				if rs.resCalls.Load() != 1 {
					t.Fatalf("resumed handshake CRL checks = %d, want 1", rs.resCalls.Load())
				}

				if !rotate {
					// Revoke the client certificate. The rejection must come from the
					// resumed-handshake check, not from a fallback full handshake.
					rs.revoked.Store(true)
					full := rs.fullCalls.Load()
					if _, err := resumeDial(rs.addr, cliCfg); err == nil {
						t.Fatal("revoked client certificate accepted on resumed session")
					}
					if rs.resCalls.Load() != 2 || rs.fullCalls.Load() != full {
						t.Fatalf("revoked session not rejected on resumption: resumed checks %d, full checks %d->%d",
							rs.resCalls.Load(), full, rs.fullCalls.Load())
					}
				} else {
					// Replace the trusted CA via a config rebuild. crypto/tls must refuse
					// to resume a session whose chain is not rooted in the new ClientCAs,
					// and the fallback full handshake must fail.
					rs.setConfig(ver, srv, pool2, cliCert.Raw)
					if _, err := resumeDial(rs.addr, cliCfg); err == nil {
						t.Fatal("client certificate from removed CA accepted")
					}
					if rs.resCalls.Load() != 1 {
						t.Fatal("session resumed after CA rotation")
					}
				}
			})
		}
	}
}
