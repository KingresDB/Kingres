// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package crypt is the encryption of a repository (design 17). Every object of an encrypted repository except its identity file is sealed with AES-256-GCM in authenticated
// chunks, and what authenticates each chunk names the repository, the path of the object, the header of the object, the number of the chunk and whether it is the last: an
// object that was copied from elsewhere in the repository, a chunk that was cut out, moved or repeated, and a stream that was truncated at a chunk boundary all fail to open.
//
// Two ways of holding the key are offered (B-e): shared-key, where one 32-byte key is held by every server (sealed per server, 8.5), and public-key, where each object has a data key of
// its own that is wrapped to the administrator's X25519 public key, so that the servers can write and never read, and a restore asks for the private key.
//
// The format of an object, all numbers big-endian:
//
//	"KBE1" | mode (1 shared, 2 public) | chunk size (4) | nonce prefix (4)  [| shared mode: salt (16)]  [| public mode: ephemeral key (32) | nonce (12) | wrapped data key (48)]  | chunks
//
// In shared mode the chunks are sealed with a key of the object: HKDF-SHA256 of the repository key, the random salt of the header, and the repository and the path of the object. So
// two objects never meet under one key and one nonce, however many there are (the nonce prefix is only 4 random bytes).
//
// A chunk is the AES-GCM seal of up to chunk size bytes of the plaintext, with the nonce prefix and the number of the chunk (8 bytes) as nonce. Every object has a last chunk
// (the only chunk of an empty object is empty), which is the one that nothing follows, and only the last may be shorter than the others.
package crypt

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// The modes of encryption (the values of engine.EncryptionSharedKey and engine.EncryptionPublicKey).
const (
	ModeNone      = "none"
	ModeSharedKey = "shared-key"
	ModePublicKey = "public-key"
)

// ChunkSize is the plaintext size of a chunk of an object this package writes.
const ChunkSize = 64 << 10

const (
	saltSize    = 16
	magic       = "KBE1"
	modeShared  = 1
	modePublic  = 2
	tagSize     = 16
	maxChunkSz  = 16 << 20
	wrappedSize = 32 + tagSize
)

// Errors of opening an object.
var (
	// ErrKeyNeeded means the repository is encrypted for a key that this server does not hold (public-key mode on a server that has only the public half).
	ErrKeyNeeded = errors.New("the key of this repository is not held here: the private key is needed")
	// ErrNotSealed means the bytes do not start as an object of an encrypted repository.
	ErrNotSealed = errors.New("the object is not in the format of an encrypted repository")
	// ErrOpen means an object failed to open: a wrong key, an object that is not the one that its name says, bytes that were changed, or a stream that was cut.
	ErrOpen = errors.New("the object does not open: wrong key, changed bytes, another place of the repository, or a cut stream")
)

// Keys holds the key material of a repository. Shared is the 32-byte key of the shared-key mode; Public and Private are the halves of the key pair of the public-key mode (a server
// that only writes has Public alone).
type Keys struct {
	Shared  []byte
	Public  *ecdh.PublicKey
	Private *ecdh.PrivateKey
}

// NewKeyPair makes a pair of X25519 keys for the public-key mode.
func NewKeyPair() (*ecdh.PrivateKey, error) { return ecdh.X25519().GenerateKey(rand.Reader) }

// NewSharedKey makes a 32-byte key for the shared-key mode.
func NewSharedKey() ([]byte, error) {
	k := make([]byte, 32)
	_, err := io.ReadFull(random, k)
	return k, err
}

// Context says where an object is: it is part of what authenticates every chunk.
type Context struct {
	RepositoryID string
	Path         string
}

func (c Context) bytes() []byte {
	var b bytes.Buffer
	for _, s := range []string{c.RepositoryID, c.Path} {
		_ = binary.Write(&b, binary.BigEndian, uint32(len(s))) //nolint:gosec // short strings
		b.WriteString(s)
	}
	return b.Bytes()
}

func (c Context) chunkAAD(header []byte, n uint64, final bool) []byte {
	h := sha256.Sum256(header)
	aad := append(h[:], c.bytes()...)
	var tail [9]byte
	binary.BigEndian.PutUint64(tail[:8], n)
	if final {
		tail[8] = 1
	}
	return append(aad, tail[:]...)
}

