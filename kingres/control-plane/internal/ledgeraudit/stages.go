// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgeraudit

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerkeys"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerround"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// MaxChunk is the most leaves of stage A that are audited between two saves of the progress, so that a pass that is cut loses at most this much.
const MaxChunk = 20000

// KeySlack is how much earlier than its activation a key may have signed (the clocks of the servers differ a little).
const KeySlack = 5 * time.Minute

func ptr[T any](v T) *T { return &v }

// auditLog advances the audit of one log within the budget. The state is saved after every stage and every chunk, so a pass that is cut or a leader that
// is replaced loses nothing.
func (s *Service) auditLog(ctx context.Context, term scheduler.Term, l ledgerpub.LogRow, st LogState, budget *int64) (LogState, error) {
	w := &logWork{doc: api.LedgerPublicationLogCheck{Origin: l.Origin, Kind: l.Kind, ShardGroupID: l.ShardGroupID, Checked: []string{}, NotChecked: []string{}, Problems: []api.LedgerCheckProblem{}}}
	if len(st.Document) > 0 {
		_ = json.Unmarshal(st.Document, &w.doc)
		// the finding of this cycle so far (the stored finding of the log is the worse of it and the finding of the cycle before, until the log is finished)
		w.finding = w.doc.Finding
		if n := len(w.doc.Problems); w.finding != "" && n > 0 {
			w.detail = w.doc.Problems[n-1].Detail
		}
	}
	save := func() error {
		w.doc.Finding = w.finding
		if rank(w.finding) > rank(st.Finding) {
			st.Finding, st.Detail = w.finding, w.detail
		}
		b, _ := json.Marshal(w.doc)
		st.Document, st.CheckedAt = b, ptr(s.now())
		return s.cfg.Store.SaveLog(ctx, term, st)
	}
	if !st.StageADone {
		if err := s.stageA(ctx, term, &l, &st, w, budget, save); err != nil {
			return st, err
		}
		if !st.StageADone {
			return st, save() // the budget of the pass is used up: the next pass continues
		}
		if w.finding == FindingAltered || w.finding == FindingUnreadable || l.Kind != ledgerpub.KindChain {
			if l.Kind != ledgerpub.KindChain {
				w.notChecked("the leaves of the aggregate against the chain logs: kingres-verify aggregate does that")
			}
			return s.finish(ctx, term, st, w)
		}
		if err := save(); err != nil {
			return st, err
		}
	}
	if *budget <= 0 && st.NextHeight < l.Size {
		return st, nil
	}
	// stage B: the database's own chain, block by block from block 0
	if err := s.stageB(ctx, &l, &st, w, budget, save); err != nil {
		return st, err
	}
	if st.NextHeight >= l.Size || w.stop || w.finding == FindingAltered || w.finding == FindingUnreadable {
		return s.finish(ctx, term, st, w)
	}
	return st, save()
}

