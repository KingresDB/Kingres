// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgeranchor

import (
	"context"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor/ots"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor/tsa"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor/worm"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// The check "anchors" of a ledger verification (design ledger-phase7.md, step 20, and 6.4 to 6.6; phase 18 task 1). It re-verifies, on the server, what
// the standalone verifier (kingres-verify anchors) verifies offline, for every anchor record of a database, with the library of this package's kinds
// (the same code that decided "anchored" when the record was made, so a difference between the evidence and the library cannot arise; the verifier
// stays the independent second implementation and the judge that does not trust this server).
//
// The result of an item is ok only when everything the kind can check was checked. A missing input (a store that cannot be reached, no CA bundle, no
// Bitcoin header, a record that is not final) makes it "incomplete", with a code and a sentence; a difference makes it "failed".

// Problem codes of the check (stable; the console and the CLI show them).
const (
	CodeNoTargets         = "no_anchor_targets"
	CodeNewestNotAnchored = "newest_not_anchored"
	CodeAnchorPending     = "anchor_pending"
	CodeAnchorFailed      = "anchor_failed"
	CodeAnchorExpired     = "anchor_expired"
	CodeEvidenceMissing   = "evidence_missing"
	CodeEvidenceInvalid   = "evidence_invalid"
	CodeDigestMismatch    = "digest_mismatch"
	CodeCheckpointChanged = "checkpoint_mismatch"
	CodeCheckpointGone    = "checkpoint_not_stored"
	CodeWormNote          = "worm_evidence_mismatch"
	CodeWormObject        = "worm_object_changed"
	CodeWormMissing       = "worm_object_missing"
	CodeWormNotFetched    = "worm_not_fetched"
	CodeTSAToken          = "tsa_token_invalid"
	CodeTSARoots          = "tsa_roots_missing"
	CodeOTSProof          = "ots_proof_invalid"
	CodeOTSClaim          = "ots_claim_invalid"
	CodeOTSNoAttestation  = "ots_no_bitcoin_attestation"
	CodeOTSNoHeader       = "ots_no_bitcoin_header"
)

// MaxCheckRecords is the most anchor records one run of the check reads (the newest).
const MaxCheckRecords = 200

// CheckSources are the inputs of the check that this package does not own.
type CheckSources struct {
	// Checkpoint returns the stored signed note of the aggregate log with this origin at a size (found false when the log or the size is not stored:
	// checkpoints are thinned).
	Checkpoint func(ctx context.Context, origin string, size int64) (note []byte, found bool, err error)
	// ReadWORM reads the version of a WORM evidence back from the store of the target and compares it with the evidence (default: builds the target
	// of the row and calls worm.Target.ReadBack). A returned *anchor.Error of a retryable class, or any error that is not a difference, means the
	// store could not be asked.
	ReadWORM func(ctx context.Context, t TargetRow, ev anchor.WORMEvidence) (worm.ReadBack, error)
	// TSARoots returns the roots, the intermediates and the pin of a TSA target (default: the CA bundle and the signer pin of its configuration).
	TSARoots func(t TargetRow) (roots, inter *x509.CertPool, pin []byte, err error)
	// OTSCheck checks OpenTimestamps evidence (default: ots.CheckEvidence with no header of its own, so only a header that the evidence carries is used).
	OTSCheck func(ev anchor.OTSEvidence, now time.Time) (*ots.EvidenceCheck, error)
}

// SetCheckSources gives the service the inputs of CheckAnchors.
func (s *Service) SetCheckSources(c CheckSources) {
	s.mu.Lock()
	s.check = c
	s.mu.Unlock()
}

func (s *Service) sources() CheckSources {
	s.mu.Lock()
	c := s.check
	s.mu.Unlock()
	if c.ReadWORM == nil {
		c.ReadWORM = s.readWORM
	}
	if c.TSARoots == nil {
		c.TSARoots = s.tsaRoots
	}
	if c.OTSCheck == nil {
		c.OTSCheck = func(ev anchor.OTSEvidence, now time.Time) (*ots.EvidenceCheck, error) {
			return ots.CheckEvidence(ev, now, nil)
		}
	}
	return c
}

// CheckOptions selects what a run reads.
type CheckOptions struct {
	// Scope is "full" (every record the run reads) or "sinceLastVerified" (the records larger than SinceSize, and the newest of every target).
	Scope string
	// SinceSize is the largest aggregate size that an earlier complete check covered.
	SinceSize int64
}

type found struct {
	code, detail string
	failed       bool
}

type itemBuilder struct {
	it    api.LedgerAnchorCheckItem
	found []found
}

func (b *itemBuilder) checked(format string, a ...any) {
	b.it.Checked = append(b.it.Checked, fmt.Sprintf(format, a...))
}

func (b *itemBuilder) notChecked(format string, a ...any) {
	b.it.NotChecked = append(b.it.NotChecked, fmt.Sprintf(format, a...))
}

func (b *itemBuilder) fail(code, format string, a ...any) {
	b.found = append(b.found, found{code: code, detail: fmt.Sprintf(format, a...), failed: true})
}

func (b *itemBuilder) incomplete(code, format string, a ...any) {
	b.found = append(b.found, found{code: code, detail: fmt.Sprintf(format, a...)})
}

func (b *itemBuilder) done() api.LedgerAnchorCheckItem {
	b.it.Result = api.CheckOK
	b.it.Problems = []api.LedgerCheckProblem{}
	for _, f := range b.found {
		r := api.CheckIncomplete
		if f.failed {
			r = api.CheckFailed
			b.it.Result = api.CheckFailed
		} else if b.it.Result == api.CheckOK {
			b.it.Result = api.CheckIncomplete
		}
		b.it.Problems = append(b.it.Problems, api.LedgerCheckProblem{Code: f.code, Result: r, Detail: f.detail})
	}
	if b.it.Checked == nil {
		b.it.Checked = []string{}
	}
	if b.it.NotChecked == nil {
		b.it.NotChecked = []string{}
	}
	return b.it
}

// NotProvedByAnchors is what no result of this check proves.
var NotProvedByAnchors = []string{
	"that a time is true: every time shown is what the outside party says (the store's clock, the time-stamp authority, a Bitcoin miner), within that party's accuracy",
	"that the signed checkpoint is the latest, or that the signer shows the same history to everyone: an anchor shows that a digest existed by a time, not that no other digest did",
	"that this server is honest: the check runs on the server whose evidence it checks; the independent check is kingres-verify anchors, run by an auditor with a trust file of their own",
	"the revocation status of a time-stamp certificate (no OCSP or CRL is read), or that a Bitcoin header is on the best chain (the server does not talk to Bitcoin)",
	"the signature on the checkpoint: the keys are the cluster's own; kingres-verify checks it under the key the auditor pinned",
}

// CheckAnchors verifies the anchors of the aggregate checkpoints of a database. It reads at most MaxCheckRecords records, newest first; nothing is
// written to the store of anchors. The error is for a failure of the control plane itself (the store of records cannot be read), never for a finding.
func (s *Service) CheckAnchors(ctx context.Context, db string, opt CheckOptions) (api.LedgerAnchorsCheck, error) {
	out := api.LedgerAnchorsCheck{Scope: opt.Scope, Items: []api.LedgerAnchorCheckItem{}, NotProved: NotProvedByAnchors}
	if out.Scope == "" {
		out.Scope = "full"
	}
	src := s.sources()
	targets, err := s.cfg.Store.Targets(ctx)
	if err != nil {
		return out, err
	}
	byID := map[int64]TargetRow{}
	for _, t := range targets {
		byID[t.ID] = t
	}
	rows, err := s.cfg.Store.Records(ctx, Filter{Database: db, Limit: MaxCheckRecords + 1})
	if err != nil {
		return out, err
	}
	if len(rows) > MaxCheckRecords {
		rows, out.Truncated = rows[:MaxCheckRecords], true
	}
	// the newest record of every target is always read again (the WORM object and the time-stamp are re-checked), the older ones by the scope
	newest := map[int64]int64{}
	var live []Row
	for _, r := range rows {
		if r.State == anchor.StateSuperseded {
			continue
		}
		live = append(live, r)
		if int64(r.Size) > newest[r.TargetID] { //nolint:gosec // below 2^62
			newest[r.TargetID] = int64(r.Size) //nolint:gosec // below 2^62
		}
	}
	sizes := map[int64]bool{}
	for _, r := range live {
		size := int64(r.Size) //nolint:gosec // below 2^62
		if out.Scope == "sinceLastVerified" && size <= opt.SinceSize && size != newest[r.TargetID] {
			continue
		}
		full, err := s.cfg.Store.Record(ctx, r.ID)
		if err != nil {
			return out, err
		}
		var tr *TargetRow
		if t, ok := byID[r.TargetID]; ok && !r.TargetGone {
			tr = &t
		}
		out.Items = append(out.Items, s.checkRow(ctx, src, full, tr))
		sizes[size] = true
	}
	out.CheckpointsChecked = len(sizes)
	// an enabled target whose newest record is behind the newest checkpoint, or that has none
	if agg, aerr := s.cfg.Store.AggregateOf(ctx, db); aerr == nil {
		for _, t := range targets {
			if !t.Enabled || newest[t.ID] >= agg.Size {
				continue
			}
			b := &itemBuilder{it: api.LedgerAnchorCheckItem{TargetID: idp(t.ID), TargetName: t.Name, Kind: t.Kind, AggregateSize: agg.Size, Origin: agg.Origin}}
			if newest[t.ID] == 0 {
				b.incomplete(CodeNewestNotAnchored, "target %s has no anchor of this database yet; the newest aggregate checkpoint (size %d) is not anchored there", t.Name, agg.Size)
			} else {
				b.incomplete(CodeNewestNotAnchored, "the newest aggregate checkpoint (size %d) is not anchored at target %s yet; its newest anchor is for size %d", agg.Size, t.Name, newest[t.ID])
			}
			out.Items = append(out.Items, b.done())
		}
	} else if !errors.Is(aerr, ErrNotFound) && !errors.Is(aerr, ErrNoAggregate) {
		return out, aerr
	}
	if len(out.Items) == 0 {
		b := &itemBuilder{it: api.LedgerAnchorCheckItem{Kind: "none"}}
		if len(targets) == 0 {
			b.incomplete(CodeNoTargets, "no anchor target is configured: the ledger of this database is not anchored, so there is nothing to verify and the check cannot say that it is anchored")
		} else {
			b.incomplete(CodeNoTargets, "no anchor record exists for this database yet (no target has anchored a checkpoint of it)")
		}
		out.Items = append(out.Items, b.done())
	}
	sort.SliceStable(out.Items, func(i, j int) bool {
		if out.Items[i].AggregateSize != out.Items[j].AggregateSize {
			return out.Items[i].AggregateSize > out.Items[j].AggregateSize
		}
		return out.Items[i].TargetName < out.Items[j].TargetName
	})
	return out, nil
}

// OverallResult is the result of a whole check: failed when any item failed, incomplete when any item is, ok only when every item is ok.
func OverallResult(items []api.LedgerAnchorCheckItem) string {
	res := api.CheckOK
	for _, it := range items {
		switch it.Result {
		case api.CheckFailed:
			return api.CheckFailed
		case api.CheckOK:
		default:
			res = api.CheckIncomplete
		}
	}
	return res
}

func idp(v int64) *int64 { return &v }

// checkRow checks one record (with its note); tr is nil when the target was deleted.
func (s *Service) checkRow(ctx context.Context, src CheckSources, r Row, tr *TargetRow) api.LedgerAnchorCheckItem {
	b := &itemBuilder{it: api.LedgerAnchorCheckItem{AnchorID: idp(r.ID), TargetName: r.TargetName, Kind: r.Kind, AggregateSize: int64(r.Size), Origin: r.Origin, EvidenceTime: r.EvidenceTime}} //nolint:gosec // below 2^62
	if tr != nil {
		b.it.TargetID = idp(tr.ID)
	}
	switch r.State {
	case anchor.StatePending:
		b.incomplete(CodeAnchorPending, "the checkpoint is not anchored yet (the record waits to be submitted)%s", lastErr(r))
		return b.done()
	case anchor.StateFailed:
		b.incomplete(CodeAnchorFailed, "the anchor failed and was not repeated%s", lastErr(r))
		return b.done()
	case anchor.StateExpired:
		b.incomplete(CodeAnchorExpired, "the anchor expired without a final attestation%s", lastErr(r))
		return b.done()
	}
	// the digest of the checkpoint, recomputed from the stored note and compared with what the record and the publication say
	p, err := anchor.ParsePayload(r.AggregateID, r.Note)
	if err != nil {
		b.fail(CodeDigestMismatch, "the stored note of the record is not a checkpoint of this aggregate: %s", clean(err.Error()))
		return b.done()
	}
	b.it.Digest = p.DigestHex()
	if p.Digest != r.PayloadSHA256 {
		b.fail(CodeDigestMismatch, "the digest of the record is not the SHA-256 of the text of its note")
	} else {
		b.checked("the digest %s was recomputed from the text of the stored checkpoint of size %d and is the digest the record stamps", p.DigestHex()[:16], r.Size)
	}
	s.compareCheckpoint(ctx, src, b, r, p)
	if len(r.Evidence) == 0 {
		if r.State == anchor.StateAnchored {
			b.fail(CodeEvidenceMissing, "the record is anchored and holds no evidence")
		} else {
			b.incomplete(CodeAnchorPending, "the record has no evidence yet (state %s)", r.State)
		}
		return b.done()
	}
	switch r.Kind {
	case anchor.KindWORM:
		s.checkWORM(ctx, src, b, r, tr, p)
	case anchor.KindTSA:
		checkTSA(src, b, r, tr, p)
	case anchor.KindOTS:
		s.checkOTS(src, b, r, p)
	default:
		b.fail(CodeEvidenceInvalid, "the kind %q is not one this server checks", clean(r.Kind))
	}
	return b.done()
}

func lastErr(r Row) string {
	if r.LastError == "" {
		return ""
	}
	return ": " + clean(r.LastError)
}

// compareCheckpoint compares the digest with the checkpoint that the publication stores for the size.
func (s *Service) compareCheckpoint(ctx context.Context, src CheckSources, b *itemBuilder, r Row, p anchor.Payload) {
	if src.Checkpoint == nil {
		b.notChecked("the checkpoint in the publication was not compared (this server has no access to it)")
		return
	}
	note, ok, err := src.Checkpoint(ctx, r.Origin, int64(r.Size)) //nolint:gosec // below 2^62
	switch {
	case err != nil:
		b.incomplete(CodeCheckpointGone, "the stored checkpoint of the publication could not be read: %s", clean(err.Error()))
	case !ok:
		b.notChecked("the checkpoint of size %d is no longer stored in the publication (checkpoints are thinned after 30 days): the digest was not compared with the publication", r.Size)
		b.incomplete(CodeCheckpointGone, "no checkpoint of size %d is stored for %s", r.Size, r.Origin)
	default:
		sp, perr := anchor.ParsePayload(r.AggregateID, note)
		if perr != nil || sp.Digest != p.Digest {
			b.fail(CodeCheckpointChanged, "the checkpoint of size %d in the publication has another text than the one that was anchored (its digest is not %s)", r.Size, p.DigestHex()[:16])
			return
		}
		b.checked("the checkpoint of size %d now stored in the publication has the anchored digest", r.Size)
	}
}

func (s *Service) checkWORM(ctx context.Context, src CheckSources, b *itemBuilder, r Row, tr *TargetRow, p anchor.Payload) {
	ev, err := anchor.ParseWORMEvidence(r.Evidence)
	if err != nil {
		b.fail(CodeEvidenceInvalid, "the evidence is not valid WORM evidence: %s", clean(err.Error()))
		return
	}
	if err := worm.VerifyNote(ev, r.AggregateID, r.Note, p.DigestHex()); err != nil {
		b.fail(CodeWormNote, "%s", clean(err.Error()))
		return
	}
	b.checked("the object key, length and SHA-256 of the evidence are those of the stored note, and the note hashes to the digest")
	b.it.EvidenceTime = timeOf(ev.LastModified, b.it.EvidenceTime)
	if tr == nil {
		b.incomplete(CodeWormNotFetched, "the target was deleted, so the object cannot be read back from the store: the evidence is the cluster's claim (version %s, lock %s until %s)", clean(ev.VersionID), ev.LockMode, ev.RetainUntil)
		return
	}
	rb, err := src.ReadWORM(ctx, *tr, ev)
	if err != nil {
		var ae *anchor.Error
		switch {
		case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
			b.fail(CodeWormMissing, "the store has no such version of the object any more (%s)", clean(ae.Error()))
		case errors.As(err, &ae):
			b.incomplete(CodeWormNotFetched, "the object could not be read back from the store: %s", clean(ae.Error()))
		case strings.HasPrefix(err.Error(), "worm:"):
			b.fail(CodeWormObject, "%s", clean(err.Error()))
		default:
			b.incomplete(CodeWormNotFetched, "the object could not be read back from the store: %s", clean(err.Error()))
		}
		return
	}
	if string(rb.Note) != string(r.Note) {
		b.fail(CodeWormObject, "the object in the store is not the note that was anchored")
		return
	}
	b.checked("the version %s was read back from the store: the bytes are the anchored note, and the length, the lock mode (%s) and the retention date (%s) are those of the evidence", clean(ev.VersionID), rb.LockMode, rb.RetainUntil.Format(time.RFC3339))
	if !rb.LastModified.IsZero() {
		b.checked("the store's own Last-Modified of the version is %s (the store's word)", rb.LastModified.Format(time.RFC3339))
	}
	b.notChecked("the lock is the store's word: in governance mode a principal with the bypass permission can delete the version")
}

func timeOf(s string, def *time.Time) *time.Time {
	if t, err := anchor.ParseTime(s); err == nil {
		return &t
	}
	return def
}

func checkTSA(src CheckSources, b *itemBuilder, r Row, tr *TargetRow, p anchor.Payload) {
	ev, err := anchor.ParseTSAEvidence(r.Evidence)
	if err != nil {
		b.fail(CodeEvidenceInvalid, "the evidence is not valid time-stamp evidence: %s", clean(err.Error()))
		return
	}
	if tr == nil {
		b.incomplete(CodeTSARoots, "the target was deleted, so its roots are not known: the token cannot be verified (the authority is %s)", clean(ev.TSAURL))
		return
	}
	roots, inter, pin, err := src.TSARoots(*tr)
	if err != nil || roots == nil {
		b.incomplete(CodeTSARoots, "the roots of the target cannot be read, so the token cannot be verified: %s", clean(fmt.Sprint(err)))
		return
	}
	info, err := tsa.VerifyEvidence(ev, p.Digest, pin, roots, inter)
	if err != nil {
		b.fail(CodeTSAToken, "%s", clean(err.Error()))
		return
	}
	b.it.EvidenceTime = &info.GenTime
	b.checked("the RFC 3161 token stamps the digest, is signed by a certificate that chains to the roots of the target (key SHA-256 %s) with id-kp-timeStamping, valid at genTime %s, and its genTime, serial, policy and signer key are those of the evidence", hex.EncodeToString(info.SignerKeySHA256[:8]), info.GenTime.UTC().Format(time.RFC3339))
	b.notChecked("no revocation status of the time-stamp certificate was read (no OCSP, no CRL); the time is the authority's word")
}

func (s *Service) checkOTS(src CheckSources, b *itemBuilder, r Row, p anchor.Payload) {
	ev, err := anchor.ParseOTSEvidence(r.Evidence)
	if err != nil {
		b.fail(CodeEvidenceInvalid, "the evidence is not valid OpenTimestamps evidence: %s", clean(err.Error()))
		return
	}
	if ev.Digest != p.DigestHex() {
		b.fail(CodeDigestMismatch, "the digest of the OpenTimestamps evidence is not the digest of the checkpoint")
		return
	}
	res, err := src.OTSCheck(ev, s.now())
	if err != nil {
		b.fail(CodeOTSProof, "%s", clean(err.Error()))
		return
	}
	b.checked("every operation of the %d calendar fragment(s) was recomputed from the digest", len(ev.Calendars))
	switch res.Status {
	case anchor.BitcoinHeaderChecked:
		c := res.Claims[res.Best]
		b.checked("the Bitcoin attestation at height %d sits on merkle root %s, which is the merkle root of the 80-byte block header kept in the evidence; the header meets its own proof of work and its time (%s) fits the submission", c.Height, hex.EncodeToString(c.Root[:8]), c.HeaderTime.UTC().Format(time.RFC3339))
		t := c.HeaderTime.UTC()
		b.it.EvidenceTime = &t
		b.notChecked("that the header is on the best Bitcoin chain: the header came from a source the operator configured, and the server does not talk to Bitcoin; check it against a node of your own (kingres-verify anchors --btc-header)")
		return
	case anchor.BitcoinClaimed:
		c := res.Claims[res.Best]
		b.incomplete(CodeOTSNoHeader, "a calendar claims a Bitcoin attestation at height %d, and it passed every check that needs no block header, but no block header was checked: supply the header of that block to kingres-verify anchors (--btc-header) to finish the check", c.Height)
		b.notChecked("the Bitcoin attestation was not compared with a block header, so no time is established")
		return
	}
	for _, c := range res.Claims {
		if c.Problem != "" {
			b.fail(CodeOTSClaim, "the Bitcoin attestation of %s at height %d is not plausible: %s", clean(c.CalendarURI), c.Height, clean(c.Problem))
		}
	}
	if len(b.found) == 0 {
		b.incomplete(CodeOTSNoAttestation, "no Bitcoin attestation yet: the calendars had not confirmed the digest in a block when the evidence was written (the attestations are pending)")
	}
	b.notChecked("no Bitcoin attestation exists to check; the proof is pending")
}

// readWORM is the default of CheckSources.ReadWORM: the target is built from its row (its credentials are those of the target) and asked.
func (s *Service) readWORM(ctx context.Context, t TargetRow, ev anchor.WORMEvidence) (worm.ReadBack, error) {
	built, err := s.build(t)
	if err != nil {
		return worm.ReadBack{}, &anchor.Error{Target: anchor.KindWORM, Op: "check", Class: anchor.ClassRefused, Code: "no_target", Text: clean(err.Error())}
	}
	wt, ok := built.Target.(*worm.Target)
	if !ok {
		return worm.ReadBack{}, errors.New("the target is not a WORM target")
	}
	return wt.ReadBack(ctx, ev)
}

// tsaRoots is the default of CheckSources.TSARoots: the CA bundle of the target's configuration and its optional signer pin.
func (s *Service) tsaRoots(t TargetRow) (*x509.CertPool, *x509.CertPool, []byte, error) {
	k, err := kindOf(t.Kind)
	if err != nil {
		return nil, nil, nil, err
	}
	cfg, _, err := splitConfig(t.Config)
	if err != nil {
		return nil, nil, nil, err
	}
	norm, info, err := k.Normalize(cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	if info.CABundle == "" {
		return nil, nil, nil, errors.New("the target has no CA bundle")
	}
	pem, err := ReadBundle(info.CABundle)
	if err != nil {
		return nil, nil, nil, err
	}
	roots, inter, err := tsa.ParseBundle(pem)
	if err != nil {
		return nil, nil, nil, err
	}
	c, err := tsa.ParseConfig(norm)
	if err != nil {
		return nil, nil, nil, err
	}
	var pin []byte
	if c.SignerKeySHA256 != "" {
		if pin, err = hex.DecodeString(c.SignerKeySHA256); err != nil {
			return nil, nil, nil, errors.New("the signer pin of the target is not hexadecimal")
		}
	}
	return roots, inter, pin, nil
}
