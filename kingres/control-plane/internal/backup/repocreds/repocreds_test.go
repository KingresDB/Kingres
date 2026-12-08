// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repocreds_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds/repocredstest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

var place = repocreds.PlaceOf("https://s3.example.com:9000", "eu-1", "wal", true, "")

func TestTheKeysOfABucketOpenOnlyForTheBucketTheyAreBoundTo(t *testing.T) {
	st := repocredstest.New(t, t.TempDir())
	c := repocreds.Credentials{AccessKeyID: "AKIATESTONLY", SecretAccessKey: "test-only-secret", SessionToken: "test-only-token"}
	st.InstallS3(t, "s-a", 1, place, c)
	got, err := repocreds.OpenS3(st.Source(), "s-a", place)
	if err != nil || got.AccessKeyID != c.AccessKeyID || got.SecretAccessKey != c.SecretAccessKey || got.SessionToken != c.SessionToken {
		t.Fatalf("%v", err)
	}
	for name, p := range map[string]repocreds.S3Place{
		"another bucket":   repocreds.PlaceOf("https://s3.example.com:9000", "eu-1", "other", true, ""),
		"another host":     repocreds.PlaceOf("https://evil.example.com:9000", "eu-1", "wal", true, ""),
		"another port":     repocreds.PlaceOf("https://s3.example.com", "eu-1", "wal", true, ""),
		"another region":   repocreds.PlaceOf("https://s3.example.com:9000", "eu-2", "wal", true, ""),
		"another style":    repocreds.PlaceOf("https://s3.example.com:9000", "eu-1", "wal", false, ""),
		"another CA":       repocreds.PlaceOf("https://s3.example.com:9000", "eu-1", "wal", true, "a CA bundle"),
		"a plain endpoint": repocreds.PlaceOf("http://s3.example.com:9000", "eu-1", "wal", true, ""),
	} {
		if _, err := repocreds.OpenS3(st.Source(), "s-a", p); !errors.Is(err, repocreds.ErrOpen) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// no secret named, or none on this server, is a missing credential and not a failure to open
	if _, err := repocreds.OpenS3(st.Source(), "", place); !errors.Is(err, repocreds.ErrMissing) {
		t.Errorf("no id: %v", err)
	}
	if _, err := repocreds.OpenS3(st.Source(), "s-none", place); !errors.Is(err, repocreds.ErrMissing) {
		t.Errorf("no file: %v", err)
	}
	if _, err := repocreds.OpenS3(nil, "s-a", place); !errors.Is(err, repocreds.ErrMissing) {
		t.Errorf("no store: %v", err)
	}
	// a secret of another kind is not the keys of a bucket
	st.InstallKey(t, "s-k", 1, 7, "shared-key", repocreds.Credentials{SharedKey: bytes.Repeat([]byte{3}, 32)})
	if _, err := repocreds.OpenS3(st.Source(), "s-k", place); !errors.Is(err, repocreds.ErrOpen) {
		t.Errorf("a key opened as access keys: %v", err)
	}
}

func TestTheKeyOfARepositoryOpensForItsRepositoryAndModeOnly(t *testing.T) {
	st := repocredstest.New(t, t.TempDir())
	k := bytes.Repeat([]byte{9}, 32)
	st.InstallKey(t, "s-k", 1, 7, "shared-key", repocreds.Credentials{SharedKey: k})
	got, err := repocreds.OpenKey(st.Source(), "s-k", 7, "shared-key")
	if err != nil || !bytes.Equal(got.SharedKey, k) || len(got.PublicKey) != 0 {
		t.Fatalf("%v", err)
	}
	if _, err := repocreds.OpenKey(st.Source(), "s-k", 8, "shared-key"); !errors.Is(err, repocreds.ErrOpen) {
		t.Errorf("the key of another repository: %v", err)
	}
	if _, err := repocreds.OpenKey(st.Source(), "s-k", 7, "public-key"); !errors.Is(err, repocreds.ErrOpen) {
		t.Errorf("another mode: %v", err)
	}
	// the fields of a kind are checked at the write: a public key file cannot hold a shared key
	if err := st.S.Put(secretstore.PutRequest{ID: "s-bad", Kind: secretstore.KindBackupRepoKey, Slot: secretstore.SlotActive, Gen: 1, Binding: repocreds.KeyBinding(7, "public-key"),
		Fields: repocreds.Credentials{SharedKey: k}.KeyFields(), Token: "01"}); err == nil {
		t.Error("a shared key was kept for a public-key repository")
	}
}

func TestAnEndpointThatIsNotHTTPSCannotHoldKeys(t *testing.T) {
	if _, err := repocreds.S3Binding(repocreds.PlaceOf("http://127.0.0.1:9000", "r", "bucket", true, "")); err == nil {
		t.Fatal("a plain endpoint got a binding")
	}
	if _, err := repocreds.S3Binding(repocreds.PlaceOf("https://", "r", "bucket", true, "")); err == nil {
		t.Fatal("an endpoint without a host got a binding")
	}
}

func TestNoFormatOfTheCredentialsPrintsASecret(t *testing.T) {
	c := repocreds.Credentials{AccessKeyID: "AKIATESTONLY", SecretAccessKey: "test-only-secret", SessionToken: "test-only-token", SharedKey: []byte("test-only-shared-key-material-32")}
	b, _ := json.Marshal(c)
	texts := []string{fmt.Sprint(c), fmt.Sprintf("%v", c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), fmt.Sprintf("%s", c), string(b)} //nolint:gosimple // every verb is the point
	for _, text := range texts {
		for _, s := range []string{"AKIATEST", "test-only"} {
			if strings.Contains(text, s) {
				t.Fatalf("a key is printed: %q", text)
			}
		}
	}
}

func TestALazySourceIsMissingUntilItIsSet(t *testing.T) {
	var l repocreds.Lazy
	if _, err := repocreds.OpenS3(&l, "s-a", place); !errors.Is(err, repocreds.ErrMissing) {
		t.Fatalf("%v", err)
	}
	st := repocredstest.New(t, t.TempDir())
	st.InstallS3(t, "s-a", 1, place, repocreds.Credentials{AccessKeyID: "AK", SecretAccessKey: "s"})
	l.Set(st.Source())
	if _, err := repocreds.OpenS3(&l, "s-a", place); err != nil {
		t.Fatalf("%v", err)
	}
}
