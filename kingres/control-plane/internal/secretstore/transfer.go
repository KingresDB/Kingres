// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The slot kinds as the callers name them.
const (
	KindActive = kindActive
	KindStaged = kindStaged
)

// Slot is one slot of a secret as it travels between two servers over the mutual-TLS server-to-server API (design 4.3a A.3 (b), 4.3 requirement 3): the
// generation, the tuple and the password. It is the one place where a secret leaves the store, and only to a holder of a certificate of the cluster.
type Slot struct {
	Kind     string
	Gen      int64
	Tuple    Tuple
	Password Password
}

// TupleDigest is the SHA-256 of a canonical tuple, in lower-case hex: what the leader keeps in the system database in place of the tuple.
func TupleDigest(canonical string) string {
	h := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(h[:])
}

// ParseCanonical reads the text that Canonical made back into a tuple (the length-prefixed members: id, servers, scheme, port, startTls, bindDn, baseDn).
func ParseCanonical(c string) (Tuple, error) {
	orig := c
	var parts []string
	for len(c) > 0 {
		i := strings.IndexByte(c, ':')
		if i <= 0 {
			return Tuple{}, ErrBadTuple
		}
		n, err := strconv.Atoi(c[:i])
		if err != nil || n < 0 || i+1+n > len(c) {
			return Tuple{}, ErrBadTuple
		}
		parts = append(parts, c[i+1:i+1+n])
		c = c[i+1+n:]
	}
	if len(parts) != 7 {
		return Tuple{}, ErrBadTuple
	}
	port, err := strconv.Atoi(parts[3])
	if err != nil {
		return Tuple{}, ErrBadTuple
	}
	t := Tuple{SecretID: parts[0], Servers: strings.Split(parts[1], ","), Scheme: parts[2], Port: port, StartTLS: parts[4] == "true", BindDN: parts[5], BaseDN: parts[6]}
	if got, err := t.Canonical(); err != nil || got != orig {
		return Tuple{}, ErrBadTuple
	}
	return t, nil
}

