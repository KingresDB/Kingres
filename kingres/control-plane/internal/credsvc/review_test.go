// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credsvc

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

func goodKey(seed byte) []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = seed*31 + byte(i)*7
	}
	return k
}

// H1 of the review: with an external key file, a missing key is never a lost key. However often the server starts, no file is moved aside or removed, and the files
// open again when the key is back.
func TestExternalKeyMissingKeepsEveryFileAcrossStarts(t *testing.T) {
	kf := filepath.Join(tempDir(t), "k")
	_ = os.WriteFile(kf, goodKey(4), 0o600)
	st, err := secretstore.OpenWith(filepath.Join(tempDir(t), "secrets"), secretstore.Options{KeyFile: kf})
	if err != nil {
		t.Fatal(err)
	}
	l := &Local{Store: st, ServerID: "a"}
	rb := secretstore.RepoKeyBinding{RepoID: "r", KeyID: "k", Mode: "shared-key"}
	if err := st.Put(secretstore.PutRequest{ID: "s-rk", Kind: secretstore.KindBackupRepoKey, Slot: secretstore.SlotActive, Gen: 1, Binding: rb, Fields: secretstore.Fields{secretstore.FieldSharedKey: secretstore.SecretString("repokey")}}); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(kf)
	for i := 0; i < 3; i++ {
		if err := l.Start(bg); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
	}
	if got := st.IDs(); len(got) != 1 {
		t.Fatalf("the secret is gone: %v", got)
	}
	rep, _ := st.Report("s-rk")
	if rep.Active.Readable || rep.Active.Gen != -1 {
		t.Fatalf("with the key missing the file is reported unreadable, not missing: %+v", rep)
	}
	_ = os.WriteFile(kf, goodKey(4), 0o600)
	if _, err := l.Open("s-rk", secretstore.KindBackupRepoKey, rb); err != nil {
		t.Fatalf("the file opens again with the key: %v", err)
	}
}

// M1: a write names the version it read; a second writer with a stale record is refused, and a Put of a record that does not exist cannot overwrite one that does.
func TestRecordsAreWrittenConditionally(t *testing.T) {
	r := NewMemRecords()
	a := Record{ID: "s-1", Kind: secretstore.KindBackupS3, Audience: secretstore.AudienceAll, BindingDigest: strings.Repeat("a", 64)}
	if err := r.Put(bg, &a); err != nil || a.Version != 1 {
		t.Fatalf("%v %d", err, a.Version)
	}
	other := Record{ID: "s-1", Kind: secretstore.KindBackupS3}
	if err := r.Put(bg, &other); !errors.Is(err, ErrConflict) {
		t.Fatalf("a record that was never read overwrote one: %v", err)
	}
	x, _, _ := r.Get(bg, "s-1")
	y, _, _ := r.Get(bg, "s-1")
	x.MaxGen = 5
	if err := r.Put(bg, &x); err != nil {
		t.Fatal(err)
	}
	y.MaxGen = 9
	if err := r.Put(bg, &y); !errors.Is(err, ErrConflict) {
		t.Fatalf("a stale record overwrote a newer one: %v", err)
	}
	if got, _, _ := r.Get(bg, "s-1"); got.MaxGen != 5 {
		t.Fatalf("%+v", got)
	}
}

// M2: the use of a secret is counted by a Touch, so a task that ends while the secret is deleted or rotated cannot undo either; run them against each other.
func TestAuditUseDoesNotUndoADeleteOrAStage(t *testing.T) {
	c := newSim(t, "a", "b")
	svc := c.svc("a")
	st, _ := c.stageS3(cn, "s-race")
	_, _ = svc.Activate(bg, "admin", "s-race", st.Record.StagedGen)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				svc.AuditUse(bg, "system", 1, []string{"s-race"})
			}
		}
	}()
	for i := 0; i < 5; i++ {
		if _, err := c.stageS3("again", "s-race"); err != nil {
			t.Fatal(err)
		}
	}
	rec, _, _ := c.records.Get(bg, "s-race")
	if rec.StagedGen != 6 || rec.MaxGen != 6 {
		t.Fatalf("a use undid a stage: %+v", rec)
	}
	if _, err := svc.Discard(bg, "admin", "s-race", 0); err != nil {
		t.Fatal(err)
	}
	c.owners.SetReferences("s-race")
	if _, err := svc.Delete(bg, "admin", "s-race"); err != nil {
		t.Fatal(err)
	}
	close(stop)
	wg.Wait()
	svc.AuditUse(bg, "system", 2, []string{"s-race"})
	rec, _, _ = c.records.Get(bg, "s-race")
	if !rec.Deleted || rec.TombstoneGen == 0 {
		t.Fatalf("a use undid a delete: %+v", rec)
	}
}