func gcm(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, errors.New("the key is not 32 bytes")
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func nonceOf(prefix []byte, n uint64) []byte {
	nn := make([]byte, 12)
	copy(nn, prefix)
	binary.BigEndian.PutUint64(nn[4:], n)
	return nn
}

// random is the source of every random value of this package (a test replaces it).
var random io.Reader = rand.Reader

// objectKey is the key of one object of the shared-key mode.
func objectKey(shared, salt []byte, c Context) ([]byte, error) {
	return hkdf.Key(sha256.New, shared, salt, "kingres-backup-object-key-v1"+string(c.bytes()), 32)
}

func wrapKey(shared, ephPub, adminPub []byte) ([]byte, error) {
	return hkdf.Key(sha256.New, shared, append(append([]byte{}, ephPub...), adminPub...), "kingres-backup-key-wrap-v1", 32)
}

// header returns the header of a new object and the key its chunks are sealed with.
func newHeader(mode string, k Keys, c Context) (hdr, dataKey, prefix []byte, err error) {
	prefix = make([]byte, 4)
	if _, err := io.ReadFull(random, prefix); err != nil {
		return nil, nil, nil, err
	}
	var b bytes.Buffer
	b.WriteString(magic)
	switch mode {
	case ModeSharedKey:
		if len(k.Shared) != 32 {
			return nil, nil, nil, errors.New("the shared key is not set")
		}
		b.WriteByte(modeShared)
		_ = binary.Write(&b, binary.BigEndian, uint32(ChunkSize))
		b.Write(prefix)
		salt := make([]byte, saltSize)
		if _, err := io.ReadFull(random, salt); err != nil {
			return nil, nil, nil, err
		}
		b.Write(salt)
		dataKey, err = objectKey(k.Shared, salt, c)
		if err != nil {
			return nil, nil, nil, err
		}
		return b.Bytes(), dataKey, prefix, nil
	case ModePublicKey:
		if k.Public == nil {
			return nil, nil, nil, errors.New("the public key is not set")
		}
		b.WriteByte(modePublic)
		_ = binary.Write(&b, binary.BigEndian, uint32(ChunkSize))
		b.Write(prefix)
		eph, err := ecdh.X25519().GenerateKey(random)
		if err != nil {
			return nil, nil, nil, err
		}
		shared, err := eph.ECDH(k.Public)
		if err != nil {
			return nil, nil, nil, err
		}
		wk, err := wrapKey(shared, eph.PublicKey().Bytes(), k.Public.Bytes())
		if err != nil {
			return nil, nil, nil, err
		}
		dataKey = make([]byte, 32)
		if _, err := io.ReadFull(random, dataKey); err != nil {
			return nil, nil, nil, err
		}
		wa, err := gcm(wk)
		if err != nil {
			return nil, nil, nil, err
		}
		nonce := make([]byte, 12)
		if _, err := io.ReadFull(random, nonce); err != nil {
			return nil, nil, nil, err
		}
		b.Write(eph.PublicKey().Bytes())
		b.Write(nonce)
		// the head so far is the authenticated data of the wrap, with where the object is
		wrapped := wa.Seal(nil, nonce, dataKey, append(append([]byte{}, b.Bytes()...), c.bytes()...))
		b.Write(wrapped)
		return b.Bytes(), dataKey, prefix, nil
	}
	return nil, nil, nil, fmt.Errorf("the mode %q does not encrypt", mode)
}

type sealer struct {
	src     io.Reader
	aead    cipher.AEAD
	c       Context
	header  []byte
	prefix  []byte
	out     bytes.Buffer
	n       uint64
	cur     []byte
	started bool
	done    bool
	err     error
}

// Encrypt returns a reader of the sealed object whose plaintext is src. The mode is shared-key or public-key.
func Encrypt(src io.Reader, mode string, k Keys, c Context) (io.Reader, error) {
	hdr, dk, prefix, err := newHeader(mode, k, c)
	if err != nil {
		return nil, err
	}
	a, err := gcm(dk)
	if err != nil {
		return nil, err
	}
	s := &sealer{src: src, aead: a, c: c, header: hdr, prefix: prefix}
	s.out.Write(hdr)
	return s, nil
}

func (s *sealer) Read(p []byte) (int, error) {
	for s.out.Len() == 0 {
		if s.done {
			return 0, io.EOF
		}
		if s.err != nil {
			return 0, s.err
		}
		s.fill()
	}
	return s.out.Read(p)
}

func (s *sealer) block() ([]byte, error) {
	b := make([]byte, ChunkSize)
	n, err := io.ReadFull(s.src, b)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return b[:n], nil
}

// fill seals the next chunk. It looks one block ahead, so that the last chunk is known to be the last when it is sealed: it is the one that nothing follows.
func (s *sealer) fill() {
	var err error
	if !s.started {
		if s.cur, err = s.block(); err != nil {
			s.err = err
			return
		}
		s.started = true
	}
	ahead, err := s.block()
	if err != nil {
		s.err = err
		return
	}
	final := len(ahead) == 0
	s.seal(s.cur, final)
	s.cur = ahead
}

func (s *sealer) seal(plain []byte, final bool) {
	ct := s.aead.Seal(nil, nonceOf(s.prefix, s.n), plain, s.c.chunkAAD(s.header, s.n, final))
	s.out.Write(ct)
	s.n++
	if final {
		s.done = true
	}
}

type opener struct {
	src     io.Reader
	aead    cipher.AEAD
	c       Context
	header  []byte
	prefix  []byte
	chunk   int
	n       uint64
	cur     []byte
	pending []byte // the sealed chunk that was read ahead
	have    bool
	eof     bool
	plain   bytes.Reader
	err     error
}

// Decrypt returns a reader of the plaintext of a sealed object. A failure of any chunk is an error of the read at that point (ErrOpen); a stream that ends before its last chunk
// is one too. The header is read at once, so a wrong key or an object that is not sealed fails before any plaintext is given.
func Decrypt(src io.Reader, mode string, k Keys, c Context) (io.Reader, error) {
	var fixed [4 + 1 + 4 + 4]byte
	if _, err := io.ReadFull(src, fixed[:]); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotSealed, err)
	}
	if string(fixed[:4]) != magic {
		return nil, ErrNotSealed
	}
	chunk := int(binary.BigEndian.Uint32(fixed[5:9]))
	if chunk <= 0 || chunk > maxChunkSz {
		return nil, fmt.Errorf("%w: the chunk size", ErrNotSealed)
	}
	hdr := append([]byte{}, fixed[:]...)
	var dataKey []byte
	switch fixed[4] {
	case modeShared:
		if mode != ModeSharedKey {
			return nil, fmt.Errorf("%w: the object is sealed with a shared key, the repository says %s", ErrNotSealed, mode)
		}
		if len(k.Shared) != 32 {
			return nil, ErrKeyNeeded
		}
		var salt [saltSize]byte
		if _, err := io.ReadFull(src, salt[:]); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrNotSealed, err)
		}
		hdr = append(hdr, salt[:]...)
		var kerr error
		if dataKey, kerr = objectKey(k.Shared, salt[:], c); kerr != nil {
			return nil, kerr
		}
	case modePublic:
		if mode != ModePublicKey {
			return nil, fmt.Errorf("%w: the object is sealed to a public key, the repository says %s", ErrNotSealed, mode)
		}
		if k.Private == nil {
			return nil, ErrKeyNeeded
		}
		var rest [32 + 12 + wrappedSize]byte
		if _, err := io.ReadFull(src, rest[:]); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrNotSealed, err)
		}
		hdr = append(hdr, rest[:]...)
		ephPub, err := ecdh.X25519().NewPublicKey(rest[:32])
		if err != nil {
			return nil, ErrOpen
		}
		shared, err := k.Private.ECDH(ephPub)
		if err != nil {
			return nil, ErrOpen
		}
		wk, err := wrapKey(shared, rest[:32], k.Private.PublicKey().Bytes())
		if err != nil {
			return nil, err
		}
		wa, err := gcm(wk)
		if err != nil {
			return nil, err
		}
		head := hdr[:len(fixed)+32+12]
		dataKey, err = wa.Open(nil, rest[32:44], rest[44:], append(append([]byte{}, head...), c.bytes()...))
		if err != nil {
			return nil, ErrOpen
		}
	default:
		return nil, ErrNotSealed
	}
	a, err := gcm(dataKey)
	if err != nil {
		return nil, err
	}
	return &opener{src: src, aead: a, c: c, header: hdr, prefix: fixed[9:13], chunk: chunk}, nil
}

