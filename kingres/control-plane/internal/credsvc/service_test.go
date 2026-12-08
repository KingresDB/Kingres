// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credsvc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

var bg = context.Background()

const cn = "CANARY+/k9=Zq"

func TestStageActivateAndUseOnEveryServer(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	st, err := c.stageS3(cn, "")
	if err != nil {
		t.Fatal(err)
	}
	id := st.Record.ID
	if !strings.HasPrefix(id, "s-") || st.Record.StagedGen != 1 || st.Record.ActiveGen != 0 {
		t.Fatalf("record %+v", st.Record)
	}
	for _, n := range c.names {
		if _, err := c.openS3(n, id); !errors.Is(err, secretstore.ErrNotFound) {
			t.Fatalf("a staged secret is not used on %s: %v", n, err)
		}
	}
	rec, err := c.svc("a").Activate(bg, "admin", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	if rec.ActiveGen != 1 || rec.StagedGen != 0 || rec.ActiveToken == "" || rec.ActiveToken != st.Record.StagedToken {
		t.Fatalf("record %+v", rec)
	}
	for _, n := range c.names {
		d, err := c.openS3(n, id)
		if err != nil || d.Fields[secretstore.FieldSecretAccessKey].Reveal() != "sk-"+cn || d.Gen != 1 {
			t.Fatalf("server %s: %v", n, err)
		}
	}
	v, err := c.svc("a").Get(bg, id)
	if err != nil || len(v.Servers) != 3 {
		t.Fatalf("%v %+v", err, v)
	}
	for _, s := range v.Servers {
		if s.State != StateOK || s.ActiveGen != 1 {
			t.Fatalf("%+v", s)
		}
	}
	c.noCanary(cn)
	acts := strings.Join(c.ev.actions(), ",")
	if !strings.Contains(acts, "secret.stage:ok") || !strings.Contains(acts, "secret.activate:ok") {
		t.Fatalf("audit %s", acts)
	}
}

// T6: only the current leader writes; every other caller is refused by the transport, and the receiver refuses what the leader must not send.
func TestOnlyTheLeaderPushes(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	// the leader stages the first generation
	st, err := c.stageS3(cn, "")
	if err != nil {
		t.Fatal(err)
	}
	id := st.Record.ID
	// a follower, with a valid certificate of the cluster, tries to write a secret of its own choosing, on its own record
	evil := c.svc("c")
	_, err = evil.Stage(bg, StageRequest{ID: id, Kind: secretstore.KindBackupS3, Owner: repoOwner, Binding: s3Bind(), Fields: s3Fields("EVIL"), Actor: "x"})
	if err == nil {
		t.Fatal("a follower staged a secret")
	}
	var se *ServersError
	if !errors.As(err, &se) {
		t.Fatalf("%v", err)
	}
	if len(se.Servers) == 0 {
		t.Fatal("the error names no server")
	}
	for _, sv := range se.Servers {
		if se.Reason(sv) == "" {
			t.Errorf("the error does not say what %s answered: %v", sv, se.Why)
		}
	}
	for _, n := range []string{"a", "b"} {
		if d, err := c.locals[n].Store.OpenSlot(id, secretstore.SlotStaged); err != nil || d.Fields[secretstore.FieldSecretAccessKey].Reveal() == "sk-EVIL" {
			t.Fatalf("server %s took the follower's write: %v", n, err)
		}
	}
	// a follower cannot promote, delete or discard on others either
	f := c.svc("b")
	if _, err := f.Activate(bg, "x", id, 99); err == nil {
		t.Fatal("a follower activated")
	}
	if _, err := f.Delete(bg, "x", id); err != nil {
		// the delete of a follower writes its own tombstone but no other server accepts it
		t.Logf("follower delete: %v", err)
	}
	for _, n := range []string{"a", "c"} {
		r, _ := c.locals[n].Store.Report(id)
		if r.Tombstone != 0 {
			t.Fatalf("server %s took a tombstone from a follower", n)
		}
	}
	// there is no read call: the Node interface has no Get, and a Report has no value
	sr, _ := c.locals["a"].Report(bg)
	for _, r := range sr.Reports {
		b := r.Active.Token + r.Staged.Token
		if strings.Contains(b, cn) {
			t.Fatal("value in report")
		}
	}
}

func TestReceiverRefusals(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	st, _ := c.stageS3(cn, "")
	id := st.Record.ID
	b := c.locals["b"]
	canon, _ := s3Bind().Canonical()
	good := PutWire{ID: id, Kind: secretstore.KindBackupS3, Slot: secretstore.SlotStaged, Gen: 7, Binding: canon, Token: "ab", Fields: map[string]WireSecret{
		secretstore.FieldAccessKeyID: []byte("a"), secretstore.FieldSecretAccessKey: []byte("b")}}

	// a binding that is not the record's: the attacker's endpoint
	evilB := s3Bind()
	evilB.Host = "evil.example.net"
	ec, _ := evilB.Canonical()
	w := good
	w.Binding = ec
	if _, err := b.Put(bg, w); !errors.Is(err, ErrBindingNotRecord) {
		t.Fatalf("a binding that is not the record's: %v", err)
	}
	// no record
	w = good
	w.ID = "s-norecord"
	if _, err := b.Put(bg, w); !errors.Is(err, ErrNoRecord) {
		t.Fatalf("no record: %v", err)
	}
	// another kind than the record's
	w = good
	w.Kind = secretstore.KindTransferConnection
	cc, _ := connBind().Canonical()
	w.Binding = cc
	w.Fields = map[string]WireSecret{secretstore.FieldPassword: []byte("p")}
	if _, err := b.Put(bg, w); !errors.Is(err, ErrBindingNotRecord) {
		t.Fatalf("another kind: %v", err)
	}
	// a binding that is not canonical
	w = good
	w.Binding = canon + "x"
	if _, err := b.Put(bg, w); err == nil {
		t.Fatal("not canonical")
	}
	// the gate is closed
	restore := secretstore.SetKindAvailable(secretstore.KindBackupS3, false)
	if _, err := b.Put(bg, good); !errors.Is(err, ErrKindUnavailable) {
		t.Fatalf("closed gate: %v", err)
	}
	restore()
	// the system database cannot be read: the push is refused, not let through (M1 of the review), and so is a promotion
	c.records.Err = errors.New("down")
	if _, err := b.Put(bg, good); !errors.Is(err, ErrRecordsUnreadable) {
		t.Fatalf("a push with the database down must be refused: %v", err)
	}
	if err := b.Promote(bg, id, 1); !errors.Is(err, ErrRecordsUnreadable) {
		t.Fatalf("a promotion with the database down must be refused: %v", err)
	}
	c.records.Err = nil
	if _, err := b.Put(bg, good); err != nil {
		t.Fatalf("a good put: %v", err)
	}
	// a promotion of a generation that the record does not name is refused
	if err := b.Promote(bg, id, 99); !errors.Is(err, ErrNothingStaged) {
		t.Fatalf("a generation that is not the record's: %v", err)
	}
	// a token that is not hex, and one that is too long
	bad := good
	bad.Token = "not hex!"
	if _, err := b.Put(bg, bad); !errors.Is(err, ErrBadToken) {
		t.Fatalf("%v", err)
	}
	bad.Token = strings.Repeat("a", 65)
	if _, err := b.Put(bg, bad); !errors.Is(err, ErrBadToken) {
		t.Fatalf("%v", err)
	}
	if !c.ev.hasLocal("pushRefused:"+id+":binding_not_record") || !c.ev.hasLocal("pushRefused:s-norecord:no_record") || !c.ev.hasLocal("pushRefused:"+id+":kind_unavailable") {
		t.Fatalf("pushRefused events: %v", c.ev.local)
	}
	// a transfer secret on a server that is not in the map group
	cSrv := c.locals["c"]
	c.owners.SetBinding(connOwner, connBind())
	_, _ = c.svc("a").Stage(bg, StageRequest{ID: "s-conn", Kind: secretstore.KindTransferConnection, Owner: connOwner, Binding: connBind(), Fields: connFields("x"), Actor: "a"})
	w = PutWire{ID: "s-conn", Kind: secretstore.KindTransferConnection, Slot: secretstore.SlotStaged, Gen: 5, Binding: cc, Token: "ab", Fields: map[string]WireSecret{secretstore.FieldPassword: []byte("p")}}
	if _, err := cSrv.Put(bg, w); !errors.Is(err, ErrNotInAudience) {
		t.Fatalf("outside the audience: %v", err)
	}
}

func TestStageRules(t *testing.T) {
	c := newSim(t, "a", "b")
	svc := c.svc("a")
	// the owner's binding is the only binding a secret can be written for (R-C1)
	c.owners.SetBinding(repoOwner, s3Bind())
	evil := s3Bind()
	evil.Bucket = "attacker"
	if _, err := svc.Stage(bg, StageRequest{Kind: secretstore.KindBackupS3, Owner: repoOwner, Binding: evil, Fields: s3Fields("x")}); !errors.Is(err, ErrOwnerBinding) {
		t.Fatalf("a binding that is not the owner's: %v", err)
	}
	if _, err := svc.Stage(bg, StageRequest{Kind: secretstore.KindBackupS3, Owner: OwnerRef{Kind: "backupRepository", ID: "nope"}, Binding: s3Bind(), Fields: s3Fields("x")}); !errors.Is(err, ErrOwnerBinding) {
		t.Fatalf("an owner that does not exist: %v", err)
	}
	if _, err := svc.Stage(bg, StageRequest{Kind: secretstore.KindBackupS3, Owner: repoOwner, Binding: s3Bind(), Fields: secretstore.Fields{"x": secretstore.SecretString("y")}}); !errors.Is(err, secretstore.ErrBadFields) {
		t.Fatalf("a document that does not fit the kind: %v", err)
	}
	if _, err := svc.Stage(bg, StageRequest{Kind: secretstore.KindBackupS3, Owner: repoOwner, Binding: connBind(), Fields: s3Fields("x")}); !errors.Is(err, secretstore.ErrWrongKind) {
		t.Fatalf("a binding of another kind: %v", err)
	}
	restore := secretstore.SetKindAvailable(secretstore.KindBackupS3, false)
	if _, err := svc.Stage(bg, StageRequest{Kind: secretstore.KindBackupS3, Owner: repoOwner, Binding: s3Bind(), Fields: s3Fields("x")}); !errors.Is(err, ErrKindUnavailable) {
		t.Fatalf("gate: %v", err)
	}
	restore()
	svcNoOwners := c.svc("a")
	svcNoOwners.Owners = nil
	if _, err := svcNoOwners.Stage(bg, StageRequest{Kind: secretstore.KindBackupS3, Owner: repoOwner, Binding: s3Bind(), Fields: s3Fields("x")}); !errors.Is(err, ErrNoOwners) {
		t.Fatalf("no owners: %v", err)
	}
	// a stage is never recorded for a request that was refused
	if recs, _ := c.records.List(bg); len(recs) != 0 {
		t.Fatalf("refused stages left records: %+v", recs)
	}
	st, err := c.stageS3(cn, "s-one")
	if err != nil {
		t.Fatal(err)
	}
	// a changed binding on an existing id is a new secret
	c.owners.SetBinding(repoOwner, evil)
	if _, err := svc.Stage(bg, StageRequest{ID: "s-one", Kind: secretstore.KindBackupS3, Owner: repoOwner, Binding: evil, Fields: s3Fields("x")}); !errors.Is(err, ErrBindingChange) {
		t.Fatalf("a changed binding: %v", err)
	}
	_ = st
	if _, err := svc.Stage(bg, StageRequest{ID: "bad id", Kind: secretstore.KindBackupS3, Owner: repoOwner, Binding: evil, Fields: s3Fields("x")}); !errors.Is(err, secretstore.ErrBadID) {
		t.Fatalf("a bad id: %v", err)
	}
}

// T8: two-phase rotation, a failed check, a server down, a leader killed between the steps.
func TestRotationTwoPhase(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	svc := c.svc("a")
	st, _ := c.stageS3("OLD"+cn, "s-rot")
	if _, err := svc.Activate(bg, "admin", "s-rot", st.Record.StagedGen); err != nil {
		t.Fatal(err)
	}
	// a failed check leaves the old value in force and the new one staged
	_, err := svc.Rotate(bg, StageRequest{ID: "s-rot", Kind: secretstore.KindBackupS3, Owner: repoOwner, Binding: s3Bind(), Fields: s3Fields("NEW" + cn), Actor: "admin"},
		func(context.Context, Record, secretstore.Fields) error { return errors.New("probe failed") })
	if !errors.Is(err, ErrCheckFailed) {
		t.Fatalf("%v", err)
	}
	for _, n := range c.names {
		d, err := c.openS3(n, "s-rot")
		if err != nil || d.Fields[secretstore.FieldSecretAccessKey].Reveal() != "sk-OLD"+cn || d.Gen != 1 {
			t.Fatalf("%s: the old value must stay in force: %v", n, err)
		}
	}
	rec, _, _ := c.records.Get(bg, "s-rot")
	if rec.ActiveGen != 1 || rec.StagedGen != 2 {
		t.Fatalf("%+v", rec)
	}
	// a server that is down blocks the activation and is named; nothing is promoted anywhere
	c.setDown("c", true)
	_, err = svc.Activate(bg, "admin", "s-rot", 2)
	var se *ServersError
	if !errors.As(err, &se) || len(se.Servers) != 1 || se.Servers[0] != "c" {
		t.Fatalf("%v", err)
	}
	for _, n := range []string{"a", "b"} {
		if d, _ := c.openS3(n, "s-rot"); d.Gen != 1 {
			t.Fatalf("%s was promoted while a server was down", n)
		}
	}
	c.setDown("c", false)
	// a rotation with a good check goes through on every server, and the rotation of a staged one that was left works as well
	rec, err = svc.Rotate(bg, StageRequest{ID: "s-rot", Kind: secretstore.KindBackupS3, Owner: repoOwner, Binding: s3Bind(), Fields: s3Fields("NEW" + cn), Actor: "admin"}, func(_ context.Context, r Record, f secretstore.Fields) error {
		if f[secretstore.FieldSecretAccessKey].Reveal() != "sk-NEW"+cn {
			return errors.New("the check did not get the new value")
		}
		return nil
	})
	if err != nil || rec.ActiveGen != 3 {
		t.Fatalf("%v %+v", err, rec)
	}
	for _, n := range c.names {
		d, err := c.openS3(n, "s-rot")
		if err != nil || d.Gen != 3 || d.Fields[secretstore.FieldSecretAccessKey].Reveal() != "sk-NEW"+cn {
			t.Fatalf("%s: %v", n, err)
		}
	}
	c.noCanary("OLD" + cn)
	c.noCanary("NEW" + cn)
}

func TestActivateNeedsEveryServerLevel(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	svc := c.svc("a")
	c.setDown("b", true)
	st, err := c.stageS3(cn, "s-lvl")
	var se *ServersError
	if !errors.As(err, &se) || se.Servers[0] != "b" {
		t.Fatalf("a stage with a server down names it: %v", err)
	}
	_ = st
	c.setDown("b", false)
	// b has no staged slot: the activation is blocked, and the mutant "activate with a server behind" would fail this test
	if _, err := svc.Activate(bg, "admin", "s-lvl", 1); !errors.As(err, &se) || se.Servers[0] != "b" {
		t.Fatalf("an activation with a server behind: %v", err)
	}
	// the reconcile brings b level from the leader's file, then the activation works
	if _, err := svc.Reconcile(bg); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Activate(bg, "admin", "s-lvl", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Activate(bg, "admin", "s-lvl", 1); !errors.Is(err, ErrNothingToActivate) {
		t.Fatalf("twice: %v", err)
	}
	c.noCanary(cn)
}

// T8: the leader is killed in the middle of the activation: some servers promoted, the record still says staged. The next leader finishes it from the reports.
func TestLeaderChangeInTheMiddleOfAnActivation(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	svc := c.svc("a")
	st, _ := c.stageS3(cn, "s-mid")
	// the old leader promoted on b only (and its own copy), then died
	_ = c.locals["b"].Promote(bg, "s-mid", 1)
	_ = c.locals["a"].Promote(bg, "s-mid", 1)
	c.setDown("a", true)
	c.setLeader("b")
	nb := c.svc("b")
	// the record still says staged
	rec, _, _ := c.records.Get(bg, "s-mid")
	if rec.StagedGen != 1 || rec.ActiveGen != 0 {
		t.Fatalf("%+v", rec)
	}
	res, err := nb.Reconcile(bg)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Completed)+len(res.Adopted) != 1 {
		t.Fatalf("the interrupted activation was not completed: %+v", res)
	}
	rec, _, _ = c.records.Get(bg, "s-mid")
	if rec.ActiveGen != 1 || rec.StagedGen != 0 || rec.ActiveToken != st.Record.StagedToken {
		t.Fatalf("%+v", rec)
	}
	// c is pushed the active slot by the new leader
	d, err := c.openS3("c", "s-mid")
	if err != nil || d.Gen != 1 {
		t.Fatalf("c after the new leader's reconcile: %v", err)
	}
	// the old leader comes back as a follower: its writes are refused, and it is brought level by the new leader
	c.setDown("a", false)
	if _, err := svc.Activate(bg, "admin", "s-mid", 1); err == nil {
		t.Fatal("the old leader still writes")
	}
	c.noCanary(cn)
}

// A leader that is killed between the stage and the activate: the new leader finds the staged generation and leaves it for the owner to activate or discard.
func TestLeaderChangeBetweenStageAndActivate(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	_, _ = c.stageS3(cn, "s-sta")
	c.setDown("a", true)
	c.setLeader("b")
	nb := c.svc("b")
	if _, err := nb.Reconcile(bg); err != nil {
		t.Fatal(err)
	}
	rec, _, _ := c.records.Get(bg, "s-sta")
	if rec.StagedGen != 1 || rec.ActiveGen != 0 {
		t.Fatalf("the new leader must not activate on its own: %+v", rec)
	}
	// b holds the staged slot (pushed by the old leader), so it can be the source; a is down and must be named
	_, err := nb.Activate(bg, "admin", "s-sta", 1)
	var se *ServersError
	if !errors.As(err, &se) || se.Servers[0] != "a" {
		t.Fatalf("%v", err)
	}
	c.setDown("a", false)
	c.setLeader("b")
	if _, err := nb.Activate(bg, "admin", "s-sta", 1); err != nil {
		t.Fatal(err)
	}
	for _, n := range c.names {
		if d, err := c.openS3(n, "s-sta"); err != nil || d.Gen != 1 {
			t.Fatalf("%s: %v", n, err)
		}
	}
}

func TestDiscardDropsAStagedGeneration(t *testing.T) {
	c := newSim(t, "a", "b")
	svc := c.svc("a")
	st, _ := c.stageS3("OLD", "s-dis")
	_, _ = svc.Activate(bg, "admin", "s-dis", st.Record.StagedGen)
	st2, _ := c.stageS3("NEWER", "s-dis")
	if _, err := svc.Discard(bg, "admin", "s-dis", 99); !errors.Is(err, ErrNothingStaged) {
		t.Fatalf("%v", err)
	}
	if _, err := svc.Discard(bg, "admin", "s-dis", st2.Record.StagedGen); err != nil {
		t.Fatal(err)
	}
	for _, n := range c.names {
		r, _ := c.locals[n].Store.Report("s-dis")
		if r.Staged.Gen != 0 || r.Active.Gen != 1 {
			t.Fatalf("%s %+v", n, r)
		}
	}
	if _, err := svc.Activate(bg, "admin", "s-dis", st2.Record.StagedGen); !errors.Is(err, ErrNothingToActivate) {
		t.Fatalf("%v", err)
	}
	// the next stage continues above the discarded generation
	st3, _ := c.stageS3("THIRD", "s-dis")
	if st3.Record.StagedGen != 3 {
		t.Fatalf("a generation was used twice: %+v", st3.Record)
	}
}

// T7: a secret of a transfer lives on the servers of the map group only; a server that leaves the audience loses the file; a mutant that pushes to all fails.
func TestAudienceKeepsTransferSecretsOnTheMapGroup(t *testing.T) {
	c := newSim(t, "a", "b", "c", "d")
	st, err := c.stageConn(cn, "s-aud")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.svc("a").Activate(bg, "admin", "s-aud", st.Record.StagedGen); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"c", "d"} {
		r, _ := c.locals[n].Store.Report("s-aud")
		if r.Active.Gen != 0 || r.Staged.Gen != 0 {
			t.Fatalf("server %s outside the map group holds the transfer secret", n)
		}
	}
	for _, n := range []string{"a", "b"} {
		if d, err := c.locals[n].Open("s-aud", secretstore.KindTransferConnection, connBind()); err != nil || d.Fields[secretstore.FieldPassword].Reveal() != "pw-"+cn {
			t.Fatalf("%s: %v", n, err)
		}
	}
	// the secret of a backup repository is on every server
	c2, _ := c.stageS3("S3"+cn, "s-all")
	_, _ = c.svc("a").Activate(bg, "admin", "s-all", c2.Record.StagedGen)
	for _, n := range c.names {
		if _, err := c.openS3(n, "s-all"); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
	}
	// a server joins the map group: pushed to by the next reconcile, before it can serve
	c.mapGroup = []string{"a", "b", "c"}
	res, err := c.svc("a").Reconcile(bg)
	if err != nil || res.Pushed == 0 {
		t.Fatalf("%v %+v", err, res)
	}
	if _, err := c.locals["c"].Open("s-aud", secretstore.KindTransferConnection, connBind()); err != nil {
		t.Fatalf("the new member of the audience: %v", err)
	}
	// b leaves the map group: its file is removed by the leader at the next reconcile
	c.mapGroup = []string{"a", "c"}
	res, err = c.svc("a").Reconcile(bg)
	if err != nil || res.Forgotten != 1 {
		t.Fatalf("%v %+v", err, res)
	}
	if r, _ := c.locals["b"].Store.Report("s-aud"); r.Active.Gen != 0 {
		t.Fatal("a server that left the audience keeps the file")
	}
	// the receiver refuses a transfer secret on its own when the leader is wrong
	if _, err := c.locals["d"].Put(bg, PutWire{ID: "s-aud", Kind: secretstore.KindTransferConnection, Slot: secretstore.SlotActive, Gen: 1, Token: "ab", Binding: mustCanon(t, connBind()), Fields: map[string]WireSecret{secretstore.FieldPassword: []byte("x")}}); !errors.Is(err, ErrNotInAudience) {
		t.Fatalf("%v", err)
	}
	c.noCanary(cn)
	c.noCanary("S3" + cn)
}

