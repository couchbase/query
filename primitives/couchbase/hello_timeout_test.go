//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/couchbase/gomemcached"
	memcached "github.com/couchbase/gomemcached/client"
)

// a memcached that accepts connections and answers HELLO after helloDelay and everything else after delay (never, if
// negative)
func handshakeNode(t *testing.T, helloDelay, delay time.Duration) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer conn.Close()
				go func() { <-done; conn.Close() }()
				br := bufio.NewReader(conn)
				hdr := make([]byte, gomemcached.HDR_LEN)
				for {
					req := &gomemcached.MCRequest{}
					if _, err := req.Receive(br, hdr); err != nil {
						return
					}
					d := delay
					if req.Opcode == gomemcached.HELLO {
						d = helloDelay
					}
					if d < 0 {
						continue
					}
					time.Sleep(d)
					res := &gomemcached.MCResponse{Opcode: req.Opcode, Opaque: req.Opaque, Status: gomemcached.SUCCESS}
					if req.Opcode == gomemcached.SASL_LIST_MECHS {
						res.Body = []byte("PLAIN")
					}
					if _, err := conn.Write(res.Bytes()); err != nil {
						return
					}
				}
			}()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		close(done)
		wg.Wait()
	})
	return ln.Addr().String()
}

func setHandshakeTimeouts(t *testing.T, hello, setup time.Duration) {
	oldHello, oldSetup, oldXerror := DefaultDialTimeout, DefaultTimeout, EnableXerror
	DefaultDialTimeout, DefaultTimeout, EnableXerror = hello, setup, true // a feature, so that HELLO is sent
	t.Cleanup(func() { DefaultDialTimeout, DefaultTimeout, EnableXerror = oldHello, oldSetup, oldXerror })
}

// A node that accepts a connection but doesn't answer HELLO (e.g. its memcached is stopped) fails the connection after
// the connection timeout, not DefaultTimeout
func TestMkConnHelloTimeout(t *testing.T) {
	setHandshakeTimeouts(t, 200*time.Millisecond, time.Minute)
	host := handshakeNode(t, -1, -1)

	start := time.Now()
	conn, _, err := defaultMkConn(host, &basicAuth{u: "user", p: "pass"}, nil, "b")
	if err == nil {
		conn.Close()
		t.Fatalf("connected to a node that doesn't answer HELLO")
	}
	if !isSetupTimeout(err) || !isTimeoutError(err) {
		t.Errorf("error %v isn't a setup timeout", err)
	}
	if el := time.Since(start); el > 5*time.Second {
		t.Errorf("failed after %v, expected about the connection timeout", el)
	}
}

// The rest of the setup, which can wait for credentials, keeps DefaultTimeout: a node that answers HELLO at once and
// authenticates slower than the connection timeout connects, with no deadline left on the connection
func TestMkConnSlowAuth(t *testing.T) {
	setHandshakeTimeouts(t, 100*time.Millisecond, time.Minute)
	host := handshakeNode(t, 0, 300*time.Millisecond)

	conn, _, err := defaultMkConn(host, &basicAuth{u: "user", p: "pass"}, nil, "b")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close()

	// no deadline left: a request answered later than the connection timeout still succeeds
	if _, err := conn.Send(&gomemcached.MCRequest{Opcode: gomemcached.NOOP}); err != nil {
		t.Errorf("request after connect: %v", err)
	}
}

// A node that doesn't authenticate in time fails the connection with a timeout that isn't a HELLO timeout
func TestMkConnAuthTimeout(t *testing.T) {
	setHandshakeTimeouts(t, time.Second, 200*time.Millisecond)
	host := handshakeNode(t, 0, -1)

	conn, _, err := defaultMkConn(host, &basicAuth{u: "user", p: "pass"}, nil, "b")
	if err == nil {
		conn.Close()
		t.Fatalf("connected to a node that doesn't authenticate")
	}
	if isSetupTimeout(err) || !isTimeoutError(err) {
		t.Errorf("error %v: expected a timeout that isn't a setup timeout", err)
	}
}

// A HELLO or TLS handshake timeout, with no new map and no replica, is retried with backoff until the node answers; a
// timeout authenticating isn't retried
func TestGetVbConnectionSetupTimeoutRetried(t *testing.T) {
	readTimeout := errors.New("read tcp 127.0.0.1:50000->127.0.0.1:11210: i/o timeout")
	for _, c := range []struct {
		what  string
		err   error
		retry bool
	}{
		{"HELLO timeout", setupTimeoutError{readTimeout, "HELLO"}, true},
		{"TLS handshake timeout", setupTimeoutError{context.DeadlineExceeded, "TLS handshake"}, true},
		{"auth timeout", readTimeout, false},
	} {
		b, _ := notAvailableTestBucket(t, false, 0)
		failures := 2
		b.getConnPool(0).mkConn = func(h string, ah AuthHandler, tlsConfig *tls.Config,
			bucketName string) (*memcached.Client, string, error) {
			if failures > 0 {
				failures--
				return nil, "", c.err
			}
			return testMkConn(h, ah, tlsConfig, bucketName)
		}
		calls := 0
		err := b.do3(0, func(mc *memcached.Client, vb uint16) error {
			calls++
			return nil
		}, false, false, false, minBackOffRetriesLimit)
		switch {
		case c.retry && (err != nil || calls != 1 || failures != 0):
			t.Errorf("%s: expected the operation to run after 2 retries, got %v, %d calls, %d failures left", c.what,
				err, calls, failures)
		case !c.retry && (err == nil || calls != 0 || failures != 1):
			t.Errorf("%s: expected it to fail without a retry, got %v, %d calls, %d failures left", c.what, err, calls,
				failures)
		}
	}
}

