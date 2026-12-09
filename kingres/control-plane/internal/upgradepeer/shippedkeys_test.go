// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradepeer

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradetest"
)

// throwaway key: the tests never use a key of the project
func throwaway(t *testing.T) (keyString, fp string) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return upgradetest.KeyOf(pub)
}

func writeKey(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// the check of the tests: every name is safe except those that contain "unsafe" (the owner and the mode cannot be made on every system the tests run on)
func testCheck(fi fs.FileInfo) error {
	if strings.Contains(fi.Name(), "unsafe") {
		return errors.New("writable by others")
	}
	return nil
}

func read(t *testing.T, dir string) ([]helperclient.KeyInfo, []string) {
	t.Helper()
	var warns []string
	got := ShippedKeys{Dir: dir, Check: testCheck, Warn: func(w string) { warns = append(warns, w) }}.Read()
	return got, warns
}

func TestShippedKeysAreReadAsAHelperWouldAnswer(t *testing.T) {
	dir := t.TempDir()
	ks1, fp1 := throwaway(t)
	ks2, fp2 := throwaway(t)
	writeKey(t, dir, fp1+".key", ks1+"\n")
	writeKey(t, dir, fp2+".key", ks2+"\n")
	writeKey(t, dir, fp2+".retired", "retired: 2026-12-01T00:00:00Z\nby: test\n")
	got, warns := read(t, dir)
	if len(warns) != 0 {
		t.Errorf("warnings: %v", warns)
	}
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	by := map[string]helperclient.KeyInfo{got[0].Fingerprint: got[0], got[1].Fingerprint: got[1]}
	if by[fp1].Retired || !by[fp2].Retired || by[fp1].Source != "shipped" {
		t.Errorf("%+v", got)
	}
	if got[0].Fingerprint > got[1].Fingerprint {
		t.Error("not sorted")
	}
}

func TestMalformedAndMissingKeyFilesAreIgnoredWithAWarning(t *testing.T) {
	dir := t.TempDir()
	good, gfp := throwaway(t)
	other, ofp := throwaway(t)
	writeKey(t, dir, gfp+".key", good+"\n")
	writeKey(t, dir, strings.Repeat("a", 64)+".key", good+"\n")                      // the name is not the fingerprint
	writeKey(t, dir, strings.Repeat("b", 64)+".key", "not a key\n")                  // not a key string
	writeKey(t, dir, ofp+".key", other)                                              // no newline
	writeKey(t, dir, strings.Repeat("c", 64)+".key", good+"\nextra\n")               // more than one line
	writeKey(t, dir, strings.Repeat("d", 64)+".key", strings.Repeat("x", 1000)+"\n") // too large
	writeKey(t, dir, "notes.txt", "x")                                               // a stray
	writeKey(t, dir, strings.Repeat("e", 64)+"unsafe.key", "x")                      // not a name of a key file
	got, warns := read(t, dir)
	if len(got) != 1 || got[0].Fingerprint != gfp {
		t.Errorf("only the good key is listed: %+v", got)
	}
	if len(warns) != 7 {
		t.Errorf("%d warnings: %v", len(warns), warns)
	}
	// a missing directory lists nothing and says so
	got, warns = read(t, filepath.Join(dir, "none"))
	if len(got) != 0 || len(warns) != 1 {
		t.Errorf("missing directory: %+v %v", got, warns)
	}
	// an empty directory lists nothing
	got, _ = read(t, t.TempDir())
	if len(got) != 0 {
		t.Errorf("empty directory: %+v", got)
	}
}

func TestAFileThatIsNotSafeIsIgnoredAndAnUnsafeRetirementStillRetires(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "keys")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ks, fp := throwaway(t)
	writeKey(t, dir, fp+".key", ks+"\n")
	// a retirement that cannot be read still retires: a mistake must not bring a retired key back
	if err := os.Mkdir(filepath.Join(dir, fp+".retired"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, warns := read(t, dir)
	if len(got) != 1 || !got[0].Retired || len(warns) != 1 {
		t.Errorf("%+v %v", got, warns)
	}
	// an unsafe directory lists nothing
	bad := filepath.Join(root, "unsafe")
	if err := os.Mkdir(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	writeKey(t, bad, fp+".key", ks+"\n")
	if got, warns := read(t, bad); len(got) != 0 || len(warns) != 1 {
		t.Errorf("unsafe directory: %+v %v", got, warns)
	}
	// a link in place of a file is not followed
	if runtime.GOOS != "windows" {
		lk := filepath.Join(root, "links")
		_ = os.Mkdir(lk, 0o755)
		ks2, fp2 := throwaway(t)
		writeKey(t, root, "real.txt", ks2+"\n")
		if err := os.Symlink(filepath.Join(root, "real.txt"), filepath.Join(lk, fp2+".key")); err == nil {
			if got, warns := read(t, lk); len(got) != 0 || len(warns) != 1 {
				t.Errorf("link: %+v %v", got, warns)
			}
		}
	}
}

func TestTheDefaultCheckRefusesWhatRootDoesNotOwn(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		t.Skip("needs Linux and a user that is not root")
	}
	dir := t.TempDir()
	ks, fp := throwaway(t)
	writeKey(t, dir, fp+".key", ks+"\n")
	var warns []string
	got := ShippedKeys{Dir: dir, Warn: func(w string) { warns = append(warns, w) }}.Read()
	if len(got) != 0 || len(warns) == 0 {
		t.Errorf("a directory of an ordinary user was accepted: %+v", got)
	}
}

// The status of a server of an image gives the keys of the files, and a server with a helper keeps the answer of its helper.
func TestAnImageServerWithoutAHelperReportsTheKeysOfItsFiles(t *testing.T) {
	ctx := context.Background()
	a, h := newAgent(t)
	a.Helper = nil
	a.FromImage = true
	a.ShippedKeys = func() []helperclient.KeyInfo { return []helperclient.KeyInfo{{Fingerprint: "ab", Source: "shipped"}} }
	got, err := a.Handle(ctx, CallStatus, nil)
	st := got.(StatusResult)
	if err != nil || st.HelperPresent || len(st.Keys) != 1 || st.Keys[0].Fingerprint != "ab" {
		t.Errorf("no helper: %+v %v", st, err)
	}
	// the helper socket of an image does not answer: the same
	a.Helper = h
	h.statusErr = errors.New("connect: no such file")
	got, _ = a.Handle(ctx, CallStatus, nil)
	if st = got.(StatusResult); st.HelperPresent || len(st.Keys) != 1 {
		t.Errorf("silent helper: %+v", st)
	}
	// a helper that answers is the authority
	h.statusErr = nil
	h.status = &helperclient.Response{OK: true, Helper: "0.3.0", Keys: []helperclient.KeyInfo{{Fingerprint: "cd"}}}
	got, _ = a.Handle(ctx, CallStatus, nil)
	if st = got.(StatusResult); !st.HelperPresent || len(st.Keys) != 1 || st.Keys[0].Fingerprint != "cd" {
		t.Errorf("helper: %+v", st)
	}
	// a server that is not an image never reads the files
	a.Helper, a.FromImage = nil, false
	got, _ = a.Handle(ctx, CallStatus, nil)
	if st = got.(StatusResult); len(st.Keys) != 0 {
		t.Errorf("not an image: %+v", st)
	}
}

func TestAnUnsafeAncestorOfTheDirectoryListsNothing(t *testing.T) {
	root := filepath.Join(t.TempDir(), "unsafe")
	dir := filepath.Join(root, "share", "keys")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ks, fp := throwaway(t)
	writeKey(t, dir, fp+".key", ks+"\n")
	if got, warns := read(t, dir); len(got) != 0 || len(warns) != 1 {
		t.Errorf("unsafe ancestor: %+v %v", got, warns)
	}
}

func TestARetirementWithoutItsKeyFileReportsTheKeyAsRetired(t *testing.T) {
	dir := t.TempDir()
	fp := strings.Repeat("a", 64)
	writeKey(t, dir, fp+".retired", "retired: 2026-12-01T00:00:00Z\nby: test\n")
	got, warns := read(t, dir)
	if len(got) != 1 || got[0].Fingerprint != fp || !got[0].Retired || len(warns) != 0 {
		t.Errorf("%+v %v", got, warns)
	}
	// a retirement that is not valid still retires, and says so
	fp2 := strings.Repeat("b", 64)
	writeKey(t, dir, fp2+".retired", "retired: yesterday\nby: test\n")
	got, warns = read(t, dir)
	if len(got) != 2 || !got[1].Retired || len(warns) != 1 {
		t.Errorf("%+v %v", got, warns)
	}
}

func TestADirectoryWithTooManyEntriesListsNothing(t *testing.T) {
	dir := t.TempDir()
	ks, fp := throwaway(t)
	writeKey(t, dir, fp+".key", ks+"\n")
	for i := 0; i < maxShippedEntries; i++ {
		writeKey(t, dir, strings.Repeat("z", 3)+string(rune('a'+i%26))+strings.Repeat("0", i), "x")
	}
	if got, warns := read(t, dir); len(got) != 0 || len(warns) != 1 {
		t.Errorf("%+v %v", got, warns)
	}
}

func TestRetiredContent(t *testing.T) {
	for _, ok := range []string{"retired: 2026-12-01T00:00:00Z\nby: x\n"} {
		if err := retiredContent([]byte(ok)); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "retired: 2026-12-01T00:00:00Z\nby: x", "by: x\nretired: 2026-12-01T00:00:00Z\n", "retired: 2026-12-01T00:00:00Z\nby: \n", "retired: 2026-12-01T00:00:00Z\nby: x\nmore: y\n", "retired: x\nby: x\n"} {
		if retiredContent([]byte(bad)) == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// Only the official image reads the files: the marker, owned as the check says, and no helper binary. A package server in a container has the helper.
func TestImageBuild(t *testing.T) {
	d := t.TempDir()
	marker, helper := filepath.Join(d, "IMAGE-BUILD"), filepath.Join(d, "kingres-upgrade-helper")
	all := func(fs.FileInfo) error { return nil }
	none := func(fs.FileInfo) error { return errors.New("unsafe") }
	if ImageBuild(marker, helper, all) {
		t.Error("no marker")
	}
	writeKey(t, d, "IMAGE-BUILD", "package\n")
	if ImageBuild(marker, helper, all) {
		t.Error("wrong content")
	}
	writeKey(t, d, "IMAGE-BUILD", "image\n")
	if !ImageBuild(marker, helper, all) {
		t.Error("an image has the marker and no helper")
	}
	if ImageBuild(marker, helper, none) {
		t.Error("an unsafe marker")
	}
	writeKey(t, d, "kingres-upgrade-helper", "x")
	if ImageBuild(marker, helper, all) {
		t.Error("a server with the helper binary is never an image")
	}
}
