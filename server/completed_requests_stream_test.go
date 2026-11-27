//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package server

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/couchbase/query/encryption"
	"github.com/couchbase/query/encryption/openssl"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/ffdc"
	"github.com/couchbase/query/util"
)

// streamFileContent returns a plaintext stream file as close() leaves it: a gzip stream followed by the TOC trailer.
func streamFileContent(t *testing.T, marker string, withTOC bool) []byte {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if _, err := z.Write([]byte(`{"statement":"` + marker + `"}`)); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	written := uint64(b.Len())
	if withTOC {
		buf := binary.BigEndian.AppendUint64(nil, 0) // offset of the single record
		buf = binary.BigEndian.AppendUint32(buf, _STREAM_MAGIC)
		buf = binary.BigEndian.AppendUint32(buf, 1)
		buf = binary.BigEndian.AppendUint64(buf, written)
		b.Write(buf)
	}
	return b.Bytes()
}

func writeFile(t *testing.T, name string, content []byte) {
	if err := os.WriteFile(name, content, 0600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, name string) []byte {
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %v: %v", name, err)
	}
	return b
}

func exists(name string) bool {
	_, err := os.Stat(name)
	return err == nil
}

// useLogDir points the global log path at dir for the duration of the test
func useLogDir(t *testing.T, dir string) {
	prev := ffdc.GetPath()
	ffdc.Init(dir)
	// runs before dir is removed, since cleanups run in reverse order of registration
	t.Cleanup(func() {
		if prev != "" {
			ffdc.Init(prev)
		}
	})
}

// newTestStream points the log path at a fresh directory and returns a stream that has not loaded its files
func newTestStream(t *testing.T) *requestLogStream {
	useLogDir(t, t.TempDir())
	return &requestLogStream{}
}

func loadAndListFiles(s *requestLogStream) []uint64 {
	s.Lock()
	s.loadFiles()
	s.Unlock()
	return listFiles(s)
}

// returns the numbers of the managed archive files
func listFiles(s *requestLogStream) []uint64 {
	s.filesLock.Lock()
	defer s.filesLock.Unlock()
	var nums []uint64
	for e := s.files.Front(); e != nil; e = e.Next() {
		nums = append(nums, e.Value.(*fileInfo).num)
	}
	return nums
}

func reportsKey(t *testing.T, s *requestLogStream, key string) bool {
	keys, err := s.GetInUseKeys(crsKeyDataType)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}

// A leftover active file from a previous run is archived at startup and tracked for key management (MB-75674)
func TestCRSLoadFilesAdoptsLeftoverActiveFile(t *testing.T) {
	s := newTestStream(t)
	content := streamFileContent(t, "leftover", true)
	writeFile(t, requestLogStreamActiveFileName(3), content)

	nums := loadAndListFiles(s)

	if len(nums) != 1 || nums[0] != 1 {
		t.Fatalf("managed files = %v, want [1]", nums)
	}
	if exists(requestLogStreamActiveFileName(3)) {
		t.Errorf("leftover active file was not renamed")
	}
	if !bytes.Equal(readFile(t, requestLogStreamFileName(1)), content) {
		t.Errorf("archive does not hold the leftover file's content")
	}
	if !reportsKey(t, s, encryption.UNENCRYPTED_KEY_ID) {
		t.Errorf("unencrypted key not reported in use although an unencrypted archive exists")
	}
	if got := atomic.LoadUint64(&s.size); got != uint64(len(content)) {
		t.Errorf("size = %v, want %v", got, len(content))
	}
}

// Leftover active files get archive numbers after the existing archives and do not overwrite them
func TestCRSLoadFilesDoesNotOverwriteArchives(t *testing.T) {
	s := newTestStream(t)
	a1 := streamFileContent(t, "archive1", true)
	a2 := streamFileContent(t, "archive2", true)
	act := streamFileContent(t, "active0", true)
	writeFile(t, requestLogStreamFileName(1), a1)
	writeFile(t, requestLogStreamFileName(2), a2)
	writeFile(t, requestLogStreamActiveFileName(0), act)

	nums := loadAndListFiles(s)

	if len(nums) != 3 || nums[0] != 1 || nums[1] != 2 || nums[2] != 3 {
		t.Fatalf("managed files = %v, want [1 2 3]", nums)
	}
	if !bytes.Equal(readFile(t, requestLogStreamFileName(1)), a1) {
		t.Errorf("archive 1 was overwritten")
	}
	if !bytes.Equal(readFile(t, requestLogStreamFileName(2)), a2) {
		t.Errorf("archive 2 was overwritten")
	}
	if !bytes.Equal(readFile(t, requestLogStreamFileName(3)), act) {
		t.Errorf("archive 3 does not hold the leftover file's content")
	}
	if got := atomic.LoadUint64(&s.fileNum); got != 3 {
		t.Errorf("fileNum = %v, want 3", got)
	}
}

