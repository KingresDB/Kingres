// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package worm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor"
)

// ReadBack is what ReadBack found at the store about a version that evidence names.
type ReadBack struct {
	// Note is the body of the version (at most anchor.MaxSignedNote bytes).
	Note []byte
	// LockMode and RetainUntil are what the store answers now.
	LockMode    string
	RetainUntil time.Time
	// LastModified is the store's own time of the version (zero when the store sent none).
	LastModified time.Time
}

// ReadBack asks the store for the version named by the evidence (HEAD and GET by version id) and compares it with the evidence: the version id, the
// lock mode, the retention date, the length, and the SHA-256 and the bytes of the object. It is what the verifier does with --worm-url, made with the
// credentials of the target. An error of class anchor.ClassPermanent from the library's transport (a status of the store) or a text of this package
// that begins "worm:" is a difference: the object is not what the evidence says. A transport failure (the store cannot be reached) is returned as an
// *anchor.Error that the caller classifies with anchor.ClassOf; it says nothing about the object.
func (t *Target) ReadBack(ctx context.Context, ev anchor.WORMEvidence) (ReadBack, error) {
	var out ReadBack
	if err := ev.Validate(); err != nil {
		return out, err
	}
	ctx, cancel := withTimeout(ctx)
	defer cancel()
	h, err := t.head(ctx, "check-head", ev.Key, ev.VersionID)
	if err != nil {
		return out, err
	}
	if h.status == http.StatusNotFound {
		// a HEAD has no body, so it cannot say what is missing (the version, the key or the bucket): a GET of the same version answers with the code
		if g, gerr := t.get(ctx, "check-get", ev.Key, ev.VersionID); gerr == nil && g.status == http.StatusNotFound {
			return out, t.s.statusError("check-get", g)
		}
	}
	if h.status != http.StatusOK {
		return out, t.s.statusError("check-head", h)
	}
	if err := VerifyHead(ev, h.header); err != nil {
		return out, err
	}
	g, err := t.get(ctx, "check-get", ev.Key, ev.VersionID)
	if err != nil {
		return out, err
	}
	if g.status != http.StatusOK {
		return out, t.s.statusError("check-get", g)
	}
	sum := sha256.Sum256(g.body)
	if uint64(len(g.body)) != ev.ContentLength || hex.EncodeToString(sum[:]) != ev.ObjectSHA256 {
		return out, errors.New("worm: the bytes of the version are not those of the evidence")
	}
	out.Note = bytes.Clone(g.body)
	out.LockMode = h.header.Get(hdrMode)
	if rt, perr := time.Parse(time.RFC3339Nano, h.header.Get(hdrRetain)); perr == nil {
		out.RetainUntil = rt.UTC()
	}
	if lm := h.header.Get("Last-Modified"); lm != "" {
		if tm, perr := http.ParseTime(lm); perr == nil {
			out.LastModified = tm.UTC()
		}
	}
	return out, nil
}