// Export opens a slot for a holder to give it to another server. It is the read behind the fetch call of the server-to-server API; the active slot is the one a
// server that joins needs first and the staged slot the second.
func (s *Store) Export(id, kind string) (Slot, error) {
	if !ValidID(id) {
		return Slot{}, ErrBadID
	}
	if kind != kindActive && kind != kindStaged {
		return Slot{}, ErrBadTuple
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sl, err := s.open(id, kind)
	if err != nil {
		return Slot{}, err
	}
	t, err := ParseCanonical(sl.Tuple)
	if err != nil {
		return Slot{}, ErrUnreadable
	}
	return Slot{Kind: kind, Gen: sl.Gen, Tuple: t, Password: sl.Pw}, nil
}

// Install writes a slot that another server fetched from a holder. It refuses an older or a rival generation as Stage does: the generation must be above the
// slots that exist and above a tombstone, and an existing active slot never changes its tuple. Installing the same slot again is a no-op. An active slot that
// is installed replaces a staged slot of the same or an older generation (the staged one was superseded by the install).
func (s *Store) Install(sl Slot) error {
	if sl.Kind == kindStaged {
		return s.Stage(sl.Tuple, sl.Gen, sl.Password)
	}
	if sl.Kind != kindActive {
		return ErrBadTuple
	}
	tuple, err := sl.Tuple.Canonical()
	if err != nil {
		return err
	}
	if sl.Gen < 1 || sl.Password.Reveal() == "" {
		return ErrBadTuple
	}
	id := sl.Tuple.SecretID
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.statusLocked(id)
	if err != nil {
		return err
	}
	if sl.Gen == st.ActiveGen && st.ActiveTuple == tuple {
		if cur, err := s.open(id, kindActive); err == nil && cur.Pw.Equal(sl.Password) {
			return nil
		}
	}
	if sl.Gen <= st.ActiveGen {
		return ErrOlderGeneration
	}
	if sl.Gen <= st.TombstoneGen {
		return ErrTombstoned
	}
	if st.ActiveGen > 0 && st.ActiveTuple != tuple {
		return ErrTupleChange
	}
	root, err := s.key(true)
	if err != nil {
		return err
	}
	b, err := s.seal(root, id, kindActive, sl.Gen, tuple, sl.Password)
	if err != nil {
		return err
	}
	if err := s.writeAtomic(s.path(id, kindActive+".sealed"), b); err != nil {
		return err
	}
	if st.StagedGen > 0 && st.StagedGen <= sl.Gen {
		if err := removeFile(s.path(id, kindStaged+".sealed")); err != nil && !os.IsNotExist(err) {
			return err
		}
		return syncDir(s.dir)
	}
	return nil
}

// asideSuffix ends the name of a file that MoveAside kept: it is not a temp file, so no sweep of the temp files removes it (a lost key may come back). Forget, Delete and
// WipeAll remove the aside copies of their id.
const asideSuffix = ".aside"

// RemoveSlots unlinks both slots of a secret and every aside copy of it, without a tombstone (a server that left the audience, or a file that is pushed again).
func (s *Store) RemoveSlots(id string) error {
	if !ValidID(id) {
		return ErrBadID
	}
	if s.keyPath != "" {
		// with an external key that cannot be read the files are not damaged, the key is away: nothing is unlinked until it is back
		if _, err := s.externalRing(); err != nil {
			return ErrKeyUnavailable
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unlinkLocked(id, true)
}

func (s *Store) unlinkLocked(id string, slots bool) error {
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		n := e.Name()
		aside := strings.HasPrefix(n, id+".") && strings.HasSuffix(n, asideSuffix)
		slot := slots && (n == id+".active.sealed" || n == id+".staged.sealed")
		if aside || slot {
			if err := removeFile(filepath.Join(s.dir, n)); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return syncDir(s.dir)
}

// MoveAside renames the slot files of a secret that cannot be opened (or all of them, with id empty, after the key was lost) to a name that the cleanup of the
// temp files removes, so that a new key and a fresh fetch can take their place (design 4.3a A.1, "key lost or unreadable"). The server never overwrites or
// regenerates silently: this is the one explicit step, and it is taken only after the caller has seen that a holder has the secret.
func (s *Store) MoveAside(id string) error {
	if s.keyPath != "" {
		return ErrKeyUnavailable // with an external key nothing is moved aside: the administrator brings the key back
	}
	if id != "" && !ValidID(id) {
		return ErrBadID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	stamp := strconv.FormatInt(time.Now().UnixNano(), 10)
	for _, e := range ents {
		n := e.Name()
		if !strings.HasSuffix(n, ".sealed") || (id != "" && !strings.HasPrefix(n, id+".")) {
			continue
		}
		if err := renameFile(filepath.Join(s.dir, n), filepath.Join(s.dir, n+".unreadable."+stamp+asideSuffix)); err != nil {
			return err
		}
	}
	return syncDir(s.dir)
}

// IDs lists the references that have a sealed slot or a tombstone in this store.
func (s *Store) IDs() []string {
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, e := range ents {
		n := e.Name()
		for _, suf := range []string{".active.sealed", ".staged.sealed", ".tombstone"} {
			if id, ok := strings.CutSuffix(n, suf); ok && ValidID(id) && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}

// KeyLost reports whether the key is missing while sealed files exist: the files cannot be opened and the store never makes a new key over them (design 4.3a
// A.1). The caller fetches the secrets from a holder, moves the files aside with MoveAside("") and installs what it fetched under a new key.
func (s *Store) KeyLost() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keyPath != "" {
		return false // an external key that cannot be read is ErrKeyUnavailable (unreadable), never a lost key: the files are not touched
	}
	if _, err := os.Stat(filepath.Join(s.dir, keyFile)); err == nil {
		return false
	}
	return s.hasSealed()
}

// RestoreAside brings back the files that MoveAside kept when the key that comes back opens them: a server that started while its key file was missing moved its sealed
// files aside (see credsvc.Local.Start) and, with no holder to push them again, would otherwise lose a secret that an administrator restored the key of (design 27.7, a
// transfer paused for its secret goes on when the key is back). A file goes back only when its own place is empty and the current key opens it (the newest copy first), so
// a secret that was pushed again under a new key is never replaced by an old one. It returns the number of files restored.
func (s *Store) RestoreAside() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.keyring(false); err != nil {
		return 0, nil // the key is still away (or there is none): nothing opens
	}
	ents, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil // no store directory, so no aside copies
	}
	if err != nil {
		return 0, err
	}
	n := 0
	for i := len(ents) - 1; i >= 0; i-- { // the stamps have the same length, so the names sort by time
		name := ents[i].Name()
		cut := strings.Index(name, ".sealed.unreadable.")
		if cut < 0 || !strings.HasSuffix(name, asideSuffix) {
			continue
		}
		orig := name[:cut] + ".sealed"
		base := name[:cut]
		dot := strings.LastIndex(base, ".")
		if dot < 0 {
			continue
		}
		id, kind := base[:dot], base[dot+1:]
		if !ValidID(id) || (kind != kindActive && kind != kindStaged) {
			continue
		}
		if _, err := os.Stat(filepath.Join(s.dir, orig)); err == nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.dir, name)) //nolint:gosec // inside the store directory
		if err != nil {
			continue
		}
		sl, err := s.openBytes(b, id, kind)
		if err != nil {
			continue
		}
		// A secret that was deleted while this server was down has a tombstone here only when the delete reached this server; the aside copy of such a generation is not
		// restored. When the tombstone is not known here, the copy is restored as it is: it is a copy this server held before, not new material, and the reconcile of the leader removes the slots of a
		// deleted record at its next pass.
		if sl.Gen <= s.tombstoneGen(id) {
			continue
		}
		if err := renameFile(filepath.Join(s.dir, name), filepath.Join(s.dir, orig)); err != nil {
			return n, err
		}
		n++
	}
	if n > 0 {
		return n, syncDir(s.dir)
	}
	return 0, nil
}