// A leftover active file without a TOC (process killed before close) is removed, not left in plaintext
func TestCRSLoadFilesRemovesLeftoverWithoutTOC(t *testing.T) {
	s := newTestStream(t)
	writeFile(t, requestLogStreamActiveFileName(1), streamFileContent(t, "killed", false))

	nums := loadAndListFiles(s)

	if len(nums) != 0 {
		t.Fatalf("managed files = %v, want none", nums)
	}
	if exists(requestLogStreamActiveFileName(1)) {
		t.Errorf("leftover active file without TOC was not removed")
	}
}

// Active files are not touched while capture is running
func TestCRSLoadFilesIgnoresActiveFilesWhileCapturing(t *testing.T) {
	s := newTestStream(t)
	writeFile(t, requestLogStreamActiveFileName(0), streamFileContent(t, "live", true))
	atomic.StoreUint64(&s.active, 1)

	nums := loadAndListFiles(s)

	if len(nums) != 0 {
		t.Fatalf("managed files = %v, want none", nums)
	}
	if !exists(requestLogStreamActiveFileName(0)) {
		t.Errorf("active file was renamed or removed while capturing")
	}
}

const _CRS_MARKER = "CRS_EAR_MARKER_SELECT_ssn_FROM_customers_9c41"

var _CBEF_MAGIC_CRS = []byte("\x00Couchbase Encrypted\x00")

type crsTestProvider struct {
	active *encryption.EaRKey            // nil: encryption at rest disabled for the "log" type
	keys   map[string]*encryption.EaRKey // other (e.g. previously active) keys that can still be used to decrypt
}

func (this *crsTestProvider) GetActiveKey(dt encryption.KeyDataType) (*encryption.EaRKey, errors.Error) {
	return this.active, nil
}

func (this *crsTestProvider) GetKey(dt encryption.KeyDataType, keyID string) (*encryption.EaRKey, errors.Error) {
	if this.active != nil && this.active.Id == keyID {
		return this.active, nil
	}
	if k, ok := this.keys[keyID]; ok {
		return k, nil
	}
	return nil, errors.NewEncryptionError(errors.E_ENCRYPTION_KEY_INFO_NOT_FOUND, nil, keyID, dt.String())
}

func (this *crsTestProvider) DeleteKeyDataType(dt encryption.KeyDataType) {}

func init() {
	openssl.Init()
}

// writes a closed (valid TOC) plaintext stream file at index idx, as a previous run with encryption at rest disabled
// for logs would have left it
func writePreviousRunStreamFile(t *testing.T, idx uint64) string {
	f := &requestStreamFile{index: idx, keyID: _STREAM_UNSET_KEY_ID, encryptionProvider: &crsTestProvider{}}
	if err := f.encode(map[string]any{"statement": "SELECT ssn FROM customers WHERE name = $1",
		"positionalArgs": []any{_CRS_MARKER}}); err != nil {
		t.Fatal(err)
	}
	f.close()
	if f.keyID != encryption.UNENCRYPTED_KEY_ID {
		t.Fatalf("setup: stream file was not written unencrypted (key id %q)", f.keyID)
	}
	return requestLogStreamActiveFileName(idx)
}

// startup with the log key active, as cbq-engine main does: ffdc.Init(logDir), InitRequestStream (which loads the files; its
// periodic orphan cleanup is not started here) then InitEncryptionProvider
func crsStartup(t *testing.T, dir string, key *encryption.EaRKey) *requestLogStream {
	useLogDir(t, dir)
	requestLog.stream = requestLogStream{} // fresh process state
	t.Cleanup(func() { requestLog.stream = requestLogStream{} })
	stream := &requestLog.stream
	stream.Lock()
	stream.loadFiles()
	stream.Unlock()
	stream.InitEncryptionProvider(&crsTestProvider{active: key})
	return stream
}

