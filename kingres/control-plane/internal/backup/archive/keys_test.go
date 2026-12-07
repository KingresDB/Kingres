// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archive

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds/repocredstest"
)

// The helper is a process of its own: it opens the keys of an encrypted repository from the store below the data directory, with the binding of the repository, and a server
// that has none is a credentials-missing error.
func TestTheHelperOpensTheKeyOfARepositoryFromTheStoreOfItsDataDirectory(t *testing.T) {
	data, repoDir := t.TempDir(), t.TempDir()
	st := State{State: StateActive, Repository: RepoRef{Kind: "directory", Path: repoDir, Base: repoDir, RepositoryID: 7, Encryption: "shared-key", Refs: repocreds.Refs{Key: "s-k7"}}}
	if _, _, err := st.OpenIn(data); !errors.Is(err, repocreds.ErrMissing) {
		t.Fatalf("no key on this server: %v", err)
	}
	repocredstest.New(t, SecretsDir(data)).InstallKey(t, "s-k7", 1, 7, "shared-key", repocreds.Credentials{SharedKey: bytes.Repeat([]byte{5}, 32)})
	if _, _, err := st.OpenIn(data); err != nil {
		t.Fatal(err)
	}
	other := st
	other.Repository.RepositoryID = 8
	if _, _, err := other.OpenIn(data); !errors.Is(err, repocreds.ErrOpen) {
		t.Fatalf("the key of another repository: %v", err)
	}
}

func TestTheStateFileNamesTheKeyFileOfAnExternalProviderAndHoldsNoSecret(t *testing.T) {
	defer SetSecretsKeyFile("")
	SetSecretsKeyFile("/etc/kingres/secrets.key")
	p := filepath.Join(t.TempDir(), "s.json")
	if err := WriteState(p, State{State: StateActive, Repository: RepoRef{Kind: "directory", Path: "/r", Refs: repocreds.Refs{S3: "s-x", Key: "s-y"}}}); err != nil {
		t.Fatal(err)
	}
	got, err := ReadState(p)
	if err != nil || got.SecretsKeyFile != "/etc/kingres/secrets.key" || got.Repository.Refs.S3 != "s-x" || got.Repository.Refs.Key != "s-y" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestThePrivateKeyOfARestoreIsReadFromAFileAndNeverFromTheEnvironment(t *testing.T) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	want, _ := ecdh.X25519().NewPrivateKey(b)
	dir := t.TempDir()
	f := filepath.Join(dir, "private.key")
	if err := os.WriteFile(f, []byte(hex.EncodeToString(b)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadPrivateKeyFile(f)
	if err != nil || !bytes.Equal(got.Bytes(), want.Bytes()) {
		t.Fatalf("%v", err)
	}
	bad := filepath.Join(dir, "bad.key")
	if err := os.WriteFile(bad, []byte("not hex"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPrivateKeyFile(bad); err == nil {
		t.Error("a key that is not hex was read")
	}
	if _, err := ReadPrivateKeyFile(filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing file was read")
	}
	if runtime.GOOS != "windows" {
		wide := filepath.Join(dir, "wide.key")
		if err := os.WriteFile(wide, []byte(hex.EncodeToString(b)), 0o644); err != nil { //nolint:gosec // the point of the test
			t.Fatal(err)
		}
		if _, err := ReadPrivateKeyFile(wide); err == nil {
			t.Error("a key file that others can read was accepted")
		}
	}
	// the old environment variable of the key itself means nothing now
	t.Setenv("KINGRES_BACKUP_PRIVATE_KEY", hex.EncodeToString(b))
	st := State{State: StateActive, Repository: RepoRef{Kind: "directory", Path: dir, Base: dir, RepositoryID: 3, Encryption: "public-key", Refs: repocreds.Refs{Key: "s-k3"}}}
	if _, _, err := st.OpenIn(t.TempDir()); !errors.Is(err, repocreds.ErrMissing) {
		t.Errorf("%v", err)
	}
}
