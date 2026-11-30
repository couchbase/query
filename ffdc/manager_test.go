//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package ffdc

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"io"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/couchbase/query/encryption"
	"github.com/couchbase/query/encryption/openssl"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/util"
)

func init() {
	openssl.Init()
}

const _MARKER = "FFDC_EAR_MARKER_SELECT_ssn_FROM_customers_7d2e"

var logDataType = encryption.KeyDataType{TypeName: encryption.LOG_KEY_DATATYPE}

type testProvider struct {
	active *encryption.EaRKey // nil: encryption at rest disabled for the "log" type
	keys   map[string]*encryption.EaRKey
}

func (this *testProvider) GetActiveKey(dt encryption.KeyDataType) (*encryption.EaRKey, errors.Error) {
	return this.active, nil
}

func (this *testProvider) GetKey(dt encryption.KeyDataType, keyID string) (*encryption.EaRKey, errors.Error) {
	if k, ok := this.keys[keyID]; ok {
		return k, nil
	}
	return nil, errors.NewEncryptionError(errors.E_ENCRYPTION_KEY_INFO_NOT_FOUND, nil, keyID, dt.String())
}

func (this *testProvider) DeleteKeyDataType(dt encryption.KeyDataType) {}

func newUUID(t *testing.T) string {
	id, err := util.UUIDV4()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// returns a key with a UUID key ID, as the key manager generates them
func newKey(t *testing.T) *encryption.EaRKey {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		t.Fatal(err)
	}
	return &encryption.EaRKey{Id: newUUID(t), Cipher: encryption.AES_256_GCM_CIPHER, Key: k}
}

// newProvider returns a provider that knows all the given keys, with the first one active
func newProvider(keys ...*encryption.EaRKey) *testProvider {
	p := &testProvider{keys: make(map[string]*encryption.EaRKey)}
	for _, k := range keys {
		p.keys[k.Id] = k
	}
	if len(keys) > 0 {
		p.active = keys[0]
	}
	return p
}

// isolate gives the test a fresh log directory, FFDC manager and empty occurrences, and restores the package state afterwards.
// Init() is not called: tests write their dumps first and then call startup().
func isolate(t *testing.T) string {
	dir := t.TempDir()
	prevDir, prevMgr := cbLogDir, ffdcMgr
	prevOccs := make(map[string][]*occurrence, len(reasons))
	for k, r := range reasons {
		r.Lock()
		prevOccs[k] = r.occurrences
		r.occurrences = nil
		r.Unlock()
	}
	cbLogDir = dir
	ffdcMgr = createFFDCManager()

	// runs before dir is removed, since cleanups run in reverse order of registration
	t.Cleanup(func() {
		os.Chmod(dir, 0700)
		cbLogDir, ffdcMgr = prevDir, prevMgr
		for k, r := range reasons {
			r.Lock()
			r.occurrences = prevOccs[k]
			r.Unlock()
		}
	})
	return dir
}

// startup loads the dumps in dir, as the service does at start, and returns the FFDC manager
func startup(dir string, p *testProvider) *ffdcManager {
	Init(dir)
	ffdcMgr.InitEncryptionProvider(p)
	return ffdcMgr
}

// dumpName returns the name of a dump of the given action, as capture() names it
func dumpName(what string, ts string, encrypted bool) string {
	name := fileNamePrefix + "_" + Manual + "_" + what + "_00012345_" + ts
	if !encrypted {
		name += unencryptedFileExtension
	}
	return name
}

func writeRaw(t *testing.T, dir string, name string, b []byte) {
	if err := os.WriteFile(path.Join(dir, name), b, 0600); err != nil {
		t.Fatal(err)
	}
}

// writes a plaintext (gzipped) dump holding the marker
func writePlainDump(t *testing.T, dir string, name string) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	z.Write([]byte(_MARKER))
	z.Close()
	writeRaw(t, dir, name, b.Bytes())
}