func crsKey(t *testing.T) *encryption.EaRKey {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		t.Fatal(err)
	}
	return &encryption.EaRKey{Id: newUUID(t), Cipher: encryption.AES_256_GCM_CIPHER, Key: k}
}

// returns a UUID, as the key manager uses for key IDs
func newUUID(t *testing.T) string {
	id, err := util.UUIDV4()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// files in dir from which a disk reader can recover the marker (raw, or gunzipped)
func filesWithMarker(t *testing.T, dir string) []string {
	var rv []string
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		readable := b
		if zr, err := gzip.NewReader(bytes.NewReader(b)); err == nil {
			zr.Multistream(false)
			if inflated, _ := io.ReadAll(zr); len(inflated) > 0 {
				readable = append(append([]byte(nil), b...), inflated...)
			}
		}
		if bytes.Contains(readable, []byte(_CRS_MARKER)) {
			rv = append(rv, e.Name())
		}
	}
	return rv
}

func checkPlaintextTrackedAndDropped(t *testing.T, dir string, stream *requestLogStream) {
	if m := filesWithMarker(t, dir); len(m) == 0 {
		t.Fatalf("setup: no plaintext stream file with the marker in %s", dir)
	}

	keys, err := stream.GetInUseKeys(crsKeyDataType)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(keys, encryption.UNENCRYPTED_KEY_ID) {
		t.Errorf("GetInUseKeys(log) = %q: does not report \"\" (unencrypted data) although %v is plaintext on disk",
			keys, filesWithMarker(t, dir))
	}

	// ns_server asks to drop "" to encrypt existing unencrypted data
	if err := stream.DropKey(crsKeyDataType, encryption.UNENCRYPTED_KEY_ID); err != nil {
		t.Errorf("DropKey(\"\") failed: %v", err)
	}
	if m := filesWithMarker(t, dir); len(m) != 0 {
		for _, name := range m {
			b, _ := os.ReadFile(filepath.Join(dir, name))
			t.Errorf("after DropKey(\"\") %s is still plaintext (CBEF magic: %v), marker readable",
				name, bytes.HasPrefix(b, _CBEF_MAGIC_CRS))
		}
	}
}

// Leftover active stream file (rlstream.N) from a previous run.
func TestCRSLeftoverActiveFileTrackedForEncryption(t *testing.T) {
	dir := t.TempDir()
	useLogDir(t, dir)
	writePreviousRunStreamFile(t, 3)
	stream := crsStartup(t, dir, crsKey(t))
	checkPlaintextTrackedAndDropped(t, dir, stream)
}

// While an active file is archived, its key is always on the active file or in the files list, never on neither:
// archive() keeps the active file locked until the archive is in the files list
func TestCRSArchiveMovesKeyAtomically(t *testing.T) {
	s := newTestStream(t)
	s.Lock()
	s.loadFiles()
	s.Unlock()
	file := &requestStreamFile{index: 0, keyID: _STREAM_UNSET_KEY_ID, encryptionProvider: &crsTestProvider{}}
	s.streamFiles = []*requestStreamFile{file}
	if err := file.encode(map[string]any{"statement": "SELECT 1"}); err != nil {
		t.Fatal(err)
	}
	if file.keyID != encryption.UNENCRYPTED_KEY_ID {
		t.Fatalf("setup: key id %q", file.keyID)
	}

	// hold filesLock so the archive cannot be added to the files list yet
	s.filesLock.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		file.Lock()
		file.close()
		s.archive(file) // unlocks the file
	}()

	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if file.TryLock() {
			lost := file.isClosed() && file.keyID == _STREAM_UNSET_KEY_ID && s.files.Len() == 0
			file.Unlock()
			if lost {
				s.filesLock.Unlock()
				<-done
				t.Fatal("key removed from the active file before the archive is in the files list")
			}
		}
		runtime.Gosched()
	}
	s.filesLock.Unlock()
	<-done

	if s.files.Len() != 1 || file.keyID != _STREAM_UNSET_KEY_ID {
		t.Fatalf("after archive: managed files = %v, active file key id %q", s.files.Len(), file.keyID)
	}
	if !reportsKey(t, s, encryption.UNENCRYPTED_KEY_ID) {
		t.Errorf("unencrypted key not reported in use although an unencrypted archive exists")
	}
}