// Only the step's deadline passing is a setup timeout, not other errors isTimeoutError takes, such as no route to
// host. A setup timeout is a timeout to isTimeoutError (which the
// per-node bulk get's nodeUnreachable uses too), though the TLS handshake's context error alone isn't
func TestMarkSetupTimeout(t *testing.T) {
	readDeadline := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
	noRoute := errors.New("read tcp 127.0.0.1:50000->127.0.0.1:11210: connect: no route to host")
	for _, c := range []struct {
		what     string
		err      error
		step     string
		deadline error
		marked   bool
	}{
		{"HELLO deadline", readDeadline, "HELLO", os.ErrDeadlineExceeded, true},
		{"HELLO no route", noRoute, "HELLO", os.ErrDeadlineExceeded, false},
		{"TLS handshake deadline", context.DeadlineExceeded, "TLS handshake", context.DeadlineExceeded, true},
	} {
		err := markSetupTimeout(c.err, c.step, c.deadline)
		if isSetupTimeout(err) != c.marked {
			t.Errorf("%s: setup timeout %v, expected %v", c.what, isSetupTimeout(err), c.marked)
		}
		if c.marked && (!isTimeoutError(err) || !errors.Is(err, c.deadline)) {
			t.Errorf("%s: %v isn't a timeout to isTimeoutError, or lost its cause", c.what, err)
		}
	}
}

// Of the errors a TLS connect fails with, only the handshake timing out is a setup timeout: not the TCP connect timing
// out (the node unreachable), whose real error also matches context.DeadlineExceeded
func TestMarkTLSHandshakeTimeout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	// a dialer whose deadline has passed: the connect itself times out
	_, connectTimeout := tls.DialWithDialer(&net.Dialer{Deadline: time.Now().Add(-time.Second)}, "tcp",
		ln.Addr().String(), &tls.Config{})
	if !errors.Is(connectTimeout, context.DeadlineExceeded) {
		t.Fatalf("connect timeout %v doesn't match context.DeadlineExceeded: the test no longer covers the case", connectTimeout)
	}
	if err := markTLSHandshakeTimeout(connectTimeout); isSetupTimeout(err) {
		t.Errorf("a TCP connect timeout (%v) is marked as a TLS handshake timeout", connectTimeout)
	}
	if err := markTLSHandshakeTimeout(context.DeadlineExceeded); !isSetupTimeout(err) || !isTimeoutError(err) {
		t.Errorf("a handshake timeout isn't marked: %v", err)
	}
	if markTLSHandshakeTimeout(nil) != nil {
		t.Errorf("no error marked")
	}
}

// A TLS connection whose handshake isn't answered in time fails as a setup timeout
func TestMkConnTLSHandshakeTimeout(t *testing.T) {
	old := connectTLS
	connectTLS = func(prot, dest string, config *tls.Config) (*memcached.Client, error) {
		return nil, context.DeadlineExceeded // as tls.DialWithDialer fails a handshake past the dial timeout
	}
	t.Cleanup(func() { connectTLS = old })

	_, _, err := defaultMkConn("127.0.0.1:11207", &basicAuth{u: "user", p: "pass"}, &tls.Config{}, "b")
	if !isSetupTimeout(err) || !isTimeoutError(err) {
		t.Errorf("error %v isn't a setup timeout", err)
	}
}

// A node that never answers HELLO is retried for no longer in all than DefaultTimeout, not for every retry allowed
func TestGetVbConnectionHelloTimeoutBounded(t *testing.T) {
	old := DefaultTimeout
	DefaultTimeout = 300 * time.Millisecond
	t.Cleanup(func() { DefaultTimeout = old })

	b, _ := notAvailableTestBucket(t, false, 0)
	attempts := 0
	b.getConnPool(0).mkConn = func(h string, ah AuthHandler, tlsConfig *tls.Config,
		bucketName string) (*memcached.Client, string, error) {
		attempts++
		return nil, "", setupTimeoutError{&net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}, "HELLO"}
	}
	start := time.Now()
	err := b.do3(0, func(mc *memcached.Client, vb uint16) error { return nil }, false, false, false,
		minBackOffRetriesLimit)
	if err == nil {
		t.Fatalf("expected the operation to fail")
	}
	if el := time.Since(start); el > 2*time.Second || attempts >= minBackOffRetriesLimit {
		t.Errorf("failed after %v and %d attempts, expected about %v and fewer than %d", el, attempts,
			DefaultTimeout, minBackOffRetriesLimit)
	}
}

// The operations retrying a node that doesn't answer HELLO refresh at most once an interval between them
func TestGetVbConnectionHelloTimeoutRefreshes(t *testing.T) {
	for _, c := range []struct {
		interval  time.Duration
		refreshes int32
	}{{time.Hour, 1}, {0, 3}} {
		old := setupRefreshInterval
		setupRefreshInterval = c.interval
		b, refreshes := notAvailableTestBucket(t, false, 0)
		failures := 3
		b.getConnPool(0).mkConn = func(h string, ah AuthHandler, tlsConfig *tls.Config,
			bucketName string) (*memcached.Client, string, error) {
			if failures > 0 {
				failures--
				return nil, "", setupTimeoutError{&net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}, "HELLO"}
			}
			return testMkConn(h, ah, tlsConfig, bucketName)
		}
		err := b.do3(0, func(mc *memcached.Client, vb uint16) error { return nil }, false, false, false,
			minBackOffRetriesLimit)
		setupRefreshInterval = old
		if err != nil {
			t.Fatalf("interval %v: %v", c.interval, err)
		}
		if n := atomic.LoadInt32(refreshes); n != c.refreshes {
			t.Errorf("interval %v: %d refreshes for 3 HELLO timeouts, expected %d", c.interval, n, c.refreshes)
		}
	}
}
