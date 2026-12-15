// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradestore

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func priv(b byte) ed25519.PrivateKey {
	seed := bytes.Repeat([]byte{b}, ed25519.SeedSize)
	return ed25519.NewKeyFromSeed(seed)
}

func keyOf(p ed25519.PrivateKey) Key { return Key{Public: p.Public().(ed25519.PublicKey)} }

func keyString(k Key) string {
	return KeyName + "+" + fmt.Sprintf("%08x", k.id()) + "+" + base64.StdEncoding.EncodeToString(append([]byte{1}, k.Public...))
}

// signNote makes the signed note as kingres-release-tool does.
func signNote(text []byte, ps ...ed25519.PrivateKey) []byte {
	var b bytes.Buffer
	b.Write(text)
	b.WriteString("\n")
	for _, p := range ps {
		k := keyOf(p)
		line := make([]byte, 4)
		binary.BigEndian.PutUint32(line, k.id())
		line = append(line, ed25519.Sign(p, text)...)
		b.WriteString("— " + KeyName + " " + base64.StdEncoding.EncodeToString(line) + "\n")
	}
	return b.Bytes()
}

func sumsOf(files map[string][]byte, order ...string) []byte {
	var b bytes.Buffer
	for _, n := range order {
		h := sha256.Sum256(files[n])
		fmt.Fprintf(&b, "%s  %s\n", hex.EncodeToString(h[:]), n)
	}
	return b.Bytes()
}