// GetInUseKeys runs concurrently with archiving without deadlocking and always reports the archived files' key
func TestCRSArchiveConcurrentGetInUseKeys(t *testing.T) {
	s := newTestStream(t)
	s.Lock()
	s.loadFiles()
	s.Unlock()
	file := &requestStreamFile{index: 0, keyID: _STREAM_UNSET_KEY_ID, encryptionProvider: &crsTestProvider{}}
	s.streamFiles = []*requestStreamFile{file}

	write := func() {
		file.Lock()
		if err := file.encode(map[string]any{"statement": "SELECT 1"}); err != nil {
			file.Unlock()
			t.Error(err)
			return
		}
		file.close()
		s.archive(file) // unlocks the file
	}
	write() // from here on the unencrypted key is always either on the active file or in the files list

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 500; i++ {
			write()
		}
	}()
	for checking := true; checking; {
		select {
		case <-done:
			checking = false
		default:
		}
		if !reportsKey(t, s, encryption.UNENCRYPTED_KEY_ID) {
			t.Fatal("unencrypted key not reported in use while an unencrypted archive exists")
		}
	}
	if got := s.files.Len(); got != 501 {
		t.Errorf("managed files = %v, want 501", got)
	}
}

// makes path impossible to remove, truncate or open, as for a file that cannot be cleaned up
func makeUnremovable(t *testing.T, path string) {
	dir := filepath.Dir(path)
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		os.Chmod(dir, 0700)
		os.Chmod(path, 0600)
	})
	if _, err := os.Open(path); err == nil {
		t.Skip("cannot make the file unreadable (running as root?)")
	}
}

// a CBEF header with an invalid key ID length: the file may be encrypted, but with which key cannot be determined
func corruptCBEFHeader() []byte {
	h := make([]byte, 80)
	copy(h, "\x00Couchbase Encrypted\x00")
	h[27] = 0xff // key ID length
	return h
}

// makes path impossible to remove or truncate, but still readable
func makeUnremovableReadable(t *testing.T, path string) {
	if os.Getuid() == 0 {
		t.Skip("cannot make the file unremovable when running as root")
	}
	dir := filepath.Dir(path)
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		os.Chmod(dir, 0700)
		os.Chmod(path, 0600)
	})
}

// An archive whose CBEF key ID cannot be read is not tracked as unencrypted: it is removed, or tracked as an orphan with an unknown
// key, which blocks key drops
func TestCRSLoadFilesInvalidHeaderTrackedAsUnknown(t *testing.T) {
	s := newTestStream(t)
	path := requestLogStreamFileName(5)
	writeFile(t, path, corruptCBEFHeader())
	makeUnremovableReadable(t, path)

	if nums := loadAndListFiles(s); len(nums) != 0 {
		t.Errorf("managed files = %v, want none", nums)
	}
	if len(s.orphanFiles) != 1 || s.orphanFiles[0].keyID != _STREAM_UNKNOWN_KEY_ID {
		t.Fatalf("orphans = %+v, want one with an unknown key id", s.orphanFiles)
	}
	if reportsKey(t, s, encryption.UNENCRYPTED_KEY_ID) {
		t.Errorf("file with an unreadable key ID reported as unencrypted")
	}
	if err := s.DropKey(crsKeyDataType, newUUID(t)); err == nil {
		t.Errorf("DropKey succeeded although an orphan with an unknown key remains")
	}
}

// An orphan file whose CBEF key ID cannot be read keeps the key the caller knows it uses, instead of being tracked as unencrypted
func TestCRSOrphanInvalidHeaderKeepsKnownKey(t *testing.T) {
	s := newTestStream(t)
	path := requestLogStreamFileName(6)
	writeFile(t, path, corruptCBEFHeader())
	makeUnremovableReadable(t, path)

	keyID := newUUID(t)
	removeArchiveFiles(6, keyID, s)

	if len(s.orphanFiles) != 1 || s.orphanFiles[0].keyID != keyID {
		t.Fatalf("orphans = %+v, want one with key id %q", s.orphanFiles, keyID)
	}
}

