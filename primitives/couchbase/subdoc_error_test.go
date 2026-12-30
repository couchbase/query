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
	"errors"
	"testing"

	"github.com/couchbase/gomemcached"
	memcached "github.com/couchbase/gomemcached/client"
	qerrors "github.com/couchbase/query/errors"
)

// MB-76860: a connection error became a nil response in a non nil error

func TestProcessSubdocMultiError(t *testing.T) {
	ops := []memcached.SubDocOp{{Path: "a", Xattr: true}, {Path: "b"}}

	if err := processSubdocMultiError(ops, nil); err != nil {
		t.Errorf("nil changed to %v", err)
	}
	conn := errors.New("connection reset by peer")
	if err := processSubdocMultiError(ops, conn); err != conn {
		t.Errorf("connection error changed to %#v", err)
	}
	res := &gomemcached.MCResponse{Status: gomemcached.NOT_MY_VBUCKET}
	if err := processSubdocMultiError(ops, res); err != error(res) {
		t.Errorf("%v changed to %#v", res, err)
	}
	// the second operation failed
	res = &gomemcached.MCResponse{Status: gomemcached.SUBDOC_BAD_MULTI,
		Body: []byte{1, 0, byte(gomemcached.SUBDOC_PATH_NOT_FOUND)}}
	err := processSubdocMultiError(ops, res)
	if qerr, ok := err.(qerrors.Error); !ok || qerr.Code() != qerrors.E_CB_SUBDOC_SET {
		t.Errorf("expected a sub-document error, got %#v", err)
	}
}

// a connection that fails when it is used
type failingConn struct {
	testT
	err error
}

func (c failingConn) Write([]byte) (int, error) {
	return 0, c.err
}

// the operations that set values through the sub-document API are retried on a new connection after a connection
// error, and return an error that isn't retried as it is
func TestSubdocConnectionError(t *testing.T) {
	xattrs := map[string]interface{}{"x": 1}
	for name, op := range map[string]func(b *Bucket) error{
		"SetsSubDoc": func(b *Bucket) error {
			_, err := b.SetsSubDoc("k", []memcached.SubDocOp{{Path: "a", Value: []byte("1"), Counter: true}})
			return err
		},
		"Write": func(b *Bucket) error {
			_, _, err := b.WriteWithCAS("k", 0, 0, map[string]interface{}{}, xattrs, 0)
			return err
		},
		"CasWithMeta": func(b *Bucket) error {
			_, _, _, err := b.CasWithMeta("k", 0, 0, 1, map[string]interface{}{}, xattrs)
			return err
		},
	} {
		b, _ := notAvailableTestBucket(t, false, 0)
		conns := 0
		b.getConnPool(0).mkConn = func(h string, ah AuthHandler, tlsConfig *tls.Config,
			bucketName string) (*memcached.Client, string, error) {
			conns++
			c := &failingConn{err: errors.New("write tcp 127.0.0.1:50000->127.0.0.1:11210: write: broken pipe")}
			if conns > 1 {
				c.err = errors.New("not retried")
			}
			mc, err := memcached.Wrap(c)
			return mc, "", err
		}
		err := op(b)
		if err == nil || !errContains(err, "not retried") {
			t.Errorf("%s: expected the error of the second connection, got %v", name, err)
		}
		if conns != 2 {
			t.Errorf("%s: expected one retry on a new connection, got %d connections", name, conns)
		}
	}
}
