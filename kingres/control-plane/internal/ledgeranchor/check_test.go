// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgeranchor

import (
	"context"
	"crypto/x509"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor/ots"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor/tsa"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// The check "anchors" (phase 18 task 1): every result of an item (ok, failed, incomplete) with its code, for each kind of anchor.

// withSources gives the service the stored checkpoints that makeNote makes (what putAgg stores) unless the test says otherwise.
func (e *env) withSources(mutate func(*CheckSources)) {
	cs := CheckSources{Checkpoint: func(_ context.Context, origin string, size int64) ([]byte, bool, error) {
		return makeNote(origin, uint64(size)), true, nil //nolint:gosec // a test size
	}}
	if mutate != nil {
		mutate(&cs)
	}
	e.svc.SetCheckSources(cs)
}

func (e *env) check(opt CheckOptions) api.LedgerAnchorsCheck {
	e.t.Helper()
	out, err := e.svc.CheckAnchors(e.ctx(), "shop", opt)
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

// anchoredWorm anchors a checkpoint of size 3 at a WORM target on the fake store and returns the evidence.
func (e *env) anchoredWorm() anchor.WORMEvidence {
	e.t.Helper()
	e.addWorm("vault")
	e.putAgg("shop", 3)
	if err := e.runEnqueue(); err != nil {
		e.t.Fatal(err)
	}
	if err := e.runSubmit(); err != nil {
		e.t.Fatal(err)
	}
	r := e.rows()[0]
	if r.State != anchor.StateAnchored {
		e.t.Fatalf("not anchored: %+v", r)
	}
	ev, err := anchor.ParseWORMEvidence(r.Evidence)
	if err != nil {
		e.t.Fatal(err)
	}
	return ev
}

func codes(it api.LedgerAnchorCheckItem) string {
	var cs []string
	for _, p := range it.Problems {
		cs = append(cs, p.Code+":"+p.Result)
	}
	return strings.Join(cs, ",")
}

func wantItem(t *testing.T, c api.LedgerAnchorsCheck, result string, code string) api.LedgerAnchorCheckItem {
	t.Helper()
	if len(c.Items) != 1 {
		t.Fatalf("want one item, got %d: %+v", len(c.Items), c.Items)
	}
	it := c.Items[0]
	if it.Result != result {
		t.Fatalf("result %s (%s), want %s", it.Result, codes(it), result)
	}
	if code != "" && !strings.Contains(codes(it), code) {
		t.Fatalf("problems %q, want %s", codes(it), code)
	}
	if code == "" && len(it.Problems) != 0 {
		t.Fatalf("an ok item with problems: %s", codes(it))
	}
	if len(c.NotProved) == 0 {
		t.Error("a check says nothing of what it does not prove")
	}
	return it
}

func TestCheckWormAnchorIsOkWithItsEvidence(t *testing.T) {
	e := newEnv(t)
	ev := e.anchoredWorm()
	e.withSources(nil)
	it := wantItem(t, e.check(CheckOptions{}), api.CheckOK, "")
	if it.Kind != "worm" || it.AggregateSize != 3 || it.Digest == "" || it.AnchorID == nil || it.TargetName != "vault" {
		t.Errorf("the item does not say which anchor: %+v", it)
	}
	text := strings.Join(it.Checked, "\n")
	for _, want := range []string{"recomputed from the text of the stored checkpoint", "now stored in the publication", "read back from the store", ev.VersionID} {
		if !strings.Contains(text, want) {
			t.Errorf("the evidence does not say %q:\n%s", want, text)
		}
	}
	if len(it.NotChecked) == 0 {
		t.Error("a WORM anchor says nothing of what is the store's word")
	}
}

func TestCheckWormObjectAlteredAtTheStoreFails(t *testing.T) {
	e := newEnv(t)
	ev := e.anchoredWorm()
	e.withSources(nil)
	v := e.s3.stored(ev.Key)[0]
	e.s3.mu.Lock()
	v.body = append([]byte("X"), v.body[1:]...) // same length, other bytes
	e.s3.mu.Unlock()
	wantItem(t, e.check(CheckOptions{}), api.CheckFailed, CodeWormObject)
}

func TestCheckWormVersionGoneFails(t *testing.T) {
	e := newEnv(t)
	ev := e.anchoredWorm()
	e.withSources(nil)
	e.s3.mu.Lock()
	delete(e.s3.objects, ev.Key)
	e.s3.mu.Unlock()
	wantItem(t, e.check(CheckOptions{}), api.CheckFailed, CodeWormMissing)
}

func TestCheckWormStoreDownIsIncompleteNeverOk(t *testing.T) {
	e := newEnv(t)
	e.anchoredWorm()
	e.withSources(nil)
	e.s3.close()
	it := wantItem(t, e.check(CheckOptions{}), api.CheckIncomplete, CodeWormNotFetched)
	if len(it.Checked) == 0 {
		t.Error("the offline part of the check was not made")
	}
}

func TestCheckWormTargetDeletedIsIncomplete(t *testing.T) {
	e := newEnv(t)
	tgID := e.addWorm("vault").ID
	e.putAgg("shop", 3)
	_ = e.runEnqueue()
	_ = e.runSubmit()
	e.withSources(nil)
	if err := e.svc.DeleteTarget(e.ctx(), tgID); err != nil {
		t.Fatal(err)
	}
	wantItem(t, e.check(CheckOptions{}), api.CheckIncomplete, CodeWormNotFetched)
}

func TestCheckPublicationThatChangedSinceTheAnchorFails(t *testing.T) {
	e := newEnv(t)
	e.anchoredWorm()
	e.withSources(func(c *CheckSources) {
		c.Checkpoint = func(_ context.Context, origin string, size int64) ([]byte, bool, error) {
			return makeNote(origin+"x"[:0], uint64(size)+1), true, nil //nolint:gosec // another size in the text, the same origin
		}
	})
	wantItem(t, e.check(CheckOptions{}), api.CheckFailed, CodeCheckpointChanged)
}

// M1: the thinning rule keeps the checkpoints that an anchor names, so one that is missing is missing, not thinned.
func TestCheckCheckpointOfAnAnchorThatIsNotStoredIsFailedNotThinned(t *testing.T) {
	e := newEnv(t)
	e.anchoredWorm()
	e.withSources(func(c *CheckSources) {
		c.Checkpoint = func(context.Context, string, int64) ([]byte, bool, error) { return nil, false, nil }
	})
	it := wantItem(t, e.check(CheckOptions{}), api.CheckFailed, CodeCheckpointGone)
	if !strings.Contains(strings.Join(it.NotChecked, " "), "is not stored") || strings.Contains(it.Problems[0].Detail, "thinned after") {
		t.Errorf("the item does not say what was not compared: %v", it.NotChecked)
	}
}

func TestCheckDigestOfTheRecordThatIsNotTheDigestOfItsNoteFails(t *testing.T) {
	e := newEnv(t)
	e.anchoredWorm()
	e.withSources(nil)
	e.st.mu.Lock()
	for _, r := range e.st.rows {
		r.PayloadSHA256[0] ^= 0xff
	}
	e.st.mu.Unlock()
	wantItem(t, e.check(CheckOptions{}), api.CheckFailed, CodeDigestMismatch)
}

func TestCheckWormEvidenceOfAnotherNoteFails(t *testing.T) {
	e := newEnv(t)
	e.anchoredWorm()
	e.withSources(nil)
	e.st.mu.Lock()
	for _, r := range e.st.rows {
		// the name of the key in a signature line changes the bytes, not the text: the object's SHA-256 no longer matches
		r.Note = []byte(strings.Replace(string(makeNote(r.Origin, 3)), "kingres-test", "kingres-tesu", 1))
	}
	e.st.mu.Unlock()
	wantItem(t, e.check(CheckOptions{}), api.CheckFailed, CodeWormNote)
}

func TestCheckWithNoTargetsIsIncompleteAndNeverOk(t *testing.T) {
	e := newEnv(t)
	e.putAgg("shop", 3)
	e.withSources(nil)
	c := e.check(CheckOptions{})
	wantItem(t, c, api.CheckIncomplete, CodeNoTargets)
	if OverallResult(c.Items) != api.CheckIncomplete {
		t.Errorf("overall %s", OverallResult(c.Items))
	}
}

func TestCheckRecordThatIsNotFinalIsIncomplete(t *testing.T) {
	e := newEnv(t)
	e.addWorm("vault")
	e.putAgg("shop", 3)
	if err := e.runEnqueue(); err != nil {
		t.Fatal(err)
	}
	e.withSources(nil)
	wantItem(t, e.check(CheckOptions{}), api.CheckIncomplete, CodeAnchorPending)
	e.st.mu.Lock()
	for _, r := range e.st.rows {
		r.State, r.LastError = anchor.StateFailed, "the store refused"
	}
	e.st.mu.Unlock()
	it := wantItem(t, e.check(CheckOptions{}), api.CheckIncomplete, CodeAnchorFailed)
	if !strings.Contains(it.Problems[0].Detail, "the store refused") {
		t.Errorf("the reason is not shown: %s", it.Problems[0].Detail)
	}
}

func TestCheckNewestCheckpointNotAnchoredYet(t *testing.T) {
	e := newEnv(t)
	e.anchoredWorm()
	e.putAgg("shop", 5) // a newer checkpoint that no record covers
	e.withSources(nil)
	c := e.check(CheckOptions{})
	if len(c.Items) != 2 {
		t.Fatalf("items: %+v", c.Items)
	}
	if c.Items[0].AggregateSize != 5 || c.Items[0].Result != api.CheckIncomplete || !strings.Contains(codes(c.Items[0]), CodeNewestNotAnchored) {
		t.Errorf("the target without an anchor of the newest checkpoint: %+v", c.Items[0])
	}
	if c.Items[1].Result != api.CheckOK {
		t.Errorf("the older anchor: %+v", c.Items[1])
	}
	if OverallResult(c.Items) != api.CheckIncomplete {
		t.Error("an unanchored newest checkpoint made the check ok")
	}
}

func TestCheckScopeSinceLastVerifiedKeepsTheNewestOfEveryTarget(t *testing.T) {
	e := newEnv(t)
	e.addWorm("vault")
	for _, size := range []int64{3, 4, 5} {
		e.putAgg("shop", size)
		_ = e.runEnqueue()
		_ = e.runSubmit()
	}
	e.withSources(nil)
	full := e.check(CheckOptions{Scope: "full"})
	since := e.check(CheckOptions{Scope: "sinceLastVerified", SinceSize: 4})
	if len(full.Items) != 3 {
		t.Fatalf("full: %d items", len(full.Items))
	}
	if len(since.Items) != 1 || since.Items[0].AggregateSize != 5 {
		t.Errorf("since: %+v", since.Items)
	}
	if full.Items[0].Result != api.CheckOK {
		t.Errorf("%s", codes(full.Items[0]))
	}
}

func TestCheckTSAToken(t *testing.T) {
	e := newTSAEnv(t)
	e.add("authority", e.bundle)
	e.putAgg("shop", 3)
	if err := e.runEnqueue(); err != nil {
		t.Fatal(err)
	}
	if err := e.runSubmit(); err != nil {
		t.Fatal(err)
	}
	if e.rows()[0].State != anchor.StateAnchored {
		t.Fatalf("not anchored: %+v", e.rows()[0])
	}
	e.withSources(nil)
	it := wantItem(t, e.check(CheckOptions{}), api.CheckOK, "")
	if it.Kind != "tsa" || it.EvidenceTime == nil || !strings.Contains(strings.Join(it.Checked, " "), "chains to the roots") {
		t.Errorf("%+v", it)
	}
	if !strings.Contains(strings.Join(it.NotChecked, " "), "revocation") {
		t.Errorf("not said that revocation is not read: %v", it.NotChecked)
	}
	// the roots of another authority: the token does not verify
	other := newAuthority(t, authOpts{})
	e.withSources(func(c *CheckSources) {
		c.TSARoots = func(TargetRow) (*x509.CertPool, *x509.CertPool, []byte, error) {
			r, i, err := tsa.ParseBundle(other.bundlePEM())
			return r, i, nil, err
		}
	})
	wantItem(t, e.check(CheckOptions{}), api.CheckFailed, CodeTSAToken)
	// no roots at all: incomplete
	e.withSources(func(c *CheckSources) {
		c.TSARoots = func(TargetRow) (*x509.CertPool, *x509.CertPool, []byte, error) {
			return nil, nil, nil, errors.New("no bundle")
		}
	})
	wantItem(t, e.check(CheckOptions{}), api.CheckIncomplete, CodeTSARoots)
	// a pinned signer that is not the signer of the token
	e.withSources(func(c *CheckSources) {
		c.TSARoots = func(TargetRow) (*x509.CertPool, *x509.CertPool, []byte, error) {
			r, i, err := tsa.ParseBundle(e.a.bundlePEM())
			return r, i, make([]byte, 32), err
		}
	})
	wantItem(t, e.check(CheckOptions{}), api.CheckFailed, CodeTSAToken)
}

func TestCheckTSATokenOfAnotherDigestFails(t *testing.T) {
	e := newTSAEnv(t)
	e.add("authority", e.bundle)
	e.putAgg("shop", 3)
	_ = e.runEnqueue()
	_ = e.runSubmit()
	e.withSources(nil)
	e.st.mu.Lock()
	for _, r := range e.st.rows {
		r.PayloadSHA256[1] ^= 1
	}
	e.st.mu.Unlock()
	// the digest of the record no longer matches its note, and the token stamps the old digest
	it := e.check(CheckOptions{}).Items[0]
	if it.Result != api.CheckFailed || !strings.Contains(codes(it), CodeDigestMismatch) {
		t.Errorf("%s", codes(it))
	}
}

func TestCheckOpenTimestamps(t *testing.T) {
	e := newEnv(t)
	a, b := newOTSCal(t), newOTSCal(t)
	id := e.otsRecord(nil, a, b)
	_ = e.runSubmit()
	e.withSources(nil)
	// pending: no Bitcoin attestation yet
	it := wantItem(t, e.check(CheckOptions{}), api.CheckIncomplete, CodeOTSNoAttestation)
	if it.Kind != "ots" || len(it.Checked) == 0 {
		t.Errorf("%+v", it)
	}
	// a claim without a header: incomplete, with the way to finish it
	a.set(func(c *otsCal) { c.upgrade, c.height = true, plausibleHeight(e) })
	e.clock.Advance(15 * time.Minute)
	if err := e.runUpgrade(); err != nil {
		t.Fatal(err)
	}
	if e.row(id).State != anchor.StateClaimed {
		t.Fatalf("not claimed: %+v", e.row(id))
	}
	it = wantItem(t, e.check(CheckOptions{}), api.CheckIncomplete, CodeOTSNoHeader)
	if !strings.Contains(it.Problems[0].Detail, "--btc-header") {
		t.Errorf("the detail does not say how to finish: %s", it.Problems[0].Detail)
	}
	// a header that checked: ok, and the caveat that the header is not shown to be on the best chain
	e.withSources(func(c *CheckSources) {
		c.OTSCheck = func(ev anchor.OTSEvidence, now time.Time) (*ots.EvidenceCheck, error) {
			res, err := ots.CheckEvidence(ev, now, nil)
			if err != nil {
				return nil, err
			}
			res.Status, res.Best = anchor.BitcoinHeaderChecked, 0
			res.Claims[0].HeaderChecked, res.Claims[0].HeaderTime = true, e.clock.Now()
			return res, nil
		}
	})
	it = wantItem(t, e.check(CheckOptions{}), api.CheckOK, "")
	if !strings.Contains(strings.Join(it.NotChecked, " "), "best Bitcoin chain") {
		t.Errorf("the caveat is missing: %v", it.NotChecked)
	}
	// a proof that does not parse against the digest fails
	e.withSources(func(c *CheckSources) {
		c.OTSCheck = func(anchor.OTSEvidence, time.Time) (*ots.EvidenceCheck, error) {
			return nil, errors.New("ots: fragment of x: bad")
		}
	})
	wantItem(t, e.check(CheckOptions{}), api.CheckFailed, CodeOTSProof)
	// evidence of another digest fails
	e.withSources(nil)
	e.st.mu.Lock()
	r := e.st.rows[id]
	ev, _ := anchor.ParseOTSEvidence(r.Evidence)
	ev.Digest = strings.Repeat("ab", 32)
	r.Evidence, _ = anchor.EncodeEvidence(ev)
	e.st.mu.Unlock()
	wantItem(t, e.check(CheckOptions{}), api.CheckFailed, CodeDigestMismatch)
}

func TestOverallResult(t *testing.T) {
	ok, fail, inc := api.LedgerAnchorCheckItem{Result: api.CheckOK}, api.LedgerAnchorCheckItem{Result: api.CheckFailed}, api.LedgerAnchorCheckItem{Result: api.CheckIncomplete}
	for _, c := range []struct {
		items []api.LedgerAnchorCheckItem
		want  string
	}{
		{[]api.LedgerAnchorCheckItem{ok, ok}, api.CheckOK},
		{[]api.LedgerAnchorCheckItem{ok, inc}, api.CheckIncomplete},
		{[]api.LedgerAnchorCheckItem{inc, fail, ok}, api.CheckFailed},
		{nil, api.CheckOK},
	} {
		if got := OverallResult(c.items); got != c.want {
			t.Errorf("%+v: %s, want %s", c.items, got, c.want)
		}
	}
}