// finish ends the audit of a log in this cycle. An altered finding is recorded in the state of the log and stays until an administrator acknowledges it
// (Service.Acknowledge): a later clean, unreadable or behind cycle is recorded beside it and never replaces it.
func (s *Service) finish(ctx context.Context, term scheduler.Term, st LogState, w *logWork) (LogState, error) {
	now := s.now()
	discarded := false
	if w.finding == FindingAltered && st.AlteredDetail == "" {
		// the row of the log has to exist (a first audit that ends in its first step has saved nothing yet); saving never writes a finding, a mark or an epoch
		if err := s.cfg.Store.SaveLog(ctx, term, st); err != nil {
			return st, err
		}
		// the finding is written by a statement of its own that applies only while no acknowledgement came after this pass read the state
		ok, err := s.cfg.Store.RaiseAltered(ctx, term, st.LogID, st.AckEpoch, w.detail, now)
		if err != nil {
			return st, err
		}
		if ok {
			st.AlteredDetail, st.AlteredAt = w.detail, &now
		} else if cur, err := s.cfg.Store.LogStates(ctx, st.Database); err == nil && sameEpoch(cur, st) {
			// not an acknowledgement: a finding is recorded already (a pass that read the state before it was written)
			for _, c := range cur {
				if c.LogID == st.LogID {
					st.AlteredDetail, st.AlteredAt = c.AlteredDetail, c.AlteredAt
				}
			}
		} else {
			w.doc.Problems = append(w.doc.Problems, api.LedgerCheckProblem{Code: "acknowledged_meanwhile", Result: api.CheckIncomplete,
				Detail: "an administrator acknowledged this log while it was being audited, so this finding was not recorded; the next audit starts from the new baseline"})
			// the report says what it is: this log was not found altered by an audit that the acknowledgement overtook, and no alert follows from it
			w.finding, w.detail, discarded = FindingNone, "", true
		}
	}
	switch w.finding {
	case FindingNone:
		w.doc.Result = api.CheckOK
	case FindingAltered:
		w.doc.Result = api.CheckFailed
		s.altered.Add(1)
	case FindingBehind:
		w.doc.Result, _ = api.CheckIncomplete, s.behind.Add(1)
	default:
		w.doc.Result, _ = api.CheckIncomplete, s.unread.Add(1)
	}
	w.doc.Finding = w.finding
	if discarded {
		w.doc.Result = api.CheckIncomplete // an audit that an acknowledgement overtook is not a pass either
	}
	if st.AlteredDetail != "" && w.finding != FindingAltered {
		w.doc.Problems = append(w.doc.Problems, api.LedgerCheckProblem{Code: "altered_unacknowledged", Result: api.CheckFailed,
			Detail: "an earlier audit found the publication altered (" + st.AlteredDetail + ") and no administrator has acknowledged it, so the alert stays"})
		w.doc.Finding, w.doc.Result = FindingAltered, api.CheckFailed
	}
	w.doc.BlocksCompared = st.Compared
	st.Done, st.Finding, st.Detail = true, w.finding, w.detail
	if w.finding == FindingUnreadable {
		st.UnreadableCycles++
	} else {
		st.UnreadableCycles = 0
	}
	b, _ := json.Marshal(w.doc)
	st.Document, st.CheckedAt = b, ptr(now)
	if err := s.cfg.Store.SaveLog(ctx, term, st); err != nil {
		return st, err
	}
	return st, nil
}

// stageA audits the stored publication of a log by itself: the newest checkpoint (its note, its signature, the high-water mark of earlier audits, the older
// stored checkpoints) and then, in chunks that resume where a cut pass stopped, every tile and entry bundle against the root of that checkpoint.
func (s *Service) stageA(ctx context.Context, term scheduler.Term, l *ledgerpub.LogRow, st *LogState, w *logWork, budget *int64, save func() error) error {
	if st.AuditSize == 0 {
		if done, err := s.stageA0(ctx, l, st, w); err != nil || done {
			return err
		}
		if err := save(); err != nil {
			return err
		}
	}
	var fr ledgerlog.Frontier
	if st.AuditPos > 0 {
		var err error
		if fr, err = ledgerlog.ParseFrontier(st.AuditFrontier); err != nil || fr.Size() != uint64(st.AuditPos) { //nolint:gosec // not negative
			st.AuditPos, fr = 0, ledgerlog.Frontier{} // a damaged saved state: the audit of the tiles starts again
		}
	}
	var root ledgerlog.Hash
	copy(root[:], st.AuditRoot)
	tiles := s.cfg.Pub.Tiles(l.ID, 0)
	for st.AuditPos < st.AuditSize && *budget > 0 {
		n := st.AuditSize - st.AuditPos
		if n > MaxChunk {
			n = MaxChunk
		}
		if n > *budget {
			n = *budget
		}
		next, err := ledgerlog.AuditResume(ctx, tiles, uint64(st.AuditSize), root, fr, uint64(st.AuditPos), uint64(st.AuditPos+n)) //nolint:gosec // stored sizes
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if isIntegrity(err) {
				w.note(FindingAltered, "tiles_altered", fmt.Sprintf("the stored tiles of %s do not give the root of the checkpoint of size %d: %s", l.Origin, st.AuditSize, clean(err.Error())))
			} else {
				w.note(FindingUnreadable, "tiles_unreadable", fmt.Sprintf("the stored tiles of %s could not be read: %s", l.Origin, clean(err.Error())))
			}
			st.StageADone = true
			return nil
		}
		fr = next
		st.AuditPos += n
		st.AuditFrontier = fr.Marshal()
		*budget -= n
		if err := save(); err != nil {
			return err
		}
	}
	if st.AuditPos < st.AuditSize {
		return nil
	}
	w.checked("every tile and entry bundle up to size %d was re-read: each entry has the leaf hash of its tile, each tile above hashes the tiles below it, and the root is the root of the checkpoint", st.AuditSize)
	switch {
	case !st.AuditSigned:
		// a checkpoint whose signature does not count must not move the mark: a forged one would make the real publication look rolled back
		w.notChecked("the high-water mark was not raised: no signature that counts was verified on this checkpoint")
	case st.AuditSize >= st.HighSize:
		ok, err := s.cfg.Store.RaiseHigh(ctx, term, st.LogID, st.AckEpoch, st.AuditSize, st.AuditRoot)
		if err != nil {
			return err
		}
		if ok {
			st.HighSize, st.HighRoot = st.AuditSize, st.AuditRoot
		}
	}
	st.AuditFrontier = nil
	st.StageADone = true
	return nil
}