// An orphan file that cannot be read is tracked with the key it is known to use, not as unencrypted
func TestCRSOrphanUsesKnownKeyWhenUnreadable(t *testing.T) {
	s := newTestStream(t)
	path := requestLogStreamFileName(7)
	writeFile(t, path, []byte("encrypted data"))
	makeUnremovable(t, path)

	keyID := newUUID(t)
	removeArchiveFiles(7, keyID, s)

	if len(s.orphanFiles) != 1 || s.orphanFiles[0].keyID != keyID {
		t.Fatalf("orphans = %+v, want one with key id %q", s.orphanFiles, keyID)
	}
	if !reportsKey(t, s, keyID) {
		t.Errorf("orphan's key not reported in use")
	}
}

// An orphan file whose key is unknown blocks dropping any key, since it may be encrypted with it
func TestCRSOrphanWithUnknownKeyBlocksDrop(t *testing.T) {
	s := newTestStream(t)
	s.Lock()
	s.loadFiles()
	s.Unlock()
	path := requestLogStreamFileName(8)
	writeFile(t, path, []byte("data"))
	makeUnremovable(t, path)

	removeArchiveFiles(8, _STREAM_UNKNOWN_KEY_ID, s)

	if len(s.orphanFiles) != 1 || s.orphanFiles[0].keyID != _STREAM_UNKNOWN_KEY_ID {
		t.Fatalf("orphans = %+v, want one with an unknown key id", s.orphanFiles)
	}
	if reportsKey(t, s, _STREAM_UNKNOWN_KEY_ID) {
		t.Errorf("unknown key id reported as a key in use")
	}
	if err := s.DropKey(crsKeyDataType, newUUID(t)); err == nil {
		t.Errorf("DropKey succeeded although an orphan with an unknown key remains")
	}
}

// returns a stream with loaded files that is capturing into a single active file, without the background goroutines
func capturingStream(t *testing.T, p *crsTestProvider) *requestLogStream {
	return startCapturing(newTestStream(t), p)
}

// loads the files of s from the current log directory and starts capturing into a single active file, without the background
// goroutines
func startCapturing(s *requestLogStream, p *crsTestProvider) *requestLogStream {
	s.Lock()
	s.loadFiles()
	s.Unlock()
	s.InitEncryptionProvider(p)
	s.streamFiles = []*requestStreamFile{{index: 0, keyID: _STREAM_UNSET_KEY_ID, encryptionProvider: p}}
	atomic.StoreUint64(&s.active, 1)
	return s
}

// returns the key in the header of the file at path
func fileKey(t *testing.T, path string) string {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	encrypted, keyID, err := isEncrypted(f)
	if err != nil {
		t.Fatal(err)
	}
	if !encrypted {
		return encryption.UNENCRYPTED_KEY_ID
	}
	return keyID
}

// reads archive num from disk (not from the read cache) and checks that it still holds the marker
func checkArchiveContent(t *testing.T, s *requestLogStream, num uint64) {
	s.cache = readCache{}
	ce, err := s.load(num, false)
	if err != nil || ce == nil {
		t.Fatalf("archive %v cannot be read: %v", num, err)
	}
	m, ok := ce.read(0).(map[string]interface{})
	if !ok || m["statement"] != _CRS_MARKER {
		t.Errorf("archive %v lost its content: %v", num, ce.read(0))
	}
}