// writes a dump holding the marker, encrypted with key
func writeEncryptedDump(t *testing.T, dir string, name string, key *encryption.EaRKey) {
	f, err := os.Create(path.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = encryption.EncryptFileAsCBEF(strings.NewReader(_MARKER), f, key, encryption.CBEF_ZLIB, _ENCRYPTION_BUFFER_SIZE)
	if err != nil {
		t.Fatal(err)
	}
}

// a header starting with the CBEF magic whose key ID length is invalid, so the key cannot be determined
func corruptHeader() []byte {
	h := make([]byte, 80)
	copy(h, "\x00Couchbase Encrypted\x00")
	h[27] = 0xff // key ID length
	return h
}

// returns the key the dump is encrypted with, after checking that it decrypts to the marker
func dumpKey(t *testing.T, dir string, name string, p *testProvider) string {
	f, err := os.Open(path.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	encrypted, keyID, err := encryption.GetKeyIdFromCBEF(f)
	if err != nil || !encrypted {
		t.Fatalf("%v is not encrypted (err: %v)", name, err)
	}
	f.Seek(0, io.SeekStart)
	var out bytes.Buffer
	if err := encryption.DecryptCBEFFile(f, &out, func(id string) (*encryption.EaRKey, errors.Error) {
		return p.GetKey(logDataType, id)
	}); err != nil {
		t.Fatalf("%v cannot be decrypted: %v", name, err)
	}
	if !bytes.Contains(out.Bytes(), []byte(_MARKER)) {
		t.Fatalf("%v lost its content", name)
	}
	return keyID
}

func inUseKeys(t *testing.T, mgr *ffdcManager) []string {
	keys, err := mgr.GetInUseKeys(logDataType)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(keys)
	return keys
}

func dirEntries(t *testing.T, dir string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

// makes the files in dir impossible to remove while keeping them readable
func makeDirReadOnly(t *testing.T, dir string) {
	if os.Getuid() == 0 {
		t.Skip("cannot make files unremovable when running as root")
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
}

// Dropping a key re-encrypts every dump using it with the active key: plaintext dumps when "" is dropped, and dumps encrypted with
// an old key when that key is dropped. Afterwards only the active key is in use and the content is preserved.
func TestDropKeyTransformsDumps(t *testing.T) {
	dir := isolate(t)
	k1, k2 := newKey(t), newKey(t)
	p := newProvider(k2, k1)
	writePlainDump(t, dir, dumpName(Completed, "2026-11-30-152738.995", false))
	writeEncryptedDump(t, dir, dumpName(Active, "2026-11-30-152738.995", true), k1)
	mgr := startup(dir, p)

	if got, want := inUseKeys(t, mgr), []string{encryption.UNENCRYPTED_KEY_ID, k1.Id}; !slices.Equal(got, want) {
		t.Fatalf("in use keys before drop = %q, want %q", got, want)
	}

	if err := mgr.DropKey(logDataType, encryption.UNENCRYPTED_KEY_ID); err != nil {
		t.Fatalf("DropKey(\"\") failed: %v", err)
	}
	if err := mgr.DropKey(logDataType, k1.Id); err != nil {
		t.Fatalf("DropKey(%q) failed: %v", k1.Id, err)
	}
	if err := mgr.DropKey(logDataType, k2.Id); err == nil {
		t.Errorf("DropKey of the active key succeeded")
	}

	if got, want := inUseKeys(t, mgr), []string{k2.Id}; !slices.Equal(got, want) {
		t.Errorf("in use keys after drop = %q, want %q", got, want)
	}
	files := dirEntries(t, dir)
	if len(files) != 2 {
		t.Fatalf("files after drop = %v, want the two dumps only (no staging files)", files)
	}
	for _, name := range files {
		if strings.HasSuffix(name, unencryptedFileExtension) {
			t.Errorf("%v still has the unencrypted extension", name)
			continue
		}
		if k := dumpKey(t, dir, name, p); k != k2.Id {
			t.Errorf("%v is encrypted with %q, want %q", name, k, k2.Id)
		}
	}
}

// At startup each dump is tracked with the key it is encrypted with. Files the service did not create are left alone, staging
// files from an interrupted key drop are removed, and a dump whose key cannot be determined is removed rather than ignored.
func TestInitTracksDumpsByKey(t *testing.T) {
	dir := isolate(t)
	k1 := newKey(t)
	plain := dumpName(Completed, "2026-11-30-152738.995", false)
	encrypted := dumpName(Vitals, "2026-11-30-152738.995", true)
	foreign := dumpName(Stacks, "2026-11-30-152738.995", true) // no .gz extension and not CBEF: not created by the service
	corrupt := dumpName(Active, "2026-11-30-153012.421", true)
	staging := reencryptFileNamePrefix + "_" + strings.TrimPrefix(encrypted, fileNamePrefix+"_") + "." + newUUID(t)

	writePlainDump(t, dir, plain)
	writeEncryptedDump(t, dir, encrypted, k1)
	writeRaw(t, dir, foreign, []byte("not a dump"))
	writeRaw(t, dir, corrupt, corruptHeader())
	writeEncryptedDump(t, dir, staging, k1)

	mgr := startup(dir, newProvider(k1))

	if got, want := inUseKeys(t, mgr), []string{encryption.UNENCRYPTED_KEY_ID, k1.Id}; !slices.Equal(got, want) {
		t.Errorf("in use keys = %q, want %q", got, want)
	}
	files := dirEntries(t, dir)
	sort.Strings(files)
	want := []string{foreign, plain, encrypted}
	sort.Strings(want)
	if !slices.Equal(files, want) {
		t.Errorf("files after startup = %v, want %v", files, want)
	}
	if len(mgr.orphanFiles) != 0 {
		t.Errorf("orphans = %v, want none", mgr.orphanFiles)
	}
}

// A tracked dump is only untracked once it no longer exists. A dump that cannot be stat'ed for another reason may still be on
// disk, so its key must still be reported.
func TestCleanupUntracksOnlyRemovedDumps(t *testing.T) {
	dir := isolate(t)
	k1 := newKey(t)
	name := dumpName(Completed, "2026-11-30-152738.995", true)
	writeEncryptedDump(t, dir, name, k1)
	mgr := startup(dir, newProvider(k1))

	cleanupInaccessible := func() {
		for _, r := range reasons {
			for _, occ := range r.occurrences {
				occ.cleanup(true)
			}
		}
	}

	if os.Getuid() == 0 {
		t.Skip("cannot make the dump inaccessible when running as root")
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	cleanupInaccessible()
	os.Chmod(dir, 0700)
	if !slices.Contains(inUseKeys(t, mgr), k1.Id) {
		t.Fatalf("key of a dump that could not be stat'ed is no longer reported")
	}

	if err := os.Remove(path.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	cleanupInaccessible()
	if keys := inUseKeys(t, mgr); len(keys) != 0 {
		t.Errorf("in use keys after the dump was removed = %q, want none", keys)
	}
}

// An orphan file with a known key blocks dropping only that key; an orphan with an unknown key blocks dropping any key
func TestOrphanWithKnownKeyBlocksOnlyItsKey(t *testing.T) {
	dir := isolate(t)
	k1, k2, k3 := newKey(t), newKey(t), newKey(t)
	mgr := startup(dir, newProvider(k3, k1, k2))

	name := dumpName(Completed, "2026-11-30-152738.995", true)
	writeEncryptedDump(t, dir, name, k1)
	makeDirReadOnly(t, dir)
	mgr.trackOrphanFileFromName(name)

	if len(mgr.orphanFiles) != 1 || mgr.orphanFiles[0].CurrentKeyId(true) != k1.Id {
		t.Fatalf("orphans = %v, want one with key id %q", mgr.orphanFiles, k1.Id)
	}
	if !slices.Contains(inUseKeys(t, mgr), k1.Id) {
		t.Errorf("orphan's key not reported in use")
	}
	if err := mgr.DropKey(logDataType, k2.Id); err != nil {
		t.Errorf("DropKey(%q) failed although no file uses it: %v", k2.Id, err)
	}
	if err := mgr.DropKey(logDataType, k1.Id); err == nil {
		t.Errorf("DropKey(%q) succeeded although an orphan encrypted with it remains", k1.Id)
	}
}

// A dump whose key cannot be determined is tracked as an orphan with an unknown key. The unknown key is not reported as a key in
// use, but the orphan blocks dropping any key, since it may be encrypted with it, until it can be removed: DropKey cleans up
// orphans before checking them.
func TestUnknownOrphanBlocksDropsUntilRemoved(t *testing.T) {
	dir := isolate(t)
	mgr := startup(dir, newProvider(newKey(t)))
	unused := newUUID(t) // a key no file is known to use

	name := dumpName(Completed, "2026-11-30-152738.995", true)
	writeRaw(t, dir, name, corruptHeader())
	makeDirReadOnly(t, dir)
	mgr.trackOrphanFileFromName(name)

	if len(mgr.orphanFiles) != 1 || mgr.orphanFiles[0].CurrentKeyId(true) != _UNKNOWN_KEY_ID {
		t.Fatalf("orphans = %v, want one with an unknown key id", mgr.orphanFiles)
	}
	if keys := inUseKeys(t, mgr); len(keys) != 0 {
		t.Errorf("in use keys = %q, want none: the unknown key id must not be reported", keys)
	}
	if err := mgr.DropKey(logDataType, unused); err == nil {
		t.Fatalf("DropKey succeeded although an orphan with an unknown key remains")
	}

	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := mgr.DropKey(logDataType, unused); err != nil {
		t.Errorf("DropKey failed after the orphan became removable: %v", err)
	}
	if len(mgr.orphanFiles) != 0 {
		t.Errorf("orphans = %v, want none", mgr.orphanFiles)
	}
	if files := dirEntries(t, dir); len(files) != 0 {
		t.Errorf("files = %v, want the orphan removed", files)
	}
}

// GetInUseKeys reports the key of every sensitive dump, and the unencrypted key for a sensitive dump that is not encrypted. Dumps
// without sensitive data are not tracked for key management and report nothing. Nothing is reported for other key data types.
func TestGetInUseKeysReportsSensitiveDumpsOnly(t *testing.T) {
	k1 := newKey(t)
	ts := "2026-11-30-152738.995"

	cases := []struct {
		name  string
		write func(dir string)
		want  []string
	}{
		{"sensitive dump, encrypted", func(dir string) {
			writeEncryptedDump(t, dir, dumpName(Completed, ts, true), k1)
		}, []string{k1.Id}},
		{"sensitive dump, not encrypted", func(dir string) {
			writePlainDump(t, dir, dumpName(Completed, ts, false))
		}, []string{encryption.UNENCRYPTED_KEY_ID}},
		{"dump without sensitive data", func(dir string) {
			writePlainDump(t, dir, dumpName(Stacks, ts, false))
		}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := isolate(t)
			c.write(dir)
			mgr := startup(dir, newProvider(k1))

			if got := inUseKeys(t, mgr); !slices.Equal(got, c.want) {
				t.Errorf("in use keys = %q, want %q", got, c.want)
			}
			keys, err := mgr.GetInUseKeys(encryption.KeyDataType{TypeName: encryption.OTHER_KEY_DATATYPE})
			if err != nil || len(keys) != 0 {
				t.Errorf("in use keys for another data type = %q (err: %v), want none", keys, err)
			}
		})
	}
}
