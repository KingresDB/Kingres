// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

// data returns the bytes of a complete upload of the name (the small files that stay in the uploads area: the sums and the note).
func (u *Uploads) data(name string) ([]byte, bool) {
	ents, _ := os.ReadDir(u.Root)
	for _, e := range ents {
		m, err := u.read(e.Name())
		if err != nil || m.FileName != name || !m.Complete {
			continue
		}
		b, err := os.ReadFile(filepath.Join(u.dir(m.ID), "data"))
		if err == nil {
			return b, true
		}
	}
	return nil, false
}

// uploadedSigned returns the signed sums files that were uploaded complete with their notes: a sums file counts only with its note. The parts (kingres-SHA256SUMS-<part>) are
// used when there are any, and the single file of a release up to 0.4.1 only when it is all there is.
func (u *Uploads) uploadedSigned() []upgradestore.Signed {
	ents, _ := os.ReadDir(u.Root)
	have := map[string]bool{}
	for _, e := range ents {
		if m, err := u.read(e.Name()); err == nil && m.Complete && (upgradestore.IsSumsName(m.FileName) || upgradestore.IsNoteName(m.FileName)) {
			have[m.FileName] = true
		}
	}
	var names []string
	for n := range have {
		if upgradestore.IsSumsName(n) && have[upgradestore.NoteOf(n)] {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var parts []string
	for _, n := range names {
		if n != upgradestore.SumsBase {
			parts = append(parts, n)
		}
	}
	if len(parts) > 0 {
		names = parts
	}
	var out []upgradestore.Signed
	for _, n := range names {
		s, ok1 := u.data(n)
		nt, ok2 := u.data(upgradestore.NoteOf(n))
		if ok1 && ok2 {
			out = append(out, upgradestore.Signed{Name: n, Sums: s, Note: nt})
		}
	}
	return out
}

// signed returns the verified sums when the sums and their notes were uploaded and every note is signed by a key that is trusted; the signer is the first fingerprint. A file that
// two parts list makes the whole set refused.
func (s *Service) signed(ctx context.Context) (entries []upgradestore.Entry, signer string, ok bool) {
	parts := s.Uploads.uploadedSigned()
	if len(parts) == 0 {
		return nil, "", false
	}
	keys, err := s.trustedKeys(ctx)
	if err != nil {
		return nil, "", false
	}
	set, err := upgradestore.VerifySet(parts, keys)
	if err != nil {
		return nil, "", false
	}
	return set.Entries, set.Signers[0], true
}

// WireUploads connects the uploads of this service to its store: the rule of the order at the creation, and what happens when a file is complete.
func (s *Service) WireUploads() {
	ctx := context.Background()
	s.Uploads.Listed = func(name string) (bool, bool) {
		entries, _, ok := s.signed(ctx)
		if !ok {
			return false, false
		}
		_, listed := upgradestore.Find(entries, name)
		return listed, true
	}
	s.Uploads.Sink = func(f UploadFile) error { return s.sink(ctx, f) }
}

// partsFitTogether checks the signed parts that are uploaded together with the one that is being completed (sums and note of the name of file): the same rule as signed, which
// refuses a set where a file is in two parts. The parts of a release of 0.5.0 are used when there are any, and the single file of an older release only when it is all there is.
func (s *Service) partsFitTogether(file string, sums, note []byte, keys []upgradestore.Key) error {
	name := file
	if upgradestore.IsNoteName(file) {
		name = strings.TrimSuffix(file, ".note")
	}
	all := []upgradestore.Signed{{Name: name, Sums: sums, Note: note}}
	for _, p := range s.Uploads.uploadedSigned() {
		if p.Name != name {
			all = append(all, p)
		}
	}
	var parts []upgradestore.Signed
	for _, p := range all {
		if p.Name != upgradestore.SumsBase {
			parts = append(parts, p)
		}
	}
	if len(parts) > 0 {
		all = parts
	}
	if len(all) < 2 {
		return nil
	}
	_, err := upgradestore.VerifySet(all, keys)
	return err
}

func (s *Service) sink(ctx context.Context, f UploadFile) error {
	kind, version, major := classify(f.Name)
	switch kind {
	case "sums", "note":
		// both are kept in the uploads area; when the second one is complete, the note must verify with a trusted key and its text must be the sums
		other := upgradestore.NoteOf(f.Name)
		if kind == "note" {
			other = strings.TrimSuffix(f.Name, ".note")
		}
		ob, have := s.Uploads.data(other)
		if !have {
			return nil
		}
		mine, err := os.ReadFile(f.Path)
		if err != nil {
			return err
		}
		sums, note := mine, ob
		if kind == "note" {
			sums, note = ob, mine
		}
		keys, err := s.trustedKeys(ctx)
		if err != nil {
			return err
		}
		if _, err := upgradestore.VerifyNote(sums, note, keys); err != nil {
			return problem.New(problem.UploadChecksumMismatch, "The note is not a signed note over these sums with a key that the cluster trusts: "+cut(err.Error(), 160)+". The upload was deleted.")
		}
		if _, err := upgradestore.ParseSums(sums); err != nil {
			return problem.New(problem.UploadChecksumMismatch, "The sums file does not read: "+cut(err.Error(), 160)+". The upload was deleted.")
		}
		// a file that is listed here and in a part uploaded before is refused (every file is in exactly one part). The upload that is being completed is not complete yet
		// (its record says so after the sink returns), so uploadedSigned does not hold it: it is added here, or the last part of a pair would never be compared.
		if err := s.partsFitTogether(f.Name, sums, note, keys); err != nil {
			return problem.New(problem.UploadChecksumMismatch, "The sums files of this release do not fit together: "+cut(err.Error(), 160)+". The upload was deleted.")
		}
		return nil
	case "package", "manifest":
		entries, signer, ok := s.signed(ctx)
		if !ok {
			return problem.New(problem.UpgradeUploadOrder, "Upload the sums and their signed note first.")
		}
		e, listed := upgradestore.Find(entries, f.Name)
		if !listed {
			return problem.New(problem.UploadChecksumMismatch, "The signed sums do not list this file. The upload was deleted.")
		}
		if e.Hash != f.Sum {
			return problem.New(problem.UploadChecksumMismatch, "The SHA-256 of the file is not the one in the signed sums. The upload was deleted.")
		}
		majors := []int{major}
		if kind == "manifest" {
			majors = []int{18, 19}
			b, err := os.ReadFile(f.Path)
			if err != nil {
				return err
			}
			if _, err := upgradestore.CheckManifest(entries, version, b); err != nil {
				return problem.New(problem.UploadChecksumMismatch, "The manifest does not read: "+cut(err.Error(), 160)+". The upload was deleted.")
			}
		}
		for _, mj := range majors {
			if err := s.putFile(version, mj, f); err != nil {
				return err
			}
			// the sums, their note and the manifest are in the directory of every major that has a file, so that a server finds what it needs next to its package
			var signedNames []string
			for _, p := range s.Uploads.uploadedSigned() {
				signedNames = append(signedNames, p.Name, upgradestore.NoteOf(p.Name))
			}
			for _, n := range signedNames {
				if b, ok := s.Uploads.data(n); ok {
					if _, err := s.Store.Put(version, mj, n, bytes.NewReader(b), int64(len(b))); err != nil && !errors.Is(err, upgradestore.ErrExists) {
						return err
					}
				}
			}
		}
		if kind == "manifest" {
			rec, _ := s.known(ctx, version)
			rec.Version, rec.Source, rec.Stored, rec.Verified, rec.SignedBy = version, "upload", true, true, signer
			if rec.Source == "" {
				rec.Source = "upload"
			}
			return s.Repo.PutRelease(ctx, rec)
		}
		return nil
	}
	return problem.New(problem.UploadChecksumMismatch, "This is not a file of a release. The upload was deleted.")
}

func (s *Service) putFile(version string, major int, f UploadFile) error {
	r, err := os.Open(f.Path)
	if err != nil {
		return err
	}
	defer r.Close()
	_, err = s.Store.PutChecked(version, major, f.Name, r, f.Size, f.Sum)
	if errors.Is(err, upgradestore.ErrHash) {
		return problem.New(problem.UploadChecksumMismatch, "The SHA-256 of the file is not the one in the signed sums. The upload was deleted.")
	}
	if errors.Is(err, upgradestore.ErrExists) {
		return nil
	}
	if errors.Is(err, upgradestore.ErrQuota) {
		return problem.New(problem.TransferQuotaExceeded, "The file does not fit the quota of the upgrade store.")
	}
	return err
}
