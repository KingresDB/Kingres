// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/checkpoint"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/testdir"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/trust"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

var t0 = time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)

type testWitness struct {
	name  string
	priv  ed25519.PrivateKey
	indep bool
}

func newTestWitnesses(n int) []testWitness {
	var out []testWitness
	for i := 0; i < n; i++ {
		out = append(out, testWitness{name: fmt.Sprintf("w%d.example", i+1), priv: newSigner(byte(40 + i)).priv})
	}
	return out
}

func (w testWitness) cosigner() witness.Cosigner {
	c, err := witness.NewCosigner(w.name, w.priv.Public().(ed25519.PublicKey))
	if err != nil {
		panic(err)
	}
	c.Independent = w.indep
	c.Operator = "test operator"
	return c
}

// setPolicy rewrites the trust file of a publication with a witness policy (through trust.Marshal, so that the writer is tested too).
func setPolicy(t *testing.T, trustPath string, ws []testWitness, k int, age time.Duration) {
	t.Helper()
	data, err := os.ReadFile(trustPath)
	if err != nil {
		t.Fatal(err)
	}
	f, err := trust.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	p := witness.Policy{Threshold: k, MaxAge: age}
	for _, w := range ws {
		p.Witnesses = append(p.Witnesses, w.cosigner())
	}
	f.Witness = &trust.WitnessPolicy{Policy: p}
	out, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trustPath, out, 0o644); err != nil {
		t.Fatal(err)
	}
	// the file reads back to the same policy
	back, err := trust.Parse(out)
	if err != nil || back.Witness == nil || back.Witness.Threshold != k || len(back.Witness.Witnesses) != len(ws) {
		t.Fatalf("the policy did not survive a write: %v", err)
	}
}