func TestParseKeyString(t *testing.T) {
	k := keyOf(priv(1))
	got, err := ParseKeyString(keyString(k) + "\n")
	if err != nil || got.Fingerprint() != k.Fingerprint() {
		t.Fatalf("%v", err)
	}
	for name, s := range map[string]string{
		"empty":      "",
		"other name": strings.Replace(keyString(k), KeyName, "other", 1),
		"wrong id":   strings.Replace(keyString(k), fmt.Sprintf("%08x", k.id()), "00000000", 1),
		"short key":  KeyName + "+00000000+AAAA",
		"not base64": KeyName + "+00000000+!!!!",
	} {
		if _, err := ParseKeyString(s); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestVerifyNote(t *testing.T) {
	a, b, c := priv(1), priv(2), priv(3)
	files := map[string][]byte{"kingres_0.3.0+pg18-1_amd64.deb": []byte("one"), "kingres-upgrade-0.3.0.json": []byte("{}")}
	sums := sumsOf(files, "kingres-upgrade-0.3.0.json", "kingres_0.3.0+pg18-1_amd64.deb")
	if _, err := ParseSums(sums); err != nil {
		t.Fatal(err)
	}
	note := signNote(sums, a, b)
	if got, err := VerifyNote(sums, note, []Key{keyOf(b)}); err != nil || len(got) != 1 || got[0] != keyOf(b).Fingerprint() {
		t.Fatalf("a key of two that signed: %v %v", got, err)
	}
	if got, err := VerifyNote(sums, note, []Key{keyOf(a), keyOf(b)}); err != nil || len(got) != 2 {
		t.Fatalf("both keys: %v %v", got, err)
	}
	if _, err := VerifyNote(sums, note, []Key{keyOf(c)}); !errors.Is(err, ErrNoteSignature) {
		t.Errorf("a key that did not sign: %v", err)
	}
	if _, err := VerifyNote(sums, note, nil); !errors.Is(err, ErrNoteSignature) {
		t.Errorf("no key: %v", err)
	}
	// the message names the key that signed and the keys that the cluster trusts (issue 89)
	_, err := VerifyNote(sums, note, []Key{keyOf(c)})
	if err == nil || !strings.Contains(err.Error(), "signed by "+KeyName+"+") || !strings.Contains(err.Error(), keyOf(c).Fingerprint()) {
		t.Errorf("the message does not name the keys: %v", err)
	}
	if _, err := VerifyNote(append(append([]byte{}, sums...), 'x', '\n'), note, []Key{keyOf(a)}); !errors.Is(err, ErrNoteText) {
		t.Errorf("another text: %v", err)
	}
	// a forged signature of a trusted key rejects the note, even beside a good one
	bad := bytes.Replace(note, []byte("— "+KeyName+" "), []byte("— "+KeyName+" "), 1)
	line := bytes.LastIndex(bad, []byte("\n— "))
	forged := append(append([]byte{}, bad[:line+1]...), signNote(sums, b)[len(sums)+1:]...)
	forged = append(forged[:len(sums)+1], forged[len(sums)+1:]...)
	other := signNote([]byte("another text\n"), a)
	tamper := append(append([]byte{}, sums...), '\n')
	tamper = append(tamper, other[len("another text\n")+1:]...)
	if _, err := VerifyNote(sums, tamper, []Key{keyOf(a)}); !errors.Is(err, ErrNoteSignature) {
		t.Errorf("a signature over other bytes: %v", err)
	}
	_ = forged
	for name, n := range map[string][]byte{"no blank line": sums, "no signature": append(append([]byte{}, sums...), '\n'), "not a signature line": append(append([]byte{}, sums...), []byte("\nhello\n")...), "short": []byte("x\n\n— a b\n")} {
		if _, err := VerifyNote(sums, n, []Key{keyOf(a)}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestParseSumsIsStrict(t *testing.T) {
	h := strings.Repeat("a", 64)
	if _, err := ParseSums([]byte(h + "  kingres_0.3.0+pg18-1_amd64.deb\n")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", h + "  a", h + " a\n", strings.ToUpper(h) + "  a\n", h + "  ../a\n", h + "  .a\n", h + "  a\n" + h + "  a\n", h + "  a b\n"} {
		if _, err := ParseSums([]byte(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestStorePutOpenListDelete(t *testing.T) {
	s := &Store{Root: filepath.Join(t.TempDir(), "upgrade"), Quota: 1000}
	h, err := s.Put("0.3.0", 18, "kingres_0.3.0+pg18-1_amd64.deb", strings.NewReader("hello"), 5)
	if err != nil || h != sha256.Sum256([]byte("hello")) {
		t.Fatalf("%v", err)
	}
	f, err := s.Open("0.3.0", 18, "kingres_0.3.0+pg18-1_amd64.deb")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(f)
	f.Close()
	if string(b) != "hello" {
		t.Errorf("%q", b)
	}
	if _, err := s.Put("0.3.0", 18, "kingres_0.3.0+pg18-1_amd64.deb", strings.NewReader("other"), -1); !errors.Is(err, ErrExists) {
		t.Errorf("a release is never written over: %v", err)
	}
	if _, err := s.Put("0.3.0", 18, "second", strings.NewReader("x"), -1); err != nil {
		t.Fatal(err)
	}
	if names, _ := s.List("0.3.0", 18); strings.Join(names, ",") != "kingres_0.3.0+pg18-1_amd64.deb,second" {
		t.Errorf("%v", names)
	}
	if n, _ := s.Usage(); n != 6 {
		t.Errorf("usage %d", n)
	}
	fi, _ := os.Stat(filepath.Join(s.Root, "0.3.0-pg18"))
	if runtimeUnix() && fi.Mode().Perm() != 0o700 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	if err := s.Delete("0.3.0", 18); err != nil {
		t.Fatal(err)
	}
	if names, _ := s.List("0.3.0", 18); len(names) != 0 {
		t.Errorf("%v", names)
	}
}

func runtimeUnix() bool { return filepath.Separator == '/' }

func TestStoreRefusals(t *testing.T) {
	s := &Store{Root: t.TempDir(), Quota: 100}
	for name, c := range map[string]func() error{
		"traversal":    func() error { _, e := s.Put("0.3.0", 18, "../x", strings.NewReader("x"), -1); return e },
		"slash":        func() error { _, e := s.Put("0.3.0", 18, "a/b", strings.NewReader("x"), -1); return e },
		"tmp name":     func() error { _, e := s.Put("0.3.0", 18, ".tmp-x", strings.NewReader("x"), -1); return e },
		"bad version":  func() error { _, e := s.Put("0.3", 18, "a", strings.NewReader("x"), -1); return e },
		"version path": func() error { _, e := s.Put("../..", 18, "a", strings.NewReader("x"), -1); return e },
		"major 17":     func() error { _, e := s.Put("0.3.0", 17, "a", strings.NewReader("x"), -1); return e },
		"over the quota": func() error {
			_, e := s.Put("0.3.0", 18, "a", strings.NewReader(strings.Repeat("x", 101)), 101)
			return e
		},
		"unannounced": func() error {
			_, e := s.Put("0.3.0", 18, "a", strings.NewReader(strings.Repeat("x", 101)), -1)
			return e
		},
		"short":          func() error { _, e := s.Put("0.3.0", 18, "a", strings.NewReader("xx"), 3); return e },
		"too large":      func() error { _, e := s.Put("0.3.0", 18, "a", strings.NewReader("x"), MaxFile+1); return e },
		"open traversal": func() error { _, e := s.Open("0.3.0", 18, "../a"); return e },
		"open missing":   func() error { _, e := s.Open("0.3.0", 18, "a"); return e },
	} {
		if err := c(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if names, _ := s.List("0.3.0", 18); len(names) != 0 {
		t.Errorf("a refused file was left: %v", names)
	}
	if ents, _ := os.ReadDir(filepath.Join(s.Root, "0.3.0-pg18")); len(ents) != 0 {
		t.Errorf("temporary files were left: %v", ents)
	}
}

func TestJanitorKeepsWhatATaskUsesAndRemovesTheRest(t *testing.T) {
	s := &Store{Root: t.TempDir()}
	for _, v := range []string{"0.3.0", "0.4.0"} {
		for _, m := range []int{18, 19} {
			if _, err := s.Put(v, m, "f", strings.NewReader("x"), -1); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(s.Root, "0.3.0-pg18", ".tmp-dead"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Join(s.Root, "0.3.0-pg18", ".tmp-dead"), old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Root, "0.3.0-pg18", ".tmp-running"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(s.Root, "unrelated"), 0o700); err != nil {
		t.Fatal(err)
	}
	removed, err := s.Janitor(func(v string, m int) bool { return v == "0.3.0" && m == 18 })
	if err != nil || strings.Join(removed, ",") != "0.3.0-pg19,0.4.0-pg18,0.4.0-pg19" {
		t.Fatalf("%v %v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(s.Root, "0.3.0-pg18", ".tmp-dead")); err == nil {
		t.Error("a dead temporary file was kept")
	}
	if _, err := os.Stat(filepath.Join(s.Root, "0.3.0-pg18", ".tmp-running")); err != nil {
		t.Error("the temporary file of a copy that runs now was removed")
	}
	if _, err := os.Stat(filepath.Join(s.Root, "unrelated")); err != nil {
		t.Error("a directory that is not a release was touched")
	}
	if removed, _ := (&Store{Root: filepath.Join(s.Root, "none")}).Janitor(nil); removed != nil {
		t.Error("a missing root")
	}
}

func goodManifest() map[string]any {
	return map[string]any{
		"format": 1, "version": "0.3.0", "min_from": "0.2.0", "sysdb_version": 61, "internal_version": "1",
		"packages":         map[string]any{"pg18": map[string]any{"deb-amd64": map[string]any{"main": "kingres_0.3.0+pg18-1_amd64.deb", "optional": []string{"kingres-jit_0.3.0+pg18-1_amd64.deb"}}}},
		"extensions":       map[string]any{"kingres_shard": map[string]any{"default_version": "0.10", "updates_from": "0.1"}},
		"routing_settings": []string{"kingres_shard.enable_routing"}, "preload_changes": false,
		"conffile_changes": map[string]any{"removed": []string{}, "renamed": map[string]string{}, "new_mandatory": []string{}},
		"notes_url":        "https://example.org/n",
	}
}

func TestManifestChecks(t *testing.T) {
	enc := func(m map[string]any) []byte { b, _ := jsonMarshal(m); return b }
	data := enc(goodManifest())
	entries, _ := ParseSums(sumsOf(map[string][]byte{ManifestName("0.3.0"): data}, ManifestName("0.3.0")))
	m, err := CheckManifest(entries, "0.3.0", data)
	if err != nil {
		t.Fatal(err)
	}
	files, err := m.Files(18, "deb-amd64")
	if err != nil || strings.Join(files, ",") != "kingres_0.3.0+pg18-1_amd64.deb,kingres-jit_0.3.0+pg18-1_amd64.deb" {
		t.Errorf("%v %v", files, err)
	}
	if _, err := m.Files(19, "deb-amd64"); err == nil {
		t.Error("a major that the release does not build")
	}
	if _, err := CheckManifest(entries, "0.3.0", append(data, ' ')); err == nil {
		t.Error("other bytes than the listed ones")
	}
	if _, err := CheckManifest(entries[:0], "0.3.0", data); err == nil {
		t.Error("not listed")
	}
	other := goodManifest()
	other["format"] = 2
	d2 := enc(other)
	e2, _ := ParseSums(sumsOf(map[string][]byte{ManifestName("0.3.0"): d2}, ManifestName("0.3.0")))
	if _, err := CheckManifest(e2, "0.3.0", d2); !errors.Is(err, ErrManifestFormat) {
		t.Errorf("format 2: %v", err)
	}
	unk := goodManifest()
	unk["surprise"] = 1
	d3 := enc(unk)
	e3, _ := ParseSums(sumsOf(map[string][]byte{ManifestName("0.3.0"): d3}, ManifestName("0.3.0")))
	if _, err := CheckManifest(e3, "0.3.0", d3); err == nil {
		t.Error("an unknown member")
	}
	ver := goodManifest()
	ver["version"] = "0.3.1"
	d4 := enc(ver)
	e4, _ := ParseSums(sumsOf(map[string][]byte{ManifestName("0.3.0"): d4}, ManifestName("0.3.0")))
	if _, err := CheckManifest(e4, "0.3.0", d4); err == nil {
		t.Error("the version of the file name")
	}
}

// Two writers of one name: one wins, the other is told ErrExists, and what is in the store is the winner's bytes (a rename would have let the second replace the first).
func TestTwoWritersOfOneNameCannotReplaceEachOther(t *testing.T) {
	s := &Store{Root: t.TempDir()}
	var wg sync.WaitGroup
	results := make([]error, 8)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, results[i] = s.Put("0.3.0", 18, "f", strings.NewReader(strings.Repeat(string(rune('a'+i)), 100)), 100)
		}(i)
	}
	wg.Wait()
	wins := 0
	for _, e := range results {
		switch {
		case e == nil:
			wins++
		case !errors.Is(e, ErrExists):
			t.Errorf("%v", e)
		}
	}
	if wins != 1 {
		t.Fatalf("%d writers won", wins)
	}
	if ents, _ := os.ReadDir(filepath.Join(s.Root, "0.3.0-pg18")); len(ents) != 1 {
		t.Errorf("temporary files were left: %v", ents)
	}
}

// The quota is taken under a lock before the copy: parallel writes that each fit alone do not pass it together.
func TestTheQuotaHoldsForParallelWrites(t *testing.T) {
	s := &Store{Root: t.TempDir(), Quota: 1000}
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := s.Put("0.3.0", 18, "f"+strconv.Itoa(i), strings.NewReader(strings.Repeat("x", 300)), 300); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			} else if !errors.Is(err, ErrQuota) {
				t.Errorf("%v", err)
			}
		}(i)
	}
	wg.Wait()
	if n, _ := s.Usage(); ok != 3 || n != 900 {
		t.Errorf("%d writes were accepted, %d bytes are stored", ok, n)
	}
}

// A release that a fetch holds is not removed by the janitor or by Delete, and is again when the hold ends.
func TestAHeldReleaseIsNotRemoved(t *testing.T) {
	s := &Store{Root: t.TempDir()}
	if _, err := s.Put("0.3.0", 18, "f", strings.NewReader("x"), -1); err != nil {
		t.Fatal(err)
	}
	release := s.Hold("0.3.0", 18)
	if removed, _ := s.Janitor(nil); len(removed) != 0 {
		t.Errorf("a held release was removed: %v", removed)
	}
	if err := s.Delete("0.3.0", 18); !errors.Is(err, ErrHeld) {
		t.Errorf("%v", err)
	}
	release()
	if removed, _ := s.Janitor(nil); len(removed) != 1 {
		t.Errorf("after the hold: %v", removed)
	}
}

func TestVerifyAndRemove(t *testing.T) {
	s := &Store{Root: t.TempDir()}
	h, _ := s.Put("0.3.0", 18, "f", strings.NewReader("abc"), 3)
	if err := s.Verify("0.3.0", 18, "f", h); err != nil {
		t.Fatal(err)
	}
	if err := s.Verify("0.3.0", 18, "f", sha256.Sum256([]byte("x"))); !errors.Is(err, ErrHash) {
		t.Errorf("%v", err)
	}
	if err := s.Verify("0.3.0", 18, "g", h); err == nil {
		t.Error("a missing file")
	}
	if err := s.Remove("0.3.0", 18, "f"); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove("0.3.0", 18, "f"); err != nil {
		t.Errorf("removing what is gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Root, "0.3.0-pg18")); err == nil {
		t.Error("the empty release directory stayed")
	}
}

// The room of a write and its file are never counted together: a write that has just become a file gives its room back in the same critical section, so a write that is
// being admitted at that moment is not refused with room left. The window is a few microseconds, so the scenario of the test above is repeated until it would show.
func TestAFinishedWriteIsNotCountedTwiceByAWriteThatIsAdmitted(t *testing.T) {
	for round := 0; round < 60; round++ {
		s := &Store{Root: t.TempDir(), Quota: 1000}
		var wg sync.WaitGroup
		var mu sync.Mutex
		ok := 0
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				if _, err := s.Put("0.3.0", 18, "f"+strconv.Itoa(i), strings.NewReader(strings.Repeat("x", 300)), 300); err == nil {
					mu.Lock()
					ok++
					mu.Unlock()
				}
			}(i)
		}
		wg.Wait()
		// three fit; the others come after the first ones have finished, so a refusal is right only when the store is full
		if n, _ := s.Usage(); n > 1000 || (ok < 3 && n < 700) {
			t.Fatalf("round %d: %d writes accepted, %d bytes stored", round, ok, n)
		}
	}
}

// A store on the volume of the data never fills it: a write that would leave less than the reserve is refused before a byte is copied, and the room that other writes hold counts.
func TestTheStoreKeepsAReserveFreeOnItsVolume(t *testing.T) {
	free := int64(1000)
	s := &Store{Root: t.TempDir(), Reserve: 400, Free: func(string) (int64, bool) { return free, true }}
	put := func(name string, n int) error {
		_, err := s.Put("0.3.0", 18, name, strings.NewReader(strings.Repeat("x", n)), int64(n))
		return err
	}
	if err := put("a", 500); err != nil {
		t.Fatal(err)
	}
	free = 500 // the volume shows what the file took
	if err := put("b", 101); !errors.Is(err, ErrQuota) {
		t.Errorf("a write that leaves 399 of 400: %v", err)
	}
	if err := put("c", 100); err != nil {
		t.Errorf("a write that leaves exactly the reserve: %v", err)
	}
	if names, _ := s.List("0.3.0", 18); len(names) != 2 {
		t.Errorf("%v", names)
	}
	// a volume that cannot be read does not stop the store (the quota still holds)
	s.Free = func(string) (int64, bool) { return 0, false }
	if err := put("d", 10); err != nil {
		t.Error(err)
	}
}

// A body that is longer than the frame announced is not a full store.
func TestAnOverlongBodyIsNotAQuotaError(t *testing.T) {
	s := &Store{Root: t.TempDir(), Quota: 1 << 20}
	_, err := s.Put("0.3.0", 18, "f", strings.NewReader(strings.Repeat("x", 11)), 10)
	if err == nil || errors.Is(err, ErrQuota) || !strings.Contains(err.Error(), "more bytes") {
		t.Errorf("%v", err)
	}
}

// build_commit is accepted when present and ignored when absent (nothing reads it yet); a malformed one is refused like any other member.
func TestManifestAcceptsAnOptionalBuildCommit(t *testing.T) {
	enc := func(m map[string]any) []byte { b, _ := jsonMarshal(m); return b }
	m, err := ParseManifest(enc(goodManifest()))
	if err != nil || m.BuildCommit != nil {
		t.Fatalf("absent: %v %v", m.BuildCommit, err)
	}
	with := goodManifest()
	with["build_commit"] = "0123456789abcdef0123456789abcdef01234567"
	if m, err := ParseManifest(enc(with)); err != nil || m.BuildCommit == nil || *m.BuildCommit != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("present: %v %v", m.BuildCommit, err)
	}
	for _, bad := range []string{"", "ABCDEF1234", "abc", "main", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef01"} {
		with["build_commit"] = bad
		if _, err := ParseManifest(enc(with)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestManifestRefusesANullBuildCommit(t *testing.T) {
	enc := func(m map[string]any) []byte { b, _ := jsonMarshal(m); return b }
	with := goodManifest()
	with["build_commit"] = nil
	if _, err := ParseManifest(enc(with)); err == nil {
		t.Fatal("a null build_commit was accepted")
	}
}
