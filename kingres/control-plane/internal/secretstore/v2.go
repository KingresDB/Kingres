// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
)

// The v2 file (design 6.1). One file per slot, secrets/<id>.active.sealed and secrets/<id>.staged.sealed, the same names as the v1 file of phase 16; the first four
// bytes tell them apart (a v1 file is JSON and starts with '{').
//
//	offset  size  content
//	0       4     magic "KSC2"
//	4       1     format version, 2
//	5       4     key id, big endian (the id of the key of the keyring that sealed the file)
//	9       8     generation, big endian
//	17      1     length K of the kind name
//	18      K     the kind name
//	18+K    4     length B of the binding, big endian
//	22+K    B     the canonical binding (it is not secret: the system database keeps its digest)
//	22+K+B  12    nonce
//	...     n     AES-256-GCM ciphertext and tag of the document {"f":{name: base64 value},"t":version token}
//
// The key of the file is HKDF-SHA256(root key, no salt, "kingres-secret-v2" 0x00 kind 0x00 id), 32 bytes. The authenticated data is the length-prefixed list
// ("kingres-secret-v2", id, kind, slot, generation as decimal text, key id as decimal text, canonical binding), each member as a 4-byte big-endian length and the
// bytes. The id and the slot are those of the file name, so a staged file copied to the active name, or a file copied to another id, does not open; promotion is a
// re-seal, not a rename.

const (
	v2Magic   = "KSC2"
	v2Version = 2
	v2Info    = "kingres-secret-v2"
)

func v2aad(id string, kind Kind, slotName string, gen int64, keyID uint32, binding string) []byte {
	var b bytes.Buffer
	put := func(s string) {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(s)))
		b.Write(n[:])
		b.WriteString(s)
	}
	put(v2Info)
	put(id)
	put(string(kind))
	put(slotName)
	put(strconv.FormatInt(gen, 10))
	put(strconv.FormatUint(uint64(keyID), 10))
	put(binding)
	return b.Bytes()
}

func v2aead(root []byte, kind Kind, id string) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, root, nil, v2Info+"\x00"+string(kind)+"\x00"+id, 32)
	if err != nil {
		return nil, err
	}
	blk, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

type v2doc struct {
	F map[string][]byte `json:"f"`
	T string            `json:"t,omitempty"`
}

func sealV2(r keyring, id string, kind Kind, slotName string, gen int64, binding, token string, f Fields) ([]byte, error) {
	root := r.current()
	if len(root) != 32 {
		return nil, ErrKeyUnavailable
	}
	a, err := v2aead(root, kind, id)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, a.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	d := v2doc{F: map[string][]byte{}, T: token}
	for n, v := range f {
		d.F[n] = v.Bytes()
	}
	pt, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	if len(kind) > 255 {
		return nil, ErrBadTuple
	}
	var out bytes.Buffer
	out.WriteString(v2Magic)
	out.WriteByte(v2Version)
	var n8 [8]byte
	binary.BigEndian.PutUint32(n8[:4], r.Current)
	out.Write(n8[:4])
	binary.BigEndian.PutUint64(n8[:], uint64(gen))
	out.Write(n8[:])
	out.WriteByte(byte(len(kind)))
	out.WriteString(string(kind))
	binary.BigEndian.PutUint32(n8[:4], uint32(len(binding)))
	out.Write(n8[:4])
	out.WriteString(binding)
	out.Write(nonce)
	out.Write(a.Seal(nil, nonce, pt, v2aad(id, kind, slotName, gen, r.Current, binding)))
	for i := range pt {
		pt[i] = 0
	}
	return out.Bytes(), nil
}

// openV2 opens a file of this format. The id and the slot are those of the file name.
func openV2(r keyring, b []byte, id, slotName string) (slot, error) {
	bad := slot{}
	if len(b) < 22 || b[4] != v2Version {
		return bad, ErrUnreadable
	}
	keyID := binary.BigEndian.Uint32(b[5:9])
	gen := int64(binary.BigEndian.Uint64(b[9:17]))
	kl := int(b[17])
	if len(b) < 18+kl+4 {
		return bad, ErrUnreadable
	}
	kind := Kind(b[18 : 18+kl])
	bl := int(binary.BigEndian.Uint32(b[18+kl : 22+kl]))
	rest := b[22+kl:]
	if bl < 0 || bl > len(rest)-12 {
		return bad, ErrUnreadable
	}
	binding := string(rest[:bl])
	nonce, ct := rest[bl:bl+12], rest[bl+12:]
	if !ValidKind(kind) || gen < 1 {
		return bad, ErrUnreadable
	}
	root, ok := r.get(keyID)
	if !ok {
		return bad, ErrUnreadable
	}
	a, err := v2aead(root, kind, id)
	if err != nil {
		return bad, ErrUnreadable
	}
	pt, err := a.Open(nil, nonce, ct, v2aad(id, kind, slotName, gen, keyID, binding))
	if err != nil {
		return bad, ErrUnreadable
	}
	var d v2doc
	err = json.Unmarshal(pt, &d)
	for i := range pt {
		pt[i] = 0
	}
	if err != nil {
		return bad, ErrUnreadable
	}
	f := Fields{}
	for n, v := range d.F {
		f[n] = NewSecret(v)
	}
	sl := slot{V: 2, Gen: gen, Tuple: binding, Kind: kind, Fields: f, Token: d.T, KeyID: keyID}
	if kind == KindLDAPBind {
		sl.Pw = NewPassword(f[FieldPassword].Reveal())
	}
	return sl, nil
}

