// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The root key of a server (design section 5). One key per server, never sent anywhere and never stored in the system database. The default provider is the file
// <dir>/store.key, made by the server itself the first time it seals a secret; the second provider (Q1 B, the setting secrets.keyFile) names a file that was
// provided from outside the data directory (a systemd credential, a Kubernetes Secret, a volume of its own, a Vault agent) and is never made by the server.
//
// The key file has two forms. A file of exactly 32 bytes is one key with the id 1 (the form of 0.3.x, and the form the server makes). A file that starts with
// "KSK2\n" holds a JSON keyring of up to two keys with ids, written by a rekey (design 5.3): the current key, and the previous one until every sealed file carries
// the current id.

const ringMagic = "KSK2\n"

// ErrKeyUnavailable is a key provider that cannot be read (an external key file that is missing, too wide or damaged): every secret is unreadable on this server and
// nothing is regenerated (design 5.1).
var ErrKeyUnavailable = fmt.Errorf("%w: the key of the provider cannot be read", ErrUnreadable)

// ErrRekeyLDAP is a rekey (or an external key file) refused because a stored LDAP bind password exists or may be used: the hook of 0.3.1 cannot read the new formats.
var ErrRekeyLDAP = errors.New("secretstore: the store holds, or may hold, an LDAP bind password, which the hook of 0.3.1 reads only with a raw key file and the old file format; no rekey and no external key file until the hook reads the new formats")

// ErrLDAPKeyFormat is a write of an LDAP bind password refused because the key of this server is not the raw 32-byte file that the hook of 0.3.1 reads (a key ring left
// by a rekey, or an external key file).
var ErrLDAPKeyFormat = errors.New("secretstore: an LDAP bind password is not stored here: the key of this server is a key ring or an external key file, and the hook of 0.3.1 reads only a raw 32-byte store.key. To recover, store no LDAP secret until the hook reads the new key formats, or start this store again: move the sealed files and store.key away, set no secrets-key-file, and enter the secrets again")

// ldapKeyOK reports whether the key of this store is one that the hook reads: the default provider, and a file of exactly 32 bytes (or none yet).
func (s *Store) ldapKeyOK() error {
	if s.keyPath != "" {
		return ErrLDAPKeyFormat
	}
	b, err := os.ReadFile(filepath.Join(s.dir, keyFile))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if bytes.HasPrefix(b, []byte(ringMagic)) {
		return ErrLDAPKeyFormat
	}
	return nil
}

// ErrRekeyIncomplete is a rekey that could not re-seal every file; the old key is kept.
var ErrRekeyIncomplete = errors.New("secretstore: not every file could be sealed under the new key; the old key is kept")

type keyEntry struct {
	ID  uint32 `json:"id"`
	Key []byte `json:"key"`
}

// keyring is the keys of a server: the current key first.
type keyring struct {
	Current uint32     `json:"current"`
	Keys    []keyEntry `json:"keys"`
}

func (k keyring) get(id uint32) ([]byte, bool) {
	for _, e := range k.Keys {
		if e.ID == id {
			return e.Key, true
		}
	}
	return nil, false
}

func (k keyring) current() []byte {
	b, _ := k.get(k.Current)
	return b
}

// ordered returns the keys with the current one first (the order that a file without a key id is tried in).
func (k keyring) ordered() []keyEntry {
	out := append([]keyEntry(nil), k.Keys...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID == k.Current && out[j].ID != k.Current })
	return out
}

func (k keyring) encode() []byte {
	b, _ := json.Marshal(k)
	return append([]byte(ringMagic), b...)
}