func (o *opener) readSealed() ([]byte, bool, error) {
	buf := make([]byte, o.chunk+tagSize)
	n, err := io.ReadFull(o.src, buf)
	switch {
	case err == nil:
		return buf, false, nil
	case errors.Is(err, io.EOF):
		return nil, true, nil
	case errors.Is(err, io.ErrUnexpectedEOF):
		return buf[:n], false, nil
	}
	return nil, false, err
}

func (o *opener) Read(p []byte) (int, error) {
	for o.plain.Len() == 0 {
		if o.err != nil {
			return 0, o.err
		}
		if o.eof {
			return 0, io.EOF
		}
		o.advance()
	}
	return o.plain.Read(p)
}

func (o *opener) advance() {
	if !o.have {
		sealed, end, err := o.readSealed()
		if err != nil {
			o.err = err
			return
		}
		if end {
			o.err = fmt.Errorf("%w: the object has no chunk", ErrOpen)
			return
		}
		o.pending, o.have = sealed, true
	}
	cur := o.pending
	next, end, err := o.readSealed()
	if err != nil {
		o.err = err
		return
	}
	final := end
	pt, oerr := o.aead.Open(nil, nonceOf(o.prefix, o.n), cur, o.c.chunkAAD(o.header, o.n, final))
	if oerr != nil {
		o.err = ErrOpen
		return
	}
	if !final && len(cur) != o.chunk+tagSize {
		o.err = ErrOpen
		return
	}
	o.n++
	o.plain = *bytes.NewReader(pt)
	if final {
		o.eof = true
	} else {
		o.pending = next
	}
}

