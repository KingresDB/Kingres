// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func s3b() S3Binding {
	return S3Binding{Host: "s3.example.net", Region: "eu-1", Bucket: "wal", CADigest: strings.Repeat("ab", 32)}
}

func s3Fields(canary string) Fields {
	return Fields{FieldAccessKeyID: SecretString("AKIA" + canary), FieldSecretAccessKey: SecretString("sk-" + canary), FieldSessionToken: SecretString("tok-" + canary)}
}

func connB() ConnectionBinding {
	return ConnectionBinding{Purpose: "source", Host: "Db.Example.Net", Database: "app", User: "repl", SSLMode: "verify-full", RootCertDigest: strings.Repeat("cd", 32)}
}

func putFor(id string, k Kind, slot string, gen int64, b Binding, f Fields) PutRequest {
	return PutRequest{ID: id, Kind: k, Slot: slot, Gen: gen, Binding: b, Fields: f, Token: fmt.Sprintf("tok%d", gen)}
}

// everyForm returns the forms of a canary that a leak could take: plain, base64, hex and URL-encoded.
func everyForm(c string) []string {
	return []string{c, base64.StdEncoding.EncodeToString([]byte(c)), base64.RawStdEncoding.EncodeToString([]byte(c)), base64.URLEncoding.EncodeToString([]byte(c)), hex.EncodeToString([]byte(c)), url.QueryEscape(c)}
}

// dirHolds reports the first file under dir that holds any form of the canary.
func dirHolds(t *testing.T, dir string, canary string) string {
	t.Helper()
	var hit string
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		for _, f := range everyForm(canary) {
			if bytes.Contains(b, []byte(f)) {
				hit = p
			}
		}
		return nil
	})
	return hit
}

func TestSecretAndFieldsPrintNothing(t *testing.T) {
	c := "canary-Zq81"
	s := SecretString(c)
	f := Fields{"a": s}
	type req struct {
		F Fields
		S Secret
		P *Secret
	}
	r := req{F: f, S: s, P: &s}
	for _, v := range []any{s, &s, f, r, &r, []Secret{s}, map[string]Secret{"x": s}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d", "%T"} {
			if out := fmt.Sprintf(verb, v); verb != "%T" && strings.Contains(out, c) {
				t.Fatalf("%s of %T printed the value: %s", verb, v, out)
			}
		}
		if b, err := json.Marshal(v); err != nil || bytes.Contains(b, []byte(c)) {
			t.Fatalf("JSON of %T: %s %v", v, b, err)
		}
	}
	if b, _ := s.MarshalText(); string(b) != "[redacted]" {
		t.Fatal("text form")
	}
	var back Secret
	if err := json.Unmarshal([]byte(`"abc"`), &back); err != nil || back.Reveal() != "abc" {
		t.Fatal("a secret reads a JSON string")
	}
	if err := json.Unmarshal([]byte(`123`), &back); err == nil || strings.Contains(err.Error(), "123") {
		t.Fatalf("a decode error repeats the value: %v", err)
	}
	s.Wipe()
	if strings.Contains(string(s.Bytes()), "canary") {
		t.Fatal("wipe")
	}
}

func TestBindingsAreCanonicalAndRoundTrip(t *testing.T) {
	cases := []Binding{
		s3b(),
		RepoKeyBinding{RepoID: "r1", KeyID: "k1", Mode: "shared-key"},
		connB(),
		RoleBinding{TransferID: "t1", Role: "kingres_xfer_t1", Hosts: []string{"B.example.net", "a.example.net"}, SSLMode: "verify-ca", ClusterRoot: strings.Repeat("ef", 32)},
		Tuple{SecretID: "ref", Servers: []string{"ldap.example.net"}, BindDN: "cn=x", BaseDN: "dc=x"},
	}
	seen := map[string]bool{}
	for _, b := range cases {
		c, err := b.Canonical()
		if err != nil {
			t.Fatalf("%T: %v", b, err)
		}
		if seen[c] {
			t.Fatalf("two kinds share a canonical text: %q", c)
		}
		seen[c] = true
		back, err := ParseBinding(b.SecretKind(), c)
		if err != nil {
			t.Fatalf("%T parse: %v", b, err)
		}
		if c2, _ := back.Canonical(); c2 != c {
			t.Fatalf("%T does not round trip", b)
		}
		if _, err := ParseBinding(b.SecretKind(), c+"x"); err == nil {
			t.Fatalf("%T: trailing bytes accepted", b)
		}
	}
	// the same members under another kind are not the same text, so a binding of one kind never opens as another
	c1, _ := RoleBinding{TransferID: "t1", Role: "r", Hosts: []string{"h"}, SSLMode: "verify-ca", ClusterRoot: strings.Repeat("ef", 32)}.Canonical()
	if _, err := ParseBinding(KindTransferConnection, c1); err == nil {
		t.Fatal("a role binding parsed as a connection binding")
	}
	// host names are lower-cased; the order of the hosts of a role does not matter; defaults are made explicit
	a, _ := connB().Canonical()
	b2 := connB()
	b2.Host = "db.example.net"
	b2.Port = 5432
	if x, _ := b2.Canonical(); x != a {
		t.Fatal("host case or default port changed the canonical text")
	}
	r1, _ := RoleBinding{TransferID: "t", Role: "r", Hosts: []string{"a", "b"}, SSLMode: "verify-ca", ClusterRoot: strings.Repeat("11", 32)}.Canonical()
	r2, _ := RoleBinding{TransferID: "t", Role: "r", Hosts: []string{"b", "a"}, SSLMode: "verify-ca", ClusterRoot: strings.Repeat("11", 32)}.Canonical()
	if r1 != r2 {
		t.Fatal("the order of the hosts matters")
	}
}

func TestBadBindingsAreRefused(t *testing.T) {
	bad := []Binding{
		S3Binding{Host: "h", Region: "r", Bucket: "b", Scheme: "http"},
		S3Binding{Host: "", Region: "r", Bucket: "b"},
		S3Binding{Host: "h", Region: "r", Bucket: "b", CADigest: "zz"},
		S3Binding{Host: "h/x", Region: "r", Bucket: "b"},
		S3Binding{Host: "h,evil", Region: "r", Bucket: "b"},
		ConnectionBinding{Purpose: "source", Host: "a,b", Database: "d", User: "u", SSLMode: "verify-full", RootCertDigest: strings.Repeat("a", 64)},
		RepoKeyBinding{RepoID: "r", KeyID: "k", Mode: "private-key"},
		ConnectionBinding{Purpose: "source", Host: "h", Database: "d", User: "u", SSLMode: "require", RootCertDigest: strings.Repeat("a", 64)},
		ConnectionBinding{Purpose: "source", Host: "h", Database: "d", User: "u", SSLMode: "verify-full"}, // no root certificate digest
		ConnectionBinding{Purpose: "elsewhere", Host: "h", Database: "d", User: "u", SSLMode: "verify-full", RootCertDigest: strings.Repeat("a", 64)},
		RoleBinding{TransferID: "t", Role: "r", SSLMode: "verify-full", ClusterRoot: strings.Repeat("a", 64)},
	}
	for i, b := range bad {
		if _, err := b.Canonical(); err == nil {
			t.Errorf("bad binding %d (%T) was accepted", i, b)
		}
	}
}