// sealSlot seals an opened slot again under the current key of the ring, in its own format; forceV2 turns a v1 file into a v2 file (a rekey does).
func (s *Store) sealSlot(r keyring, id, slotName string, sl slot, forceV2 bool) ([]byte, error) {
	if sl.V == 2 || forceV2 {
		f := sl.Fields
		if f == nil {
			f = Fields{FieldPassword: SecretString(sl.Pw.Reveal())}
		}
		kind := sl.Kind
		if kind == "" {
			kind = KindLDAPBind
		}
		return sealV2(r, id, kind, slotName, sl.Gen, sl.Tuple, sl.Token, f)
	}
	return s.seal(r.current(), id, slotName, sl.Gen, sl.Tuple, sl.Pw)
}

// ------------------------------------------------------------------ the API of the shared store

// Slot names as the callers of the shared store write them.
const (
	SlotActive = kindActive
	SlotStaged = kindStaged
)

// ErrGenerationJump is a generation too far above the ones that exist (design 7.2 (c)).
var ErrGenerationJump = errors.New("secretstore: the generation is too far above the ones that exist")

// maxJump bounds how far above the generations that a server holds a pushed generation may be.
const maxJump = 1 << 20

// PutRequest is a write of one slot: the stage of a new generation (SlotStaged) or the install of the active slot of a server that is behind (SlotActive).
type PutRequest struct {
	ID      string
	Kind    Kind
	Slot    string
	Gen     int64
	Binding Binding
	Fields  Fields
	// Token is the random version token of the write; it is sealed with the document and reported by the server (never derived from a value).
	Token string
}