// Store is a repo.Store that seals what it writes and opens what it reads. The identity file is the one object that is never sealed (it has to be readable first and holds
// nothing secret). Listing and deleting see the names, which are not secret either.
type Store struct {
	Inner repo.Store
	Mode  string
	Keys  Keys
	// RepositoryID is part of what authenticates an object: the same bytes copied into another repository do not open.
	RepositoryID string
}

var _ repo.Store = (*Store)(nil)

func (s *Store) plain(key string) bool { return key == repo.IdentityKey }

// Kind implements repo.Store.
func (s *Store) Kind() string { return s.Inner.Kind() }

// Put implements repo.Store: the plaintext is sealed while it is streamed to the inner store. ExpectSHA256 is the digest of the plaintext and is checked after the write; a
// mismatch deletes the object.
func (s *Store) Put(ctx context.Context, key string, r io.Reader, o repo.PutOptions) (repo.ObjectInfo, error) {
	if s.plain(key) {
		return s.Inner.Put(ctx, key, r, o)
	}
	h := sha256.New()
	enc, err := Encrypt(io.TeeReader(r, h), s.Mode, s.Keys, Context{RepositoryID: s.RepositoryID, Path: key})
	if err != nil {
		return repo.ObjectInfo{}, err
	}
	expect := o.ExpectSHA256
	o.ExpectSHA256 = ""
	info, err := s.Inner.Put(ctx, key, enc, o)
	if err != nil {
		return info, err
	}
	if expect != "" {
		if got := fmt.Sprintf("%x", h.Sum(nil)); got != lower(expect) {
			_ = s.Inner.Delete(ctx, key)
			return repo.ObjectInfo{}, fmt.Errorf("%w: %s", repo.ErrChecksum, key)
		}
	}
	return info, nil
}

func lower(s string) string { return string(bytes.ToLower([]byte(s))) }

// PlainSize is the size of the plaintext of a sealed object that is sealed bytes long, in the given mode; -1 when that is not the size of an object of this package.
func PlainSize(mode string, sealed int64) int64 {
	head := int64(4 + 1 + 4 + 4)
	if mode == ModePublicKey {
		head += 32 + 12 + wrappedSize
	} else {
		head += saltSize
	}
	body := sealed - head
	if body < tagSize {
		return -1
	}
	per := int64(ChunkSize + tagSize)
	n := body / per * ChunkSize
	if rem := body % per; rem > 0 {
		if rem < tagSize {
			return -1
		}
		n += rem - tagSize
	}
	return n
}

type reader struct {
	io.Reader
	closer io.Closer
}

func (r reader) Close() error { return r.closer.Close() }

// Get implements repo.Store.
func (s *Store) Get(ctx context.Context, key string) (io.ReadCloser, repo.ObjectInfo, error) {
	rc, info, err := s.Inner.Get(ctx, key)
	if err != nil || s.plain(key) {
		return rc, info, err
	}
	dec, err := Decrypt(rc, s.Mode, s.Keys, Context{RepositoryID: s.RepositoryID, Path: key})
	if err != nil {
		rc.Close()
		return nil, info, fmt.Errorf("%s: %w", key, err)
	}
	// the size that a reader of the object sees is that of the plaintext
	info.Size = PlainSize(s.Mode, info.Size)
	return reader{dec, rc}, info, nil
}

// Stat implements repo.Store: the size is that of the plaintext (what a Get gives), and List gives the bytes that are stored.
func (s *Store) Stat(ctx context.Context, key string) (repo.ObjectInfo, error) {
	info, err := s.Inner.Stat(ctx, key)
	if err == nil && !s.plain(key) {
		info.Size = PlainSize(s.Mode, info.Size)
	}
	return info, err
}

// List implements repo.Store.
func (s *Store) List(ctx context.Context, prefix string) ([]repo.ObjectInfo, error) {
	return s.Inner.List(ctx, prefix)
}

// Children implements repo.Store.
func (s *Store) Children(ctx context.Context, prefix string) ([]string, error) {
	return s.Inner.Children(ctx, prefix)
}

// Delete implements repo.Store.
func (s *Store) Delete(ctx context.Context, key string) error { return s.Inner.Delete(ctx, key) }