func TestFieldsOfEachKind(t *testing.T) {
	rb := RepoKeyBinding{RepoID: "r", KeyID: "k", Mode: "shared-key"}
	pb := RepoKeyBinding{RepoID: "r", KeyID: "k", Mode: "public-key"}
	tb := TupleOK()
	cases := []struct {
		name string
		k    Kind
		b    Binding
		f    Fields
		ok   bool
	}{
		{"s3 ok", KindBackupS3, s3b(), s3Fields("x"), true},
		{"s3 without token", KindBackupS3, s3b(), Fields{FieldAccessKeyID: SecretString("a"), FieldSecretAccessKey: SecretString("b")}, true},
		{"s3 missing secret", KindBackupS3, s3b(), Fields{FieldAccessKeyID: SecretString("a")}, false},
		{"s3 empty value", KindBackupS3, s3b(), Fields{FieldAccessKeyID: SecretString("a"), FieldSecretAccessKey: SecretString("")}, false},
		{"s3 unknown field", KindBackupS3, s3b(), Fields{FieldAccessKeyID: SecretString("a"), FieldSecretAccessKey: SecretString("b"), "extra": SecretString("c")}, false},
		{"shared key", KindBackupRepoKey, rb, Fields{FieldSharedKey: SecretString("k")}, true},
		{"shared key with a public key", KindBackupRepoKey, rb, Fields{FieldSharedKey: SecretString("k"), FieldPublicKey: SecretString("p")}, false},
		{"public key mode with a shared key", KindBackupRepoKey, pb, Fields{FieldSharedKey: SecretString("k")}, false},
		{"public key", KindBackupRepoKey, pb, Fields{FieldPublicKey: SecretString("p")}, true},
		{"a private key is never stored", KindBackupRepoKey, pb, Fields{FieldPublicKey: SecretString("p"), "privateKey": SecretString("x")}, false},
		{"connection password", KindTransferConnection, connB(), Fields{FieldPassword: SecretString("p")}, true},
		{"connection client certificate only", KindTransferConnection, connB(), Fields{FieldClientKey: SecretString("k"), FieldClientCert: SecretString("c")}, true},
		{"connection key without certificate", KindTransferConnection, connB(), Fields{FieldPassword: SecretString("p"), FieldClientKey: SecretString("k")}, false},
		{"connection nothing", KindTransferConnection, connB(), Fields{}, false},
		{"role", KindTransferRole, RoleBinding{TransferID: "t", Role: "r", Hosts: []string{"h"}, SSLMode: "verify-full", ClusterRoot: strings.Repeat("a", 64)}, Fields{FieldPassword: SecretString("p")}, true},
		{"ldap", KindLDAPBind, tb, Fields{FieldPassword: SecretString("p")}, true},
		{"ldap with a token", KindLDAPBind, tb, Fields{FieldPassword: SecretString("p"), FieldSessionToken: SecretString("t")}, false},
		{"wrong kind for the binding", KindBackupS3, connB(), s3Fields("x"), false},
		{"too large", KindTransferRole, RoleBinding{TransferID: "t", Role: "r", Hosts: []string{"h"}, SSLMode: "verify-full", ClusterRoot: strings.Repeat("a", 64)}, Fields{FieldPassword: NewSecret(make([]byte, maxFieldBytes+1))}, false},
	}
	for _, c := range cases {
		c.f = fill(c.f)
		err := ValidateFields(c.k, c.b, c.f)
		if (err == nil) != c.ok {
			t.Errorf("%s: err=%v want ok=%v", c.name, err, c.ok)
		}
	}
}

// fill makes the zero bytes of the too-large case non-empty.
func fill(f Fields) Fields {
	for n, v := range f {
		if v.Len() > 0 && v.Bytes()[0] == 0 {
			b := v.Bytes()
			for i := range b {
				b[i] = 'x'
			}
			f[n] = Secret{b: b}
		}
	}
	return f
}

func TupleOK() Tuple {
	return Tuple{SecretID: "ref", Servers: []string{"ldap.example.net"}, BindDN: "cn=svc,dc=example", BaseDN: "dc=example"}
}

func TestPutStagePromoteOpenActive(t *testing.T) {
	st := newStore(t)
	canary := "CANARY-8b1f"
	id := "s-abc"
	b := s3b()
	if err := st.Put(putFor(id, KindBackupS3, SlotStaged, 1, b, s3Fields(canary))); err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenActive(id, KindBackupS3, b); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a staged slot is not used: %v", err)
	}
	if err := st.Promote(id, 1); err != nil {
		t.Fatal(err)
	}
	d, err := st.OpenActive(id, KindBackupS3, b)
	if err != nil {
		t.Fatal(err)
	}
	if d.Gen != 1 || d.Fields[FieldSecretAccessKey].Reveal() != "sk-"+canary || d.Token != "tok1" || d.Legacy || d.Kind != KindBackupS3 {
		t.Fatalf("doc %+v", d)
	}
	// a rotation: stage 2, the active one is still generation 1
	if err := st.Put(putFor(id, KindBackupS3, SlotStaged, 2, b, s3Fields("NEW-"+canary))); err != nil {
		t.Fatal(err)
	}
	d, _ = st.OpenActive(id, KindBackupS3, b)
	if d.Gen != 1 {
		t.Fatal("staging changed the active slot")
	}
	rep, _ := st.Report(id)
	if rep.Active.Gen != 1 || rep.Staged.Gen != 2 || !rep.Active.Readable || !rep.Staged.Readable || rep.Active.Token != "tok1" || rep.Staged.Token != "tok2" || rep.Kind != KindBackupS3 {
		t.Fatalf("report %+v", rep)
	}
	if rep.Active.BindingDigest != BindingDigest(mustCanonBinding(t, b)) {
		t.Fatal("the report carries the digest of the binding")
	}
	if err := st.Promote(id, 2); err != nil {
		t.Fatal(err)
	}
	d, _ = st.OpenActive(id, KindBackupS3, b)
	if d.Gen != 2 || d.Fields[FieldAccessKeyID].Reveal() != "AKIANEW-"+canary || d.Token != "tok2" {
		t.Fatalf("after the promotion: %+v", d)
	}
	if hit := dirHolds(t, st.dir, canary); hit != "" {
		t.Fatalf("the canary is in %s", hit)
	}
	if hit := dirHolds(t, st.dir, "NEW-"+canary); hit != "" {
		t.Fatalf("the canary is in %s", hit)
	}
}

