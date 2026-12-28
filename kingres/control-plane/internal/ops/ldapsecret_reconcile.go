// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// The loops that run on every server (not only on the leader): the reconcile of the sealed store against the records (design 4.3a A.3 (f), A.4, A.5) and the
// re-check of the TLS setting of the LDAP client library (A.9).

// ReconcileSecrets brings the store of this server up to date by generation: a server that joined or came back fetches the slots it lacks from a holder (both of
// them, so that a server added between the stage and the activation does not end without an active password), promotes a staged slot whose generation the record
// says is active (the catch-up promotion, without a new call), removes what a deletion removed (the tombstone by generation), and replaces a file that cannot be
// opened by a fetch of the same secret (the old file is moved aside first). It never invents a secret and never regenerates a lost key silently. When something
// changed the access rules are rendered again. It reports whether anything changed.
func (o *Ops) ReconcileSecrets(ctx context.Context) (bool, error) {
	if !secretstore.StoredPasswordAvailable() {
		return false, nil // held out of the release: there is nothing to bring up to date (secretstore/gate.go)
	}
	if o.SecretStore == nil {
		return false, nil
	}
	recs, err := o.secretRecs().list(ctx)
	if err != nil {
		return false, err // without the record nothing is compared, and the files on disk stay in force
	}
	changed := false
	if o.SecretStore.KeyLost() {
		if ok := o.recoverLostKey(ctx, recs); ok {
			changed = true
		}
	}
	for _, rec := range recs {
		c, err := o.reconcileOne(ctx, rec)
		if err != nil {
			o.Log.Warn("a stored bind password could not be brought up to date", "reference", rec.ID, "error", err.Error())
		}
		changed = changed || c
	}
	if changed {
		if err := o.renderRulesLocal(ctx); err != nil {
			o.Log.Warn("the access rules could not be rendered after the stored bind passwords changed", "error", err.Error())
		}
	}
	return changed, nil
}

// holders are the other servers, in order.
func (o *Ops) secretHolders(ctx context.Context) []string {
	m := o.secretMembers(ctx)
	if len(m) > 0 {
		return m[1:]
	}
	return nil
}

// fetchSlot asks the holders in turn for a slot of the reference and takes the first one that belongs to the record (the digest of its tuple is the record's and
// its generation is at least the wanted one).
func (o *Ops) fetchSlot(ctx context.Context, rec secretRecord, kind string, atLeast int64) (SecretWire, bool) {
	for _, h := range o.secretHolders(ctx) {
		w, err := o.secretNodeOf(h).Fetch(ctx, rec.ID, kind)
		if err != nil {
			continue
		}
		c, err := w.Tuple.Canonical()
		if err != nil || secretstore.TupleDigest(c) != rec.TupleDigest || w.Gen < atLeast || w.ID != rec.ID || w.Kind != kind {
			continue
		}
		return w, true
	}
	return SecretWire{}, false
}