// stageA0 is the part of stage A that is not chunked: it fixes the checkpoint that the chunks audit and makes every check that needs no read of the whole
// tree. It returns done true when stage A has nothing more to do (an empty log, a missing checkpoint, a finding).
func (s *Service) stageA0(ctx context.Context, l *ledgerpub.LogRow, st *LogState, w *logWork) (bool, error) {
	// the checkpoint is read first and the log row after it: the collector appends leaves before the signer stores a checkpoint of them, so a row read
	// after the checkpoint is at least as large as it unless something was deleted. The row of the start of the pass can be older than the checkpoint.
	cp, cperr := s.cfg.Pub.LatestCheckpoint(ctx, l.ID)
	if cperr != nil && !errors.Is(cperr, ledgerpub.ErrNotFound) {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		w.note(FindingUnreadable, "checkpoint_unreadable", "the newest checkpoint of the log could not be read: "+clean(cperr.Error()))
		st.StageADone = true
		return true, nil
	}
	if done, err := s.refresh(ctx, l, w); err != nil || done {
		st.StageADone = true
		return true, err
	}
	if errors.Is(cperr, ledgerpub.ErrNotFound) {
		switch {
		case l.Size == 0 && st.HighSize > 0:
			w.note(FindingAltered, "publication_emptied", fmt.Sprintf("the log %s holds no leaves, and an earlier audit verified a checkpoint of size %d", l.Origin, st.HighSize))
		case l.Size == 0:
			w.checked("the log is empty (size 0): there is nothing stored to re-read")
		case st.HighSize > 0:
			w.note(FindingAltered, "checkpoint_missing", fmt.Sprintf("no checkpoint of %s is stored, and an earlier audit verified one of size %d", l.Origin, st.HighSize))
		default:
			w.note(FindingBehind, "no_checkpoint", fmt.Sprintf("the log %s has %d leaves and no signed checkpoint yet", l.Origin, l.Size))
		}
		st.StageADone = true
		return true, nil
	}
	w.doc.CheckedSize = cp.Size
	switch {
	case cp.Size > l.Size:
		w.note(FindingAltered, "checkpoint_ahead", fmt.Sprintf("the checkpoint of %s has size %d and the log has %d leaves (read after the checkpoint)", l.Origin, cp.Size, l.Size))
	case cp.Size < st.HighSize:
		w.note(FindingAltered, "publication_rolled_back", fmt.Sprintf("the newest checkpoint of %s has size %d, and an earlier audit verified one of size %d: the publication was rolled back", l.Origin, cp.Size, st.HighSize))
	case cp.Size == st.HighSize && st.HighSize > 0 && !bytes.Equal(cp.Root, st.HighRoot):
		w.note(FindingAltered, "checkpoint_root_changed", fmt.Sprintf("the checkpoint of %s at size %d has another root than the one an earlier audit verified", l.Origin, cp.Size))
	}
	if w.finding == FindingAltered {
		st.StageADone = true
		return true, nil
	}
	n, err := ledgerlog.ParseNote(cp.Note)
	var c ledgerlog.Checkpoint
	if err == nil {
		c, err = ledgerlog.ParseCheckpoint(n.Text)
	}
	if err != nil || c.Origin != l.Origin || int64(c.Size) != cp.Size || !bytes.Equal(c.Root[:], cp.Root) { //nolint:gosec // a parsed size
		w.note(FindingAltered, "checkpoint_note_mismatch", fmt.Sprintf("the stored note of %s does not say the origin, the size and the root that are stored for size %d", l.Origin, cp.Size))
		st.StageADone = true
		return true, nil
	}
	w.checked("the stored note of the checkpoint of size %d says the origin, the size and the root that are stored", cp.Size)
	st.AuditSigned = s.signature(ctx, *l, cp, w)
	if w.finding == FindingAltered || w.finding == FindingUnreadable {
		st.StageADone = true
		return true, nil
	}
	if done, err := s.olderCheckpoints(ctx, *l, cp, st, w); err != nil || done {
		st.StageADone = true
		return true, err
	}
	st.AuditSize, st.AuditRoot, st.AuditPos, st.AuditFrontier = cp.Size, append([]byte(nil), cp.Root...), 0, ledgerlog.Frontier{}.Marshal()
	return false, nil
}