func mustCanonBinding(t *testing.T, b Binding) string {
	t.Helper()
	c, err := b.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// T5, store side: the binding of the file is compared with the binding of what is about to be done, at every use, and nothing is returned on a mismatch.
func TestOpenActiveRefusesAnotherBinding(t *testing.T) {
	st := newStore(t)
	id := "s-bind"
	b := s3b()
	_ = st.Put(putFor(id, KindBackupS3, SlotActive, 1, b, s3Fields("c")))
	for name, other := range map[string]Binding{
		"another host":     S3Binding{Host: "evil.example.net", Region: b.Region, Bucket: b.Bucket, CADigest: b.CADigest},
		"another bucket":   S3Binding{Host: b.Host, Region: b.Region, Bucket: "other", CADigest: b.CADigest},
		"another region":   S3Binding{Host: b.Host, Region: "us-9", Bucket: b.Bucket, CADigest: b.CADigest},
		"path style":       S3Binding{Host: b.Host, Region: b.Region, Bucket: b.Bucket, CADigest: b.CADigest, PathStyle: true},
		"another CA":       S3Binding{Host: b.Host, Region: b.Region, Bucket: b.Bucket, CADigest: strings.Repeat("00", 32)},
		"another port":     S3Binding{Host: b.Host, Port: 8443, Region: b.Region, Bucket: b.Bucket, CADigest: b.CADigest},
		"an invalid value": S3Binding{},
	} {
		d, err := st.OpenActive(id, KindBackupS3, other)
		if !errors.Is(err, ErrBindingMismatch) || d.Fields != nil {
			t.Errorf("%s: err=%v fields=%v", name, err, d.Fields)
		}
	}
	if _, err := st.OpenActive(id, KindTransferConnection, connB()); !errors.Is(err, ErrWrongKind) {
		t.Fatalf("another kind: %v", err)
	}
	if _, err := st.OpenActive(id, KindBackupS3, connB()); !errors.Is(err, ErrWrongKind) {
		t.Fatalf("a binding of another kind: %v", err)
	}
	if _, err := st.OpenActive(id, KindBackupS3, b); err != nil {
		t.Fatal(err)
	}
}

func TestPutRules(t *testing.T) {
	st := newStore(t)
	id := "s-rules"
	b := s3b()
	f := s3Fields("a")
	if err := st.Put(putFor(id, KindBackupS3, SlotStaged, 5, b, f)); err != nil {
		t.Fatal(err)
	}
	if err := st.Put(putFor(id, KindBackupS3, SlotStaged, 5, b, f)); err != nil {
		t.Fatalf("the same write again is a no-op: %v", err)
	}
	if err := st.Put(putFor(id, KindBackupS3, SlotStaged, 5, b, s3Fields("b"))); !errors.Is(err, ErrOlderGeneration) {
		t.Fatalf("a rival at the same generation: %v", err)
	}
	if err := st.Put(putFor(id, KindBackupS3, SlotStaged, 4, b, f)); !errors.Is(err, ErrOlderGeneration) {
		t.Fatalf("older: %v", err)
	}
	if err := st.Put(putFor(id, KindBackupS3, SlotStaged, 5+maxJump+1, b, f)); !errors.Is(err, ErrGenerationJump) {
		t.Fatalf("jump: %v", err)
	}
	if err := st.Promote(id, 5); err != nil {
		t.Fatal(err)
	}
	other := b
	other.Bucket = "other"
	if err := st.Put(putFor(id, KindBackupS3, SlotStaged, 6, other, f)); !errors.Is(err, ErrTupleChange) {
		t.Fatalf("a reference never changes its binding: %v", err)
	}
	if err := st.Put(putFor(id, KindTransferConnection, SlotStaged, 6, connB(), Fields{FieldPassword: SecretString("p")})); !errors.Is(err, ErrTupleChange) {
		t.Fatalf("a reference never changes its kind: %v", err)
	}
	if err := st.Put(putFor(id, KindBackupS3, SlotActive, 5, b, f)); err != nil {
		t.Fatalf("the active slot again: %v", err)
	}
	if err := st.Put(putFor(id, KindBackupS3, "other", 6, b, f)); err == nil {
		t.Fatal("an unknown slot name")
	}
	if err := st.Put(putFor("bad id", KindBackupS3, SlotStaged, 6, b, f)); !errors.Is(err, ErrBadID) {
		t.Fatal(err)
	}
	if err := st.Put(PutRequest{ID: id, Kind: KindBackupS3, Slot: SlotStaged, Gen: 6, Binding: connB(), Fields: f}); !errors.Is(err, ErrWrongKind) {
		t.Fatalf("binding of the wrong kind: %v", err)
	}
	if err := st.Put(putFor(id, KindBackupS3, SlotStaged, 6, b, Fields{})); !errors.Is(err, ErrBadFields) {
		t.Fatalf("empty document: %v", err)
	}
	// an install of the active slot of a server that is behind replaces a staged slot that it supersedes
	if err := st.Put(putFor(id, KindBackupS3, SlotStaged, 7, b, f)); err != nil {
		t.Fatal(err)
	}
	if err := st.Put(putFor(id, KindBackupS3, SlotActive, 8, b, s3Fields("c"))); err != nil {
		t.Fatal(err)
	}
	rep, _ := st.Report(id)
	if rep.Active.Gen != 8 || rep.Staged.Gen != 0 {
		t.Fatalf("report %+v", rep)
	}
}

func TestDeleteTombstoneAndDiscardOfV2(t *testing.T) {
	st := newStore(t)
	id := "s-del"
	b := s3b()
	_ = st.Put(putFor(id, KindBackupS3, SlotActive, 1, b, s3Fields("a")))
	_ = st.Put(putFor(id, KindBackupS3, SlotStaged, 2, b, s3Fields("b")))
	if err := st.Discard(id, 9); !errors.Is(err, ErrNothingStaged) {
		t.Fatalf("the wrong generation: %v", err)
	}
	if err := st.Discard(id, 2); err != nil {
		t.Fatal(err)
	}
	if err := st.Discard(id, 2); !errors.Is(err, ErrNothingStaged) {
		t.Fatalf("twice: %v", err)
	}
	if rep, _ := st.Report(id); rep.Active.Gen != 1 || rep.Staged.Gen != 0 {
		t.Fatalf("discard touched the active slot: %+v", rep)
	}
	_ = st.Put(putFor(id, KindBackupS3, SlotStaged, 3, b, s3Fields("c")))
	if err := st.Delete(id, 1); err != nil {
		t.Fatal(err)
	}
	rep, _ := st.Report(id)
	if rep.Tombstone != 4 || rep.Active.Gen != 0 || rep.Staged.Gen != 0 {
		t.Fatalf("after the delete: %+v", rep)
	}
	// a server that was down gets the old file again: refused by the tombstone
	if err := st.Put(putFor(id, KindBackupS3, SlotActive, 3, b, s3Fields("old"))); !errors.Is(err, ErrTombstoned) {
		t.Fatalf("an old file after the tombstone: %v", err)
	}
	if err := st.Put(putFor(id, KindBackupS3, SlotActive, 5, b, s3Fields("new"))); err != nil {
		t.Fatalf("a new life above the tombstone: %v", err)
	}
}

// T12 (Go side): the file of the format of 0.3.x opens as ldap.bind, with its binding, and every call of the store reads it.
func TestV1FixtureOpensAsLdapBind(t *testing.T) {
	dir := tempDir(t)
	for _, n := range []string{"store.key", "dc1.active.sealed", "dc1.staged.sealed"} {
		b, err := os.ReadFile(filepath.Join("testdata", "v1-0.3.x", n))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	tp := Tuple{SecretID: "dc1", Servers: []string{"ldap1.example.net", "ldap2.example.net"}, Scheme: "ldaps", BindDN: "cn=svc,dc=example,dc=net", BaseDN: "dc=example,dc=net"}
	d, err := st.OpenActive("dc1", KindLDAPBind, tp)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Legacy || d.Gen != 3 || d.Kind != KindLDAPBind || d.Fields[FieldPassword].Reveal() != "fixture-password-v1" {
		t.Fatalf("%+v", d)
	}
	// the binding check applies to the old file as well
	wrong := tp
	wrong.BindDN = "cn=other"
	if _, err := st.OpenActive("dc1", KindLDAPBind, wrong); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("%v", err)
	}
	if _, err := st.OpenActive("dc1", KindBackupS3, s3b()); !errors.Is(err, ErrWrongKind) {
		t.Fatalf("%v", err)
	}
	rep, _ := st.Report("dc1")
	if rep.Kind != KindLDAPBind || rep.Active.Gen != 3 || rep.Staged.Gen != 4 || !rep.Active.Readable {
		t.Fatalf("%+v", rep)
	}
	// the calls of phase 16 still work, and the staged slot promotes in its own format
	if _, tup, pw, err := st.Active("dc1"); err != nil || pw.Reveal() != "fixture-password-v1" || tup == "" {
		t.Fatalf("%v", err)
	}
	if err := st.Promote("dc1", 4); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "dc1.active.sealed"))
	if !bytes.HasPrefix(b, []byte("{")) {
		t.Fatal("promoting a file of 0.3.x keeps its format")
	}
	// a v2 file of kind ldap.bind is not written until the hook of 0.3.1 reads it (it reads the file of 0.3.x only)
	if err := st.Put(putFor("dc1", KindLDAPBind, SlotStaged, 5, tp, Fields{FieldPassword: SecretString("new-v2")})); !errors.Is(err, ErrKindUnavailable) {
		t.Fatalf("a v2 ldap.bind file was written: %v", err)
	}
}