func (o *Ops) reconcileOne(ctx context.Context, rec secretRecord) (bool, error) {
	st, err := o.SecretStateLocal(rec.ID)
	if err != nil {
		return false, err
	}
	if rec.Deleted {
		if st.ActiveGen != 0 || st.StagedGen != 0 || st.TombstoneGen < rec.TombstoneGen {
			return true, o.SecretDeleteLocal(rec.ID, rec.TombstoneGen)
		}
		return false, nil
	}
	changed := false
	// a file that cannot be opened: fetch the secret again, then move the old files aside (a name that the cleanup removes) and install what was fetched
	if st.ActiveGen < 0 || st.StagedGen < 0 {
		var got []SecretWire
		if rec.ActiveGen > 0 {
			if w, ok := o.fetchSlot(ctx, rec, secretstore.KindActive, rec.ActiveGen); ok {
				got = append(got, w)
			}
		}
		if rec.StagedGen > 0 {
			if w, ok := o.fetchSlot(ctx, rec, secretstore.KindStaged, rec.StagedGen); ok {
				got = append(got, w)
			}
		}
		if len(got) == 0 {
			return false, errors.New("the file cannot be opened and no other server could give the secret")
		}
		if err := o.SecretStore.MoveAside(rec.ID); err != nil {
			return false, err
		}
		for _, w := range got {
			if err := o.SecretInstallLocal(w); err != nil {
				return true, err
			}
		}
		changed = true
		if st, err = o.SecretStateLocal(rec.ID); err != nil {
			return changed, err
		}
	}
	// the catch-up promotion: the record says that the generation this server holds staged is the active one
	if rec.ActiveGen > 0 && st.StagedGen == rec.ActiveGen && st.ActiveGen < rec.ActiveGen && st.StagedTupleDigest == rec.TupleDigest {
		if err := o.SecretPromoteLocal(rec.ID, rec.ActiveGen); err != nil {
			return changed, err
		}
		changed = true
		if st, err = o.SecretStateLocal(rec.ID); err != nil {
			return changed, err
		}
	}
	if rec.ActiveGen > 0 && (st.ActiveGen < rec.ActiveGen || (st.ActiveGen == rec.ActiveGen && st.ActiveTupleDigest != rec.TupleDigest)) {
		w, ok := o.fetchSlot(ctx, rec, secretstore.KindActive, rec.ActiveGen)
		if !ok {
			return changed, errors.New("no other server could give the active generation")
		}
		if err := o.SecretInstallLocal(w); err != nil {
			return changed, err
		}
		changed = true
		if st, err = o.SecretStateLocal(rec.ID); err != nil {
			return changed, err
		}
	}
	// the staged slot, for a server that joined between the stage and the activation
	if rec.StagedGen > 0 && st.StagedGen < rec.StagedGen && st.ActiveGen < rec.StagedGen {
		if w, ok := o.fetchSlot(ctx, rec, secretstore.KindStaged, rec.StagedGen); ok {
			if err := o.SecretInstallLocal(w); err != nil {
				return changed, err
			}
			changed = true
		}
	}
	return changed, nil
}

// recoverLostKey: the key is missing and sealed files exist. The slots are fetched from the holders first; only when every secret of the records has been fetched
// are the old files moved aside and the slots installed under a new key (design 4.3a A.1). Otherwise nothing is touched and the server reports itself stale.
func (o *Ops) recoverLostKey(ctx context.Context, recs []secretRecord) bool {
	var got []SecretWire
	for _, rec := range recs {
		if rec.Deleted {
			continue
		}
		if rec.ActiveGen > 0 {
			w, ok := o.fetchSlot(ctx, rec, secretstore.KindActive, rec.ActiveGen)
			if !ok {
				return false
			}
			got = append(got, w)
		}
		if rec.StagedGen > 0 {
			if w, ok := o.fetchSlot(ctx, rec, secretstore.KindStaged, rec.StagedGen); ok {
				got = append(got, w)
			}
		}
	}
	if len(got) == 0 {
		return false
	}
	if err := o.SecretStore.MoveAside(""); err != nil {
		return false
	}
	for _, w := range got {
		if err := o.SecretInstallLocal(w); err != nil {
			o.Log.Warn("a fetched secret could not be installed under the new key", "reference", w.ID)
		}
	}
	return true
}

// renderRulesLocal writes the stored rules to this server again (the one function of every render) and reloads.
func (o *Ops) renderRulesLocal(ctx context.Context) error {
	cur, err := o.currentRules(ctx)
	if err != nil {
		return err
	}
	g := o.ruleGuard()
	if g == nil {
		return errors.New("this server has no instance")
	}
	return g.ApplyRules(ctx, cur.Rules, cur.TLSRequired)
}

// ------------------------------------------------------------------ the re-check of the LDAP TLS setting (A.9)

// LdapGuard is what the re-check needs from this server's instances: the textual turn of the ldap rules to reject, the question whether such a turn is in the
// file, and the render of the rules. cluster.Service implements it.
type LdapGuard interface {
	RejectLdapRules(ctx context.Context) (int, error)
	HasLdapReject() bool
	ApplyRules(ctx context.Context, rules []api.NetworkAccessRule, tlsRequired bool) error
}

func (o *Ops) ruleGuard() LdapGuard {
	if o.ldapGuardOverride != nil {
		return o.ldapGuardOverride
	}
	if o.Local == nil {
		return nil
	}
	return o.Local
}

// ldapTLS is the state of the check: whether the last observation said unverified, how many reads failed in a row, and whether there was an observation at all.
type ldapTLS struct {
	mu         sync.Mutex
	checked    bool
	unverified bool
	badReads   int
}