func parseRing(b []byte) (keyring, error) {
	if len(b) == 32 {
		return keyring{Current: 1, Keys: []keyEntry{{ID: 1, Key: append([]byte(nil), b...)}}}, nil
	}
	if !bytes.HasPrefix(b, []byte(ringMagic)) {
		return keyring{}, fmt.Errorf("%w: the key has the wrong size", ErrUnreadable)
	}
	var k keyring
	if err := json.Unmarshal(b[len(ringMagic):], &k); err != nil || len(k.Keys) == 0 || len(k.Keys) > 2 {
		return keyring{}, fmt.Errorf("%w: the keyring is damaged", ErrUnreadable)
	}
	seen := map[uint32]bool{}
	for _, e := range k.Keys {
		if len(e.Key) != 32 || e.ID == 0 || seen[e.ID] {
			return keyring{}, fmt.Errorf("%w: the keyring is damaged", ErrUnreadable)
		}
		seen[e.ID] = true
	}
	if !seen[k.Current] {
		return keyring{}, fmt.Errorf("%w: the keyring is damaged", ErrUnreadable)
	}
	return k, nil
}

// plausibleKey refuses a key that cannot be random: all bytes alike (a zero-filled file, a placeholder) or fewer than 8 distinct byte values.
func plausibleKey(k []byte) bool {
	if len(k) != 32 {
		return false
	}
	seen := map[byte]bool{}
	for _, c := range k {
		seen[c] = true
	}
	return len(seen) >= 8
}

func randomBytes(n int) ([]byte, error) {
	b := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return nil, err
	}
	return b, nil
}

// Options are the settings of a store that are not the directory.
type Options struct {
	// KeyFile is the key file of the external provider (secrets.keyFile). Empty: the default file in the directory.
	KeyFile string
}

// OpenWith is Open with options.
func OpenWith(dir string, o Options) (*Store, error) {
	s, err := Open(dir)
	if err != nil {
		return nil, err
	}
	s.keyPath = o.KeyFile
	return s, nil
}

// KeyProvider says where the key comes from: "file" (the default) or "external".
func (s *Store) KeyProvider() string {
	if s.keyPath != "" {
		return "external"
	}
	return "file"
}

// KeyLocation is the path of the key file that is in use.
func (s *Store) KeyLocation() string {
	if s.keyPath != "" {
		return s.keyPath
	}
	return filepath.Join(s.dir, keyFile)
}