// olderCheckpoints compares the roots that the tiles give for the sizes of the earlier stored checkpoints, and for the size an earlier audit verified,
// with the stored roots: history is only appended to, so the tree of a larger size contains each of them.
func (s *Service) olderCheckpoints(ctx context.Context, l ledgerpub.LogRow, cp ledgerpub.Checkpoint, st *LogState, w *logWork) (bool, error) {
	tiles := s.cfg.Pub.Tiles(l.ID, 0)
	older, err := s.cfg.Pub.Checkpoints(ctx, l.ID, cp.Size, MaxOlderCheckpoints)
	if err != nil {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		w.note(FindingUnreadable, "checkpoint_unreadable", "the older checkpoints of the log could not be read: "+clean(err.Error()))
		return true, nil
	}
	type sized struct {
		size int64
		root []byte
		what string
	}
	var list []sized
	for _, o := range older {
		if o.Size > 0 && o.Size < cp.Size {
			list = append(list, sized{o.Size, o.Root, "the stored checkpoint of size %d has another root than the tiles give for that size"})
		}
	}
	if st.HighSize > 0 && st.HighSize < cp.Size {
		list = append(list, sized{st.HighSize, st.HighRoot, "the checkpoint of size %d that an earlier audit verified has another root than the tiles give for that size now: the history was rewritten"})
	}
	for _, o := range list {
		r, err := ledgerlog.NewReader(ctx, tiles, uint64(o.size)) //nolint:gosec // a stored size
		var got ledgerlog.Hash
		if err == nil {
			got, err = r.Root()
		}
		switch {
		case err != nil && ctx.Err() != nil:
			return true, ctx.Err()
		case err != nil && !isIntegrity(err):
			w.note(FindingUnreadable, "tiles_unreadable", fmt.Sprintf("the tiles for the checkpoint of size %d could not be read: %s", o.size, clean(err.Error())))
			return true, nil
		case err != nil || !bytes.Equal(got[:], o.root):
			w.note(FindingAltered, "older_checkpoint_mismatch", fmt.Sprintf(o.what, o.size))
			return true, nil
		}
	}
	if len(list) > 0 {
		w.checked("%d earlier checkpoint(s) (stored ones and the one an earlier audit verified) have the root that the tiles give for their size", len(list))
	}
	return false, nil
}

// counts tells whether a signature of a key counts for a checkpoint of this size signed at this time: the key was not revoked, was active by then and is
// not retired below the size.
func counts(k ledgerkeys.TrustKey, size int64, signedAt time.Time) bool {
	if k.Revoked {
		return false
	}
	if k.MaxTreeSize != nil && uint64(size) > *k.MaxTreeSize { //nolint:gosec // a stored size
		return false
	}
	return k.NotBefore == nil || !signedAt.Before(k.NotBefore.Add(-KeySlack))
}

// signature checks the signature of the newest checkpoint under the keys of the cluster. No key set, or no key that counts, is never a pass.
func (s *Service) signature(ctx context.Context, l ledgerpub.LogRow, cp ledgerpub.Checkpoint, w *logWork) bool {
	if s.cfg.Keys == nil {
		w.note(FindingUnreadable, "keys_unreadable", "the signature of the checkpoint was not verified: no key set is available to this audit")
		return false
	}
	keys, err := s.cfg.Keys(ctx)
	if err != nil || len(keys) == 0 {
		w.note(FindingUnreadable, "keys_unreadable", "the signature of the checkpoint was not verified: the key set could not be read")
		return false
	}
	pubs := make([]ed25519.PublicKey, 0, len(keys))
	for _, k := range keys {
		pubs = append(pubs, k.Public)
	}
	_, signers, err := ledgerlog.VerifyCheckpoint(cp.Note, l.Origin, pubs...)
	if err != nil {
		w.note(FindingAltered, "checkpoint_signature_invalid", fmt.Sprintf("the note of the checkpoint of size %d of %s is not signed by a key of the cluster's key set: %s", cp.Size, l.Origin, clean(err.Error())))
		return false
	}
	for _, sg := range signers {
		for _, k := range keys {
			if bytes.Equal(k.Public, sg) && counts(k, cp.Size, cp.SignedAt) {
				w.checked("the checkpoint of size %d is signed by a key of the cluster's key set that was not revoked and was active when it was signed", cp.Size)
				return true
			}
		}
	}
	w.note(FindingBehind, "checkpoint_signature_not_trusted", fmt.Sprintf("the checkpoint of size %d of %s is signed only by keys that do not count for it (revoked, not yet active when it was signed, or retired below its size): it has to be signed again by a key that counts", cp.Size, l.Origin))
	return false
}

