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
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds/repocredstest"
)

// The helper is a process of its own: it opens the keys of an encrypted repository from the store below the data directory, with the binding of the repository, and a server
// that has none is a credentials-missing error.
func TestTheHelperOpensTheKeyOfARepositoryFromTheStoreOfItsDataDirectory(t *testing.T) {
	// the repository lies below the base of the repositories, which is not the repository itself: the helper directory is <base>/backup, and a repository that
	// is the base contains it (the overlap check refuses that, on every platform)
	data, base := t.TempDir(), t.TempDir()
	repoDir := filepath.Join(base, "repository")
	if err := os.Mkdir(repoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	st := State{State: StateActive, Repository: RepoRef{Kind: "directory", Path: repoDir, Base: base, RepositoryID: 7, Encryption: "shared-key", Refs: repocreds.Refs{Key: "s-k7"}}}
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
	defer func() { secretsKeyFile, secretsKeyFileSet = "", false }()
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

// The state files that were written before the key moved are rewritten at the start of kingresd (review M2 of 2026-12-08): the helper reads nothing but its state file.
func TestTheStateFilesAreRefreshedWhenTheKeyFileChanges(t *testing.T) {
	defer func() { secretsKeyFile, secretsKeyFileSet = "", false }()
	data := t.TempDir()
	st := State{State: StateActive, Repository: RepoRef{Kind: "directory", Path: "/r", Base: "/r", RepositoryID: 3, Refs: repocreds.Refs{Key: "s-k3"}}}
	for _, p := range []string{StatePath(data, false, 1), StatePath(data, false, 2), StatePath(data, true, 9)} {
		if err := WriteState(p, st); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := RefreshStateFiles(data); n != 0 || err != nil {
		t.Fatalf("kingresd has not said which key file it uses: %d %v", n, err)
	}
	for i, want := range []string{"/etc/kingres/secrets.key", "/etc/kingres/other.key", ""} {
		SetSecretsKeyFile(want)
		n, err := RefreshStateFiles(data)
		if n != 3 || err != nil {
			t.Fatalf("round %d: rewrote %d: %v", i, n, err)
		}
		for _, p := range []string{StatePath(data, false, 1), StatePath(data, false, 2), StatePath(data, true, 9)} {
			if got, err := ReadState(p); err != nil || got.SecretsKeyFile != want || got.Repository.Refs.Key != "s-k3" {
				t.Fatalf("round %d: %s: %+v %v", i, p, got, err)
			}
		}
		if n, err := RefreshStateFiles(data); n != 0 || err != nil {
			t.Fatalf("round %d: a second refresh rewrote %d: %v", i, n, err)
		}
	}
	// a state file that cannot be read is named, the others are done
	if err := os.WriteFile(StatePath(data, false, 5), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	SetSecretsKeyFile("/k")
	if n, err := RefreshStateFiles(data); n != 3 || err == nil {
		t.Fatalf("%d %v", n, err)
	}
}

// A key file that cannot be opened is said, with what is wrong with it, and not folded into "holds no credentials" (review M2).
func TestTheHelperSaysWhyTheStoreOfTheSecretsCannotBeOpened(t *testing.T) {
	data, repoDir := t.TempDir(), t.TempDir()
	bad := filepath.Join(t.TempDir(), "bad.key")
	if err := os.WriteFile(bad, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	repocredstest.New(t, SecretsDir(data)).InstallKey(t, "s-k7", 1, 7, "shared-key", repocreds.Credentials{SharedKey: bytes.Repeat([]byte{5}, 32)})
	st := State{State: StateActive, SecretsKeyFile: bad,
		Repository: RepoRef{Kind: "directory", Path: repoDir, Base: repoDir, RepositoryID: 7, Encryption: "shared-key", Refs: repocreds.Refs{Key: "s-k7"}}}
	// the key file does not hold a key: the error says so, and never shows what the file holds
	_, _, err := st.OpenIn(data)
	if err == nil || !strings.Contains(err.Error(), "not 32 raw bytes") || strings.Contains(err.Error(), "short") {
		t.Fatalf("the cause is not said, or the file is shown: %v", err)
	}
	// the store cannot even be opened (its directory is a file): the error of the open is joined to "holds no credentials"
	other := t.TempDir()
	if err := os.MkdirAll(filepath.Join(other, "backup"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(SecretsDir(other), []byte("x"), 0o600); err != nil {
		t.Skipf("the directory of the secrets cannot be made a file here: %v", err)
	}
	st.SecretsKeyFile = ""
	_, _, err = st.OpenIn(other)
	if !errors.Is(err, repocreds.ErrMissing) || !strings.Contains(err.Error(), "could not be opened") {
		t.Fatalf("%v", err)
	}
}