// M3: the aside copies of an id go with Forget and Delete.
func TestForgetAndDeleteRemoveTheAsideCopies(t *testing.T) {
	c := newSim(t, "a", "b")
	svc := c.svc("a")
	st, _ := c.stageS3(cn, "s-as")
	_, _ = svc.Activate(bg, "admin", "s-as", st.Record.StagedGen)
	count := func(n string) int {
		k := 0
		ents, _ := os.ReadDir(c.dirs[n])
		for _, e := range ents {
			if strings.Contains(e.Name(), ".aside") {
				k++
			}
		}
		return k
	}
	// a key that was lost on b: its files are moved aside by the one explicit step
	_ = os.Remove(filepath.Join(c.dirs["b"], "store.key"))
	if err := c.locals["b"].Start(bg); err != nil || count("b") == 0 {
		t.Fatalf("%v %d", err, count("b"))
	}
	if _, err := svc.Reconcile(bg); err != nil {
		t.Fatal(err)
	}
	c.owners.SetReferences("s-as")
	if _, err := svc.Delete(bg, "admin", "s-as"); err != nil {
		t.Fatal(err)
	}
	if count("b") != 0 {
		t.Fatal("the aside copies of a deleted secret are left")
	}
}

// Lows: a PutWire that is marshalled by accident holds no value; the owner of a record cannot change; a refusal of the same secret is audited once in a while.
func TestWireRedactsOwnerIsFixedAndRefusalsAreRateLimited(t *testing.T) {
	w := PutWire{ID: "s-1", Fields: map[string]WireSecret{"password": []byte("CANARY-wire")}}
	b, _ := json.Marshal(w)
	if strings.Contains(string(b), "CANARY") || strings.Contains(string(b), "Q0FOQVJZ") {
		t.Fatalf("a marshalled PutWire holds the value: %s", b)
	}
	raw, _ := json.Marshal(w.Wire())
	var back PutWire
	if err := json.Unmarshal(raw, &back); err != nil || string(back.Fields["password"]) != "CANARY-wire" {
		t.Fatalf("the body of the call does not round trip: %v", err)
	}

	c := newSim(t, "a", "b")
	if _, err := c.stageS3(cn, "s-own"); err != nil {
		t.Fatal(err)
	}
	other := OwnerRef{Kind: "backupRepository", ID: "repo2"}
	c.owners.SetBinding(other, s3Bind())
	_, err := c.svc("a").Stage(bg, StageRequest{ID: "s-own", Kind: secretstore.KindBackupS3, Owner: other, Binding: s3Bind(), Fields: s3Fields("x"), Actor: "x"})
	if !errors.Is(err, ErrOwnerChange) {
		t.Fatalf("another owner took a secret: %v", err)
	}

	st, _ := c.stageS3(cn, "s-rl")
	_, _ = c.svc("a").Activate(bg, "admin", "s-rl", st.Record.StagedGen)
	evil := s3Bind()
	evil.Bucket = "x"
	for i := 0; i < 50; i++ {
		_, _ = c.locals["b"].Open("s-rl", secretstore.KindBackupS3, evil)
	}
	n := 0
	for _, e := range c.ev.local {
		if strings.HasPrefix(e, "mismatch:s-rl") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d audit entries for 50 refused uses", n)
	}
}

