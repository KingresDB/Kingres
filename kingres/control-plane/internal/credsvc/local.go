// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credsvc

import (
	"context"
	"errors"
	"os"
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
	Events     Events
	// BackupRoots are the paths that the product's file backup names, for the key-location check.
	BackupRoots []string

	mu         sync.Mutex
	mismatches map[string]bool
	uses       map[secretstore.Kind]int64
	lastUse    map[string]time.Time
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
		rec, ok, rerr := l.Records.Get(ctx, w.ID)
		if rerr == nil {
			switch {
			case !ok || rec.Deleted:
				return refuse("no_record", ErrNoRecord)
			case rec.Kind != w.Kind || rec.BindingDigest != secretstore.BindingDigest(w.Binding):
				return refuse("binding_not_record", ErrBindingNotRecord)
			}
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

// Promote makes the staged slot of the generation the active one (idempotent).
func (l *Local) Promote(_ context.Context, id string, gen int64) error {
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

// Forget removes the slots of a secret that this server must no longer hold (it left the audience, or a file cannot be opened and is to be pushed again), without a
// tombstone. The key is not touched.
func (l *Local) Forget(_ context.Context, id string) error { return l.Store.MoveAside(id) }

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
	return nil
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
	l.mu.Lock()
	for id := range l.mismatches {
		out.Mismatches = append(out.Mismatches, id)
	}
	l.mismatches = nil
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
			l.mismatches = map[string]bool{}
		}
		l.mismatches[id] = true
		l.mu.Unlock()
		l.ev().BindingMismatch(id, kind)
	case errors.Is(err, secretstore.ErrUnreadable) || errors.Is(err, secretstore.ErrKeyLost):
		l.ev().Unreadable(id, kind)
	}
	return d, err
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
