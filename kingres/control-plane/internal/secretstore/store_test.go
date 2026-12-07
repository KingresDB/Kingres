// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func tup(id string) Tuple {
	return Tuple{SecretID: id, Servers: []string{"ldap1.example.org", "ldap2.example.org"}, Scheme: "ldaps", BindDN: "cn=svc,dc=example,dc=org", BaseDN: "ou=people,dc=example,dc=org"}
}

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(tempDir(t), "secrets"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPasswordIsRedacted(t *testing.T) {
	p := NewPassword("s3cret-value")
	b, _ := json.Marshal(struct{ P Password }{p})
	for _, got := range []string{fmt.Sprint(p), fmt.Sprintf("%v %+v %s %q %#v", p, p, p, p, p), string(b), fmt.Sprint(struct{ P Password }{p})} {
		if strings.Contains(got, "s3cret") {
			t.Fatalf("a verb printed the value: %s", got)
		}
	}
	if p.Reveal() != "s3cret-value" {
		t.Fatal("Reveal")
	}
}

func TestTupleCanonicalForms(t *testing.T) {
	a, _ := tup("x").Canonical()
	// upper-case host names, the explicit default port and an empty scheme with startTls off are the same tuple
	b := tup("x")
	b.Servers = []string{"LDAP1.example.org", "Ldap2.Example.org"}
	b.Port = 636
	if got, _ := b.Canonical(); got != a {
		t.Fatalf("\n%s\n%s", got, a)
	}
	b.Scheme = ""
	if got, _ := b.Canonical(); got != a {
		t.Fatal("the default scheme is ldaps")
	}
	// every member changes the tuple
	for name, mod := range map[string]func(*Tuple){
		"id":       func(x *Tuple) { x.SecretID = "y" },
		"order":    func(x *Tuple) { x.Servers = []string{x.Servers[1], x.Servers[0]} },
		"server":   func(x *Tuple) { x.Servers = []string{"evil.example.org", x.Servers[1]} },
		"scheme":   func(x *Tuple) { x.Scheme, x.StartTLS = "ldap", true },
		"port":     func(x *Tuple) { x.Port = 637 },
		"startTls": func(x *Tuple) { x.StartTLS = true },
		"bindDn":   func(x *Tuple) { x.BindDN = "cn=other,dc=example,dc=org" },
		"baseDn":   func(x *Tuple) { x.BaseDN = "dc=elsewhere" },
	} {
		x := tup("x")
		mod(&x)
		got, err := x.Canonical()
		if err != nil || got == a {
			t.Errorf("%s: %v %v", name, got == a, err)
		}
	}
	// a member cannot shift into the next one
	p, q := tup("x"), tup("x")
	p.BindDN, p.BaseDN = "cn=a", "b,dc=x"
	q.BindDN, q.BaseDN = "cn=a,b", ",dc=x"
	cp, _ := p.Canonical()
	cq, _ := q.Canonical()
	if cp == cq {
		t.Fatal("the members are not length-prefixed")
	}
	for _, bad := range []Tuple{{}, {SecretID: "x"}, {SecretID: "bad name", Servers: []string{"h"}, BindDN: "cn=a"}, {SecretID: "x", Servers: []string{"h"}}} {
		if _, err := bad.Canonical(); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestStageThenPromoteThenActive(t *testing.T) {
	s := newStore(t)
	if err := s.Stage(tup("dir"), 1, NewPassword("pw-one")); err != nil {
		t.Fatal(err)
	}
	// nothing is active until the promotion: the render has no password
	if _, _, _, err := s.Active("dir"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a staged slot must not be rendered: %v", err)
	}
	if err := s.Promote("dir", 2); !errors.Is(err, ErrNothingStaged) {
		t.Fatalf("promoting a generation that is not staged: %v", err)
	}
	if err := s.Promote("dir", 1); err != nil {
		t.Fatal(err)
	}
	gen, tuple, pw, err := s.Active("dir")
	want, _ := tup("dir").Canonical()
	if err != nil || gen != 1 || tuple != want || pw.Reveal() != "pw-one" {
		t.Fatalf("%d %q %v", gen, tuple, err)
	}
	// stage 2: the active slot still has generation 1 (the old password keeps being rendered)
	if err := s.Stage(tup("dir"), 2, NewPassword("pw-two")); err != nil {
		t.Fatal(err)
	}
	if g, _, p, _ := s.Active("dir"); g != 1 || p.Reveal() != "pw-one" {
		t.Fatalf("staging changed what is rendered: %d", g)
	}
	st, _ := s.Status("dir")
	if st.ActiveGen != 1 || st.StagedGen != 2 {
		t.Fatalf("%+v", st)
	}
	// the promotion is idempotent and removes the staged slot
	for i := 0; i < 2; i++ {
		if err := s.Promote("dir", 2); err != nil {
			t.Fatal(err)
		}
	}
	if g, _, p, _ := s.Active("dir"); g != 2 || p.Reveal() != "pw-two" {
		t.Fatalf("%d", g)
	}
	if st, _ := s.Status("dir"); st.StagedGen != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestStoreRefusesAnOlderInstall(t *testing.T) {
	s := newStore(t)
	_ = s.Stage(tup("d"), 5, NewPassword("a"))
	_ = s.Promote("d", 5)
	for _, g := range []int64{1, 4, 5} {
		if err := s.Stage(tup("d"), g, NewPassword("b")); !errors.Is(err, ErrOlderGeneration) {
			t.Errorf("generation %d: %v", g, err)
		}
	}
	if err := s.Stage(tup("d"), 6, NewPassword("c")); err != nil {
		t.Fatal(err)
	}
	// a rival of the staged generation is refused too
	if err := s.Stage(tup("d"), 6, NewPassword("rival")); !errors.Is(err, ErrOlderGeneration) {
		t.Fatalf("%v", err)
	}
}

func TestNoTupleChangeOnAReference(t *testing.T) {
	s := newStore(t)
	_ = s.Stage(tup("d"), 1, NewPassword("a"))
	_ = s.Promote("d", 1)
	other := tup("d")
	other.Servers = []string{"evil.example.org"}
	// with a password and (the store takes none without) always refused
	if err := s.Stage(other, 2, NewPassword("new")); !errors.Is(err, ErrTupleChange) {
		t.Fatalf("%v", err)
	}
	if st, _ := s.Status("d"); st.StagedGen != 0 {
		t.Fatal("a refused call staged something")
	}
	// the same tuple, another password, is fine
	if err := s.Stage(tup("d"), 2, NewPassword("new")); err != nil {
		t.Fatal(err)
	}
}

func TestSealedFileBindsNameKindAndTuple(t *testing.T) {
	s := newStore(t)
	_ = s.Stage(tup("one"), 1, NewPassword("p1"))
	_ = s.Promote("one", 1)
	_ = s.Stage(tup("two"), 1, NewPassword("p2"))
	// a sealed file copied to another reference name does not open
	b, _ := os.ReadFile(s.path("one", "active.sealed"))
	if err := os.WriteFile(s.path("copy", "active.sealed"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.Active("copy"); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("a renamed reference opened: %v", err)
	}
	// a staged file renamed to the active name does not open (the slot kind is authenticated)
	b, _ = os.ReadFile(s.path("two", "staged.sealed"))
	if err := os.WriteFile(s.path("two", "active.sealed"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.Active("two"); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("a staged file opened as active: %v", err)
	}
	// ... also when the header says active: the authenticated data holds the kind, not only the header
	var sh sealed
	_ = json.Unmarshal(b, &sh)
	sh.Kind = "active"
	fixed, _ := json.Marshal(sh)
	_ = os.WriteFile(s.path("two", "active.sealed"), fixed, 0o600)
	if _, _, _, err := s.Active("two"); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("a staged file with an edited header opened as active: %v", err)
	}
	// a header whose tuple or generation was changed does not open
	for _, edit := range []func(*sealed){
		func(h *sealed) { h.Gen = 99 },
		func(h *sealed) { h.Tuple = strings.Replace(h.Tuple, "ldap1", "evil1", 1) },
	} {
		raw, _ := os.ReadFile(s.path("one", "active.sealed"))
		var h sealed
		_ = json.Unmarshal(raw, &h)
		edit(&h)
		out, _ := json.Marshal(h)
		if err := os.WriteFile(s.path("one", "active.sealed"), out, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := s.Active("one"); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("a changed header opened: %v", err)
		}
		_ = os.WriteFile(s.path("one", "active.sealed"), raw, 0o600)
	}
	if _, _, pw, err := s.Active("one"); err != nil || pw.Reveal() != "p1" {
		t.Fatalf("the intact file must open: %v", err)
	}
}

// A direct write that puts back an older valid file opens: the sealing cannot tell. It is caught by the comparison with the record, which the store does not do.
func TestAnOlderValidFileOpens(t *testing.T) {
	s := newStore(t)
	_ = s.Stage(tup("d"), 1, NewPassword("old"))
	_ = s.Promote("d", 1)
	old, _ := os.ReadFile(s.path("d", "active.sealed"))
	_ = s.Stage(tup("d"), 2, NewPassword("new"))
	_ = s.Promote("d", 2)
	if err := os.WriteFile(s.path("d", "active.sealed"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	if g, _, p, err := s.Active("d"); err != nil || g != 1 || p.Reveal() != "old" {
		t.Fatalf("%d %v", g, err)
	}
}

func TestStoreFilesAndKey(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("modes are checked on Unix")
	}
	restore := setUmask(0)
	defer restore()
	s := newStore(t)
	_ = s.Stage(tup("d"), 1, NewPassword("p"))
	_ = s.Promote("d", 1)
	_ = s.Stage(tup("d"), 2, NewPassword("q"))
	mode := func(p string) os.FileMode {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return st.Mode().Perm()
	}
	if m := mode(s.dir); m != 0o700 {
		t.Errorf("directory %o", m)
	}
	for _, f := range []string{"store.key", "d.active.sealed", "d.staged.sealed"} {
		if m := mode(filepath.Join(s.dir, f)); m != 0o600 {
			t.Errorf("%s %o", f, m)
		}
	}
	// two first writes at once make one key
	s2 := newStore(t)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			other, _ := Open(s2.dir) // two stores of one directory: the lock does not cover them, the O_EXCL does
			errs[i] = other.Stage(tup(fmt.Sprintf("r%d", i)), 1, NewPassword("p"))
		}()
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Errorf("writer %d: %v", i, e)
		}
	}
	for i := range errs {
		if err := s2.Promote(fmt.Sprintf("r%d", i), 1); err != nil {
			t.Errorf("a secret written beside another key cannot be opened: %v", err)
		}
	}
}

func TestLostKeyIsNotRegeneratedSilently(t *testing.T) {
	s := newStore(t)
	_ = s.Stage(tup("d"), 1, NewPassword("p"))
	_ = s.Promote("d", 1)
	if err := os.Remove(filepath.Join(s.dir, "store.key")); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.Active("d"); !errors.Is(err, ErrKeyLost) {
		t.Fatalf("%v", err)
	}
	if err := s.Stage(tup("e"), 1, NewPassword("p")); !errors.Is(err, ErrKeyLost) {
		t.Fatalf("a write must not make a new key beside sealed files: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "store.key")); err == nil {
		t.Fatal("a key was made")
	}
}

func TestNoFileHoldsTheOldPassword(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("modes are checked on Unix")
	}
	s := newStore(t)
	// a stale temp file of mode 0644 that holds the old password is in the way of the write
	stale := s.path("d", "staged.sealed.tmp")
	if err := os.WriteFile(stale, []byte("the old password"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stale, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.Stage(tup("d"), 1, NewPassword("fresh")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Fatal("the stale temp file stayed")
	}
	st, _ := os.Stat(s.path("d", "staged.sealed"))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o", st.Mode().Perm())
	}
	// the start removes a stale temp file that a crash left
	crash := s.path("x", "active.sealed.tmp")
	_ = os.WriteFile(crash, []byte("a password"), 0o644)
	if err := s.RemoveStaleTemps(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(crash); err == nil {
		t.Fatal("RemoveStaleTemps left it")
	}
	// the sealed files hold no clear password
	_ = s.Promote("d", 1)
	ents, _ := os.ReadDir(s.dir)
	for _, e := range ents {
		b, _ := os.ReadFile(filepath.Join(s.dir, e.Name()))
		if bytes.Contains(b, []byte("fresh")) {
			t.Errorf("%s holds the password in clear", e.Name())
		}
	}
}

func TestDeleteLeavesATombstone(t *testing.T) {
	s := newStore(t)
	_ = s.Stage(tup("d"), 3, NewPassword("a"))
	_ = s.Promote("d", 3)
	_ = s.Stage(tup("d"), 4, NewPassword("b"))
	if err := s.Delete("d", 0); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"active", "staged"} {
		if _, err := os.Stat(s.path("d", k+".sealed")); err == nil {
			t.Errorf("%s slot stayed", k)
		}
	}
	st, _ := s.Status("d")
	if st.TombstoneGen != 5 || st.ActiveGen != 0 {
		t.Fatalf("%+v", st)
	}
	// an old generation (a server that was down brings it back) and the generation of the tombstone are refused; a new one continues above
	for _, g := range []int64{1, 3, 4, 5} {
		if err := s.Stage(tup("d"), g, NewPassword("old")); err == nil {
			t.Errorf("generation %d accepted after the deletion", g)
		}
	}
	if err := s.Stage(tup("d"), 6, NewPassword("again")); err != nil {
		t.Fatal(err)
	}
	// and the secret may now have another tuple: it is a new reference in all but name only after a delete, and the old tuple is gone
	other := tup("d")
	other.Servers = []string{"new.example.org"}
	if err := s.Delete("d", 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Stage(other, 8, NewPassword("x")); err != nil {
		t.Fatalf("a deleted reference starts again: %v", err)
	}
}

func TestBadNamesAreRefused(t *testing.T) {
	s := newStore(t)
	for _, id := range []string{"", "../x", "a/b", "a b", strings.Repeat("a", 65), "a.b"} {
		if err := s.Stage(Tuple{SecretID: id, Servers: []string{"h"}, BindDN: "cn=a"}, 1, NewPassword("p")); err == nil {
			t.Errorf("accepted %q", id)
		}
		if _, _, _, err := s.Active(id); err == nil {
			t.Errorf("opened %q", id)
		}
	}
}

// A reader that loses the race for the first key never sees a key that is not whole: many rounds of many first writes at once, all of which
// must stage and promote, and leave one key of 32 bytes and no temporary file behind.
func TestFirstWritesAtOnceNeverSeeAHalfWrittenKey(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hundreds of fresh files at once make the virus scanner of a Windows host hold files, which fails the other tests of the package; the race is the same one that TestStoreFilesAndKey runs once")
	}
	for round := 0; round < 10; round++ {
		dir := filepath.Join(tempDir(t), "secrets")
		if _, err := Open(dir); err != nil {
			t.Fatal(err)
		}
		const writers = 8
		errs := make([]error, writers)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				other, err := Open(dir)
				if err != nil {
					errs[i] = err
					return
				}
				errs[i] = other.Stage(tup(fmt.Sprintf("r%d", i)), 1, NewPassword("p"))
			}()
		}
		wg.Wait()
		for i, e := range errs {
			if e != nil {
				t.Fatalf("round %d writer %d: %v", round, i, e)
			}
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			if strings.Contains(e.Name(), ".tmp-") {
				t.Fatalf("round %d: a stray file is left: %s", round, e.Name())
			}
		}
		if b, err := os.ReadFile(filepath.Join(dir, "store.key")); err != nil || len(b) != 32 {
			t.Fatalf("round %d: the key is %d bytes (%v)", round, len(b), err)
		}
	}
}

// A first writer that crashed between making the key and writing it leaves an empty key. With no sealed file beside it the key holds nothing, so the next
// write makes it again; the reader of a key that is not there yet is not changed.
func TestEmptyKeyWithNoSealedFileIsMadeAgain(t *testing.T) {
	s := newStore(t)
	p := filepath.Join(s.dir, "store.key")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Stage(tup("d"), 1, NewPassword("p")); err != nil {
		t.Fatalf("%v", err)
	}
	if err := s.Promote("d", 1); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || len(b) != 32 {
		t.Fatalf("the key is %d bytes (%v)", len(b), err)
	}
	if _, _, pw, err := s.Active("d"); err != nil || pw.Reveal() != "p" {
		t.Fatalf("%v", err)
	}
}

// Beside a sealed file an empty or short key is never replaced: that would make the sealed files unreadable for good.
func TestEmptyKeyBesideSealedFilesIsNeverRegenerated(t *testing.T) {
	for _, content := range [][]byte{nil, []byte("short")} {
		s := newStore(t)
		_ = s.Stage(tup("d"), 1, NewPassword("p"))
		_ = s.Promote("d", 1)
		p := filepath.Join(s.dir, "store.key")
		if err := os.WriteFile(p, content, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.Stage(tup("e"), 1, NewPassword("q")); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("%q: %v", content, err)
		}
		if b, _ := os.ReadFile(p); !bytes.Equal(b, content) {
			t.Fatalf("the key file was changed: %q", b)
		}
	}
}

// A short key (not empty) with no sealed file is damaged, not a crashed first write: it is not replaced silently either.
func TestShortKeyWithNoSealedFileIsNotReplaced(t *testing.T) {
	s := newStore(t)
	p := filepath.Join(s.dir, "store.key")
	if err := os.WriteFile(p, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Stage(tup("d"), 1, NewPassword("p")); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("%v", err)
	}
}