// ldapTLSFailedReads is the number of failed reads in a row that turn the rules to reject (design A.9 (c)): one transient error does not reject every LDAP login.
const ldapTLSFailedReads = 2

// observeLdapTLS reads the setting once and updates the state: a value of never, allow or try turns the state to unverified at once, a failed read only when it
// repeats, a verified value turns it back.
func (o *Ops) observeLdapTLS() {
	var st api.LdapTLSState
	if o.HostFacts != nil {
		st = o.HostFacts().LdapTLS
	} else {
		// No reader of the facts: the TLS state cannot be established, so it counts as unverified (design A.9, fail closed). It matters only to a server that
		// has an ldap rule: a render without one writes nothing that this state could change.
		st = api.LdapTLSState{Verified: false, Request: "unknown", Source: "no reader of the TLS setting"}
	}
	o.ldap.mu.Lock()
	defer o.ldap.mu.Unlock()
	o.ldap.checked = true
	switch {
	case st.Verified:
		o.ldap.badReads, o.ldap.unverified = 0, false
	case st.Request == "unreadable":
		o.ldap.badReads++
		if o.ldap.badReads >= ldapTLSFailedReads {
			o.ldap.unverified = true
		}
	default:
		o.ldap.badReads, o.ldap.unverified = 0, true
	}
}

// LdapVerified is the function that the render of this server asks (instance.Manager.SetRenderPolicy): false while the LDAP client library does not verify the
// certificate of the directory. The first call reads the setting itself, so that a start of an instance never renders before an observation.
func (o *Ops) LdapVerified() bool {
	o.ldap.mu.Lock()
	checked := o.ldap.checked
	o.ldap.mu.Unlock()
	if !checked {
		o.observeLdapTLS()
	}
	o.ldap.mu.Lock()
	defer o.ldap.mu.Unlock()
	return !o.ldap.unverified
}

// RecheckLdapTLS is the check every 60 seconds (the figure is the length of the window with unverified TLS): it observes the setting and, when the rules of the file
// on disk disagree with it, turns the ldap rules to reject by a textual change that needs no database (it fails closed with the system database down), or restores
// them from the stored rules and the active slot when the setting is verified again (the restore needs the database: with it down the file stays reject). It
// reports whether it changed the file.
func (o *Ops) RecheckLdapTLS(ctx context.Context) (bool, error) {
	o.observeLdapTLS()
	o.ldap.mu.Lock()
	unverified := o.ldap.unverified
	o.ldap.mu.Unlock()
	g := o.ruleGuard()
	if g == nil {
		return false, nil
	}
	if unverified {
		n, err := g.RejectLdapRules(ctx)
		return n > 0, err
	}
	if !g.HasLdapReject() {
		return false, nil
	}
	if o.RestoreUnderWay != nil {
		if on, err := o.RestoreUnderWay(); err != nil || on {
			return false, err // the file stays reject until the restore has ended
		}
	}
	cur, err := o.currentRules(ctx)
	if err != nil {
		return false, err // fail closed wins: the file stays reject until the record is back
	}
	if err := g.ApplyRules(ctx, cur.Rules, cur.TLSRequired); err != nil {
		return false, err
	}
	return true, nil
}

// RunSecretLoops runs the two loops of this server until ctx ends: the reconcile of the sealed store and the re-check of the TLS setting.
func (o *Ops) RunSecretLoops(ctx context.Context, reconcileEvery, tlsEvery time.Duration) {
	if reconcileEvery <= 0 {
		reconcileEvery = 30 * time.Second
	}
	if tlsEvery <= 0 {
		tlsEvery = 60 * time.Second
	}
	if o.SecretStore != nil {
		_ = o.SecretStore.RemoveStaleTemps()
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		t := time.NewTicker(reconcileEvery)
		defer t.Stop()
		for {
			if _, err := o.ReconcileSecrets(ctx); err != nil {
				o.Log.Debug("the reconcile of the stored bind passwords did not run", "error", err.Error())
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	go func() {
		defer wg.Done()
		t := time.NewTicker(tlsEvery)
		defer t.Stop()
		for {
			if _, err := o.RecheckLdapTLS(ctx); err != nil {
				o.Log.Debug("the re-check of the LDAP TLS setting did not complete", "error", err.Error())
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	wg.Wait()
}
