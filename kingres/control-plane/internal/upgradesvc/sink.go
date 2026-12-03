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

// signed returns the verified sums when both the sums and the note were uploaded and the note is signed by a key that is trusted; the signer is the first fingerprint.
func (s *Service) signed(ctx context.Context) (entries []upgradestore.Entry, signer string, ok bool) {
	sums, ok1 := s.Uploads.data(SumsName)
	note, ok2 := s.Uploads.data(NoteName)
	if !ok1 || !ok2 {
		return nil, "", false
	}
	keys, err := s.trustedKeys(ctx)
	if err != nil {
		return nil, "", false
	}
	by, err := upgradestore.VerifyNote(sums, note, keys)
	if err != nil {
		return nil, "", false
	}
	entries, err = upgradestore.ParseSums(sums)
	if err != nil {
		return nil, "", false
	}
	return entries, by[0], true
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

func (s *Service) sink(ctx context.Context, f UploadFile) error {
	kind, version, major := classify(f.Name)
	switch kind {
	case "sums", "note":
		// both are kept in the uploads area; when the second one is complete, the note must verify with a trusted key and its text must be the sums
		other := NoteName
		if kind == "note" {
			other = SumsName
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
			for _, n := range []string{SumsName, NoteName} {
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