// Put writes a slot under the rules of phase 16 (an older or a rival generation is refused, a reference never changes its binding or its kind, the same write
// again is a no-op). The kind must be right for the fields and the binding. It does not look at the gates: the caller that writes for an owner does.
func (s *Store) Put(req PutRequest) error {
	if !ValidID(req.ID) {
		return ErrBadID
	}
	if req.Slot != kindActive && req.Slot != kindStaged {
		return ErrBadTuple
	}
	if req.Binding == nil || req.Binding.SecretKind() != req.Kind {
		return ErrWrongKind
	}
	if req.Kind == KindLDAPBind {
		return ErrKindUnavailable // the LDAP path still writes the file of 0.3.x (Stage, Promote); a rekey turns it into a v2 file, which the hook reads (design 18)
	}
	if err := ValidateFields(req.Kind, req.Binding, req.Fields); err != nil {
		return err
	}
	bind, err := req.Binding.Canonical()
	if err != nil {
		return err
	}
	if req.Gen < 1 {
		return ErrBadTuple
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	act, aerr := s.open(req.ID, kindActive)
	stg, serr := s.open(req.ID, kindStaged)
	for _, e := range []error{aerr, serr} {
		if e != nil && !errors.Is(e, ErrNotFound) {
			return e
		}
	}
	tomb := s.tombstoneGen(req.ID)
	top := max(act.Gen, stg.Gen, tomb)
	if req.Gen > top+maxJump {
		return ErrGenerationJump
	}
	same := func(cur slot, cerr error) bool {
		return cerr == nil && cur.Gen == req.Gen && cur.Tuple == bind && cur.Kind == req.Kind && cur.Fields.Equal(req.Fields)
	}
	if req.Slot == kindStaged {
		if same(stg, serr) {
			return nil // the same write again (a repeated step) is not a rival
		}
		if req.Gen <= act.Gen || req.Gen <= stg.Gen {
			return ErrOlderGeneration
		}
	} else {
		if same(act, aerr) {
			return nil
		}
		if req.Gen <= act.Gen {
			return ErrOlderGeneration
		}
	}
	if req.Gen <= tomb {
		return ErrTombstoned
	}
	if aerr == nil && (act.Tuple != bind || act.Kind != req.Kind) {
		return ErrTupleChange
	}
	if req.Slot == kindActive && serr == nil && stg.Gen > req.Gen && (stg.Tuple != bind || stg.Kind != req.Kind) {
		return ErrTupleChange
	}
	ring, err := s.keyring(true)
	if err != nil {
		return err
	}
	b, err := sealV2(ring, req.ID, req.Kind, req.Slot, req.Gen, bind, req.Token, req.Fields)
	if err != nil {
		return err
	}
	if err := s.writeAtomic(s.path(req.ID, req.Slot+".sealed"), b); err != nil {
		return err
	}
	if req.Slot == kindActive && serr == nil && stg.Gen <= req.Gen {
		if err := removeFile(s.path(req.ID, kindStaged+".sealed")); err != nil && !os.IsNotExist(err) {
			return err
		}
		return syncDir(s.dir)
	}
	return nil
}

// Doc is an opened slot: the one place where a document leaves the store, for the user that opens it.
type Doc struct {
	ID      string
	Kind    Kind
	Slot    string
	Gen     int64
	Binding string
	Fields  Fields
	Token   string
	// Legacy is true for a file of the format of 0.3.x.
	Legacy bool
}

func (s *Store) docOf(id, slotName string, sl slot) Doc {
	return Doc{ID: id, Kind: sl.Kind, Slot: slotName, Gen: sl.Gen, Binding: sl.Tuple, Fields: sl.Fields, Token: sl.Token, Legacy: sl.V == 1}
}

// OpenSlot opens a slot (no binding check: for the code that moves slots between servers and for tests; a user of a secret calls OpenActive).
func (s *Store) OpenSlot(id, slotName string) (Doc, error) {
	if !ValidID(id) {
		return Doc{}, ErrBadID
	}
	if slotName != kindActive && slotName != kindStaged {
		return Doc{}, ErrBadTuple
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sl, err := s.open(id, slotName)
	if err != nil {
		return Doc{}, err
	}
	return s.docOf(id, slotName, sl), nil
}

// OpenActive is the read of a user of a secret, and it is the binding check of design 6.3: the file is opened in this process, its authenticated binding is compared
// with the binding of what the caller is about to do, and a mismatch is ErrBindingMismatch. A secret of another kind is ErrWrongKind. Nothing is returned on a
// mismatch.
func (s *Store) OpenActive(id string, kind Kind, want Binding) (Doc, error) {
	if !ValidID(id) {
		return Doc{}, ErrBadID
	}
	if want == nil || want.SecretKind() != kind {
		return Doc{}, ErrWrongKind
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sl, err := s.open(id, kindActive)
	if err != nil {
		return Doc{}, err
	}
	if sl.Kind != kind {
		sl.Fields.Wipe()
		return Doc{}, ErrWrongKind
	}
	if err := SameBinding(want, sl.Tuple); err != nil {
		sl.Fields.Wipe()
		return Doc{}, err
	}
	return s.docOf(id, kindActive, sl), nil
}

// Discard removes the staged slot of the generation (a staged generation that was not activated, design 9.2). Nothing staged of that generation is
// ErrNothingStaged; the active slot is never touched.
func (s *Store) Discard(id string, gen int64) error {
	if !ValidID(id) {
		return ErrBadID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.statusLocked(id)
	if err != nil {
		return err
	}
	if st.StagedGen == 0 || (gen != 0 && st.StagedGen != gen) {
		return ErrNothingStaged
	}
	if err := removeFile(s.path(id, kindStaged+".sealed")); err != nil && !os.IsNotExist(err) {
		return err
	}
	return syncDir(s.dir)
}

// SlotReport is what a server tells about one slot: generation, digest of the binding, version token, readable. No value.
type SlotReport struct {
	Gen           int64  `json:"gen"`
	BindingDigest string `json:"bindingDigest,omitempty"`
	Token         string `json:"token,omitempty"`
	// Readable is false when the file exists and cannot be opened (a lost key, a damaged or a tampered file).
	Readable bool `json:"readable"`
	// KeyUnavailable says that the file cannot be opened because this server cannot read its key (an external key that is missing, a lost key), not because the
	// file is damaged: the leader neither removes nor pushes it then, and only raises the alert.
	KeyUnavailable bool `json:"keyUnavailable,omitempty"`
}

// Report is the state of one secret on one server (design 7.4: the report that the leader compares with the record).
type Report struct {
	ID        string     `json:"id"`
	Kind      Kind       `json:"kind,omitempty"`
	Active    SlotReport `json:"active"`
	Staged    SlotReport `json:"staged"`
	Tombstone int64      `json:"tombstone,omitempty"`
}

// Report reads the state of a secret without returning a value.
func (s *Store) Report(id string) (Report, error) {
	if !ValidID(id) {
		return Report{}, ErrBadID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rep := Report{ID: id, Tombstone: s.tombstoneGen(id), Active: SlotReport{Readable: true}, Staged: SlotReport{Readable: true}}
	for _, k := range []string{kindActive, kindStaged} {
		sl, err := s.open(id, k)
		sr := SlotReport{Readable: true}
		switch {
		case err == nil:
			sr = SlotReport{Gen: sl.Gen, BindingDigest: BindingDigest(sl.Tuple), Token: sl.Token, Readable: true}
			if rep.Kind == "" {
				rep.Kind = sl.Kind
			}
			sl.Fields.Wipe()
		case errors.Is(err, ErrNotFound):
		default:
			sr = SlotReport{Gen: -1, Readable: false, KeyUnavailable: errors.Is(err, ErrKeyUnavailable) || errors.Is(err, ErrKeyLost)}
		}
		if k == kindActive {
			rep.Active = sr
		} else {
			rep.Staged = sr
		}
	}
	return rep, nil
}