// H-A of the second review: a discard, a stage and a delete outside a task step carry a fence, and a leader of an older term is refused by the servers.
func TestCallsOutsideATaskCarryAFenceAndAnOlderTermIsRefused(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	term := int64(7)
	svc := c.svc("a")
	svc.Term = func() (int64, bool) { return term, true }
	c.owners.SetBinding(repoOwner, s3Bind())
	st, err := svc.Stage(bg, StageRequest{ID: "s-f", Kind: secretstore.KindBackupS3, Owner: repoOwner, Binding: s3Bind(), Fields: s3Fields("one"), Actor: "x"})
	if err != nil {
		t.Fatalf("a stage outside a task: %v", err)
	}
	if _, err := svc.Activate(bg, "x", "s-f", st.Record.StagedGen); err != nil {
		t.Fatalf("%v", err)
	}
	if _, err := svc.Stage(bg, StageRequest{ID: "s-f", Kind: secretstore.KindBackupS3, Owner: repoOwner, Binding: s3Bind(), Fields: s3Fields("two"), Actor: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Discard(bg, "x", "s-f", 0); err != nil {
		t.Fatalf("a discard from a REST request must reach every server: %v", err)
	}
	// the same leader after its term was overtaken: every server has seen term 7, so a call under term 6 is refused
	old := c.svc("a")
	old.Term = func() (int64, bool) { return 6, true }
	_, err = old.Stage(bg, StageRequest{ID: "s-f", Kind: secretstore.KindBackupS3, Owner: repoOwner, Binding: s3Bind(), Fields: s3Fields("three"), Actor: "x"})
	var se *ServersError
	if !errors.As(err, &se) {
		t.Fatalf("a call of an older term was not refused: %v", err)
	}
	// a node without the header is refused by the receiver (what the internal API does)
	if _, err := c.svc("a").Peers.Node("b").Put(bg, PutWire{ID: "s-f"}); !errors.Is(err, ErrNoFenceSim) {
		t.Fatalf("the sim receiver must check the header: %v", err)
	}
}

// M-D: a server whose instance has no copy of the system database cannot check the record; the other checks stand there. Any other failure is a refusal.
func TestARecordThatIsNotHostedHereLetsTheOtherChecksStand(t *testing.T) {
	c := newSim(t, "a", "b")
	st, _ := c.stageS3(cn, "s-nh")
	_ = st
	c.locals["b"].Records = notHostedReader{}
	canon := mustCanon(t, s3Bind())
	w := PutWire{ID: "s-nh", Kind: secretstore.KindBackupS3, Slot: secretstore.SlotStaged, Gen: 9, Binding: canon, Token: "ab", Fields: map[string]WireSecret{secretstore.FieldAccessKeyID: []byte("a"), secretstore.FieldSecretAccessKey: []byte("b")}}
	if _, err := c.locals["b"].Put(bg, w); err != nil {
		t.Fatalf("not hosted: %v", err)
	}
	c.locals["b"].Records = c.records
	c.records.Err = errors.New("db down")
	if _, err := c.locals["b"].Put(bg, w); !errors.Is(err, ErrRecordsUnreadable) {
		t.Fatalf("%v", err)
	}
	c.records.Err = nil
}

type notHostedReader struct{}

func (notHostedReader) Get(context.Context, string) (Record, bool, error) {
	return Record{}, false, ErrRecordsNotHosted
}

// M-B at the leader: a server whose key is away keeps its files; the reconcile neither unlinks nor pushes there, and says so in an alert.
func TestReconcileLeavesAServerWhoseKeyIsAway(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	kf := filepath.Join(tempDir(t), "ext")
	_ = os.WriteFile(kf, goodKey(8), 0o600)
	ext, err := secretstore.OpenWith(c.dirs["c"], secretstore.Options{KeyFile: kf})
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(c.dirs["c"], "store.key"))
	c.locals["c"].Store = ext
	svc := c.svc("a")
	st, _ := c.stageS3(cn, "s-away")
	_, _ = svc.Activate(bg, "admin", "s-away", st.Record.StagedGen)
	if _, err := c.openS3("c", "s-away"); err != nil {
		t.Fatalf("%v", err)
	}
	_ = os.Remove(kf)
	res, err := svc.Reconcile(bg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Pushed != 0 || res.Forgotten != 0 {
		t.Fatalf("%+v", res)
	}
	if len(ext.IDs()) != 1 {
		t.Fatal("the files of a server whose key is away were unlinked")
	}
	if !c.alerts.has(AlertSecretUnreadable, "server:c") {
		t.Fatalf("%s", c.alerts.text())
	}
	_ = os.WriteFile(kf, goodKey(8), 0o600)
	if _, err := c.openS3("c", "s-away"); err != nil {
		t.Fatalf("the secret works again when the key is back: %v", err)
	}
}
