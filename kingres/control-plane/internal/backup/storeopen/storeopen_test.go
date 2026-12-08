// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package storeopen

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/crypt"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds/repocredstest"
)

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestADirectoryThatIsNotEncryptedNeedsNoCredentials(t *testing.T) {
	d := t.TempDir()
	mustMkdir(t, filepath.Join(d, "r"))
	st, err := Open(Params{Kind: "directory", Directory: filepath.Join(d, "r"), Base: d})
	if err != nil || st.Kind() != "directory" {
		t.Fatalf("%v %v", st, err)
	}
	if _, err := Open(Params{Kind: "tape"}); err == nil {
		t.Fatal("an unknown kind was opened")
	}
}

func TestAnEncryptedDirectoryIsSealedWithTheKeyOfThisServer(t *testing.T) {
	d := t.TempDir()
	mustMkdir(t, filepath.Join(d, "r"))
	creds := repocredstest.New(t, filepath.Join(d, "data"))
	p := Params{Kind: "directory", Directory: filepath.Join(d, "r"), Base: d, RepositoryID: 4, Encryption: crypt.ModeSharedKey, Creds: creds.Source(), Refs: repocreds.Refs{Key: "s-key4"}}
	// a server with no key is a server with no credentials, which is not a missing object
	if _, err := Open(p); !errors.Is(err, repocreds.ErrMissing) {
		t.Fatalf("no credentials: %v", err)
	}
	k, _ := crypt.NewSharedKey()
	creds.InstallKey(t, "s-key4", 1, 4, crypt.ModeSharedKey, repocreds.Credentials{SharedKey: k})
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := st.Put(ctx, "a/b", strings.NewReader("secret text"), repo.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	rc, _, err := st.Get(ctx, "a/b")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "secret text" {
		t.Fatalf("%q", got)
	}
	// the same directory opened without the encryption is the sealed bytes
	plain, err := Open(Params{Kind: "directory", Directory: filepath.Join(d, "r"), Base: d})
	if err != nil {
		t.Fatal(err)
	}
	rc, _, _ = plain.Get(ctx, "a/b")
	raw, _ := io.ReadAll(rc)
	rc.Close()
	if strings.Contains(string(raw), "secret text") {
		t.Fatal("the object is in the clear")
	}
	// a public-key repository needs the public key, and a server with a key of another kind does not have it
	pp := p
	pp.Encryption = crypt.ModePublicKey
	if _, err := Open(pp); err == nil {
		t.Fatal("a public-key repository was opened with a shared key")
	}
	pp.Encryption = "rot13"
	if _, err := Open(pp); err == nil {
		t.Fatal("an unknown mode was opened")
	}
}

func TestAnS3RepositoryIsOpenedFromItsConfigurationAndTheKeysOfTheStore(t *testing.T) {
	creds := repocredstest.New(t, t.TempDir())
	p := Params{Kind: "s3", RepositoryID: 9, Creds: creds.Source(), Refs: repocreds.Refs{S3: "s-s39", Key: "s-key9"},
		S3: &S3Config{Endpoint: "https://s3.example.com", Region: "eu-1", Bucket: "b", Prefix: "p"}}
	if _, err := Open(p); !errors.Is(err, repocreds.ErrMissing) {
		t.Fatalf("no credentials: %v", err)
	}
	creds.InstallS3(t, "s-s39", 1, repocreds.PlaceOf("https://s3.example.com", "eu-1", "b", false, ""), repocreds.Credentials{AccessKeyID: "AKIATESTONLY", SecretAccessKey: "test-only-secret"})
	st, err := Open(p)
	if err != nil || st.Kind() != "s3" {
		t.Fatalf("%v %v", st, err)
	}
	for name, mod := range map[string]func(p *Params){
		"no configuration": func(p *Params) { p.S3 = nil },
		"another bucket":   func(p *Params) { p.S3 = &S3Config{Endpoint: "https://s3.example.com", Region: "eu-1", Bucket: "other"} },
		"another endpoint": func(p *Params) { p.S3 = &S3Config{Endpoint: "https://evil.example.com", Region: "eu-1", Bucket: "b"} },
		"plain http to a host": func(p *Params) {
			p.S3 = &S3Config{Endpoint: "http://s3.example.com", Region: "eu-1", Bucket: "b", AcknowledgeInsecureTransport: true}
		},
		"a CA bundle without one": func(p *Params) { c := *p.S3; c.CAPEM = "not a certificate"; p.S3 = &c },
	} {
		q := p
		mod(&q)
		if _, err := Open(q); err == nil {
			t.Errorf("%s was opened", name)
		}
	}
	// the keys are never read for a place that the file does not name
	if _, err := Open(Params{Kind: "s3", RepositoryID: 9, Creds: creds.Source(), Refs: p.Refs, S3: &S3Config{Endpoint: "https://s3.example.com", Region: "eu-1", Bucket: "other"}}); !errors.Is(err, repocreds.ErrOpen) {
		t.Errorf("another bucket: %v", err)
	}
	// an encrypted S3 repository is sealed over the bucket
	k, _ := crypt.NewSharedKey()
	creds.InstallKey(t, "s-key9", 1, 9, crypt.ModeSharedKey, repocreds.Credentials{SharedKey: k})
	p.Encryption = crypt.ModeSharedKey
	if st, err := Open(p); err != nil || st.Kind() != "s3" {
		t.Fatalf("%v %v", st, err)
	}
	// the key of another repository does not open here
	p.RepositoryID = 10
	if _, err := Open(p); !errors.Is(err, repocreds.ErrOpen) {
		t.Errorf("the key of another repository: %v", err)
	}
}