// cosign attaches the cosignatures of the witnesses, at the given times, to a note.
func cosign(t *testing.T, note string, ws []testWitness, times []time.Time) string {
	t.Helper()
	n, err := signednote.Parse([]byte(note))
	if err != nil {
		t.Fatal(err)
	}
	var cs []witness.Cosignature
	for i, w := range ws {
		c, err := witness.Sign(w.priv, w.name, n.Text, times[i].Unix())
		if err != nil {
			t.Fatal(err)
		}
		cs = append(cs, c)
	}
	out, err := witness.Attach([]byte(note), cs)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func same(t time.Time, n int) []time.Time {
	out := make([]time.Time, n)
	for i := range out {
		out[i] = t
	}
	return out
}

func readCheckpoint(t *testing.T, p *publication) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(p.logDir, "checkpoint"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func cpArgs(p *publication, more ...string) []string {
	return append([]string{"checkpoint", "--trust", p.trust, "--log", p.log(), "--source", p.dir}, more...)
}

func at(t time.Time) string { return t.Format(time.RFC3339) }

func TestWithoutAPolicyWitnessesAreOnlyAWarning(t *testing.T) {
	p := newPublicationKind(t, true, 300, 700)
	code, out, errs := run(t, cpArgs(p, "--now", at(t0))...)
	if code != 0 || !strings.Contains(out, "witnesses: not checked") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	// a checkpoint that carries cosignatures is judged the same: nobody listed the witnesses
	ws := newTestWitnesses(3)
	p.write(t, "checkpoint", cosign(t, readCheckpoint(t, p), ws, same(t0, 3)))
	if code, out, _ := run(t, cpArgs(p, "--now", at(t0))...); code != 0 || !strings.Contains(out, "witnesses: not checked") {
		t.Fatalf("%d %s", code, out)
	}
	// --require-witnesses turns the missing policy into a failure
	code, out, _ = run(t, cpArgs(p, "--now", at(t0), "--require-witnesses")...)
	if code != 1 || !strings.Contains(out, "witnesses") || !strings.Contains(out, "no witness_policy") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestPolicyMetAndItsOutput(t *testing.T) {
	p := newPublicationKind(t, true, 300, 700)
	ws := newTestWitnesses(4)
	ws[0].indep, ws[1].indep = true, true
	setPolicy(t, p.trust, ws, 3, 24*time.Hour)
	p.write(t, "checkpoint", cosign(t, readCheckpoint(t, p), ws[:3], same(t0.Add(-time.Hour), 3)))
	code, out, errs := run(t, cpArgs(p, "--now", at(t0))...)
	if code != 0 || !strings.Contains(out, "witnesses: 4 listed, 3 valid, 2 independent") || !strings.Contains(out, "newest cosignature found") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if strings.Contains(out, "no independent witness") {
		t.Fatalf("independent witnesses counted but the output says none: %s", out)
	}
	// the JSON carries the same lines
	_, js, _ := run(t, cpArgs(p, "--now", at(t0), "--json")...)
	var o jsonOutput
	if err := json.Unmarshal([]byte(js), &o); err != nil || !o.Verified || !strings.Contains(strings.Join(o.Notes, "\n"), "witnesses: 4 listed") {
		t.Fatalf("%v %s", err, js)
	}
	// no independent witness among the ones that counted
	ws2 := newTestWitnesses(4)
	setPolicy(t, p.trust, ws2, 3, 24*time.Hour)
	p.write(t, "checkpoint", cosign(t, readCheckpoint(t, p), ws2[:3], same(t0, 3)))
	_, out, _ = run(t, cpArgs(p, "--now", at(t0))...)
	if !strings.Contains(out, "no independent witness") {
		t.Fatalf("%s", out)
	}
}

func TestPolicyFailures(t *testing.T) {
	p := newPublicationKind(t, true, 300, 700)
	ws := newTestWitnesses(4)
	setPolicy(t, p.trust, ws, 3, 24*time.Hour)
	base := readCheckpoint(t, p)
	fresh := same(t0, 3)
	cases := map[string]struct {
		note string
		want string
	}{
		"stripped":        {base, "stripped"},
		"below threshold": {cosign(t, base, ws[:2], same(t0, 2)), "2 of the 3"},
		"one stale":       {cosign(t, base, ws[:3], []time.Time{t0, t0, t0.Add(-48 * time.Hour)}), "older than the maximum age"},
		"all stale":       {cosign(t, base, ws[:3], same(t0.Add(-72*time.Hour), 3)), "older than the maximum age"},
		"future":          {cosign(t, base, ws[:3], []time.Time{t0, t0, t0.Add(3 * time.Hour)}), "future"},
		"stranger":        {cosign(t, base, []testWitness{ws[0], ws[1], newTestWitnesses(9)[8]}, fresh), "2 of the 3"},
	}
	for name, c := range cases {
		p.write(t, "checkpoint", c.note)
		code, out, _ := run(t, cpArgs(p, "--now", at(t0))...)
		if code != 1 || strings.Contains(out, "VERIFIED") || !strings.Contains(out, c.want) || !strings.Contains(out, "witnesses") {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}
	// a cosignature of a listed witness that does not verify (a flipped bit) counts for nothing and is reported
	good := cosign(t, base, ws[:3], fresh)
	n, _ := signednote.Parse([]byte(good))
	n.Signatures[len(n.Signatures)-1].Sig[20] ^= 1
	p.write(t, "checkpoint", rebuild(n))
	code, out, _ := run(t, cpArgs(p, "--now", at(t0))...)
	if code != 1 || !strings.Contains(out, "does not verify") {
		t.Fatalf("forged: %d %s", code, out)
	}
	// cosignatures copied from the checkpoint of another log do not verify here and count for nothing
	p2 := newPublicationKind(t, true, 100, 200)
	other := cosign(t, p2.signer.note(p2.origin, 200, refMTH(p2.all[:200])), ws[:3], fresh)
	on, _ := signednote.Parse([]byte(other))
	bn, _ := signednote.Parse([]byte(base))
	bn.Signatures = append(bn.Signatures, on.Signatures[1:]...)
	p.write(t, "checkpoint", rebuild(bn))
	code, out, _ = run(t, cpArgs(p, "--now", at(t0))...)
	if code != 1 {
		t.Fatalf("a replayed cosignature: %d %s", code, out)
	}
}

func rebuild(n *signednote.Note) string {
	out := string(n.Text) + "\n"
	for _, s := range n.Signatures {
		out += sigLineOf(s)
	}
	return out
}

func sigLineOf(s signednote.Signature) string {
	if c, ok := witness.FromSignature(s); ok {
		return c.Line()
	}
	id := []byte{byte(s.ID >> 24), byte(s.ID >> 16), byte(s.ID >> 8), byte(s.ID)}
	return "— " + s.Name + " " + base64.StdEncoding.EncodeToString(append(id, s.Sig...)) + "\n"
}

func TestMaxAgeOverrideAndAsOf(t *testing.T) {
	p := newPublicationKind(t, true, 300, 700)
	orig := readCheckpoint(t, p)
	ws := newTestWitnesses(4)
	setPolicy(t, p.trust, ws, 3, 24*time.Hour)
	times := []time.Time{t0, t0.Add(-time.Hour), t0.Add(-2 * time.Hour)}
	p.write(t, "checkpoint", cosign(t, orig, ws[:3], times))
	// fresh at t0
	if code, out, _ := run(t, cpArgs(p, "--now", at(t0))...); code != 0 {
		t.Fatalf("%d %s", code, out)
	}
	// thirty days later the archive is stale
	later := t0.Add(30 * 24 * time.Hour)
	if code, out, _ := run(t, cpArgs(p, "--now", at(later))...); code != 1 || !strings.Contains(out, "older than the maximum age") {
		t.Fatalf("stale now: %d %s", code, out)
	}
	// --max-age replaces the age of the policy
	if code, out, _ := run(t, cpArgs(p, "--now", at(later), "--max-age", "1000h")...); code != 0 {
		t.Fatalf("max-age: %d %s", code, out)
	}
	if code, _, errs := run(t, cpArgs(p, "--now", at(t0), "--max-age", "banana")...); code != 2 || !strings.Contains(errs, "--max-age") {
		t.Fatalf("bad max-age: %d %s", code, errs)
	}
	// as of the time of the archive it verifies, and the output says what was not checked
	code, out, _ := run(t, cpArgs(p, "--now", at(later), "--as-of", at(t0.Add(time.Hour)))...)
	if code != 0 || !strings.Contains(out, "not checked for freshness") || !strings.Contains(out, "verified as of "+at(t0.Add(time.Hour))) || !strings.Contains(out, "newest cosignature found: "+at(t0)) {
		t.Fatalf("as-of: %d %s", code, out)
	}
	// as of a time before a cosignature: the statement contradicts the evidence
	code, out, _ = run(t, cpArgs(p, "--now", at(later), "--as-of", at(t0.Add(-90*time.Minute)))...)
	if code != 1 || !strings.Contains(out, "future") {
		t.Fatalf("as-of before a cosignature: %d %s", code, out)
	}
	// as of a time far after: the age is judged at that time
	if code, out, _ := run(t, cpArgs(p, "--now", at(later), "--as-of", at(t0.Add(100*time.Hour)))...); code != 1 {
		t.Fatalf("as-of too late: %d %s", code, out)
	}
	// cosigned: no age judgement, bound to the newest cosignature
	code, out, _ = run(t, cpArgs(p, "--now", at(later), "--as-of", "cosigned")...)
	if code != 0 || !strings.Contains(out, "not checked for freshness") || !strings.Contains(out, "the newest cosignature") {
		t.Fatalf("cosigned: %d %s", code, out)
	}
	// cosigned does not rescue a checkpoint below the threshold
	p.write(t, "checkpoint", cosign(t, orig, ws[:2], same(t0, 2)))
	if code, out, _ := run(t, cpArgs(p, "--now", at(later), "--as-of", "cosigned")...); code != 1 {
		t.Fatalf("cosigned below threshold: %d %s", code, out)
	}
	if code, _, errs := run(t, cpArgs(p, "--as-of", "yesterday")...); code != 2 || !strings.Contains(errs, "--as-of") {
		t.Fatalf("bad as-of: %d %s", code, errs)
	}
}

func TestSkewWarning(t *testing.T) {
	p := newPublicationKind(t, true, 300, 700)
	ws := newTestWitnesses(4)
	setPolicy(t, p.trust, ws, 3, 24*time.Hour)
	p.write(t, "checkpoint", cosign(t, readCheckpoint(t, p), ws[:3], []time.Time{t0, t0.Add(-time.Hour), t0}))
	code, out, _ := run(t, cpArgs(p, "--now", at(t0))...)
	if code != 0 || !strings.Contains(out, "max_cosignature_skew") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestEpochNote(t *testing.T) {
	p := newPublicationKind(t, true, 300, 700)
	root := refMTH(p.all[:700])
	cl := witness.Closing{Old: p.origin, Size: 650, Root: root, New: p.origin, Epoch: 3}
	text := fmt.Sprintf("%s\n700\n%s\n%s\n%s\n", p.origin, base64.StdEncoding.EncodeToString(root[:]), cl.Extensions()[0], cl.Extensions()[1])
	note := witness.SignNote(p.signer.priv, p.origin, []byte(text))
	p.write(t, "checkpoint", string(note))
	code, out, errs := run(t, cpArgs(p, "--now", at(t0))...)
	if code != 0 || !strings.Contains(out, "epoch 3 claimed by this checkpoint (UNVERIFIED") || !strings.Contains(out, "size 650") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
}

func TestTrustFileWithAPolicyOfTheWrongShapeIsRefused(t *testing.T) {
	p := newPublicationKind(t, true, 300, 700)
	ws := newTestWitnesses(4)
	setPolicy(t, p.trust, ws, 3, 24*time.Hour)
	data, _ := os.ReadFile(p.trust)
	cases := map[string]string{
		"k = n/2":            strings.Replace(string(data), `"threshold": 3`, `"threshold": 2`, 1),
		"k above n":          strings.Replace(string(data), `"threshold": 3`, `"threshold": 5`, 1),
		"no age":             strings.Replace(string(data), `"max_cosignature_age"`, `"max_cosignature_agx"`, 1),
		"unknown member":     strings.Replace(string(data), `"threshold": 3`, `"threshold": 3, "quorum": 1`, 1),
		"unknown in witness": strings.Replace(string(data), `"operator"`, `"owner"`, 1),
		"f too large":        strings.Replace(string(data), `"threshold": 3`, `"threshold": 3, "assumed_colluding": 2`, 1),
		"a key of type 0x06": strings.Replace(string(data), ws[0].cosigner().VKey(), ws[0].name+"+00000000+"+base64.StdEncoding.EncodeToString(append([]byte{6}, make([]byte, 32)...)), 1),
		"name differs":       strings.Replace(string(data), `"name": "w1.example"`, `"name": "w9.example"`, 1),
	}
	for name, c := range cases {
		f := filepath.Join(testdir.New(t), "trust.json")
		if err := os.WriteFile(f, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
		code, out, errs := run(t, "checkpoint", "--trust", f, "--log", p.log(), "--source", p.dir)
		if code != 2 || strings.Contains(out, "VERIFIED") {
			t.Errorf("%s: %d %s %s", name, code, out, errs)
		}
	}
	// the reserved member stays empty
	f := filepath.Join(testdir.New(t), "trust.json")
	_ = os.WriteFile(f, []byte(strings.Replace(string(data), `"witnesses": []`, `"witnesses": ["x"]`, 1)), 0o644)
	if code, _, _ := run(t, "checkpoint", "--trust", f, "--log", p.log(), "--source", p.dir); code != 2 {
		t.Fatalf("witnesses member: %d", code)
	}
	// a recommendation is printed, not an error: 2 of 3
	setPolicy(t, p.trust, ws[:3], 2, 24*time.Hour)
	p.write(t, "checkpoint", cosign(t, readCheckpoint(t, p), ws[:2], same(t0, 2)))
	code, out, _ := run(t, cpArgs(p, "--now", at(t0))...)
	if code != 0 || !strings.Contains(out, "recommended") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestWitnessCheckCommand(t *testing.T) {
	p := newPublicationKind(t, true, 300, 700)
	ws := newTestWitnesses(4)
	note := filepath.Join(testdir.New(t), "cp")
	// no policy: fails, the point of the command
	_ = os.WriteFile(note, []byte(readCheckpoint(t, p)), 0o644)
	if code, out, _ := run(t, "witness", "check", note, "--trust", p.trust, "--log", p.log(), "--now", at(t0)); code != 1 {
		t.Fatalf("no policy: %d %s", code, out)
	}
	setPolicy(t, p.trust, ws, 3, 24*time.Hour)
	_ = os.WriteFile(note, []byte(cosign(t, readCheckpoint(t, p), ws[:3], same(t0, 3))), 0o644)
	code, out, errs := run(t, "witness", "check", "--trust", p.trust, note, "--log", p.log(), "--now", at(t0))
	if code != 0 || !strings.Contains(out, "witnesses: 4 listed, 3 valid") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	_ = os.WriteFile(note, []byte(readCheckpoint(t, p)), 0o644)
	if code, out, _ := run(t, "witness", "check", note, "--trust", p.trust, "--log", p.log(), "--now", at(t0)); code != 1 || !strings.Contains(out, "stripped") {
		t.Fatalf("stripped: %d %s", code, out)
	}
	if code, _, _ := run(t, "witness", "check", "--trust", p.trust); code != 2 {
		t.Fatalf("no file: %d", code)
	}
	if code, _, _ := run(t, "witness", "bogus"); code != 2 {
		t.Fatalf("unknown subcommand: %d", code)
	}
}

// The monitor goes through the checkpoint command: a policy applies to every poll and the state does not change format.
func TestMonitorAppliesThePolicy(t *testing.T) {
	w, a, st := monitorWorld(t)
	_ = a
	ws := newTestWitnesses(4)
	setPolicy(t, w.trust, ws, 3, 24*time.Hour)
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	srv := serve(t, w)
	// the logs carry no cosignature: the first poll fails at step witnesses and the state is not written for the log
	code, out, _ := run(t, w.monitorArgs(srv, st, 1)...)
	if code != 1 || !strings.Contains(out, "witnesses") {
		t.Fatalf("stripped: %d %s", code, out)
	}
	// cosign every checkpoint of the publication
	_ = filepath.WalkDir(w.dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "checkpoint" {
			b, _ := os.ReadFile(path)
			_ = os.WriteFile(path, []byte(cosign(t, string(b), ws[:3], same(now, 3))), 0o644)
		}
		return nil
	})
	code, out, errs := run(t, w.monitorArgs(srv, st, 1)...)
	if code != 0 || !strings.Contains(out, "witnesses: 4 listed, 3 valid") {
		t.Fatalf("cosigned: %d %s %s", code, out, errs)
	}
	// the state files hold the log's lines only and read back: a second run on the same state is fine
	if code, out, _ := run(t, w.monitorArgs(srv, st, 1)...); code != 0 {
		t.Fatalf("second run: %d %s", code, out)
	}
}

// H1: the witnesses follow the aggregate log only. A chain log judged on its own under a policy is "not witnessed" and fails (status 1), in
// every command that judges one log; inside a check of a publication (aggregate, bundle) it is covered by the aggregate of the run.
func TestAChainLogJudgedOnItsOwnFailsUnderAPolicy(t *testing.T) {
	p := newPublication(t, 300, 700)
	ws := newTestWitnesses(3)
	setPolicy(t, p.trust, ws, 3, 24*time.Hour)
	code, out, errs := run(t, cpArgs(p, "--now", at(t0))...)
	if code != 1 || !strings.Contains(out+errs, "not witnessed") {
		t.Fatalf("checkpoint: %d %s %s", code, out, errs)
	}
	note := filepath.Join(testdir.New(t), "cp.note")
	if err := os.WriteFile(note, []byte(readCheckpoint(t, p)), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs = run(t, "witness", "check", note, "--trust", p.trust, "--log", p.log(), "--now", at(t0))
	if code != 1 || !strings.Contains(out+errs, "not witnessed") {
		t.Fatalf("witness check: %d %s %s", code, out, errs)
	}
	// without a policy the same command does what it did before (a warning)
	q := newPublication(t, 300, 700)
	if code, out, errs := run(t, cpArgs(q, "--now", at(t0))...); code != 0 {
		t.Fatalf("no policy: %d %s %s", code, out, errs)
	}
}

// A bundle under a policy: the aggregate is judged on its cosignatures and must name every chain log of the bundle.
func TestBundleUnderAPolicyNeedsAWitnessedAggregateThatCoversTheChains(t *testing.T) {
	w, _, _ := stdWorld(t)
	w.bundleJSON()
	ws := newTestWitnesses(3)
	setPolicy(t, w.trust, ws, 3, 24*time.Hour)
	// no cosignature: the aggregate fails the policy
	wantRun(t, 1, w.bundleArgs(), "witnesses")
	aggCP := filepath.Join(w.dir, "a", w.aggID, "checkpoint")
	raw, err := os.ReadFile(aggCP)
	if err != nil {
		t.Fatal(err)
	}
	cosigned := cosign(t, string(raw), ws, same(time.Date(2026, 11, 19, 11, 30, 0, 0, time.UTC), 3))
	if err := os.WriteFile(aggCP, []byte(cosigned), 0o644); err != nil {
		t.Fatal(err)
	}
	wantRun(t, 0, w.bundleArgs(), "VERIFIED:")
	// a chain log that no aggregate of the bundle names is not covered
	c := makeChain(0xc3, 2, nil)
	w.addChain(c, 2)
	w.bundleJSON()
	out := wantRun(t, 1, w.bundleArgs(), "witnesses")
	if !strings.Contains(out, "not witnessed") {
		t.Fatalf("%s", out)
	}
}

// An aggregate log that an epoch change closed need not be cosigned at its head (after a restore the witnesses hold a larger tree than the
// log has): the bundle verifies when a witnessed aggregate log of the same bundle says it closed it, and fails when none does.
func TestABundleWithAClosedAggregateLogNeedsTheWitnessedLogThatClosedIt(t *testing.T) {
	// what the closes line says about the old log: its exact head (accepted), or anything else (refused: the witnesses recorded one head)
	for _, tc := range []struct {
		name string
		mode string // "exact", "names" (the epoch line only), "root" (another root), "larger" (the old log is shorter than the closed head), "smaller" (the old log is longer)
		ok   bool
	}{
		{"the exact head", "exact", true},
		{"no closes line", "names", false},
		{"another root at the size", "root", false},
		{"the old log is shorter than the closed head", "larger", false},
		{"the old log is longer than the closed head", "smaller", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, a, b := stdWorld(t)
			ws := newTestWitnesses(3)
			setPolicy(t, w.trust, ws, 3, 24*time.Hour)
			oldOrigin := w.prefix + "/a/" + w.aggID
			oldRaw, err := os.ReadFile(w.logDir("a/"+w.aggID) + "/checkpoint")
			if err != nil {
				t.Fatal(err)
			}
			oldCP, err := checkpoint.Parse([]byte(strings.SplitN(string(oldRaw), "\n\n", 2)[0] + "\n"))
			if err != nil {
				t.Fatal(err)
			}
			// the new epoch: another aggregate log, its checkpoint carries the lines of the closing statement and the cosignatures
			sum := sha256.Sum256([]byte("the aggregate id of epoch 2"))
			w.aggID = hex.EncodeToString(sum[:])
			w.leaves, w.aggEnc = nil, nil
			w.appendRound(10_000_000, member(a, 3, 0), member(b, 2, 0))
			w.appendRound(20_000_000, member(a, 5, 0), member(b, 3, 0))
			rel := "a/" + w.aggID
			origin := w.prefix + "/" + rel
			raw, err := os.ReadFile(w.logDir(rel) + "/checkpoint")
			if err != nil {
				t.Fatal(err)
			}
			text := strings.SplitN(string(raw), "\n\n", 2)[0] + "\n"
			cl := witness.Closing{Old: oldOrigin, Size: oldCP.Size, Root: oldCP.Root, New: origin, Epoch: 2}
			switch tc.mode {
			case "root":
				cl.Root[0] ^= 1
			case "larger":
				cl.Size++
			case "smaller":
				cl.Size--
			}
			if tc.mode == "names" {
				text += "epoch 2\n"
			} else {
				text += strings.Join(cl.Extensions(), "\n") + "\n"
			}
			note := signText(text, origin, w.s1)
			note = cosign(t, note, ws, same(time.Date(2026, 11, 19, 11, 30, 0, 0, time.UTC), 3))
			w.put(rel+"/checkpoint", []byte(note))
			w.bundleJSON()
			if tc.ok {
				out := wantRun(t, 0, w.bundleArgs(), "VERIFIED:")
				if !strings.Contains(out, "at exactly this size and root") {
					t.Fatalf("%s", out)
				}
				return
			}
			out := wantRun(t, 1, w.bundleArgs(), "witnesses")
			if tc.mode != "names" && !strings.Contains(out, "the witnesses did not record it") {
				t.Fatalf("%s", out)
			}
		})
	}
}

// N8: the monitor counts a chain log as covered only when a polled aggregate that meets the policy has the chain among its checked members.
// Polling some aggregate in the run is not enough: a chain that the last leaf does not name fails at the step witnesses.
func TestMonitorCountsAChainAsCoveredOnlyWhenThePolledAggregateChecksItsMember(t *testing.T) {
	w, _, st := monitorWorld(t)
	stranger := makeChain(0xb2, 4, nil)
	w.addChain(stranger, 3) // published, but no leaf of the aggregate names it
	ws := newTestWitnesses(4)
	setPolicy(t, w.trust, ws, 3, 24*time.Hour)
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	aggCP := filepath.Join(w.dir, "a", w.aggID, "checkpoint")
	raw, err := os.ReadFile(aggCP)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(aggCP, []byte(cosign(t, string(raw), ws[:3], same(now, 3))), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := serve(t, w)
	// the member chain is covered by the cosigned aggregate
	wantRun(t, 0, w.monitorArgs(srv, st, 1), "VERIFIED:", "witnesses: 4 listed, 3 valid")
	// the aggregate is verified once for all the chains of a poll, not once for each chain (finding N17)
	calls := 0
	coverageVerifyHook = func() { calls++ }
	t.Cleanup(func() { coverageVerifyHook = nil })
	// a chain that is not a member of the last leaf is not, although the same aggregate is polled in the same run
	st2 := filepath.Join(testdir.New(t), "state")
	out := wantRun(t, 1, w.monitorArgs(srv, st2, 1, "--log", "chain:"+stranger.idHex+":e1"), "witnesses")
	if !strings.Contains(out, "not witnessed") {
		t.Fatalf("a chain that no checked member of the aggregate names was counted as covered: %s", out)
	}
	if calls != 1 {
		t.Fatalf("the aggregate was verified %d times for two chains in one poll", calls)
	}
}

// N5: when the bundle holds the signed closing statement of the closed aggregate log (epoch-closing), the verifier checks it: signed under
// the old origin by a key of the trust file, and naming exactly the head, the successor and the epoch of the cosigned closes line.
func TestABundleChecksTheSignedClosingStatementOfTheClosedAggregateLog(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode string // "none", "good", "wrongkey", "othersuccessor", "otherroot", "otherepoch", "garbage"
		ok   bool
		want string
	}{
		{"no statement in the bundle", "none", true, "holds no signed closing statement"},
		{"a good statement", "good", true, "(epoch-closing) verifies under a key of the trust file"},
		{"signed by a key that is not the log's", "wrongkey", false, "not signed under the name of that log by a key of the trust file"},
		{"names another successor", "othersuccessor", false, "the head the cluster signed is not the head the witnesses recorded"},
		{"names another root", "otherroot", false, "the head the cluster signed is not the head the witnesses recorded"},
		{"names another epoch", "otherepoch", false, "the head the cluster signed is not the head the witnesses recorded"},
		{"is not a note", "garbage", false, "closing statement"},
		{"signed by a key that was retired since (not_after before now, after the cosignatures)", "retiredkey", true, "(epoch-closing) verifies under a key of the trust file"},
		{"signed by a key the trust file revokes", "revokedkey", false, "not signed under the name of that log by a key of the trust file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, a, b := stdWorld(t)
			ws := newTestWitnesses(3)
			setPolicy(t, w.trust, ws, 3, 24*time.Hour)
			oldRel := "a/" + w.aggID
			oldOrigin := w.prefix + "/" + oldRel
			oldRaw, err := os.ReadFile(w.logDir(oldRel) + "/checkpoint")
			if err != nil {
				t.Fatal(err)
			}
			oldCP, err := checkpoint.Parse([]byte(strings.SplitN(string(oldRaw), "\n\n", 2)[0] + "\n"))
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte("the aggregate id of epoch 2"))
			w.aggID = hex.EncodeToString(sum[:])
			w.leaves, w.aggEnc = nil, nil
			w.appendRound(10_000_000, member(a, 3, 0), member(b, 2, 0))
			w.appendRound(20_000_000, member(a, 5, 0), member(b, 3, 0))
			rel := "a/" + w.aggID
			origin := w.prefix + "/" + rel
			raw, err := os.ReadFile(w.logDir(rel) + "/checkpoint")
			if err != nil {
				t.Fatal(err)
			}
			text := strings.SplitN(string(raw), "\n\n", 2)[0] + "\n"
			cl := witness.Closing{Old: oldOrigin, Size: oldCP.Size, Root: oldCP.Root, New: origin, Epoch: 2}
			text += strings.Join(cl.Extensions(), "\n") + "\n"
			note := cosign(t, signText(text, origin, w.s1), ws, same(time.Date(2026, 11, 19, 11, 30, 0, 0, time.UTC), 3))
			w.put(rel+"/checkpoint", []byte(note))
			// the statement of the old log
			st, signWith := cl, w.s1
			switch tc.mode {
			case "wrongkey":
				signWith = w.s2
			case "retiredkey", "revokedkey":
				signWith = w.s2
				addTrustKey(t, w.trust, w.s2, tc.mode == "revokedkey")
			case "othersuccessor":
				st.New = origin + "x"
			case "otherroot":
				st.Root[0] ^= 1
			case "otherepoch":
				st.Epoch = 3
			}
			switch tc.mode {
			case "none":
			case "garbage":
				w.put(oldRel+"/epoch-closing", []byte("this is not a note"))
			default:
				w.put(oldRel+"/epoch-closing", []byte(signText(st.Text(), oldOrigin, signWith)))
			}
			w.bundleJSON()
			if tc.ok {
				out := wantRun(t, 0, w.bundleArgs(), "VERIFIED:")
				if !strings.Contains(out, tc.want) {
					t.Fatalf("%s", out)
				}
				return
			}
			out := wantRun(t, 1, w.bundleArgs(), "witnesses")
			if !strings.Contains(out, tc.want) {
				t.Fatalf("%s", out)
			}
		})
	}
}

// addTrustKey lists another key in the trust file: valid until 11:45 on the day of the bundle tests (after the cosignatures at 11:30 and
// before --now at 12:00), or revoked.
func addTrustKey(t *testing.T, path string, s signer, revoked bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := trust.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	until := time.Date(2026, 11, 19, 11, 45, 0, 0, time.UTC)
	f.Keys = append(f.Keys, trust.Key{Name: "older", Public: s.pub, Fingerprint: s.fp(), NotAfter: &until, Revoked: revoked})
	out, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
}