// Tampering: the file binds its id, slot, kind, generation, key id and binding; a change of any of them, or a copy to another name, does not open.
func TestV2FileBindsEverything(t *testing.T) {
	st := newStore(t)
	b := s3b()
	_ = st.Put(putFor("s-one", KindBackupS3, SlotActive, 7, b, s3Fields("a")))
	_ = st.Put(putFor("s-one", KindBackupS3, SlotStaged, 8, b, s3Fields("b")))
	active := filepath.Join(st.dir, "s-one.active.sealed")
	staged := filepath.Join(st.dir, "s-one.staged.sealed")
	orig, _ := os.ReadFile(active)
	stg, _ := os.ReadFile(staged)

	check := func(name string, ok bool) {
		t.Helper()
		_, err := st.OpenSlot("s-one", SlotActive)
		if (err == nil) != ok {
			t.Errorf("%s: err=%v want ok=%v", name, err, ok)
		}
	}
	check("the original", true)

	// a staged file copied to the active name
	_ = os.WriteFile(active, stg, 0o600)
	check("staged copied to active", false)
	// a file of another id
	_ = st.Put(putFor("s-two", KindBackupS3, SlotActive, 7, b, s3Fields("z")))
	other, _ := os.ReadFile(filepath.Join(st.dir, "s-two.active.sealed"))
	_ = os.WriteFile(active, other, 0o600)
	check("another id's file", false)

	mut := func(name string, f func(b []byte)) {
		c := append([]byte(nil), orig...)
		f(c)
		_ = os.WriteFile(active, c, 0o600)
		check(name, false)
	}
	mut("the generation", func(c []byte) { c[16]++ })
	mut("the key id", func(c []byte) { c[8]++ })
	mut("the binding", func(c []byte) { c[len(c)-60]++ })
	mut("a ciphertext byte", func(c []byte) { c[len(c)-1] ^= 1 })
	mut("the version byte", func(c []byte) { c[4] = 9 })
	// the kind: the kind name is rewritten to another kind of the same length class; the file key and the authenticated data both change
	mut("the kind", func(c []byte) { copy(c[18:], KindBackupS3[:len(KindBackupS3)-1]+"x") })
	_ = os.WriteFile(active, orig[:len(orig)-5], 0o600)
	check("truncated file", false)
	_ = os.WriteFile(active, orig[:10], 0o600)
	check("short file", false)
	_ = os.WriteFile(active, orig, 0o600)
	check("restored", true)
}

// Each kind has its own derived key: the key of one kind and id does not open the file of another kind or id (design 5.2).
func TestDerivedKeysAreSeparate(t *testing.T) {
	root := bytes.Repeat([]byte{7}, 32)
	a1, _ := v2aead(root, KindBackupS3, "s-1")
	a2, _ := v2aead(root, KindTransferRole, "s-1")
	a3, _ := v2aead(root, KindBackupS3, "s-2")
	nonce := make([]byte, a1.NonceSize())
	ct := a1.Seal(nil, nonce, []byte("x"), nil)
	if _, err := a2.Open(nil, nonce, ct, nil); err == nil {
		t.Fatal("the key of another kind opened the file")
	}
	if _, err := a3.Open(nil, nonce, ct, nil); err == nil {
		t.Fatal("the key of another id opened the file")
	}
}

func TestV2FilesHoldNoPlainValue(t *testing.T) {
	st := newStore(t)
	for i, k := range []struct {
		kind Kind
		b    Binding
		f    func(c string) Fields
	}{
		{KindBackupS3, s3b(), s3Fields},
		{KindTransferConnection, connB(), func(c string) Fields {
			return Fields{FieldPassword: SecretString("pw-" + c), FieldClientKey: SecretString("key-" + c), FieldClientCert: SecretString("cert-" + c)}
		}},
		{KindTransferRole, RoleBinding{TransferID: "t", Role: "r", Hosts: []string{"h"}, SSLMode: "verify-ca", ClusterRoot: strings.Repeat("a", 64)}, func(c string) Fields { return Fields{FieldPassword: SecretString("pw-" + c)} }},
		{KindBackupRepoKey, RepoKeyBinding{RepoID: "r", KeyID: "k", Mode: "shared-key"}, func(c string) Fields { return Fields{FieldSharedKey: SecretString("sk-" + c)} }},
	} {
		canary := fmt.Sprintf("CANARY%d-k3Xv9", i)
		id := fmt.Sprintf("s-%d", i)
		if err := st.Put(putFor(id, k.kind, SlotStaged, 1, k.b, k.f(canary))); err != nil {
			t.Fatal(err)
		}
		_ = st.Promote(id, 1)
		if hit := dirHolds(t, st.dir, canary); hit != "" {
			t.Errorf("%s: the canary is in %s", k.kind, hit)
		}
		for _, f := range k.f(canary) {
			for _, form := range everyForm(f.Reveal()) {
				if hit := dirHolds(t, st.dir, form); hit != "" {
					t.Errorf("%s: a field is in %s", k.kind, hit)
				}
			}
		}
	}
}

