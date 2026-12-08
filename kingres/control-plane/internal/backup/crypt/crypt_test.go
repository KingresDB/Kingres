// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package crypt

import (
	"bytes"
	"context"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math/rand"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

func data(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.New(rand.NewSource(int64(n) + 1)).Read(b)
	return b
}

func seal(t *testing.T, mode string, k Keys, c Context, plain []byte) []byte {
	t.Helper()
	r, err := Encrypt(bytes.NewReader(plain), mode, k, c)
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func open(mode string, k Keys, c Context, sealed []byte) ([]byte, error) {
	r, err := Decrypt(bytes.NewReader(sealed), mode, k, c)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

func keys(t *testing.T) (shared, writeOnly, both Keys) {
	t.Helper()
	sk, err := NewSharedKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	return Keys{Shared: sk}, Keys{Public: priv.PublicKey()}, Keys{Public: priv.PublicKey(), Private: priv}
}

var where = Context{RepositoryID: "repo-1", Path: "backups/g0/s/label/base/16384"}

func TestEveryLengthRoundTripsInBothModes(t *testing.T) {
	shared, writeOnly, both := keys(t)
	for _, n := range []int{0, 1, 15, 16, ChunkSize - 1, ChunkSize, ChunkSize + 1, 2 * ChunkSize, 2*ChunkSize + 7, 5*ChunkSize + 100} {
		plain := data(n)
		got, err := open(ModeSharedKey, shared, where, seal(t, ModeSharedKey, shared, where, plain))
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("shared, %d bytes: %v", n, err)
		}
		// the servers write with the public key alone and the restore reads with the private key
		got, err = open(ModePublicKey, both, where, seal(t, ModePublicKey, writeOnly, where, plain))
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("public, %d bytes: %v", n, err)
		}
	}
}

func TestTheSameBytesAreSealedDifferentlyEveryTime(t *testing.T) {
	shared, _, _ := keys(t)
	a := seal(t, ModeSharedKey, shared, where, []byte("the same plaintext"))
	b := seal(t, ModeSharedKey, shared, where, []byte("the same plaintext"))
	if bytes.Equal(a, b) {
		t.Fatal("two objects with the same plaintext are the same bytes: nonces are reused")
	}
	if bytes.Contains(a, []byte("the same plaintext")) {
		t.Fatal("the plaintext is in the sealed object")
	}
}

func repeatChunk(sealed []byte, head, chunkLen int) []byte {
	b := bytes.Clone(sealed[:head+chunkLen])
	b = append(b, sealed[head:head+chunkLen]...)
	return append(b, sealed[head+chunkLen:]...)
}

func swapChunks(sealed []byte, head, chunkLen int) []byte {
	b := bytes.Clone(sealed)
	copy(b[head:], sealed[head+chunkLen:head+2*chunkLen])
	copy(b[head+chunkLen:], sealed[head:head+chunkLen])
	return b
}

func TestAnythingThatIsChangedIsRefused(t *testing.T) {
	shared, writeOnly, both := keys(t)
	plain := data(3*ChunkSize + 500)
	sealed := seal(t, ModeSharedKey, shared, where, plain)
	chunkLen := ChunkSize + tagSize
	phead := 4 + 1 + 4 + 4
	head := phead + saltSize
	flip := func(off int) []byte { b := bytes.Clone(sealed); b[off] ^= 1; return b }
	cases := map[string][]byte{
		"a byte of the first chunk":     flip(head + 10),
		"a byte of the last chunk":      flip(len(sealed) - 3),
		"a byte of the header":          flip(9),
		"the last chunk cut off":        bytes.Clone(sealed[:head+3*chunkLen]),
		"the stream cut inside a chunk": bytes.Clone(sealed[:head+chunkLen+100]),
		"the stream cut at a boundary":  bytes.Clone(sealed[:head+2*chunkLen]),
		"a chunk repeated":              repeatChunk(sealed, head, chunkLen),
		"two chunks exchanged":          swapChunks(sealed, head, chunkLen),
		"bytes added at the end":        append(bytes.Clone(sealed), 1, 2, 3),
		"nothing but the header":        bytes.Clone(sealed[:head]),
	}
	for name, b := range cases {
		if _, err := open(ModeSharedKey, shared, where, b); err == nil {
			t.Errorf("%s was opened", name)
		}
	}
	// an object that is moved to another place of the repository, or to another repository, does not open: what authenticates it names the place
	if _, err := open(ModeSharedKey, shared, Context{RepositoryID: "repo-1", Path: "backups/g0/s/label/base/16385"}, sealed); err == nil {
		t.Error("an object of another path was opened")
	}
	if _, err := open(ModeSharedKey, shared, Context{RepositoryID: "repo-2", Path: where.Path}, sealed); err == nil {
		t.Error("an object of another repository was opened")
	}
	// a wrong key
	other, _, _ := keys(t)
	if _, err := open(ModeSharedKey, other, where, sealed); !errors.Is(err, ErrOpen) {
		t.Errorf("another key: %v", err)
	}
	// the modes are not mixed up
	if _, err := open(ModePublicKey, both, where, sealed); err == nil {
		t.Error("an object sealed with a shared key was opened as a public-key object")
	}
	// public mode: no private key, no reading; another pair, no reading; the header is bound
	psealed := seal(t, ModePublicKey, writeOnly, where, plain)
	if _, err := open(ModePublicKey, writeOnly, where, psealed); !errors.Is(err, ErrKeyNeeded) {
		t.Errorf("a server with the public key read an object: %v", err)
	}
	_, _, stranger := keys(t)
	if _, err := open(ModePublicKey, stranger, where, psealed); !errors.Is(err, ErrOpen) {
		t.Errorf("another private key: %v", err)
	}
	for _, off := range []int{phead + 3, phead + 40, phead + 60} {
		b := bytes.Clone(psealed)
		b[off] ^= 1
		if _, err := open(ModePublicKey, both, where, b); err == nil {
			t.Errorf("a changed byte %d of the wrapped key was opened", off)
		}
	}
	if _, err := open(ModePublicKey, both, Context{RepositoryID: "repo-1", Path: "elsewhere"}, psealed); err == nil {
		t.Error("an object of another path was opened with the private key")
	}
	// bytes that are not a sealed object
	if _, err := open(ModeSharedKey, shared, where, []byte("not sealed at all, just text")); !errors.Is(err, ErrNotSealed) {
		t.Errorf("plain text: %v", err)
	}
}

func TestTheStoreSealsEverythingButTheIdentityFile(t *testing.T) {
	shared, _, _ := keys(t)
	inner := repo.NewMemStore()
	s := &Store{Inner: inner, Mode: ModeSharedKey, Keys: shared, RepositoryID: "repo-1"}
	ctx := context.Background()
	secret := "pg_hba line with a password"
	body := []byte(strings.Repeat(secret, 5000))
	sum := sha256.Sum256(body)
	if _, err := s.Put(ctx, "backups/g0/x/file", bytes.NewReader(body), repo.PutOptions{ExpectSHA256: hex.EncodeToString(sum[:])}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, repo.IdentityKey, strings.NewReader(`{"clusterId":"c"}`), repo.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	// what the inner store holds is sealed, the identity file is not
	rc, _, _ := inner.Get(ctx, "backups/g0/x/file")
	raw, _ := io.ReadAll(rc)
	rc.Close()
	if bytes.Contains(raw, []byte(secret)) || len(raw) <= len(body) {
		t.Fatal("the object that the inner store holds is not sealed")
	}
	rc, _, _ = inner.Get(ctx, repo.IdentityKey)
	idRaw, _ := io.ReadAll(rc)
	rc.Close()
	if string(idRaw) != `{"clusterId":"c"}` {
		t.Fatalf("the identity file was sealed: %q", idRaw)
	}
	rc, _, err := s.Get(ctx, "backups/g0/x/file")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("%v", err)
	}
	if infos, err := s.List(ctx, "backups"); err != nil || len(infos) != 1 {
		t.Fatalf("%v %v", infos, err)
	}
	// a digest that is not the plaintext's stores nothing
	if _, err := s.Put(ctx, "other", strings.NewReader("abc"), repo.PutOptions{ExpectSHA256: strings.Repeat("0", 64)}); !errors.Is(err, repo.ErrChecksum) {
		t.Fatalf("%v", err)
	}
	if _, err := inner.Stat(ctx, "other"); !errors.Is(err, repo.ErrNotExist) {
		t.Fatal("an object that failed its digest was left")
	}
	// an object copied to another key inside the repository does not open
	if err := copyObject(ctx, inner, "backups/g0/x/file", "backups/g0/y/file"); err != nil {
		t.Fatal(err)
	}
	rc, _, err = s.Get(ctx, "backups/g0/y/file")
	if err == nil {
		_, err = io.ReadAll(rc)
		rc.Close()
	}
	if err == nil {
		t.Fatal("an object that was swapped in from another place was believed")
	}
}

func copyObject(ctx context.Context, st repo.Store, from, to string) error {
	rc, _, err := st.Get(ctx, from)
	if err != nil {
		return err
	}
	defer rc.Close()
	_, err = st.Put(ctx, to, rc, repo.PutOptions{})
	return err
}

func TestPlainSizeIsTheSizeOfWhatWasSealed(t *testing.T) {
	shared, writeOnly, _ := keys(t)
	for _, n := range []int{0, 1, ChunkSize - 1, ChunkSize, ChunkSize + 1, 3 * ChunkSize, 3*ChunkSize + 9} {
		plain := data(n)
		if got := PlainSize(ModeSharedKey, int64(len(seal(t, ModeSharedKey, shared, where, plain)))); got != int64(n) {
			t.Errorf("shared, %d bytes: %d", n, got)
		}
		if got := PlainSize(ModePublicKey, int64(len(seal(t, ModePublicKey, writeOnly, where, plain)))); got != int64(n) {
			t.Errorf("public, %d bytes: %d", n, got)
		}
	}
	if PlainSize(ModeSharedKey, 5) != -1 {
		t.Error("a size that no object has")
	}
}

// samePrefix gives every 4-byte read the same bytes, as a lucky draw of the nonce prefix would, and real random bytes for everything else.
type samePrefix struct{}

func (samePrefix) Read(p []byte) (int, error) {
	if len(p) == 4 {
		copy(p, []byte{1, 2, 3, 4})
		return 4, nil
	}
	return io.ReadFull(crand.Reader, p)
}

func TestTwoObjectsWithTheSamePrefixDoNotShareAKey(t *testing.T) {
	shared, _, _ := keys(t)
	old := random
	random = samePrefix{}
	defer func() { random = old }()
	plain := []byte("the same plaintext in two objects")
	a := seal(t, ModeSharedKey, shared, where, plain)
	b := seal(t, ModeSharedKey, shared, where, plain)
	head := 4 + 1 + 4 + 4 + saltSize
	if !bytes.Equal(a[9:13], b[9:13]) {
		t.Fatal("the test did not force an equal prefix")
	}
	if bytes.Equal(a[head:], b[head:]) {
		t.Fatal("two objects with one nonce prefix are sealed with one key and one nonce")
	}
	if got, err := open(ModeSharedKey, shared, where, a); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("the object does not open: %v", err)
	}
	// the salt is part of what authenticates the header: another salt does not open
	c := bytes.Clone(a)
	c[13] ^= 1
	if _, err := open(ModeSharedKey, shared, where, c); err == nil {
		t.Fatal("an object with another salt opened")
	}
}
