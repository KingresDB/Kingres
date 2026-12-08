// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/crypt"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
)

// keyID is the id of the secret that holds the key of the repository of the rig.
const keyID = "s-nativekey"

// refs are the ids of the secrets of the repository of the rig: the key, for an encrypted repository.
func (r *pgRig) refs() repocreds.Refs {
	if r.mode == "" || r.mode == engine.EncryptionNone {
		return repocreds.Refs{}
	}
	return repocreds.Refs{Key: keyID}
}

// putKeys makes the keys of an encrypted repository and puts them in the shared credential store of this server, as the creation of the repository does (design 8.5, 17).
// For a public-key repository the server holds the public key only; the private key is returned to the test, which is the administrator.
func (r *pgRig) putKeys(rp engine.Repository) {
	r.t.Helper()
	switch rp.Encryption {
	case engine.EncryptionSharedKey:
		k, err := crypt.NewSharedKey()
		if err != nil {
			r.t.Fatal(err)
		}
		r.store.InstallKey(r.t, keyID, 1, rp.ID, rp.Encryption, repocreds.Credentials{SharedKey: k})
	case engine.EncryptionPublicKey:
		priv, err := crypt.NewKeyPair()
		if err != nil {
			r.t.Fatal(err)
		}
		r.private = priv
		r.store.InstallKey(r.t, keyID, 1, rp.ID, rp.Encryption, repocreds.Credentials{PublicKey: priv.PublicKey().Bytes()})
	}
}

// Every object of an encrypted repository except its identity file is sealed: nothing of the data is in it in the clear, the backup is complete and restores to what was
// there, and the archive that PostgreSQL fills through the helper is sealed too. A server that holds the public key alone writes and cannot read: the restore needs the private key.
func TestAnEncryptedRepositoryTakesABackupAndRestoresIt(t *testing.T) {
	for _, mode := range []string{engine.EncryptionSharedKey, engine.EncryptionPublicKey} {
		t.Run(mode, func(t *testing.T) {
			r := newRigMode(t, mode)
			ctx := context.Background()
			c := r.conn()
			const canary = "canary-row-content-that-must-not-reach-the-repository-in-the-clear"
			if _, err := c.Exec(ctx, `CREATE TABLE t (id int PRIMARY KEY, v text)`); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Exec(ctx, `INSERT INTO t SELECT g, '`+canary+`' FROM generate_series(1, 20000) g`); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Exec(ctx, `CHECKPOINT`); err != nil {
				t.Fatal(err)
			}
			full, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Full, r.opts())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Exec(ctx, `INSERT INTO t SELECT g, 'more' FROM generate_series(20001, 20500) g`); err != nil {
				t.Fatal(err)
			}
			// an incremental backup reads the record and the manifest of its parent: in a public-key repository that takes the private key, which the administrator gives for the run
			if mode == engine.EncryptionPublicKey {
				if _, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Incremental, r.opts()); !errors.Is(err, crypt.ErrKeyNeeded) {
					t.Fatalf("an incremental backup of a public-key repository without the private key: %v", err)
				}
				r.lin.Repository.PrivateKey = r.private
			}
			inc, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Incremental, r.opts())
			if err != nil {
				t.Fatalf("the incremental backup: %v", err)
			}

			// no file of the repository holds the canary, in the clear or compressed; the only file that is readable is the identity file
			plain := 0
			err = filepath.WalkDir(r.repoDir, func(p string, d fs.DirEntry, werr error) error {
				if werr != nil || d.IsDir() {
					return werr
				}
				b, rerr := os.ReadFile(p)
				if rerr != nil {
					return rerr
				}
				if bytes.Contains(b, []byte(canary)) {
					t.Errorf("%s holds the row in the clear", p)
				}
				if filepath.Base(p) == "identity.json" || bytes.Contains(b, []byte("clusterId")) {
					plain++
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if plain == 0 {
				t.Error("the identity file was sealed: it has to be readable first")
			}
			// the credentials are in the sealed file of the server, and nothing of them is in the state files that the helper reads
			stateB, _ := os.ReadFile(archive.StatePath(r.dataDir, false, 1))
			if bytes.Contains(stateB, []byte("sharedKey")) || bytes.Contains(stateB, []byte("privateKey")) {
				t.Error("a key is in a state file")
			}

			// a server that holds the public key alone cannot read what it wrote
			if mode == engine.EncryptionPublicKey {
				noKey := r.lin
				noKey.Repository.PrivateKey = nil
				if _, err := r.eng.FetchChain(ctx, noKey, full.Label, filepath.Join(r.in.Root, "no-key")); !errors.Is(err, crypt.ErrKeyNeeded) {
					t.Fatalf("a restore without the private key: %v", err)
				}
				// the restore command of the helper reads WAL: it is given the PATH of a private key file (mode 0600) for the one restore, never the key itself
				keyFile := filepath.Join(t.TempDir(), "private.key")
				if err := os.WriteFile(keyFile, []byte(hex.EncodeToString(r.private.Bytes())), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv(archive.PrivateKeyFileEnv, keyFile)
			}
			if n := r.restoreAndCount(inc.Label); n != 20500 {
				t.Fatalf("the restored instance has %d rows, want 20500", n)
			}
		})
	}
}

// A key that is not the key of the repository does not open it.
func TestAWrongKeyDoesNotOpenAnEncryptedRepository(t *testing.T) {
	r := newRigMode(t, engine.EncryptionSharedKey)
	ctx := context.Background()
	c := r.conn()
	if _, err := c.Exec(ctx, `CREATE TABLE t (id int PRIMARY KEY); INSERT INTO t SELECT g FROM generate_series(1, 1000) g; CHECKPOINT`); err != nil {
		t.Fatal(err)
	}
	full, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Full, r.opts())
	if err != nil {
		t.Fatal(err)
	}
	other, _ := crypt.NewSharedKey()
	// the generation goes up: another key is put in the place of the key of the repository
	r.store.InstallKey(t, keyID, 2, r.repoID, engine.EncryptionSharedKey, repocreds.Credentials{SharedKey: other})
	if _, err := r.eng.FetchChain(ctx, r.lin, full.Label, filepath.Join(r.in.Root, "wrong-key")); !errors.Is(err, crypt.ErrOpen) {
		t.Fatalf("a chain was downloaded with another key: %v", err)
	}
}