// readKeyFile reads a key file. A key that another first writer has made and not yet written is seen empty: it is read again for a short while before it is
// called the wrong size (a key that stays short is damaged for good). An external file is read once: nobody is writing it.
func readKeyFile(p string, wait bool) ([]byte, error) {
	var b []byte
	tries := 25
	if !wait {
		tries = 1
	}
	for i := 0; i < tries; i++ {
		var err error
		b, err = os.ReadFile(p) //nolint:gosec // the path of the key provider
		if err != nil {
			return nil, err
		}
		if len(b) == 32 || bytes.HasPrefix(b, []byte(ringMagic)) {
			return b, nil
		}
		if i+1 < tries {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if len(b) == 0 {
		return nil, errEmptyKey
	}
	return nil, fmt.Errorf("%w: the key has the wrong size", ErrUnreadable)
}

// keyring returns the keys of this server. With create the default provider makes the key when there is none and no sealed file exists; a missing key beside sealed
// files is ErrKeyLost (the key is never regenerated silently over files that it would make unreadable). The external provider is never made.
func (s *Store) keyring(create bool) (keyring, error) {
	if s.keyPath != "" {
		return s.externalRing()
	}
	p := filepath.Join(s.dir, keyFile)
	b, err := readKeyFile(p, true)
	if create && errors.Is(err, errEmptyKey) && !s.hasSealed() {
		// A first writer of 0.3.x that crashed between making the key (O_EXCL) and writing it left an empty file for good. With no sealed file beside it nothing was
		// ever sealed under it, so it holds no secret and is made again; beside a sealed file it stays an error.
		if rerr := removeFile(p); rerr != nil && !os.IsNotExist(rerr) {
			return keyring{}, rerr
		}
		err = os.ErrNotExist
	}
	if err == nil {
		return parseRing(b)
	}
	if !os.IsNotExist(err) {
		return keyring{}, err
	}
	if s.hasSealed() {
		return keyring{}, ErrKeyLost
	}
	if !create {
		return keyring{}, ErrNotFound
	}
	k, err := randomBytes(32)
	if err != nil {
		return keyring{}, err
	}
	// The key is written to a temp file of its own, fsynced and made visible with a no-replace link or rename, so that no reader and no crash ever sees a key
	// file that is empty or half written (design R-M13); two first writers at once: the loser reads the winner's key.
	if err := s.publishNew(p, k); err != nil {
		if errors.Is(err, os.ErrExist) {
			b, rerr := readKeyFile(p, true)
			if rerr != nil {
				return keyring{}, rerr
			}
			return parseRing(b)
		}
		return keyring{}, err
	}
	return keyring{Current: 1, Keys: []keyEntry{{ID: 1, Key: k}}}, nil
}

func (s *Store) externalRing() (keyring, error) {
	b, err := readExternalKeyFile(s.keyPath)
	if err != nil {
		return keyring{}, fmt.Errorf("%w: %v", ErrKeyUnavailable, err)
	}
	if len(b) != 32 && !bytes.HasPrefix(b, []byte(ringMagic)) {
		if len(b) == 33 && b[32] == '\n' || len(b) == 34 && b[32] == '\r' {
			return keyring{}, fmt.Errorf("%w: the key file ends with a line break: it must hold exactly 32 raw bytes, with no newline (write it with a tool that does not add one)", ErrKeyUnavailable)
		}
		return keyring{}, fmt.Errorf("%w: the key file is not 32 raw bytes (%d bytes): a passphrase, a hex or base64 text is not a key", ErrKeyUnavailable, len(b))
	}
	r, err := parseRing(b)
	if err != nil {
		return keyring{}, ErrKeyUnavailable
	}
	for _, e := range r.Keys {
		if !plausibleKey(e.Key) {
			return keyring{}, fmt.Errorf("%w: the key is not 32 random bytes", ErrKeyUnavailable)
		}
	}
	return r, nil
}

// publishNew writes data to a temp file beside p (0600, fsynced) and makes it visible as p without replacing a file that exists (os.ErrExist then).
func (s *Store) publishNew(p string, data []byte) error {
	r, err := randomBytes(6)
	if err != nil {
		return err
	}
	tmp := p + "." + strconv.FormatInt(time.Now().UnixNano(), 36) + fmt.Sprintf("%x", r) + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // inside the store directory
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = removeFile(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = removeFile(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = removeFile(tmp)
		return err
	}
	if err := linkNoReplace(tmp, p); err != nil {
		_ = removeFile(tmp)
		return err
	}
	return syncDir(s.dir)
}

// key returns the current key (the one a new write seals under), making it with create.
func (s *Store) key(create bool) ([]byte, error) {
	r, err := s.keyring(create)
	if err != nil {
		return nil, err
	}
	return r.current(), nil
}

// KeyState tells, without opening any secret, whether this server can read its key.
func (s *Store) KeyState() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.keyring(false)
	if errors.Is(err, ErrNotFound) && !s.hasSealed() {
		return nil // no key yet and nothing sealed: nothing to open
	}
	return err
}

// ------------------------------------------------------------------ rekey (design 5.3)

// RekeyHooks is for the tests: a function that is called at the named steps and may return an error to stop there (a crash).
type rekeyStep string

const (
	rekeyAfterNewKey rekeyStep = "newkey" // the new key is in the keyring, nothing re-sealed
	rekeyAfterFile   rekeyStep = "file"   // one file re-sealed
	rekeyBeforeDrop  rekeyStep = "drop"   // every file carries the new id, the old key is still there
)

// Rekey moves every sealed file to a new root key. Step 1 writes the new key as the second entry of the keyring (fsync, directory fsync), step 2 re-seals each file
// under it (a temp file and a rename; a file of the format of 0.3.x becomes a file of this format), step 3 removes the old key once every file carries the new id.
// A crash in the middle leaves both keys, each file readable under its own id, and the next call finishes. Because every server has its own key, a rekey needs no
// coordination. With an external provider the administrator supplies a key file that holds both keys (the new one current), and steps 2 and 3 run; the file itself
// is the administrator's to replace.
func (s *Store) Rekey() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if StoredPasswordAvailable() || s.hasLDAPSlot() {
		// The hook of 0.3.1 reads a raw 32-byte store.key and the JSON file of 0.3.x only: a keyring file or a v2 file would turn off the stored-password logins
		// without a word. Until the hook reads the ring and the v2 file, a store that holds or may hold an ldap.bind secret is not rekeyed.
		return ErrRekeyLDAP
	}
	r, err := s.keyring(false)
	if err != nil {
		return err
	}
	if len(r.Keys) == 1 {
		if s.keyPath != "" {
			return errors.New("secretstore: an external key file needs both the old and the new key before a rekey")
		}
		var next uint32
		for _, e := range r.Keys {
			next = max(next, e.ID)
		}
		nk, err := randomBytes(32)
		if err != nil {
			return err
		}
		r = keyring{Current: next + 1, Keys: []keyEntry{{ID: next + 1, Key: nk}, r.Keys[0]}}
		if err := s.writeAtomic(filepath.Join(s.dir, keyFile), r.encode()); err != nil {
			return err
		}
		if err := s.step(rekeyAfterNewKey); err != nil {
			return err
		}
	}
	var failed []string
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		n := e.Name()
		var slotName, id string
		switch {
		case strings.HasSuffix(n, ".active.sealed"):
			slotName, id = kindActive, strings.TrimSuffix(n, ".active.sealed")
		case strings.HasSuffix(n, ".staged.sealed"):
			slotName, id = kindStaged, strings.TrimSuffix(n, ".staged.sealed")
		default:
			continue
		}
		if !ValidID(id) {
			continue
		}
		sl, err := s.open(id, slotName)
		if err != nil {
			failed = append(failed, id+"."+slotName)
			continue
		}
		if sl.V == 2 && sl.KeyID == r.Current {
			continue
		}
		b, err := s.sealSlot(r, id, slotName, sl, true)
		if err != nil {
			failed = append(failed, id+"."+slotName)
			continue
		}
		if err := s.writeAtomic(s.path(id, slotName+".sealed"), b); err != nil {
			return err
		}
		if err := s.step(rekeyAfterFile); err != nil {
			return err
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%w: %s", ErrRekeyIncomplete, strings.Join(failed, ", "))
	}
	if err := s.step(rekeyBeforeDrop); err != nil {
		return err
	}
	if s.keyPath != "" {
		return nil // the administrator removes the old key from the file they provide
	}
	cur, _ := r.get(r.Current)
	r = keyring{Current: r.Current, Keys: []keyEntry{{ID: r.Current, Key: cur}}}
	return s.writeAtomic(filepath.Join(s.dir, keyFile), r.encode())
}

// hasLDAPSlot reports whether any slot file of this store is an ldap.bind secret (a v1 file is one).
func (s *Store) hasLDAPSlot() bool {
	ents, _ := os.ReadDir(s.dir)
	for _, e := range ents {
		n := e.Name()
		var id, slotName string
		switch {
		case strings.HasSuffix(n, ".active.sealed"):
			id, slotName = strings.TrimSuffix(n, ".active.sealed"), kindActive
		case strings.HasSuffix(n, ".staged.sealed"):
			id, slotName = strings.TrimSuffix(n, ".staged.sealed"), kindStaged
		default:
			continue
		}
		b, err := os.ReadFile(s.path(id, slotName+".sealed"))
		if err != nil {
			continue
		}
		if !bytes.HasPrefix(b, []byte(v2Magic)) { // JSON: phase 16
			return true
		}
		if len(b) > 18 && int(b[17]) == len(KindLDAPBind) && len(b) >= 18+len(KindLDAPBind) && string(b[18:18+len(KindLDAPBind)]) == string(KindLDAPBind) {
			return true
		}
	}
	return false
}

func (s *Store) step(st rekeyStep) error {
	if s.hook == nil {
		return nil
	}
	return s.hook(string(st))
}
