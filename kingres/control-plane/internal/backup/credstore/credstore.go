// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package credstore keeps the credentials of a repository on a server (design 8.5 and 17): the S3 access key and secret, an optional session token and the key of an
// encrypted repository, in one sealed file per repository, <data-dir>/backup/repositories/<id>.cred, mode 0600. The file is sealed with AES-256-GCM under a key of this
// server (<data-dir>/backup/backup.key, 32 random bytes, mode 0600, made at the first use) and what authenticates it names the repository and the generation, so that a file
// copied to another repository's name, or an old generation put back, does not open.
//
// The seal protects the credentials from a copy of the file (a backup of the data directory that does not take the key, a log, a screen); it does not protect them from a
// person or a process that can read both files as the service user, and the console and the guide say so. Nothing is kept in the system database but the generation and a
// short salted fingerprint, and no value of this package prints its secret: every one of them formats as a placeholder.
package credstore

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
)

// Errors of the store.
var (
	// ErrOlderGeneration is 409 older_generation: a file of a lower generation is never written over a higher one.
	ErrOlderGeneration = errors.New("the credentials on this server are of a higher generation")
	// ErrMissing means this server has no credentials of the repository.
	ErrMissing = errors.New("this server holds no credentials of the repository")
	// ErrOpen means the file does not open: the key of this server is not the one it was sealed with, or the file was changed or is another repository's.
	ErrOpen = errors.New("the credentials do not open on this server")
)

// Credentials are the secrets of a repository. Every format of the value is a placeholder.
type Credentials struct {
	AccessKeyID     string `json:"accessKeyId,omitempty"`
	SecretAccessKey string `json:"secretAccessKey,omitempty"`
	SessionToken    string `json:"sessionToken,omitempty"`
	// SharedKey is the 32-byte key of a repository in shared-key mode; PublicKey the 32-byte X25519 public key of one in public-key mode (a server holds only the public key).
	SharedKey []byte `json:"sharedKey,omitempty"`
	PublicKey []byte `json:"publicKey,omitempty"`
}

// String implements fmt.Stringer.
func (Credentials) String() string { return "[credentials]" }

// GoString implements fmt.GoStringer.
func (Credentials) GoString() string { return "[credentials]" }

// Format implements fmt.Formatter: no verb prints a secret.
func (Credentials) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "[credentials]") }

// MarshalText implements encoding.TextMarshaler (JSON and YAML print the placeholder too).
func (Credentials) MarshalText() ([]byte, error) { return []byte("[credentials]"), nil }

// Store is the credentials of the repositories of one server.
type Store struct {
	// Dir is the data directory of kingresd.
	Dir string
}

const (
	magic     = "KRC1"
	keyName   = "backup.key"
	headerLen = 4 + 8 + 12
)

func (s Store) dir() string { return filepath.Join(s.Dir, "backup", "repositories") }
func (s Store) path(id int64) string {
	return filepath.Join(s.dir(), strconv.FormatInt(id, 10)+".cred")
}
func (s Store) keyPath() string { return filepath.Join(s.Dir, "backup", keyName) }

// key reads the key of this server, or makes it when make is set and there is none. A file that is empty (a creation that was cut before it was written) is no key: it is made
// anew. The key is written to a file of its own name first, synced, and linked into place, so that a key that exists is whole, and the directory is synced after.
func (s Store) key(make bool) ([]byte, error) {
	b, err := os.ReadFile(s.keyPath()) //nolint:gosec // below the data directory of kingresd
	if err == nil && len(b) > 0 {
		if len(b) != 32 {
			return nil, errors.New("the key of this server for the credentials is not 32 bytes")
		}
		return b, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if !make {
		if err == nil {
			return nil, os.ErrNotExist
		}
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(s.keyPath()), 0o700); err != nil {
		return nil, err
	}
	if err == nil {
		// an empty file was left by a creation that did not finish: no credential can be sealed with it
		_ = os.Remove(s.keyPath())
	}
	k := newBytes(32)
	tf, err := os.CreateTemp(filepath.Dir(s.keyPath()), ".key-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(tf.Name()) }()
	if _, err := tf.Write(k); err != nil {
		_ = tf.Close()
		return nil, err
	}
	if err := tf.Sync(); err != nil {
		_ = tf.Close()
		return nil, err
	}
	if err := tf.Close(); err != nil {
		return nil, err
	}
	if err := os.Link(tf.Name(), s.keyPath()); err != nil {
		if errors.Is(err, os.ErrExist) {
			return s.key(false) // another call made it first
		}
		return nil, err
	}
	syncDir(filepath.Dir(s.keyPath()))
	return k, nil
}

// syncDir makes the entries of a directory durable (best effort: a file system that cannot sync a directory is no worse than before).
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil { //nolint:gosec // below the data directory of kingresd
		_ = d.Sync()
		_ = d.Close()
	}
}

func newBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		panic("credstore: no randomness: " + err.Error()) // the system has no entropy: nothing can be sealed
	}
	return b
}

func aad(id, generation int64) []byte {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], uint64(id))         //nolint:gosec // an id is positive
	binary.BigEndian.PutUint64(b[8:], uint64(generation)) //nolint:gosec // a generation is positive
	return append([]byte("kingres-backup-credentials-v1"), b[:]...)
}