// stageB compares the blocks of the database's own chain with the published leaves, from where the last pass stopped.
func (s *Service) stageB(ctx context.Context, l *ledgerpub.LogRow, st *LogState, w *logWork, budget *int64, save func() error) error {
	// the size and the state of the log are read again here, at the time of the comparisons: the row of the start of the pass may be older than the leaves
	// that the collector has appended since
	if done, err := s.refresh(ctx, l, w); err != nil || done {
		return err
	}
	if l.State != ledgerpub.StateActive {
		w.notChecked("the blocks of the database: the log is %s, and a stopped log is reported by its own alert (ledgerChainDiverged)", l.State)
		w.stop = true
		return nil
	}
	if l.ShardGroupID == nil {
		w.notChecked("the blocks of the database: the log names no shard group")
		w.stop = true
		return nil
	}
	published := l.Size
	if st.NextHeight > published || published < st.HighSize {
		w.note(FindingAltered, "publication_shrunk", fmt.Sprintf("the log %s has %d leaves; an audit has already compared %d blocks of it and verified a checkpoint of size %d", l.Origin, published, st.NextHeight, st.HighSize))
		return nil
	}
	group, err := s.groupOf(ctx, *l)
	if err != nil {
		w.note(FindingUnreadable, "group_unreadable", clean(err.Error()))
		return nil
	}
	head, err := s.cfg.Source.Read(ctx, group, ledgerround.ReadRequest{Op: ledgerround.OpHead, Database: l.Database})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		w.note(FindingUnreadable, "group_unreadable", fmt.Sprintf("shard group %d could not be read: %s", group.ID, clean(err.Error())))
		return nil
	}
	if head.Empty {
		if published > 0 {
			w.note(FindingAltered, "chain_rolled_back", fmt.Sprintf("the ledger of shard group %d has no block, and %d blocks were published (a restore of an older state, or a lost tail)", group.ID, published))
		}
		return nil
	}
	if chain, err := hex.DecodeString(head.ChainID); err != nil || !bytes.Equal(chain, l.ChainID) {
		w.note(FindingAltered, "chain_replaced", fmt.Sprintf("shard group %d answers another chain than the one published for it", group.ID))
		return nil
	}
	headLen := head.Height + 1
	if headLen < published {
		w.note(FindingAltered, "chain_rolled_back", fmt.Sprintf("the head of the chain of shard group %d is block %d, below the %d blocks that were published (a restore of an older state, or a lost tail)", group.ID, head.Height, published))
		return nil
	}
	if headLen > published && st.NextHeight == 0 {
		s.behindCheck(ctx, *l, headLen, w)
	}
	r, err := ledgerlog.NewReader(ctx, s.cfg.Pub.Tiles(l.ID, 0), uint64(published)) //nolint:gosec // a stored size
	if err != nil {
		w.note(FindingUnreadable, "tiles_unreadable", clean(err.Error()))
		return nil
	}
	for st.NextHeight < published && *budget > 0 {
		n := int64(ledgerround.MaxEntries)
		if rest := published - st.NextHeight; rest < n {
			n = rest
		}
		if *budget < n {
			n = *budget
		}
		resp, err := s.cfg.Source.Read(ctx, group, ledgerround.ReadRequest{Op: ledgerround.OpEntries, Database: l.Database, From: st.NextHeight, Max: int(n)})
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			w.note(FindingUnreadable, "group_unreadable", fmt.Sprintf("the blocks %d to %d of shard group %d could not be read: %s", st.NextHeight, st.NextHeight+n-1, group.ID, clean(err.Error())))
			return nil
		}
		if len(resp.Entries) == 0 || int64(len(resp.Entries)) > n {
			w.note(FindingUnreadable, "group_unreadable", fmt.Sprintf("shard group %d returned %d blocks at height %d, %d were asked for", group.ID, len(resp.Entries), st.NextHeight, n))
			return nil
		}
		for i, e := range resp.Entries {
			idx := st.NextHeight + int64(i)
			if e.Height != idx {
				w.note(FindingAltered, "block_mismatch", fmt.Sprintf("block %d was returned where block %d was asked for", e.Height, idx))
				return nil
			}
			pub, err := r.Entry(uint64(idx)) //nolint:gosec // not negative
			switch {
			case err != nil && ctx.Err() != nil:
				return ctx.Err()
			case err != nil && !isIntegrity(err):
				w.note(FindingUnreadable, "tiles_unreadable", clean(err.Error()))
				return nil
			case err != nil || !bytes.Equal(pub, e.Entry):
				w.note(FindingAltered, "block_mismatch", fmt.Sprintf("block %d of shard group %d is not what was published at that height (%s)", idx, group.ID, l.Origin))
				return nil
			}
		}
		st.NextHeight += int64(len(resp.Entries))
		st.Compared += int64(len(resp.Entries))
		*budget -= int64(len(resp.Entries))
		w.doc.BlocksCompared = st.Compared
		if err := save(); err != nil {
			return err
		}
	}
	if st.NextHeight >= published {
		w.checked("blocks 0 to %d of shard group %d (%d blocks, the log had %d leaves when this stage ended) were read from the database and each is, byte for byte, the leaf that was published at its height", published-1, group.ID, st.Compared, published)
		w.notChecked("blocks after %d, which were written after the audit read the head", published-1)
		if st.AuditSize > 0 && published > st.AuditSize {
			w.notChecked("the leaves %d to %d are covered by no signed checkpoint: they were compared with the database and with the leaf hash of their tile only", st.AuditSize, published-1)
		}
	}
	return nil
}