func TestKindGates(t *testing.T) {
	// the gate of the stored LDAP password is open by default since 0.3.1; these tests are about the store without it
	defer SetStoredPasswordAvailable(false)()
	for _, k := range []Kind{KindBackupS3, KindBackupRepoKey, KindTransferConnection, KindTransferRole} {
		if KindAvailable(k) {
			t.Fatalf("%s is available by default", k)
		}
	}
	restore := SetKindAvailable(KindBackupS3, true)
	if !KindAvailable(KindBackupS3) || KindAvailable(KindTransferRole) {
		t.Fatal("one gate opens one kind")
	}
	restore()
	if KindAvailable(KindBackupS3) {
		t.Fatal("restore")
	}
	// ldap.bind is the gate of ADR 0062 and nothing else opens it
	if KindAvailable(KindLDAPBind) {
		t.Fatal("the LDAP gate is closed in this release")
	}
	r2 := SetKindAvailable(KindLDAPBind, true)
	if KindAvailable(KindLDAPBind) {
		t.Fatal("SetKindAvailable must not open the LDAP gate")
	}
	r2()
	r3 := SetStoredPasswordAvailable(true)
	if !KindAvailable(KindLDAPBind) {
		t.Fatal("ldap.bind follows StoredPasswordAvailable")
	}
	r3()
	if AudienceOf(KindTransferConnection) != AudienceMapGroup || AudienceOf(KindBackupS3) != AudienceAll || AudienceOf(KindTransferRole) != AudienceMapGroup || AudienceOf(KindLDAPBind) != AudienceAll {
		t.Fatal("audiences")
	}
}

func TestNewIDAndTokenAreRandomAndNameNothing(t *testing.T) {
	a, _ := NewID()
	b, _ := NewID()
	if a == b || !ValidID(a) || !strings.HasPrefix(a, "s-") {
		t.Fatalf("%q %q", a, b)
	}
	x, _ := VersionToken()
	y, _ := VersionToken()
	if x == y || len(x) != 32 {
		t.Fatalf("%q %q", x, y)
	}
}

// ------------------------------------------------------------------ the key

func TestExternalKeyIsNeverMade(t *testing.T) {
	dir := tempDir(t)
	kf := filepath.Join(tempDir(t), "external.key")
	st, err := OpenWith(filepath.Join(dir, "secrets"), Options{KeyFile: kf})
	if err != nil {
		t.Fatal(err)
	}
	if st.KeyProvider() != "external" || st.KeyLocation() != kf {
		t.Fatal("provider")
	}
	err = st.Put(putFor("s-ext", KindBackupS3, SlotStaged, 1, s3b(), s3Fields("a")))
	if !errors.Is(err, ErrKeyUnavailable) || !errors.Is(err, ErrUnreadable) {
		t.Fatalf("a missing external key: %v", err)
	}
	if _, serr := os.Stat(kf); serr == nil {
		t.Fatal("the external key file was made")
	}
	if _, serr := os.Stat(filepath.Join(st.dir, "store.key")); serr == nil {
		t.Fatal("the default key file was made beside an external provider")
	}
	if err := os.WriteFile(kf, keyOf(9), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.Put(putFor("s-ext", KindBackupS3, SlotActive, 1, s3b(), s3Fields("a"))); err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenActive("s-ext", KindBackupS3, s3b()); err != nil {
		t.Fatal(err)
	}
	// the key goes away (a credential that is not mounted yet): unreadable, nothing is regenerated
	_ = os.Remove(kf)
	if _, err := st.OpenActive("s-ext", KindBackupS3, s3b()); !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("%v", err)
	}
	rep, _ := st.Report("s-ext")
	if rep.Active.Readable {
		t.Fatal("the report says readable without a key")
	}
	if _, serr := os.Stat(kf); serr == nil {
		t.Fatal("regenerated")
	}
	// the key comes back: the file opens again
	_ = os.WriteFile(kf, keyOf(9), 0o600)
	if _, err := st.OpenActive("s-ext", KindBackupS3, s3b()); err != nil {
		t.Fatal(err)
	}
	// another key: unreadable, never overwritten
	_ = os.WriteFile(kf, keyOf(8), 0o600)
	if _, err := st.OpenActive("s-ext", KindBackupS3, s3b()); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("%v", err)
	}
	// a key that is not 32 bytes
	_ = os.WriteFile(kf, []byte("short"), 0o600)
	if err := st.KeyState(); !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("%v", err)
	}
}

func TestExternalKeyMustNotBeWide(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes mean nothing on Windows")
	}
	kf := filepath.Join(tempDir(t), "k")
	_ = os.WriteFile(kf, keyOf(9), 0o644)
	_ = os.Chmod(kf, 0o644)
	st, _ := OpenWith(tempDir(t), Options{KeyFile: kf})
	if err := st.Put(putFor("s-w", KindBackupS3, SlotActive, 1, s3b(), s3Fields("a"))); !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("a world-readable key file: %v", err)
	}
	_ = os.Chmod(kf, 0o600)
	if err := st.Put(putFor("s-w", KindBackupS3, SlotActive, 1, s3b(), s3Fields("a"))); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultKeyIsMadeWholeAndOnlyOnce(t *testing.T) {
	dir := tempDir(t)
	st1, _ := Open(dir)
	st2, _ := Open(dir)
	errc := make(chan error, 16)
	for i := 0; i < 16; i++ {
		st := st1
		if i%2 == 1 {
			st = st2
		}
		go func(i int) {
			errc <- st.Put(putFor(fmt.Sprintf("s-%d", i), KindBackupS3, SlotActive, 1, s3b(), s3Fields("c")))
		}(i)
	}
	for i := 0; i < 16; i++ {
		if err := <-errc; err != nil {
			t.Fatal(err)
		}
	}
	k, err := os.ReadFile(filepath.Join(dir, "store.key"))
	if err != nil || len(k) != 32 {
		t.Fatalf("the key: %d bytes, %v", len(k), err)
	}
	for i := 0; i < 16; i++ {
		if _, err := st1.OpenActive(fmt.Sprintf("s-%d", i), KindBackupS3, s3b()); err != nil {
			t.Fatalf("file %d does not open: %v", i, err)
		}
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("a temp file is left: %s", e.Name())
		}
	}
}

// R-M13: a crash while the key is made leaves a temp file and never a key file that is empty or half written.
func TestACrashWhileTheKeyIsMadeLeavesNoKeyFile(t *testing.T) {
	dir := tempDir(t)
	st, _ := Open(dir)
	// what a crash leaves: the temp file of a first writer, fully or partly written
	_ = os.WriteFile(filepath.Join(dir, "store.key.zzzz.tmp"), []byte("half"), 0o600)
	if err := st.Put(putFor("s-c", KindBackupS3, SlotActive, 1, s3b(), s3Fields("a"))); err != nil {
		t.Fatal(err)
	}
	if k, _ := os.ReadFile(filepath.Join(dir, "store.key")); len(k) != 32 {
		t.Fatal("the key")
	}
	if err := st.RemoveStaleTemps(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "store.key.zzzz.tmp")); err == nil {
		t.Fatal("the stale temp file of the key is not removed at start")
	}
	if _, err := st.OpenActive("s-c", KindBackupS3, s3b()); err != nil {
		t.Fatal(err)
	}
}