func aead(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// Put seals the credentials of a repository at a generation and writes the file whole or not at all. A generation below the one that is there is refused
// (ErrOlderGeneration); the same generation writes again (the call is repeatable).
func (s Store) Put(id, generation int64, c Credentials) error {
	if id <= 0 || generation <= 0 {
		return errors.New("a repository and a generation are positive numbers")
	}
	if cur, err := s.Generation(id); err == nil && cur > generation {
		return fmt.Errorf("%w: %d is held, %d was sent", ErrOlderGeneration, cur, generation)
	}
	k, err := s.key(true)
	if err != nil {
		return err
	}
	a, err := aead(k)
	if err != nil {
		return err
	}
	// the type marshals as a placeholder (MarshalText), so the secret document is made field by field
	plain, err := json.Marshal(map[string]any{"accessKeyId": c.AccessKeyID, "secretAccessKey": c.SecretAccessKey, "sessionToken": c.SessionToken, "sharedKey": c.SharedKey, "publicKey": c.PublicKey})
	if err != nil {
		return err
	}
	nonce := newBytes(12)
	var hdr [headerLen]byte
	copy(hdr[:], magic)
	binary.BigEndian.PutUint64(hdr[4:12], uint64(generation)) //nolint:gosec // positive
	copy(hdr[12:], nonce)
	out := append(hdr[:], a.Seal(nil, nonce, plain, aad(id, generation))...)
	if err := os.MkdirAll(s.dir(), 0o700); err != nil {
		return err
	}
	tf, err := os.CreateTemp(s.dir(), ".cred-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tf.Name()) }()
	if err := tf.Chmod(0o600); err != nil && !errors.Is(err, os.ErrPermission) {
		// a file system without modes (a test on a host that has none): the file is still the owner's through the directory
		_ = err
	}
	if _, err := tf.Write(out); err != nil {
		_ = tf.Close()
		return err
	}
	if err := tf.Sync(); err != nil {
		_ = tf.Close()
		return err
	}
	if err := tf.Close(); err != nil {
		return err
	}
	if err := os.Rename(tf.Name(), s.path(id)); err != nil {
		return err
	}
	syncDir(s.dir())
	return nil
}

// Generation reads the generation of the file without opening it (it is in the clear in the header).
func (s Store) Generation(id int64) (int64, error) {
	f, err := os.Open(s.path(id)) //nolint:gosec // below the data directory of kingresd
	if errors.Is(err, os.ErrNotExist) {
		return 0, ErrMissing
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var hdr [headerLen]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil || string(hdr[:4]) != magic {
		return 0, ErrOpen
	}
	return int64(binary.BigEndian.Uint64(hdr[4:12])), nil //nolint:gosec // a generation is small
}

// Get opens the credentials of a repository and returns them with their generation.
func (s Store) Get(id int64) (Credentials, int64, error) {
	b, err := os.ReadFile(s.path(id)) //nolint:gosec // below the data directory of kingresd
	if errors.Is(err, os.ErrNotExist) {
		return Credentials{}, 0, ErrMissing
	}
	if err != nil {
		return Credentials{}, 0, err
	}
	if len(b) < headerLen+16 || string(b[:4]) != magic {
		return Credentials{}, 0, ErrOpen
	}
	gen := int64(binary.BigEndian.Uint64(b[4:12])) //nolint:gosec // small
	k, err := s.key(false)
	if err != nil {
		return Credentials{}, 0, ErrOpen
	}
	a, err := aead(k)
	if err != nil {
		return Credentials{}, 0, err
	}
	plain, err := a.Open(nil, b[12:headerLen], b[headerLen:], aad(id, gen))
	if err != nil {
		return Credentials{}, 0, ErrOpen
	}
	var doc struct {
		AccessKeyID     string `json:"accessKeyId"`
		SecretAccessKey string `json:"secretAccessKey"`
		SessionToken    string `json:"sessionToken"`
		SharedKey       []byte `json:"sharedKey"`
		PublicKey       []byte `json:"publicKey"`
	}
	if err := json.Unmarshal(plain, &doc); err != nil {
		return Credentials{}, 0, ErrOpen
	}
	return Credentials{AccessKeyID: doc.AccessKeyID, SecretAccessKey: doc.SecretAccessKey, SessionToken: doc.SessionToken, SharedKey: doc.SharedKey, PublicKey: doc.PublicKey}, gen, nil
}

// Remove deletes the credentials of a repository (a repository that is retired); a file that is not there is not an error.
func (s Store) Remove(id int64) error {
	if err := os.Remove(s.path(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Fingerprint is a short value that shows that two servers hold the same secret without showing it: the first 8 bytes of an HMAC-SHA256 of the secret key and of the
// encryption key under the salt (a per-repository value that the system database keeps).
func Fingerprint(c Credentials, salt []byte) string {
	h := hmac.New(sha256.New, salt)
	for _, part := range [][]byte{[]byte(c.AccessKeyID), []byte(c.SecretAccessKey), []byte(c.SessionToken), c.SharedKey, c.PublicKey} {
		_ = binary.Write(h, binary.BigEndian, uint32(len(part))) //nolint:gosec // short
		h.Write(part)
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}