// behindCheck notes that the publication is behind: the head of the database has advanced and the newest checkpoint is older than BehindFactor intervals.
func (s *Service) behindCheck(ctx context.Context, l ledgerpub.LogRow, headLen int64, w *logWork) {
	iv := time.Minute
	if s.cfg.PublishInterval != nil {
		if d, err := s.cfg.PublishInterval(ctx); err == nil && d > 0 {
			iv = d
		}
	}
	cp, err := s.cfg.Pub.LatestCheckpoint(ctx, l.ID)
	switch {
	case errors.Is(err, ledgerpub.ErrNotFound):
		w.note(FindingBehind, "no_checkpoint", fmt.Sprintf("the database has %d blocks and %d are published, and no checkpoint is stored", headLen, l.Size))
		return
	case err != nil:
		w.note(FindingUnreadable, "checkpoint_unreadable", "the newest checkpoint of the log could not be read: "+clean(err.Error()))
		return
	}
	if age := s.now().Sub(cp.SignedAt); age > BehindFactor*iv {
		w.note(FindingBehind, "publication_behind", fmt.Sprintf("the database has %d blocks and %d are published; the newest checkpoint was signed %s ago", headLen, l.Size, age.Round(time.Second)))
	}
}

// refresh reads the row of the log again and replaces l by it: the comparisons of sizes are made against a row read after the checkpoint (or at the time of
// the comparison), never against the one read at the start of the pass, which the collector may have outgrown since.
func (s *Service) refresh(ctx context.Context, l *ledgerpub.LogRow, w *logWork) (bool, error) {
	rows, err := s.cfg.Pub.Logs(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		w.note(FindingUnreadable, "log_unreadable", "the row of the log could not be read again: "+clean(err.Error()))
		return true, nil
	}
	for _, r := range rows {
		if r.ID == l.ID {
			*l = r
			return false, nil
		}
	}
	w.note(FindingUnreadable, "log_unreadable", "the row of the log is gone while it is being audited; the next pass decides whether that is an alteration")
	return true, nil
}

// sameEpoch tells whether the stored state of the log of st has the epoch that st was read with (no acknowledgement came since).
func sameEpoch(stored []LogState, st LogState) bool {
	for _, c := range stored {
		if c.LogID == st.LogID {
			return c.AckEpoch == st.AckEpoch
		}
	}
	return false
}
