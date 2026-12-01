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
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/couchbase/query/encryption"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/util"
)

func logTestKey(t *testing.T) (*encryption.EaRKey, func(string) (*encryption.EaRKey, errors.Error)) {
	t.Helper()
	material := make([]byte, 32)
	if _, err := rand.Read(material); err != nil {
		t.Fatal(err)
	}
	id, err := util.UUIDV4()
	if err != nil {
		t.Fatal(err)
	}
	key := &encryption.EaRKey{Id: id, Cipher: encryption.AES_256_GCM_CIPHER, Key: material}
	return key, func(keyId string) (*encryption.EaRKey, errors.Error) {
		if keyId != key.Id {
			return nil, errors.NewEncryptionError(errors.E_ENCRYPTION, fmt.Errorf("unknown key ID: %s", keyId))
		}
		return key, nil
	}
}

// readLog opens the log as doLog does, from pos, and returns what is read along with the file position after it
func readLog(t *testing.T, name string, pos int64, getKey func(string) (*encryption.EaRKey, errors.Error)) (
	[]byte, int64) {

	t.Helper()
	file, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, rerr := openLogReader(file, pos, getKey)
	if rerr != nil {
		t.Fatalf("openLogReader(%d): %v", pos, rerr)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read from %d: %v", pos, err)
	}
	end, _ := file.Seek(0, io.SeekCurrent)
	return data, end
}

func TestOpenLogReaderPlain(t *testing.T) {
	dir := t.TempDir()

	// shorter than the CBEF magic, which IsCBEFReader reads
	short := filepath.Join(dir, "short.log")
	os.WriteFile(short, []byte("query line\n"), 0600)
	if got, _ := readLog(t, short, 0, nil); string(got) != "query line\n" {
		t.Errorf("short log: got %q", got)
	}

	content := bytes.Repeat([]byte("2026-12-01T00:00:00.000-08:00 [INFO] a query log line\n"), 100)
	long := filepath.Join(dir, "query.log")
	os.WriteFile(long, content, 0600)
	if got, end := readLog(t, long, 0, nil); !bytes.Equal(got, content) || end != int64(len(content)) {
		t.Errorf("log from start: got %d bytes ending at %d, want %d", len(got), end, len(content))
	}
	if got, _ := readLog(t, long, 1000, nil); !bytes.Equal(got, content[1000:]) {
		t.Errorf("log from 1000: got %d bytes, want %d", len(got), len(content)-1000)
	}
}

func TestLogResumePos(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "query.log")
	stat := func() os.FileInfo {
		t.Helper()
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	appendLog := func(s string) {
		t.Helper()
		f, err := os.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(s)
		f.Close()
	}

	appendLog("first line of the log\n")
	prev := stat()
	pos := prev.Size()

	// appended to: resume where the last read ended
	appendLog("second line\n")
	if got := logResumePos(prev, stat(), pos); got != pos {
		t.Errorf("appended: got %d, want %d", got, pos)
	}

	// truncated in place: start again
	os.WriteFile(name, []byte("new\n"), 0600)
	if got := logResumePos(prev, stat(), pos); got != 0 {
		t.Errorf("truncated: got %d, want 0", got)
	}

	// rotated, and the new log is already longer than pos: still a different file, so start again
	prev = stat()
	pos = prev.Size()
	if err := os.Rename(name, name+".1"); err != nil {
		t.Fatal(err)
	}
	appendLog("a new log that has already grown past the old position\n")
	if cur := stat(); cur.Size() <= pos {
		t.Fatalf("new log not longer than %d", pos)
	} else if got := logResumePos(prev, cur, pos); got != 0 {
		t.Errorf("rotated: got %d, want 0", got)
	}

	// cannot be checked: start again
	if got := logResumePos(prev, nil, pos); got != 0 {
		t.Errorf("no file info: got %d, want 0", got)
	}

	// nothing to compare with: fall back to the size
	cur := stat()
	if got := logResumePos(nil, cur, 5); got != 5 {
		t.Errorf("no previous file info: got %d, want 5", got)
	}
}
