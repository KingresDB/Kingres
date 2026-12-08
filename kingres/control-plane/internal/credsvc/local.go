// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credsvc

import (
	"context"
	"errors"
	"os"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// Events is where a server reports what its users and its receiver notice. Every method gets ids and kinds only.
type Events interface {
	// PushRefused: a put was refused by the receiver (design 7.2, `secret.pushRefused`); reason is a fixed code.
	PushRefused(id string, kind secretstore.Kind, reason string)
	// BindingMismatch: a user compared the binding of the file with what it was about to do and refused (`secret.bindingMismatch`).
	BindingMismatch(id string, kind secretstore.Kind)
	// Unreadable: a user could not open the file (`secret.unreadable`).
	Unreadable(id string, kind secretstore.Kind)
}

type noEvents struct{}

func (noEvents) PushRefused(string, secretstore.Kind, string) {}
func (noEvents) BindingMismatch(string, secretstore.Kind)     {}
func (noEvents) Unreadable(string, secretstore.Kind)          {}

// Local is the part of the store that runs on every server: it answers the calls of the leader, and it is the one way for a user on this server to open a secret.
// The caller of the receiving calls (Put, Promote, ...) has been checked by the transport: the internal API accepts them from the current manager leader only, with
// the fence of a live task run (V-S1, internalapi.Calls and fenceRequired).
type Local struct {
	Store    *secretstore.Store
	ServerID string
	// Records lets the receiver compare a pushed binding with the record when the system database can be read (design 7.2 (d)); nil or an error means it is not
	// reachable and the other checks stand alone.
	Records RecordReader
	// InMapGroup tells whether this server hosts an instance of the map group (the audience of the transfer kinds); nil means every server is in it.
	InMapGroup func(ctx context.Context) bool
	// RecordWait is how long a put waits for the record to appear on this server's copy of the system database (a standby that applies the leader's write a moment after the
	// leader pushes): zero is 3 seconds, a negative value does not wait. Only a record that is not there yet is waited for; a record of another kind or binding is refused at once.
	RecordWait time.Duration
	Events     Events
	// BackupRoots are the paths that the product's file backup names, for the key-location check.
	BackupRoots []string

	mu         sync.Mutex
	mismatches map[string]time.Time
	lastEvent  map[string]time.Time
	// Now is the clock (default time.Now).
	Now     func() time.Time
	uses    map[secretstore.Kind]int64
	lastUse map[string]time.Time
}

func (l *Local) ev() Events {
	if l.Events == nil {
		return noEvents{}
	}
	return l.Events
}

// Put writes a slot sent by the leader. It refuses a kind whose gate is closed, a binding that is not the canonical form of its kind, a document that does not fit,
// a server outside the audience, and, when the record is readable, a secret without a record, of another kind or with another binding.
func (l *Local) Put(ctx context.Context, w PutWire) (Ack, error) {
	refuse := func(code string, err error) (Ack, error) {
		l.ev().PushRefused(w.ID, w.Kind, code)
		return Ack{}, err
	}
	if !secretstore.ValidKind(w.Kind) || !secretstore.ValidID(w.ID) {
		return refuse("bad_request", secretstore.ErrBadTuple)
	}
	if !tokenRE.MatchString(w.Token) {
		return refuse("bad_token", ErrBadToken)
	}
	if !secretstore.KindAvailable(w.Kind) {
		return refuse("kind_unavailable", ErrKindUnavailable)
	}
	if secretstore.AudienceOf(w.Kind) == secretstore.AudienceMapGroup && l.InMapGroup != nil && !l.InMapGroup(ctx) {
		return refuse("not_in_audience", ErrNotInAudience)
	}
	b, err := secretstore.ParseBinding(w.Kind, w.Binding)
	if err != nil {
		return refuse("bad_binding", err)
	}
	if l.Records != nil {
		// The record is the check of a pushed slot (design 7.2 (d)): when it cannot be read the push is refused, not let through. The leader writes the record
		// before it pushes, and a leader that can write it can be read by the servers; a server whose database is down is brought level by the next pass.
		rec, ok, rerr := l.getRecordWaiting(ctx, w.ID)
		switch {
		case errors.Is(rerr, ErrRecordsNotHosted):
			// the other checks stand: the leader's fence, the audience, the kind, the binding, the generation
		case rerr != nil:
			return refuse("records_unreadable", ErrRecordsUnreadable)
		case rerr == nil && (!ok || rec.Deleted):
			return refuse("no_record", ErrNoRecord)
		case rec.Kind != w.Kind || rec.BindingDigest != secretstore.BindingDigest(w.Binding):
			return refuse("binding_not_record", ErrBindingNotRecord)
		}
	}
	f := secretstore.Fields{}
	for n, v := range w.Fields {
		f[n] = v.secret()
	}
	defer f.Wipe()
	if err := l.Store.Put(secretstore.PutRequest{ID: w.ID, Kind: w.Kind, Slot: w.Slot, Gen: w.Gen, Binding: b, Fields: f, Token: w.Token}); err != nil {
		return refuse("store_refused", err)
	}
	return Ack{ServerID: l.ServerID, Gen: w.Gen, Token: w.Token}, nil
}

// getRecordWaiting reads the record of a pushed secret. The leader writes the record and pushes at once, and a server that reads the system database from a standby sees
// the record a few milliseconds later, so a record that is not there is read again for a short time (RecordWait) before the push is refused as having no record; every
// other answer (an error, a deleted record) is returned at once.
func (l *Local) getRecordWaiting(ctx context.Context, id string) (Record, bool, error) {
	return l.getRecordUntil(ctx, id, nil)
}

// getRecordUntil is getRecordWaiting with a second case that is waited for: when stale is not nil and says that the record that was read is not yet the one the caller
// needs (a lagging standby that has not replayed the leader's last update, for example the staged generation), it is read again for the same bounded time. A deleted
// record is never waited for. After the wait the last record read is returned, and the caller refuses on it.
func (l *Local) getRecordUntil(ctx context.Context, id string, stale func(Record) bool) (Record, bool, error) {
	wait := l.RecordWait
	if wait == 0 {
		wait = 3 * time.Second
	}
	end := time.Now().Add(wait)
	for {
		rec, ok, err := l.Records.Get(ctx, id)
		if err != nil || (ok && (rec.Deleted || stale == nil || !stale(rec))) || wait < 0 || !time.Now().Before(end) {
			return rec, ok, err
		}
		select {
		case <-ctx.Done():
			return rec, ok, err
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Promote makes the staged slot of the generation the active one (idempotent).
func (l *Local) Promote(ctx context.Context, id string, gen int64) error {
	if l.Records != nil {
		// the standby may not have replayed the stage yet: the same bounded wait as Put, for a missing record and for a generation that is not seen yet
		rec, ok, err := l.getRecordUntil(ctx, id, func(r Record) bool { return r.StagedGen != gen && r.ActiveGen != gen })
		switch {
		case errors.Is(err, ErrRecordsNotHosted):
		case err != nil:
			l.ev().PushRefused(id, "", "records_unreadable")
			return ErrRecordsUnreadable
		case err == nil && (!ok || rec.Deleted):
			l.ev().PushRefused(id, "", "no_record")
			return ErrNoRecord
		case err == nil && rec.StagedGen != gen && rec.ActiveGen != gen:
			l.ev().PushRefused(id, rec.Kind, "generation_not_record")
			return ErrNothingStaged
		}
	}
	return l.Store.Promote(id, gen)
}

// Discard drops a staged generation.
func (l *Local) Discard(_ context.Context, id string, gen int64) error {
	err := l.Store.Discard(id, gen)
	if errors.Is(err, secretstore.ErrNothingStaged) {
		return nil
	}
	return err
}

// Delete removes both slots and writes the tombstone.
func (l *Local) Delete(_ context.Context, id string, gen int64) error { return l.Store.Delete(id, gen) }

// Forget unlinks (it does not move aside) the slots of a secret that this server must no longer hold (it left the audience, or a file cannot be opened and is to be pushed again) and every
// aside copy of it, without a tombstone. The key is not touched.
func (l *Local) Forget(_ context.Context, id string) error { return l.Store.RemoveSlots(id) }

// Wipe removes the whole store of this server, files and key, when the server is removed or leaves the cluster (design 8.2). A key from an external provider is
// the administrator's and is not touched.
func (l *Local) Wipe(_ context.Context) error { return l.Store.WipeAll() }

// Start is the work of a server at start: the stale temp files are removed (design 6.1), and a key that is lost beside sealed files moves them aside so that the
// leader can push them again (the one explicit step, design 5.4; the key is never regenerated over the files before this).
func (l *Local) Start(_ context.Context) error {
	if err := l.Store.RemoveStaleTemps(); err != nil {
		return err
	}
	// a file that is wider than 0600 is made 0600 before anything is read from it (design 6.7); the alert of the check says it was found
	for _, f := range l.Store.CheckSurroundings(secretstore.SurroundOptions{}) {
		if f.Code == secretstore.FindFileMode {
			_ = os.Chmod(f.Path, 0o600)
		}
	}
	if l.Store.KeyLost() {
		return l.Store.MoveAside("")
	}
	// the key is here: files that an earlier start moved aside while it was away come back when it opens them
	_, err := l.Store.RestoreAside()
	return err
}

// Report is the state of this server: one entry per secret it has a file or a tombstone of, the mismatches since the last report, and the findings of the check of
// its surroundings. No value.
func (l *Local) Report(_ context.Context) (ServerReport, error) {
	out := ServerReport{ServerID: l.ServerID}
	for _, id := range l.Store.IDs() {
		r, err := l.Store.Report(id)
		if err != nil {
			continue
		}
		out.Reports = append(out.Reports, r)
	}
	sort.Slice(out.Reports, func(i, j int) bool { return out.Reports[i].ID < out.Reports[j].ID })
	// A refused use stays in the report for mismatchHold, however many reads of the state there are in between (List, Get and Activate also read it); the alert of
	// the reconcile clears itself when no use was refused for that long.
	l.mu.Lock()
	for id, at := range l.mismatches {
		if l.now().Sub(at) <= mismatchHold {
			out.Mismatches = append(out.Mismatches, id)
		} else {
			delete(l.mismatches, id)
		}
	}
	l.mu.Unlock()
	sort.Strings(out.Mismatches)
	out.Findings = l.Store.CheckSurroundings(secretstore.SurroundOptions{BackupRoots: l.BackupRoots})
	if err := l.Store.KeyState(); err != nil {
		out.KeyError = "unreadable"
	}
	return out, nil
}

// Open is the read of a user of a secret on this server (the archive helper, the transfer code): the binding of the file is compared with the binding of what the
// user is about to do, at this moment, from the file (design 6.3). A mismatch is refused, remembered for the report and the alert, and returned without a value.
func (l *Local) Open(id string, kind secretstore.Kind, want secretstore.Binding) (secretstore.Doc, error) {
	d, err := l.Store.OpenActive(id, kind, want)
	switch {
	case err == nil:
		l.mu.Lock()
		if l.uses == nil {
			l.uses, l.lastUse = map[secretstore.Kind]int64{}, map[string]time.Time{}
		}
		l.uses[kind]++
		l.lastUse[id] = time.Now()
		l.mu.Unlock()
	case errors.Is(err, secretstore.ErrBindingMismatch):
		l.mu.Lock()
		if l.mismatches == nil {
			l.mismatches = map[string]time.Time{}
		}
		l.mismatches[id] = l.now()
		l.mu.Unlock()
		if l.audible("m:" + id) {
			l.ev().BindingMismatch(id, kind)
		}
	case errors.Is(err, secretstore.ErrUnreadable) || errors.Is(err, secretstore.ErrKeyLost):
		if l.audible("u:" + id) {
			l.ev().Unreadable(id, kind)
		}
	}
	return d, err
}

// mismatchHold is how long a refused use stays in the report of this server.
const mismatchHold = 10 * time.Minute

// auditGap is the shortest time between two audit entries of the same refusal of the same secret: a helper that retries every second must not fill the log.
const auditGap = time.Minute

var tokenRE = regexp.MustCompile("^[0-9a-f]{1,64}$")

func (l *Local) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// audible says whether a refusal of this kind for this secret may be audited now.
func (l *Local) audible(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lastEvent == nil {
		l.lastEvent = map[string]time.Time{}
	}
	if at, ok := l.lastEvent[key]; ok && l.now().Sub(at) < auditGap {
		return false
	}
	l.lastEvent[key] = l.now()
	return true
}

// Uses is the number of successful opens by kind since the start (the metric kingres_secret_uses_total{kind}); LastUse is the time of the last one by id.
func (l *Local) Uses() map[secretstore.Kind]int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[secretstore.Kind]int64{}
	for k, v := range l.uses {
		out[k] = v
	}
	return out
}

// LastUse is the time of the last successful open of a secret on this server.
func (l *Local) LastUse(id string) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lastUse[id]
}

// slotOf reads a slot of this server for the leader to push (the leader's own file is the source of every push).
func (l *Local) slotOf(id, slot string) (secretstore.Doc, error) { return l.Store.OpenSlot(id, slot) }

func wireOf(d secretstore.Doc, slot string) PutWire {
	w := PutWire{ID: d.ID, Kind: d.Kind, Slot: slot, Gen: d.Gen, Binding: d.Binding, Token: d.Token, Fields: map[string]WireSecret{}}
	for n, v := range d.Fields {
		w.Fields[n] = WireSecret(append([]byte(nil), v.Bytes()...))
	}
	return w
}

func wipeWire(w PutWire) {
	for _, v := range w.Fields {
		for i := range v {
			v[i] = 0
		}
	}
}

var _ Node = (*Local)(nil)