func TestLostKeyBesideV2FilesIsNeverRegenerated(t *testing.T) {
	dir := tempDir(t)
	st, _ := Open(dir)
	_ = st.Put(putFor("s-l", KindBackupS3, SlotActive, 1, s3b(), s3Fields("a")))
	_ = os.Remove(filepath.Join(dir, "store.key"))
	if _, err := st.OpenActive("s-l", KindBackupS3, s3b()); !errors.Is(err, ErrKeyLost) {
		t.Fatalf("%v", err)
	}
	if err := st.Put(putFor("s-m", KindBackupS3, SlotActive, 1, s3b(), s3Fields("a"))); !errors.Is(err, ErrKeyLost) {
		t.Fatalf("a write beside sealed files with no key: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "store.key")); err == nil {
		t.Fatal("regenerated")
	}
	if !st.KeyLost() {
		t.Fatal("KeyLost")
	}
	// the one explicit step: the files are moved aside, then a new key and a push can take their place
	if err := st.MoveAside(""); err != nil {
		t.Fatal(err)
	}
	if err := st.Put(putFor("s-l", KindBackupS3, SlotActive, 1, s3b(), s3Fields("again"))); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveStaleTemps(); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		n := 0
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			if strings.Contains(e.Name(), "unreadable") {
				n++
			}
		}
		return n
	}
	if count() == 0 {
		t.Fatal("the sweep of the temp files removed what was moved aside")
	}
	if err := st.RemoveSlots("s-l"); err != nil {
		t.Fatal(err)
	}
	if count() != 0 {
		t.Fatal("the aside copies of an id are not removed with its slots")
	}
}

// ------------------------------------------------------------------ rekey (T16)

func fillStore(t *testing.T, st *Store) map[string]string {
	t.Helper()
	want := map[string]string{}
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("s-r%d", i)
		c := fmt.Sprintf("RK%d-canary", i)
		if err := st.Put(putFor(id, KindBackupS3, SlotActive, 1, s3b(), s3Fields(c))); err != nil {
			t.Fatal(err)
		}
		want[id] = "sk-" + c
	}
	if err := st.Put(putFor("s-r0", KindBackupS3, SlotStaged, 2, s3b(), s3Fields("RKstaged-canary"))); err != nil {
		t.Fatal(err)
	}
	return want
}

func readAll(t *testing.T, st *Store, want map[string]string) {
	t.Helper()
	for id, w := range want {
		d, err := st.OpenActive(id, KindBackupS3, s3b())
		if err != nil || d.Fields[FieldSecretAccessKey].Reveal() != w {
			t.Fatalf("%s after the rekey: %v", id, err)
		}
	}
	if d, err := st.OpenSlot("s-r0", SlotStaged); err != nil || d.Gen != 2 {
		t.Fatalf("the staged slot after the rekey: %v", err)
	}
}

func TestRekeyMovesEveryFileAndDropsTheOldKey(t *testing.T) {
	// the gate of the stored LDAP password is open by default since 0.3.1; these tests are about the store without it
	defer SetStoredPasswordAvailable(false)()
	st := newStore(t)
	want := fillStore(t, st)
	oldKey, _ := os.ReadFile(filepath.Join(st.dir, "store.key"))
	if err := st.Rekey(); err != nil {
		t.Fatal(err)
	}
	readAll(t, st, want)
	nk, _ := os.ReadFile(filepath.Join(st.dir, "store.key"))
	r, err := parseRing(nk)
	if err != nil || len(r.Keys) != 1 || r.Current != 2 || bytes.Equal(r.Keys[0].Key, oldKey) {
		t.Fatalf("the keyring after the rekey: %+v %v", r, err)
	}
	// the files are sealed under key id 2, and the old key opens none of them
	for id := range want {
		b, _ := os.ReadFile(filepath.Join(st.dir, id+".active.sealed"))
		if id := uint32(b[5])<<24 | uint32(b[6])<<16 | uint32(b[7])<<8 | uint32(b[8]); id != 2 {
			t.Fatalf("key id %d", id)
		}
		if _, err := openV2(keyring{Current: 1, Keys: []keyEntry{{ID: 2, Key: oldKey}}}, b, id, SlotActive); err == nil {
			t.Fatal("the old key opens a file after the rekey")
		}
	}
	for _, c := range []string{"RK0-canary", "RKstaged-canary"} {
		if hit := dirHolds(t, st.dir, c); hit != "" {
			t.Fatalf("canary in %s", hit)
		}
	}
	// a second rekey works the same way
	if err := st.Rekey(); err != nil {
		t.Fatal(err)
	}
	readAll(t, st, want)
}

func TestRekeyIsRefusedWhileAnLDAPSecretExists(t *testing.T) {
	dir := tempDir(t)
	for _, n := range []string{"store.key", "dc1.active.sealed", "dc1.staged.sealed"} {
		b, _ := os.ReadFile(filepath.Join("testdata", "v1-0.3.x", n))
		_ = os.WriteFile(filepath.Join(dir, n), b, 0o600)
	}
	before := mustRead(t, filepath.Join(dir, "store.key"))
	st, _ := Open(dir)
	if err := st.Rekey(); !errors.Is(err, ErrRekeyLDAP) {
		t.Fatalf("the hook of 0.3.1 reads a raw key and the old file only: %v", err)
	}
	if !bytes.Equal(before, mustRead(t, filepath.Join(dir, "store.key"))) || len(before) != 32 {
		t.Fatal("the key file changed")
	}
	if b := mustRead(t, filepath.Join(dir, "dc1.active.sealed")); !bytes.HasPrefix(b, []byte("{")) {
		t.Fatal("the file of 0.3.x changed")
	}
	// an external key file is refused while the stored password may be used
	defer SetStoredPasswordAvailable(true)()
	ext, err := OpenWith(tempDir(t), Options{KeyFile: filepath.Join(tempDir(t), "k")})
	if err != nil {
		t.Fatalf("an external key must not fail the whole store when the gate is open: %v", err)
	}
	// only the LDAP kind fails (M-A of the second review): the hook reads a raw store.key and cannot read an external key
	tp := Tuple{SecretID: "x", Servers: []string{"ldap.example.net"}, BindDN: "cn=x", BaseDN: "dc=x"}
	if err := ext.Stage(tp, 1, NewPassword("pw")); !errors.Is(err, ErrLDAPKeyFormat) {
		t.Fatalf("%v", err)
	}
	if err := ext.Install(Slot{Kind: KindActive, Gen: 1, Tuple: tp, Password: NewPassword("pw")}); !errors.Is(err, ErrLDAPKeyFormat) {
		t.Fatalf("%v", err)
	}
	// and a store with the gate open is not rekeyed even when it holds no ldap file yet
	st2, _ := Open(tempDir(t))
	if err := st2.Rekey(); !errors.Is(err, ErrRekeyLDAP) {
		t.Fatalf("%v", err)
	}
}