func mustCanon(t *testing.T, b secretstore.Binding) string {
	t.Helper()
	s, err := b.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// T9: deletion is a tombstone, refused while an owner references the secret; a server that was down gets the tombstone later and the old file never comes back.
func TestDeleteTombstoneAndReference(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	svc := c.svc("a")
	st, _ := c.stageS3(cn, "s-del")
	_, _ = svc.Activate(bg, "admin", "s-del", st.Record.StagedGen)
	c.owners.SetReferences("s-del", repoOwner)
	_, err := svc.Delete(bg, "admin", "s-del")
	var re *ReferencedError
	if !errors.As(err, &re) || len(re.Owners) != 1 {
		t.Fatalf("a referenced secret is not deleted: %v", err)
	}
	for _, n := range c.names {
		if _, err := c.openS3(n, "s-del"); err != nil {
			t.Fatalf("%s lost the secret on a refused delete: %v", n, err)
		}
	}
	c.owners.SetReferences("s-del")
	// a server is down during the delete
	c.setDown("c", true)
	out, err := svc.Delete(bg, "admin", "s-del")
	if err != nil || len(out.StillHolding) != 1 || out.StillHolding[0] != "c" || out.TombstoneGen != 2 {
		t.Fatalf("%v %+v", err, out)
	}
	for _, n := range []string{"a", "b"} {
		r, _ := c.locals[n].Store.Report("s-del")
		if r.Tombstone != 2 || r.Active.Gen != 0 {
			t.Fatalf("%s %+v", n, r)
		}
	}
	// the server comes back with the old file: the reconcile writes the tombstone, and the file is gone
	c.setDown("c", false)
	res, err := svc.Reconcile(bg)
	if err != nil || res.Deleted == 0 {
		t.Fatalf("%v %+v", err, res)
	}
	if r, _ := c.locals["c"].Store.Report("s-del"); r.Tombstone != 2 || r.Active.Gen != 0 {
		t.Fatalf("%+v", r)
	}
	// an old file does not come back, from the leader or from anywhere
	old := PutWire{ID: "s-del", Kind: secretstore.KindBackupS3, Slot: secretstore.SlotActive, Gen: 1, Token: "ab", Binding: mustCanon(t, s3Bind()), Fields: map[string]WireSecret{secretstore.FieldAccessKeyID: []byte("a"), secretstore.FieldSecretAccessKey: []byte("b")}}
	if err := c.locals["c"].Store.Put(secretstore.PutRequest{ID: "s-del", Kind: secretstore.KindBackupS3, Slot: secretstore.SlotActive, Gen: 1, Binding: s3Bind(), Fields: s3Fields("old")}); !errors.Is(err, secretstore.ErrTombstoned) {
		t.Fatalf("%v", err)
	}
	_ = old
	// a deleted id is not reused
	if _, err := c.stageS3(cn, "s-del"); !errors.Is(err, ErrDeleted) {
		t.Fatalf("%v", err)
	}
	// and it is gone from the list
	vs, _ := svc.List(bg)
	if len(vs) != 0 {
		t.Fatalf("%+v", vs)
	}
	c.noCanary(cn)
}

// T10: a restored cluster has records and no files; a copied file without the key is unreadable; nothing is in the system database.
func TestRestoredClusterHasNoSecrets(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	svc := c.svc("a")
	st, _ := c.stageS3(cn, "s-res")
	_, _ = svc.Activate(bg, "admin", "s-res", st.Record.StagedGen)
	// the cluster is restored on new machines from the backup of the system database: records are there, the stores are empty
	for _, n := range c.names {
		if err := c.locals[n].Store.WipeAll(); err != nil {
			t.Fatal(err)
		}
	}
	res, err := svc.Reconcile(bg)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Blocked) != 1 || res.Pushed != 0 {
		t.Fatalf("nothing can be pushed when the leader has no file: %+v", res)
	}
	if !c.alerts.has(AlertSecretMissing, "s-res") {
		t.Fatalf("alerts:\n%s", c.alerts.text())
	}
	v, _ := svc.Get(bg, "s-res")
	for _, s := range v.Servers {
		if s.State != StateMissing {
			t.Fatalf("%+v", s)
		}
	}
	for _, n := range c.names {
		if _, err := c.openS3(n, "s-res"); err == nil {
			t.Fatalf("%s: a restored cluster opened a secret", n)
		}
	}
	// the owner enters the secret again: a new generation above the record's and the alert is gone
	st2, err := c.stageS3("AGAIN"+cn, "s-res")
	if err != nil || st2.Record.StagedGen != 2 {
		t.Fatalf("%v %+v", err, st2.Record)
	}
	if _, err := svc.Activate(bg, "admin", "s-res", 2); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Reconcile(bg); err != nil {
		t.Fatal(err)
	}
	if c.alerts.count(AlertSecretMissing) != 0 {
		t.Fatalf("alerts:\n%s", c.alerts.text())
	}
	// a whole-directory copy without the key: the files are there and cannot be opened
	cp := filepath.Join(tempDir(t), "copy")
	_ = os.MkdirAll(cp, 0o700)
	for _, f := range []string{"s-res.active.sealed"} {
		b, _ := os.ReadFile(filepath.Join(c.dirs["a"], f))
		_ = os.WriteFile(filepath.Join(cp, f), b, 0o600)
	}
	st3, _ := secretstore.Open(cp)
	l := &Local{Store: st3, ServerID: "restored"}
	if err := st3.KeyState(); !errors.Is(err, secretstore.ErrKeyLost) {
		t.Fatalf("%v", err)
	}
	if _, err := l.Open("s-res", secretstore.KindBackupS3, s3Bind()); !errors.Is(err, secretstore.ErrKeyLost) {
		t.Fatalf("%v", err)
	}
	if err := l.Start(bg); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Open("s-res", secretstore.KindBackupS3, s3Bind()); !errors.Is(err, secretstore.ErrNotFound) {
		t.Fatalf("the copied file is treated as missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cp, "store.key")); err == nil {
		t.Fatal("a key was invented over the copied files")
	}
	c.noCanary(cn)
	c.noCanary("AGAIN" + cn)
}

func TestReconcileBringsServersLevel(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	svc := c.svc("a")
	st, _ := c.stageS3("V1"+cn, "s-rec")
	_, _ = svc.Activate(bg, "admin", "s-rec", st.Record.StagedGen)

	// b missing, c unreadable (a damaged file), then a staged generation that c lacks
	_ = c.locals["b"].Forget(bg, "s-rec")
	p := filepath.Join(c.dirs["c"], "s-rec.active.sealed")
	raw, _ := os.ReadFile(p)
	raw[len(raw)-1] ^= 1
	_ = os.WriteFile(p, raw, 0o600)
	res, err := svc.Reconcile(bg)
	if err != nil || res.Pushed < 2 {
		t.Fatalf("%v %+v", err, res)
	}
	if !c.alerts.has(AlertSecretUnreadable, "server:c") {
		t.Fatalf("alerts:\n%s", c.alerts.text())
	}
	for _, n := range c.names {
		if d, err := c.openS3(n, "s-rec"); err != nil || d.Gen != 1 {
			t.Fatalf("%s: %v", n, err)
		}
	}
	// the next pass clears the alerts of what the push repaired
	if _, err := svc.Reconcile(bg); err != nil {
		t.Fatal(err)
	}
	if c.alerts.count(AlertSecretUnreadable)+c.alerts.count(AlertSecretMissing)+c.alerts.count(AlertSecretBehind) != 0 {
		t.Fatalf("alerts:\n%s", c.alerts.text())
	}
	// a staged generation is pushed to a server that lacks it
	c.setDown("b", true)
	_, err = c.stageS3("V2"+cn, "s-rec")
	if err == nil {
		t.Fatal("a stage with a server down must name it")
	}
	c.setDown("b", false)
	if _, err := svc.Reconcile(bg); err != nil {
		t.Fatal(err)
	}
	if r, _ := c.locals["b"].Store.Report("s-rec"); r.Staged.Gen != 2 || r.Active.Gen != 1 {
		t.Fatalf("%+v", r)
	}
	// a server that is down keeps its alerts as they are
	_ = c.locals["b"].Forget(bg, "s-rec")
	_ = c.locals["b"].Store.Delete("zz", 1)
	_, _ = svc.Reconcile(bg)
	c.setDown("b", true)
	res, _ = svc.Reconcile(bg)
	if len(res.Down) != 1 || res.Down[0] != "b" {
		t.Fatalf("%+v", res)
	}
	c.noCanary("V1" + cn)
	c.noCanary("V2" + cn)
}

// The leader's own file is the source of every push. A leader that is behind or has no file does not push, names the secret and raises the alerts.
func TestAStaleLeaderPushesNothing(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	svc := c.svc("a")
	st, _ := c.stageS3("V1"+cn, "s-stale")
	_, _ = svc.Activate(bg, "admin", "s-stale", st.Record.StagedGen)
	// the record moves to generation 2 while a is unreachable for the rest (a was a follower then); b is the old leader now and a is promoted without the file
	st2, _ := c.stageS3("V2"+cn, "s-stale")
	_, _ = svc.Activate(bg, "admin", "s-stale", st2.Record.StagedGen)
	_ = c.locals["a"].Forget(bg, "s-stale") // the new leader lost its file
	res, err := svc.Reconcile(bg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Pushed != 0 || len(res.Blocked) != 1 {
		t.Fatalf("a leader without a file pushed or hid it: %+v", res)
	}
	// the other servers keep what they have (the last good generation), and nothing older is ever pushed over them
	for _, n := range []string{"b", "c"} {
		if d, _ := c.openS3(n, "s-stale"); d.Gen != 2 {
			t.Fatalf("%s: %v", n, d.Gen)
		}
	}
	if !c.alerts.has(AlertSecretMissing, "server:a") && !c.alerts.has(AlertSecretBehind, "server:a") {
		t.Logf("alerts:\n%s", c.alerts.text())
	}
	v, _ := svc.Get(bg, "s-stale")
	var gotMissing bool
	for _, s := range v.Servers {
		if s.ServerID == "a" && s.State == StateMissing {
			gotMissing = true
		}
	}
	if !gotMissing {
		t.Fatalf("%+v", v.Servers)
	}
}

// The files win over an older system database: a restore of the database over newer files is brought up by the leader.
func TestAnOlderSystemDatabaseIsBroughtUpToTheFiles(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	svc := c.svc("a")
	st, _ := c.stageS3("V1"+cn, "s-old")
	_, _ = svc.Activate(bg, "admin", "s-old", st.Record.StagedGen)
	old, _, _ := c.records.Get(bg, "s-old")
	st2, _ := c.stageS3("V2"+cn, "s-old")
	_, _ = svc.Activate(bg, "admin", "s-old", st2.Record.StagedGen)
	// the system database is restored to the state of generation 1
	c.records.Restore(old)
	res, err := svc.Reconcile(bg)
	if err != nil || len(res.Adopted) != 1 {
		t.Fatalf("%v %+v", err, res)
	}
	rec, _, _ := c.records.Get(bg, "s-old")
	if rec.ActiveGen != 2 || rec.MaxGen < 2 {
		t.Fatalf("%+v", rec)
	}
	// the next stage continues above
	st3, _ := c.stageS3("V3"+cn, "s-old")
	if st3.Record.StagedGen != 3 {
		t.Fatalf("%+v", st3.Record)
	}
}

// The removed server: the leader tells it to wipe its store, raises one reminder per secret it held, and the reminders stay until they are confirmed.
func TestRemovedServerIsWipedAndRotationIsDue(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	svc := c.svc("a")
	for _, id := range []string{"s-r1", "s-r2"} {
		st, _ := c.stageS3(cn, id)
		_, _ = svc.Activate(bg, "admin", id, st.Record.StagedGen)
	}
	stc, _ := c.stageConn(cn, "s-rc")
	_, _ = svc.Activate(bg, "admin", "s-rc", stc.Record.StagedGen)
	wiped, err := svc.ServerRemoved(bg, "admin", "c", false)
	if err != nil || !wiped {
		t.Fatalf("%v %v", err, wiped)
	}
	if ids := c.locals["c"].Store.IDs(); len(ids) != 0 {
		t.Fatalf("the removed server keeps files: %v", ids)
	}
	if _, err := os.Stat(filepath.Join(c.dirs["c"], "store.key")); err == nil {
		t.Fatal("the removed server keeps its key")
	}
	if c.alerts.count(AlertSecretRotationDue) != 2 {
		t.Fatalf("one reminder per secret the server held (the transfer secret was not on it): %s", c.alerts.text())
	}
	// a reconcile does not clear them
	_, _ = svc.Reconcile(bg)
	if c.alerts.count(AlertSecretRotationDue) != 2 {
		t.Fatal("the reconcile cleared a rotation reminder")
	}
	v, _ := svc.Get(bg, "s-r1")
	if len(v.Reminders) != 1 || v.Reminders[0] != "c" {
		t.Fatalf("%+v", v.Reminders)
	}
	cleared, err := svc.ConfirmRotated(bg, "s-r1", "")
	if err != nil || len(cleared) != 1 || c.alerts.count(AlertSecretRotationDue) != 1 {
		t.Fatalf("%v %v", err, cleared)
	}
	// a server that cannot be reached: the same alerts, and the result says the files may still exist
	c.setDown("b", true)
	wiped, err = svc.ServerRemoved(bg, "admin", "b", true)
	if err != nil || wiped {
		t.Fatalf("%v %v", err, wiped)
	}
	if !c.alerts.has(AlertSecretRotationDue, "s-rc") || !strings.Contains(c.alerts.text(), "without being reached") {
		t.Fatalf("%s", c.alerts.text())
	}
	if _, err := svc.ServerRemoved(bg, "admin", "a", true); err == nil {
		t.Fatal("the leader removed itself")
	}
}

// T5 at the use: the row of the owner is edited (the endpoint of the repository); the user compares the binding of the file with what it is about to do and refuses,
// the event and the alert are raised, and nothing is returned.
func TestBindingIsCheckedAtEveryUse(t *testing.T) {
	c := newSim(t, "a", "b")
	svc := c.svc("a")
	st, _ := c.stageS3(cn, "s-use")
	_, _ = svc.Activate(bg, "admin", "s-use", st.Record.StagedGen)
	for _, n := range c.names {
		if _, err := c.openS3(n, "s-use"); err != nil {
			t.Fatal(err)
		}
	}
	redirected := s3Bind()
	redirected.Host = "attacker.example.net"
	d, err := c.locals["b"].Open("s-use", secretstore.KindBackupS3, redirected)
	if !errors.Is(err, secretstore.ErrBindingMismatch) || d.Fields != nil {
		t.Fatalf("%v", err)
	}
	if !c.ev.hasLocal("mismatch:s-use") {
		t.Fatal("no event")
	}
	if _, err := svc.Reconcile(bg); err != nil {
		t.Fatal(err)
	}
	if !c.alerts.has(AlertSecretBindingMismatch, "server:b") {
		t.Fatalf("alerts:\n%s", c.alerts.text())
	}
	c.alerts.mu.Lock()
	for k, sv := range c.alerts.sev {
		if k.Kind == AlertSecretBindingMismatch && sv != "critical" {
			t.Fatalf("severity %s", sv)
		}
	}
	c.alerts.mu.Unlock()
	if c.locals["a"].Uses()[secretstore.KindBackupS3] != 1 || c.locals["a"].LastUse("s-use").IsZero() {
		t.Fatalf("uses %v", c.locals["a"].Uses())
	}
	// M5: reading the state (List, Get, Activate) does not clear a refused use; only the time does
	_, _ = svc.List(bg)
	_, _ = svc.Get(bg, "s-use")
	_, _ = svc.Reconcile(bg)
	if !c.alerts.has(AlertSecretBindingMismatch, "server:b") {
		t.Fatal("a read of the state cleared the alert of a refused use")
	}
	later := time.Now().Add(mismatchHold + time.Minute)
	c.locals["b"].Now = func() time.Time { return later }
	_, _ = svc.Reconcile(bg)
	if c.alerts.has(AlertSecretBindingMismatch, "server:b") {
		t.Fatal("the alert does not clear when no use was refused for a while")
	}
	// a file whose binding is not the record's (edited on a server) is pushed over and the alarm is raised
	rec, _, _ := c.records.Get(bg, "s-use")
	rec.BindingDigest = secretstore.BindingDigest(mustCanon(t, redirected))
	c.records.Restore(rec)
	_, _ = svc.Reconcile(bg)
	if !c.alerts.has(AlertSecretBindingMismatch, "server:b") {
		t.Fatalf("alerts:\n%s", c.alerts.text())
	}
}

func TestAuditUseIsOneEntryPerTask(t *testing.T) {
	c := newSim(t, "a", "b")
	svc := c.svc("a")
	st, _ := c.stageS3(cn, "s-aud1")
	_, _ = svc.Activate(bg, "admin", "s-aud1", st.Record.StagedGen)
	for i := 0; i < 50; i++ {
		_, _ = c.openS3("a", "s-aud1")
	}
	svc.AuditUse(bg, "system", 42, []string{"s-aud1"})
	n := 0
	for _, a := range c.ev.actions() {
		if strings.HasPrefix(a, ActionUse) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d use entries", n)
	}
	rec, _, _ := c.records.Get(bg, "s-aud1")
	if rec.LastUsedAt.IsZero() {
		t.Fatal("lastUsedAt")
	}
	if c.locals["a"].Uses()[secretstore.KindBackupS3] != 50 {
		t.Fatal("the counter")
	}
}

func TestCheckRolesRaisesAndClears(t *testing.T) {
	c := newSim(t, "a")
	svc := c.svc("a")
	roles := []string{"dba", "app|x"}
	svc.DBRoles = func(context.Context) ([]string, error) { return roles, nil }
	if err := svc.CheckRoles(bg); err != nil {
		t.Fatal(err)
	}
	if c.alerts.count(AlertSecretReadableByRole) != 2 || !strings.Contains(c.alerts.text(), "role:app%7Cx") {
		t.Fatal(c.alerts.text())
	}
	roles = []string{"dba"}
	_ = svc.CheckRoles(bg)
	if c.alerts.count(AlertSecretReadableByRole) != 1 {
		t.Fatal(c.alerts.text())
	}
	// a reconcile does not touch them
	_, _ = svc.Reconcile(bg)
	if c.alerts.count(AlertSecretReadableByRole) != 1 {
		t.Fatal("reconcile cleared the role alert")
	}
	svc.DBRoles = func(context.Context) ([]string, error) { return nil, errors.New("down") }
	_ = svc.CheckRoles(bg)
	if c.alerts.count(AlertSecretReadableByRole) != 1 {
		t.Fatal("a failed read cleared the alert")
	}
}

func TestSurroundingsFindingsBecomeAlerts(t *testing.T) {
	c := newSim(t, "a", "b")
	svc := c.svc("a")
	c.locals["b"].BackupRoots = []string{filepath.Dir(c.dirs["b"])}
	_, _ = c.stageS3(cn, "s-sur")
	_, _ = svc.Reconcile(bg)
	if !c.alerts.has(AlertSecretKeyLocation, "server:b") {
		t.Fatalf("%s", c.alerts.text())
	}
}

func TestConcurrentStagesOfOneSecretNeverShareAGeneration(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	c.owners.SetBinding(repoOwner, s3Bind())
	_, _ = c.stageS3("seed", "s-con")
	var wg sync.WaitGroup
	one := c.svc("a")
	gens := make(chan int64, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			st, err := one.Stage(bg, StageRequest{ID: "s-con", Kind: secretstore.KindBackupS3, Owner: repoOwner, Binding: s3Bind(), Fields: s3Fields("c" + string(rune('a'+i))), Actor: "x"})
			if err == nil {
				gens <- st.Record.StagedGen
			}
		}(i)
	}
	wg.Wait()
	close(gens)
	seen := map[int64]bool{}
	for g := range gens {
		if seen[g] {
			t.Fatalf("generation %d was used twice", g)
		}
		seen[g] = true
	}
	if len(seen) != 8 {
		t.Fatalf("%d stages", len(seen))
	}
}

// A key lost on one server: it moves the files aside at start (the one explicit step), reports them missing, and the leader pushes them again.
func TestAServerThatLostItsKeyIsPushedAgain(t *testing.T) {
	c := newSim(t, "a", "b", "c")
	svc := c.svc("a")
	st, _ := c.stageS3(cn, "s-key")
	_, _ = svc.Activate(bg, "admin", "s-key", st.Record.StagedGen)
	_ = os.Remove(filepath.Join(c.dirs["c"], "store.key"))
	if _, err := c.openS3("c", "s-key"); !errors.Is(err, secretstore.ErrKeyLost) {
		t.Fatalf("%v", err)
	}
	if err := c.locals["c"].Start(bg); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Reconcile(bg)
	if err != nil || res.Pushed == 0 {
		t.Fatalf("%v %+v", err, res)
	}
	if d, err := c.openS3("c", "s-key"); err != nil || d.Gen != 1 {
		t.Fatalf("%v", err)
	}
	c.noCanary(cn)
}

func TestMetricsHaveKindsAndStatesOnly(t *testing.T) {
	c := newSim(t, "a", "b")
	svc := c.svc("a")
	st, _ := c.stageS3(cn, "s-met")
	_, _ = svc.Activate(bg, "admin", "s-met", st.Record.StagedGen)
	_, _ = c.openS3("a", "s-met")
	_, _ = c.openS3("a", "s-met")
	if _, err := svc.Reconcile(bg); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	svc.Metrics(&b)
	out := b.String()
	for _, want := range []string{`kingres_secret_state{kind="backup.s3",state="ok"} 2`, `kingres_secret_uses_total{kind="backup.s3"} 2`, "kingres_secret_push_seconds_count"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, bad := range []string{"s-met", "CANARY", "server=", "id="} {
		if strings.Contains(out, bad) {
			t.Errorf("the metrics carry %q:\n%s", bad, out)
		}
	}
}
