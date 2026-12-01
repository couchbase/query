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
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/couchbase/query/encryption"
	"github.com/couchbase/query/encryption/openssl"
	"github.com/couchbase/query/errors"
)

func init() {
	// key derivation for encrypted files comes from openssl
	openssl.Init()
}

func TestOpenLogReaderEncrypted(t *testing.T) {
	key, getKey := logTestKey(t)
	name := filepath.Join(t.TempDir(), "query.log")
	file, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	writer, werr := encryption.NewCBEFWriterSize(file, key, encryption.CBEF_NONE, 1024)
	if werr != nil {
		t.Fatal(werr)
	}
	write := func(s string) {
		if _, err := writer.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
		if err := writer.Flush(); err != nil {
			t.Fatal(err)
		}
	}

	first := string(bytes.Repeat([]byte("first part of the encrypted log\n"), 100))
	write(first)

	// from the start: the whole log, decrypted
	got, end := readLog(t, name, 0, getKey)
	if string(got) != first {
		t.Fatalf("encrypted log from start: got %d bytes, want %d", len(got), len(first))
	}

	// streaming: what is appended is read from where the last read ended
	second := "appended after the first read\n"
	write(second)
	if got, _ = readLog(t, name, end, getKey); string(got) != second {
		t.Errorf("encrypted log from %d: got %q, want %q", end, got, second)
	}

	// no encryption manager
	f, _ := os.Open(name)
	defer f.Close()
	if _, rerr := openLogReader(f, 0, nil); rerr == nil || rerr.Code() != errors.E_NO_ENCRYPTION_MANAGER {
		t.Errorf("no encryption manager: got %v", rerr)
	}
}
