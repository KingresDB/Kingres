// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The fixtures of the library kingres_ldap_password (contrib/kingres_ldap_password/t/fixture): a store made by this package, so that the C code and the Go code
// are tested on the same bytes. KINGRES_WRITE_FIXTURE=<dir> makes them again (the key is random, so the files change together). The key is a test key and
// protects nothing.
const (
	fixtureDir      = "../../../../contrib/kingres_ldap_password/t/fixture"
	fixtureID       = "dirsvc"
	fixturePassword = `Zx9-"quote\back#hash+space é`
	fixtureOther    = "ot-her-Passw0rd"
	// the second secret of the same store: the root password of the test directory of t/002_ldap_login.pl (a plain word: slapd.conf carries it)
	fixtureLdapID       = "ldaproot"
	fixtureLdapPassword = "Sl4pd-r00t-pw"
)

func fixtureTuple(t *testing.T) Tuple {
	return Tuple{SecretID: fixtureID, Servers: []string{"ldap1.example.org", "ldap2.example.org"}, Scheme: "ldaps", Port: 636, BindDN: "cn=svc,dc=example,dc=org", BaseDN: "ou=people,dc=example,dc=org"}
}

func TestWriteHookFixture(t *testing.T) {
	out := os.Getenv("KINGRES_WRITE_FIXTURE")
	if out == "" {
		t.Skip("KINGRES_WRITE_FIXTURE is not set")
	}
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Stage(fixtureTuple(t), 7, NewPassword(fixturePassword)); err != nil {
		t.Fatal(err)
	}
	if err := s.Promote(fixtureID, 7); err != nil {
		t.Fatal(err)
	}
	lt := Tuple{SecretID: fixtureLdapID, Servers: []string{"localhost"}, Scheme: "ldap", Port: 389, StartTLS: true, BindDN: "cn=Manager,dc=example,dc=net", BaseDN: "dc=example,dc=net"}
	if err := s.Stage(lt, 1, NewPassword(fixtureLdapPassword)); err != nil {
		t.Fatal(err)
	}
	if err := s.Promote(fixtureLdapID, 1); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "marker-ldaproot.txt"), []byte(HookMarker(fixtureLdapID, mustCanon(t, lt))+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// a second store with its own key: the "wrong key" of the tests
	dir2 := t.TempDir()
	s2, _ := Open(dir2)
	if err := s2.Stage(Tuple{SecretID: "other", Servers: []string{"ldap.example.org"}, BindDN: "cn=x", BaseDN: ""}, 1, NewPassword(fixtureOther)); err != nil {
		t.Fatal(err)
	}
	if err := s2.Promote("other", 1); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "marker.txt"), []byte(HookMarker(fixtureID, mustCanon(t, fixtureTuple(t)))+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for src, dst := range map[string]string{
		filepath.Join(dir, "store.key"):                    "store.key",
		filepath.Join(dir, fixtureID+".active.sealed"):     fixtureID + ".active.sealed",
		filepath.Join(dir, fixtureLdapID+".active.sealed"): fixtureLdapID + ".active.sealed",
		filepath.Join(dir2, "store.key"):                   "wrong.key",
		filepath.Join(dir2, "other.active.sealed"):         "other.active.sealed",
	} {
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, dst), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestHookFixtureOpens reads the committed fixture as the store reads its own files, so that the fixture the C tests use is a real file of this format.
func TestHookFixtureOpens(t *testing.T) {
	if _, err := os.Stat(filepath.Join(fixtureDir, "store.key")); err != nil {
		t.Skip("the fixture is not in this checkout")
	}
	dir := t.TempDir()
	for _, n := range []string{"store.key", fixtureID + ".active.sealed"} {
		b, err := os.ReadFile(filepath.Join(fixtureDir, n))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	gen, tuple, pw, err := s.Active(fixtureID)
	if err != nil {
		t.Fatal(err)
	}
	if gen != 7 || pw.Reveal() != fixturePassword {
		t.Fatalf("gen %d, password differs: %v", gen, pw.Reveal() == fixturePassword)
	}
	want, _ := fixtureTuple(t).Canonical()
	if tuple != want {
		t.Fatalf("tuple %q", tuple)
	}
	got := HookMarker(fixtureID, tuple)
	if !IsHookMarker(got) {
		t.Fatalf("marker %q", got)
	}
	// the C tests read the marker from the fixture: the digits are those of this tuple
	b, err := os.ReadFile(filepath.Join(fixtureDir, "marker.txt"))
	if err != nil || strings.TrimSpace(string(b)) != got {
		t.Fatalf("marker.txt %q does not hold %q (%v)", b, got, err)
	}
}

func TestHookMarkerShape(t *testing.T) {
	m := HookMarker("a-b_1", "tuple")
	if !IsHookMarker(m) {
		t.Fatalf("%q", m)
	}
	for _, bad := range []string{"", "kingres-ldap-ref:1:", "kingres-ldap-ref:1:a:xyz", "kingres-ldap-ref:2:a:" + m[len(m)-32:], "kingres-ldap-ref:1:a b:" + m[len(m)-32:], "kingres-ldap-ref:1:a:" + "ABCDEF0123456789ABCDEF0123456789", "secret"} {
		if IsHookMarker(bad) {
			t.Fatalf("%q accepted", bad)
		}
	}
	if HookMarker("a", "t1") == HookMarker("a", "t2") {
		t.Fatal("two tuples, one marker")
	}
}

func mustCanon(t *testing.T, tu Tuple) string {
	c, err := tu.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestSealForHook makes a store for the real-login test of the library (contrib/kingres_ldap_password/t/002_ldap_login.pl), whose directory has a port that is
// known only when the test runs: the tuple of the secret must be that of the rule, so the secret cannot be a committed file. It does nothing unless
// KINGRES_SEAL_DIR is set. The members come from KINGRES_SEAL_ID, _PASSWORD, _SERVERS (comma separated), _SCHEME, _PORT, _BINDDN and _BASEDN; the reference is
// written to KINGRES_SEAL_MARKER_FILE.
func TestSealForHook(t *testing.T) {
	dir := os.Getenv("KINGRES_SEAL_DIR")
	if dir == "" {
		t.Skip("KINGRES_SEAL_DIR is not set")
	}
	port, err := strconv.Atoi(os.Getenv("KINGRES_SEAL_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	tu := Tuple{SecretID: os.Getenv("KINGRES_SEAL_ID"), Servers: strings.Split(os.Getenv("KINGRES_SEAL_SERVERS"), ","), Scheme: os.Getenv("KINGRES_SEAL_SCHEME"),
		Port: port, BindDN: os.Getenv("KINGRES_SEAL_BINDDN"), BaseDN: os.Getenv("KINGRES_SEAL_BASEDN")}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Stage(tu, 1, NewPassword(os.Getenv("KINGRES_SEAL_PASSWORD"))); err != nil {
		t.Fatal(err)
	}
	if err := s.Promote(tu.SecretID, 1); err != nil {
		t.Fatal(err)
	}
	c, err := tu.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("KINGRES_SEAL_MARKER_FILE"), []byte(HookMarker(tu.SecretID, c)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The key formats that the library reads besides the raw key (design 18 of credential-store-040.md), made from the committed fixture by the store's own Rekey so that
// the Go and the C code are tested on the same bytes:
//
//	window/   a rekey stopped after one file: store.key is a key ring of two keys (ids 2 and 1), dirsvc is a v2 file under key 2, ldaproot is still the file of 0.3.x
//	rekeyed/  the rekey finished: store.key is a ring of the one key 2, both files are v2 files under key 2
//
// Both use the keys of the root fixture (key 1) and one new key (key 2), so the C tests can mix the files and the keys of the three directories (the ring of window/
// as an external key file, the ring of rekeyed/ with a file of 0.3.x, the raw key with a v2 file). KINGRES_WRITE_FIXTURE_KEYS=<fixture directory> writes them.
func TestWriteHookKeyFormatFixtures(t *testing.T) {
	out := os.Getenv("KINGRES_WRITE_FIXTURE_KEYS")
	if out == "" {
		t.Skip("KINGRES_WRITE_FIXTURE_KEYS is not set")
	}
	dir := t.TempDir()
	for _, n := range []string{"store.key", fixtureID + ".active.sealed", fixtureLdapID + ".active.sealed"} {
		b, err := os.ReadFile(filepath.Join(out, n))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop after the first file")
	files := 0
	s.hook = func(step string) error {
		if step == string(rekeyAfterFile) {
			files++
			if files == 1 {
				return stop
			}
		}
		return nil
	}
	if err := s.Rekey(); !errors.Is(err, stop) {
		t.Fatalf("the rekey was to stop after one file: %v", err)
	}
	copyDir := func(sub string) {
		if err := os.MkdirAll(filepath.Join(out, sub), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, n := range []string{"store.key", fixtureID + ".active.sealed", fixtureLdapID + ".active.sealed"} {
			b, err := os.ReadFile(filepath.Join(dir, n))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(out, sub, n), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	copyDir("window")
	s.hook = nil
	if err := s.Rekey(); err != nil {
		t.Fatal(err)
	}
	copyDir("rekeyed")
}

// TestHookKeyFormatFixturesOpen reads the committed fixtures of the key formats with the Go store: what the C code reads is a real file of these formats.
func TestHookKeyFormatFixturesOpen(t *testing.T) {
	if _, err := os.Stat(filepath.Join(fixtureDir, "window", "store.key")); err != nil {
		t.Skip("the fixture of the key formats is not in this checkout")
	}
	open := func(sub string, o Options, keyFrom string) *Store {
		dir := t.TempDir()
		for _, n := range []string{"store.key", fixtureID + ".active.sealed", fixtureLdapID + ".active.sealed"} {
			b, err := os.ReadFile(filepath.Join(fixtureDir, sub, n))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, n), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if keyFrom != "" {
			kb, err := os.ReadFile(filepath.Join(fixtureDir, keyFrom, "store.key"))
			if err != nil {
				t.Fatal(err)
			}
			o.KeyFile = filepath.Join(t.TempDir(), "external.key")
			if err := os.WriteFile(o.KeyFile, kb, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		s, err := OpenWith(dir, o)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	check := func(name string, s *Store, wantV2 map[string]bool) {
		for id, pw := range map[string]string{fixtureID: fixturePassword, fixtureLdapID: fixtureLdapPassword} {
			_, _, got, err := s.Active(id)
			if err != nil || got.Reveal() != pw {
				t.Fatalf("%s: %s: %v", name, id, err)
			}
			b := mustRead(t, filepath.Join(s.dir, id+".active.sealed"))
			if bytes.HasPrefix(b, []byte(v2Magic)) != wantV2[id] {
				t.Fatalf("%s: %s has the wrong format", name, id)
			}
		}
	}
	check("window", open("window", Options{}, ""), map[string]bool{fixtureID: true, fixtureLdapID: false})
	check("rekeyed", open("rekeyed", Options{}, ""), map[string]bool{fixtureID: true, fixtureLdapID: true})
	// the ring of window/ as the key file that the administrator provides, with the files of rekeyed/
	check("external ring", open("rekeyed", Options{}, "window"), map[string]bool{fixtureID: true, fixtureLdapID: true})
}

// TestRekeyForHook rekeys a store that t/003_keyformats.pl made with TestSealForHook, so that the library is tested on a rekey that the Go store really ran, and while
// one runs. It does nothing unless KINGRES_REKEY_DIR is set. KINGRES_REKEY_ROUNDS rekeys in a row (default 1). With KINGRES_REKEY_KEYFILE the store uses that key file
// as its external provider: the file (a key ring that the library has been reading) gets a new current key first, the way an administrator provides both keys.
func TestRekeyForHook(t *testing.T) {
	dir := os.Getenv("KINGRES_REKEY_DIR")
	if dir == "" {
		t.Skip("KINGRES_REKEY_DIR is not set")
	}
	rounds := 1
	if v := os.Getenv("KINGRES_REKEY_ROUNDS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("KINGRES_REKEY_ROUNDS %q", v)
		}
		rounds = n
	}
	o := Options{KeyFile: os.Getenv("KINGRES_REKEY_KEYFILE")}
	if o.KeyFile != "" {
		b, err := os.ReadFile(o.KeyFile)
		if err != nil {
			t.Fatal(err)
		}
		r, err := parseRing(b)
		if err != nil {
			t.Fatal(err)
		}
		next := r.Current + 1
		nk, err := randomBytes(32)
		if err != nil {
			t.Fatal(err)
		}
		r = keyring{Current: next, Keys: []keyEntry{{ID: next, Key: nk}, {ID: r.Current, Key: r.current()}}}
		if err := os.WriteFile(o.KeyFile, r.encode(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := OpenWith(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < rounds; i++ {
		if err := s.Rekey(); err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
	}
}

// TestSealBadPlaintextForHook writes v2 ldap.bind files whose sealed document is not in the form the store writes, for t/003_keyformats.pl: the file opens (the AEAD
// is right) and the reader of the document must refuse it. It does nothing unless KINGRES_BADPT_DIR is set; the store of that directory gets one secret per variant
// (ids bad-ok, bad-dup, bad-trail, bad-b64, bad-long, bad-extra, bad-escape) and KINGRES_BADPT_MARKERS gets one "id marker" line each. The tuple of every id is
// servers bad.example.org, scheme ldap, port 389, bind DN cn=b,dc=x, base DN dc=x.
func TestSealBadPlaintextForHook(t *testing.T) {
	dir := os.Getenv("KINGRES_BADPT_DIR")
	if dir == "" {
		t.Skip("KINGRES_BADPT_DIR is not set")
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ring, err := s.keyring(true)
	if err != nil {
		t.Fatal(err)
	}
	b64 := func(p string) string { return base64.StdEncoding.EncodeToString([]byte(p)) }
	good := b64("Bad-ok-pw")
	variants := map[string]string{
		"bad-ok":     `{"f":{"password":"` + good + `"},"t":"ab12"}`,
		"bad-dup":    `{"f":{"password":"` + good + `","password":"` + good + `"}}`,
		"bad-trail":  `{"f":{"password":"` + good + `"}}junk`,
		"bad-b64":    `{"f":{"password":"!!not base64!!"}}`,
		"bad-long":   `{"f":{"password":"` + b64(strings.Repeat("p", 1025)) + `"}}`,
		"bad-extra":  `{"f":{"password":"` + good + `"},"z":1}`,
		"bad-escape": `{"f":{"password":"\u0041` + good + `"}}`,
	}
	var markers strings.Builder
	for id, pt := range variants {
		tu := Tuple{SecretID: id, Servers: []string{"bad.example.org"}, Scheme: "ldap", Port: 389, BindDN: "cn=b,dc=x", BaseDN: "dc=x"}
		canon, err := tu.Canonical()
		if err != nil {
			t.Fatal(err)
		}
		a, err := v2aead(ring.current(), KindLDAPBind, id)
		if err != nil {
			t.Fatal(err)
		}
		nonce := make([]byte, a.NonceSize())
		var out bytes.Buffer
		out.WriteString(v2Magic)
		out.WriteByte(v2Version)
		var n8 [8]byte
		binary.BigEndian.PutUint32(n8[:4], ring.Current)
		out.Write(n8[:4])
		binary.BigEndian.PutUint64(n8[:], 1)
		out.Write(n8[:])
		out.WriteByte(byte(len(KindLDAPBind)))
		out.WriteString(string(KindLDAPBind))
		binary.BigEndian.PutUint32(n8[:4], uint32(len(canon)))
		out.Write(n8[:4])
		out.WriteString(canon)
		out.Write(nonce)
		out.Write(a.Seal(nil, nonce, []byte(pt), v2aad(id, KindLDAPBind, SlotActive, 1, ring.Current, canon)))
		if err := os.WriteFile(filepath.Join(dir, id+".active.sealed"), out.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		markers.WriteString(id + " " + HookMarker(id, canon) + "\n")
	}
	if err := os.WriteFile(os.Getenv("KINGRES_BADPT_MARKERS"), []byte(markers.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}