// Dropping a key archives the active file using it and re-encrypts every archive using it with the active key. Afterwards only
// the active key is in use, and the archives can still be read.
func TestCRSDropKeyReencryptsArchiveAndActiveFile(t *testing.T) {
	k1, k2 := crsKey(t), crsKey(t)
	p := &crsTestProvider{active: k1, keys: map[string]*encryption.EaRKey{k1.Id: k1, k2.Id: k2}}
	s := capturingStream(t, p)

	// an archive and an active file, both encrypted with k1
	s.encode(map[string]any{"statement": _CRS_MARKER})
	file := s.streamFiles[0]
	file.Lock()
	file.close()
	s.archive(file)
	s.encode(map[string]any{"statement": _CRS_MARKER})
	if file.keyID != k1.Id {
		t.Fatalf("setup: active file key = %q, want %q", file.keyID, k1.Id)
	}

	p.active = k2
	if err := s.DropKey(crsKeyDataType, k1.Id); err != nil {
		t.Fatalf("DropKey(%q) failed: %v", k1.Id, err)
	}

	keys, err := s.GetInUseKeys(crsKeyDataType)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(keys, []string{k2.Id}) {
		t.Errorf("in use keys = %q, want %q", keys, []string{k2.Id})
	}
	if nums := listFiles(s); !slices.Equal(nums, []uint64{1, 2}) {
		t.Fatalf("managed files = %v, want [1 2]: the active file was not archived", nums)
	}
	for _, num := range []uint64{1, 2} {
		if k := fileKey(t, requestLogStreamFileName(num)); k != k2.Id {
			t.Errorf("archive %v is encrypted with %q, want %q", num, k, k2.Id)
		}
		checkArchiveContent(t, s, num)
	}
	if exists(requestLogStreamActiveFileName(0)) {
		t.Errorf("active file using the dropped key is still on disk")
	}
}

// When the active key is rotated, active files using the old key are archived, so no more data is written with it. The archive
// keeps the old key until it is dropped, and new data is written with the new key.
func TestCRSActiveKeyRotatedArchivesActiveFiles(t *testing.T) {
	k1, k2 := crsKey(t), crsKey(t)
	p := &crsTestProvider{active: k1, keys: map[string]*encryption.EaRKey{k1.Id: k1, k2.Id: k2}}
	s := capturingStream(t, p)
	s.encode(map[string]any{"statement": _CRS_MARKER})

	p.active = k2
	s.ActiveKeyRotated(crsKeyDataType)

	file := s.streamFiles[0]
	if !file.isClosed() || file.keyID != _STREAM_UNSET_KEY_ID {
		t.Errorf("active file not archived after rotation (closed: %v, key: %q)", file.isClosed(), file.keyID)
	}
	if nums := listFiles(s); !slices.Equal(nums, []uint64{1}) {
		t.Fatalf("managed files = %v, want [1]", nums)
	}
	if k := fileKey(t, requestLogStreamFileName(1)); k != k1.Id {
		t.Errorf("archive is encrypted with %q, want %q", k, k1.Id)
	}
	if !reportsKey(t, s, k1.Id) {
		t.Errorf("old key not reported in use although the archive is encrypted with it")
	}
	checkArchiveContent(t, s, 1)

	s.encode(map[string]any{"statement": _CRS_MARKER})
	if file.keyID != k2.Id {
		t.Errorf("new active file key = %q, want %q", file.keyID, k2.Id)
	}
	if k := fileKey(t, requestLogStreamActiveFileName(0)); k != k2.Id {
		t.Errorf("new active file is encrypted with %q, want %q", k, k2.Id)
	}
}

// GetInUseKeys reports the keys of the open active files, of the archives found at startup (encrypted and unencrypted), and
// nothing for other key data types
func TestCRSGetInUseKeysReportsActiveAndArchiveFiles(t *testing.T) {
	k1, k2 := crsKey(t), crsKey(t)

	// a previous run left an archive encrypted with k1 and an unencrypted archive
	prev := capturingStream(t, &crsTestProvider{active: k1})
	prev.encode(map[string]any{"statement": _CRS_MARKER})
	file := prev.streamFiles[0]
	file.Lock()
	file.close()
	prev.archive(file)
	writeFile(t, requestLogStreamFileName(2), streamFileContent(t, "plain", true))

	// this run loads them and writes to an active file encrypted with k2
	s := startCapturing(&requestLogStream{}, &crsTestProvider{active: k2, keys: map[string]*encryption.EaRKey{k1.Id: k1}})
	s.encode(map[string]any{"statement": _CRS_MARKER})

	keys, err := s.GetInUseKeys(crsKeyDataType)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(keys)
	want := []string{encryption.UNENCRYPTED_KEY_ID, k1.Id, k2.Id}
	slices.Sort(want)
	if !slices.Equal(keys, want) {
		t.Errorf("in use keys = %q, want %q", keys, want)
	}

	keys, err = s.GetInUseKeys(encryption.KeyDataType{TypeName: encryption.OTHER_KEY_DATATYPE})
	if err != nil || len(keys) != 0 {
		t.Errorf("in use keys for another data type = %q (err: %v), want none", keys, err)
	}
}