// H1 of the review: an external key that cannot be read is never a lost key. Nothing is moved aside, however often the server starts, and the files open again when
// the key comes back.
func TestExternalKeyMissingNeverMovesFilesAside(t *testing.T) {
	kf := filepath.Join(tempDir(t), "k")
	_ = os.WriteFile(kf, keyOf(3), 0o600)
	st, _ := OpenWith(filepath.Join(tempDir(t), "secrets"), Options{KeyFile: kf})
	_ = st.Put(putFor("s-x", KindBackupRepoKey, SlotActive, 1, RepoKeyBinding{RepoID: "r", KeyID: "k", Mode: "shared-key"}, Fields{FieldSharedKey: SecretString("repokey")}))
	_ = os.Remove(kf)
	for i := 0; i < 3; i++ {
		if st.KeyLost() {
			t.Fatal("an external key that is missing was called lost")
		}
		if err := st.MoveAside(""); !errors.Is(err, ErrKeyUnavailable) {
			t.Fatalf("%v", err)
		}
		if err := st.RemoveStaleTemps(); err != nil {
			t.Fatal(err)
		}
	}
	ents, _ := os.ReadDir(st.dir)
	n := 0
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".sealed") {
			n++
		}
		if strings.Contains(e.Name(), "unreadable") {
			t.Fatalf("a file was moved aside: %s", e.Name())
		}
	}
	if n != 1 {
		t.Fatalf("%d sealed files", n)
	}
	_ = os.WriteFile(kf, keyOf(3), 0o600)
	if _, err := st.OpenActive("s-x", KindBackupRepoKey, RepoKeyBinding{RepoID: "r", KeyID: "k", Mode: "shared-key"}); err != nil {
		t.Fatalf("the files open again with the key: %v", err)
	}
}

func TestExternalKeySanityAndSurroundings(t *testing.T) {
	kf := filepath.Join(tempDir(t), "k")
	st, _ := OpenWith(filepath.Join(tempDir(t), "secrets"), Options{KeyFile: kf})
	for name, k := range map[string][]byte{"zeros": make([]byte, 32), "alike": bytes.Repeat([]byte{7}, 32), "short": keyOf(1)[:16]} {
		_ = os.WriteFile(kf, k, 0o600)
		if err := st.KeyState(); !errors.Is(err, ErrKeyUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	_ = os.WriteFile(kf, keyOf(5), 0o600)
	if err := st.KeyState(); err != nil {
		t.Fatal(err)
	}
	// M4: the old key of the default provider still lies beside the files
	_ = os.WriteFile(filepath.Join(st.dir, "store.key"), keyOf(2), 0o600)
	if c := codes(st.CheckSurroundings(SurroundOptions{})); !c[FindLocalKeyBesideExternal] {
		t.Fatal("the old key beside the files is not reported")
	}
}

func TestRekeyInterruptedAtEachStepFinishesOnTheNextCall(t *testing.T) {
	// the gate of the stored LDAP password is open by default since 0.3.1; these tests are about the store without it
	defer SetStoredPasswordAvailable(false)()
	for _, stop := range []struct {
		step string
		nth  int
	}{{"newkey", 1}, {"file", 1}, {"file", 2}, {"file", 3}, {"drop", 1}} {
		t.Run(fmt.Sprintf("%s-%d", stop.step, stop.nth), func(t *testing.T) {
			st := newStore(t)
			want := fillStore(t, st)
			n := 0
			crash := errors.New("crash")
			st.hook = func(step string) error {
				if step == stop.step {
					n++
					if n == stop.nth {
						return crash
					}
				}
				return nil
			}
			if err := st.Rekey(); !errors.Is(err, crash) {
				t.Fatalf("want the crash, got %v", err)
			}
			// the process restarts: a new Store on the same directory reads every file, each under its own key id
			st2, _ := Open(st.dir)
			readAll(t, st2, want)
			if stop.step != "newkey" {
				r, _ := parseRing(mustRead(t, filepath.Join(st.dir, "store.key")))
				if len(r.Keys) != 2 {
					t.Fatalf("the old key must stay until every file carries the new id: %d keys", len(r.Keys))
				}
			}
			if err := st2.Rekey(); err != nil {
				t.Fatal(err)
			}
			readAll(t, st2, want)
			r, _ := parseRing(mustRead(t, filepath.Join(st.dir, "store.key")))
			if len(r.Keys) != 1 {
				t.Fatalf("the old key was not dropped: %d keys", len(r.Keys))
			}
		})
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A file that cannot be opened keeps the old key: no file is left behind under a key that was dropped.
func TestRekeyKeepsTheOldKeyWhileAFileIsUnreadable(t *testing.T) {
	// the gate of the stored LDAP password is open by default since 0.3.1; these tests are about the store without it
	defer SetStoredPasswordAvailable(false)()
	st := newStore(t)
	want := fillStore(t, st)
	p := filepath.Join(st.dir, "s-r1.active.sealed")
	b := mustRead(t, p)
	b[len(b)-1] ^= 1
	_ = os.WriteFile(p, b, 0o600)
	delete(want, "s-r1")
	err := st.Rekey()
	if !errors.Is(err, ErrRekeyIncomplete) || !strings.Contains(err.Error(), "s-r1") {
		t.Fatalf("%v", err)
	}
	r, _ := parseRing(mustRead(t, filepath.Join(st.dir, "store.key")))
	if len(r.Keys) != 2 {
		t.Fatal("the old key was dropped with a file still unreadable")
	}
	for id, w := range want {
		if d, err := st.OpenActive(id, KindBackupS3, s3b()); err != nil || d.Fields[FieldSecretAccessKey].Reveal() != w {
			t.Fatal(id, err)
		}
	}
}

func TestExternalRekeyNeedsBothKeys(t *testing.T) {
	// the gate of the stored LDAP password is open by default since 0.3.1; these tests are about the store without it
	defer SetStoredPasswordAvailable(false)()
	kf := filepath.Join(tempDir(t), "k")
	old := keyOf(1)
	_ = os.WriteFile(kf, old, 0o600)
	st, _ := OpenWith(tempDir(t), Options{KeyFile: kf})
	_ = st.Put(putFor("s-e", KindBackupS3, SlotActive, 1, s3b(), s3Fields("a")))
	if err := st.Rekey(); err == nil {
		t.Fatal("an external provider cannot be rekeyed by the server alone")
	}
	// the administrator supplies both keys, the new one current
	nk := keyOf(2)
	_ = os.WriteFile(kf, keyring{Current: 2, Keys: []keyEntry{{ID: 2, Key: nk}, {ID: 1, Key: old}}}.encode(), 0o600)
	if _, err := st.OpenActive("s-e", KindBackupS3, s3b()); err != nil {
		t.Fatalf("the file opens under the old key of the ring: %v", err)
	}
	if err := st.Rekey(); err != nil {
		t.Fatal(err)
	}
	// the administrator drops the old key from the file
	_ = os.WriteFile(kf, keyring{Current: 2, Keys: []keyEntry{{ID: 2, Key: nk}}}.encode(), 0o600)
	if _, err := st.OpenActive("s-e", KindBackupS3, s3b()); err != nil {
		t.Fatalf("after the old key is dropped: %v", err)
	}
}

// ------------------------------------------------------------------ the surroundings (T18)

func codes(f []Finding) map[string]bool {
	m := map[string]bool{}
	for _, x := range f {
		m[x.Code] = true
	}
	return m
}

func TestSurroundingsOfAGoodStoreAreQuiet(t *testing.T) {
	st := newStore(t)
	_ = st.Put(putFor("s-q", KindBackupS3, SlotActive, 1, s3b(), s3Fields("a")))
	if f := st.CheckSurroundings(SurroundOptions{}); len(f) != 0 {
		t.Fatalf("%+v", f)
	}
}

func TestSurroundingsFindWideModesSymlinksAndStaleTemps(t *testing.T) {
	st := newStore(t)
	_ = st.Put(putFor("s-q", KindBackupS3, SlotActive, 1, s3b(), s3Fields("a")))
	tmp := filepath.Join(st.dir, "x.active.sealed.tmp")
	_ = os.WriteFile(tmp, []byte("x"), 0o600)
	if c := codes(st.CheckSurroundings(SurroundOptions{})); c[FindStaleTemp] {
		t.Fatal("a fresh temp file is not stale")
	}
	if c := codes(st.CheckSurroundings(SurroundOptions{Now: time.Now().Add(2 * time.Minute)})); !c[FindStaleTemp] {
		t.Fatal("a stale temp file")
	}
	_ = os.Remove(tmp)
	if runtime.GOOS != "windows" {
		_ = os.Chmod(filepath.Join(st.dir, "s-q.active.sealed"), 0o644)
		_ = os.Chmod(st.dir, 0o755)
		c := codes(st.CheckSurroundings(SurroundOptions{}))
		if !c[FindFileMode] || !c[FindDirMode] {
			t.Fatalf("wide modes: %v", c)
		}
		_ = os.Chmod(filepath.Join(st.dir, "s-q.active.sealed"), 0o600)
		_ = os.Chmod(st.dir, 0o700)
	}
	if err := os.Symlink(filepath.Join(st.dir, "s-q.active.sealed"), filepath.Join(st.dir, "s-link.active.sealed")); err == nil {
		if c := codes(st.CheckSurroundings(SurroundOptions{})); !c[FindSymlink] {
			t.Fatal("a symlink")
		}
	}
}

func TestSurroundingsKeyUnreadableAndKeyLocation(t *testing.T) {
	dir := filepath.Join(tempDir(t), "var", "lib", "kingres", "secrets")
	st, _ := Open(dir)
	_ = st.Put(putFor("s-q", KindBackupS3, SlotActive, 1, s3b(), s3Fields("a")))
	root := filepath.Dir(dir)
	f := codes(st.CheckSurroundings(SurroundOptions{BackupRoots: []string{root}}))
	if !f[FindKeyLocation] {
		t.Fatal("the key lies below a backup root, beside the files")
	}
	if f := codes(st.CheckSurroundings(SurroundOptions{BackupRoots: []string{filepath.Join(root, "other")}})); f[FindKeyLocation] {
		t.Fatal("a root that does not hold the store")
	}
	_ = os.Remove(filepath.Join(dir, "store.key"))
	if f := codes(st.CheckSurroundings(SurroundOptions{})); !f[FindKeyUnread] {
		t.Fatal("a lost key")
	}
	// an external provider keeps the key off the disk of the files: no location warning
	kf := filepath.Join(tempDir(t), "k")
	ext, _ := OpenWith(dir, Options{KeyFile: kf})
	f2 := codes(ext.CheckSurroundings(SurroundOptions{BackupRoots: []string{root}}))
	if f2[FindKeyLocation] || !f2[FindKeyUnread] {
		t.Fatalf("external provider: %v", f2)
	}
}

// keyOf makes a plausible 32-byte key from a seed (the external provider refuses a key that cannot be random).
func keyOf(seed byte) []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = seed*31 + byte(i)*7
	}
	return k
}

// M-A of the second review: a rekey that happened before the gate opened leaves a key ring; the file of 0.3.x is then never written under it.
func TestAnLDAPSecretIsNotWrittenUnderAKeyRing(t *testing.T) {
	// the gate of the stored LDAP password is open by default since 0.3.1; these tests are about the store without it
	defer SetStoredPasswordAvailable(false)()
	st := newStore(t)
	_ = st.Put(putFor("s-r", KindBackupS3, SlotActive, 1, s3b(), s3Fields("a")))
	if err := st.Rekey(); err != nil {
		t.Fatal(err)
	}
	if b := mustRead(t, filepath.Join(st.dir, "store.key")); len(b) == 32 {
		t.Fatal("the rekey must leave a ring for this test")
	}
	defer SetStoredPasswordAvailable(true)()
	tp := Tuple{SecretID: "x", Servers: []string{"ldap.example.net"}, BindDN: "cn=x", BaseDN: "dc=x"}
	if err := st.Stage(tp, 1, NewPassword("pw")); !errors.Is(err, ErrLDAPKeyFormat) || !strings.Contains(err.Error(), "recover") {
		t.Fatalf("%v", err)
	}
	// the other kinds go on working on the same store
	if err := st.Put(putFor("s-r2", KindBackupS3, SlotActive, 1, s3b(), s3Fields("b"))); err != nil {
		t.Fatal(err)
	}
	// a store with a raw key takes the LDAP file as before
	st2 := newStore(t)
	if err := st2.Stage(tp, 1, NewPassword("pw")); err != nil {
		t.Fatalf("%v", err)
	}
}

// M-B of the second review: an external key that is away does not make the files damaged: the report says so, and the slots are not unlinked.
func TestExternalKeyAwayIsReportedAsKeyUnavailableAndNothingIsUnlinked(t *testing.T) {
	kf := filepath.Join(tempDir(t), "k")
	_ = os.WriteFile(kf, keyOf(6), 0o600)
	st, _ := OpenWith(filepath.Join(tempDir(t), "secrets"), Options{KeyFile: kf})
	_ = st.Put(putFor("s-k", KindBackupS3, SlotActive, 1, s3b(), s3Fields("a")))
	_ = os.Remove(kf)
	rep, _ := st.Report("s-k")
	if rep.Active.Readable || !rep.Active.KeyUnavailable {
		t.Fatalf("%+v", rep)
	}
	if err := st.RemoveSlots("s-k"); !errors.Is(err, ErrKeyUnavailable) {
		t.Fatalf("%v", err)
	}
	if len(st.IDs()) != 1 {
		t.Fatal("a slot was unlinked")
	}
	// a damaged file with a good key is not KeyUnavailable
	_ = os.WriteFile(kf, keyOf(6), 0o600)
	p := filepath.Join(st.dir, "s-k.active.sealed")
	b := mustRead(t, p)
	b[len(b)-1] ^= 1
	_ = os.WriteFile(p, b, 0o600)
	rep, _ = st.Report("s-k")
	if rep.Active.Readable || rep.Active.KeyUnavailable {
		t.Fatalf("a damaged file is not a key problem: %+v", rep)
	}
	if err := st.RemoveSlots("s-k"); err != nil {
		t.Fatalf("a damaged file is removed so that a good one can be pushed: %v", err)
	}
}

func TestExternalKeyWithANewlineOrTextSaysWhat(t *testing.T) {
	kf := filepath.Join(tempDir(t), "k")
	st, _ := OpenWith(filepath.Join(tempDir(t), "secrets"), Options{KeyFile: kf})
	_ = os.WriteFile(kf, append(keyOf(2), '\n'), 0o600)
	if err := st.KeyState(); err == nil || !strings.Contains(err.Error(), "line break") {
		t.Fatalf("%v", err)
	}
	_ = os.WriteFile(kf, []byte("correct horse battery staple"), 0o600)
	if err := st.KeyState(); err == nil || !strings.Contains(err.Error(), "passphrase") {
		t.Fatalf("%v", err)
	}
}
