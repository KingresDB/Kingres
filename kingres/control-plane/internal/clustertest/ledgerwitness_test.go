// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// The witnesses of the multi-node ledger on a real publication (design phase8-multinode-ledger.md 5.1, ADR 0033): three real
// kingres-witness processes follow the aggregate log of a database on two servers; the leader asks them for cosignatures after every
// checkpoint, the publication serves the checkpoint with the cosignature lines, and the standalone verifier applies a witness policy of
// its trust file to what it reads (the checkpoint over HTTP files, and a bundle).

// witnessProc is one real kingres-witness.
type witnessProc struct {
	t     *testing.T
	name  string
	vkey  string
	port  int
	dir   string
	cfg   string
	cmd   *exec.Cmd
	url   string
	state string
}

func witnessBinary(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("KINGRES_WITNESS_BIN")
	if bin == "" {
		t.Skip("KINGRES_WITNESS_BIN does not name a built kingres-witness")
	}
	// the witnesses of the test listen on loopback, which the daemon refuses for a witness unless it is told otherwise
	t.Setenv("KINGRES_LEDGER_WITNESS_ALLOW_PRIVATE", "1")
	return bin
}

// newWitness makes the key of a witness (kingres-witness keygen) and its directory.
func newWitness(t *testing.T, name string) *witnessProc {
	t.Helper()
	w := &witnessProc{t: t, name: name, dir: t.TempDir(), port: pgtest.FreePort(t)}
	t.Cleanup(func() { pgtest.ReleasePorts(w.port) })
	w.state = filepath.Join(w.dir, "state")
	if err := os.MkdirAll(w.state, 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(w.dir, "witness.key")
	out, err := exec.Command(witnessBinary(t), "keygen", "-name", name, "-out", key).Output() //nolint:gosec // the witness under test
	if err != nil {
		t.Fatalf("kingres-witness keygen: %v", err)
	}
	w.vkey = strings.TrimSpace(string(out))
	w.url = fmt.Sprintf("http://127.0.0.1:%d", w.port)
	return w
}

// start writes the configuration (the log it follows and the keys that sign it) and runs the process; it waits until it answers.
func (w *witnessProc) start(origin string, logKeys []string) {
	w.t.Helper()
	cfg := map[string]any{
		"name": w.name, "listen": fmt.Sprintf("127.0.0.1:%d", w.port), "key_file": filepath.Join(w.dir, "witness.key"), "state_dir": w.state,
		"logs": []map[string]any{{"origin": origin, "keys": logKeys, "epochs": false}},
		"rate": map[string]any{},
	}
	raw, _ := json.Marshal(cfg)
	w.cfg = filepath.Join(w.dir, "witness.json")
	if err := os.WriteFile(w.cfg, raw, 0o600); err != nil {
		w.t.Fatal(err)
	}
	w.cmd = exec.Command(witnessBinary(w.t), "run", "-config", w.cfg) //nolint:gosec // the witness under test
	logf, err := os.Create(filepath.Join(w.dir, "witness.log"))
	if err != nil {
		w.t.Fatal(err)
	}
	w.cmd.Stdout, w.cmd.Stderr = logf, logf
	if err := w.cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	cmd := w.cmd
	w.t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait(); _ = logf.Close() })
	until(w.t, 30*time.Second, w.name+" to answer", func() bool {
		resp, err := http.Get(w.url + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == 200
	})
}

// stop ends the process (its own PID only).
func (w *witnessProc) stop() {
	w.t.Helper()
	_ = w.cmd.Process.Kill()
	_, _ = w.cmd.Process.Wait()
}

// downloadRaw is download for a checkpoint that carries cosignature lines: ledgerlog.ParseNote reads signatures of 64 bytes only, so the size
// is read from the text of the note, which is its second line.
func downloadRaw(t *testing.T, base, lp, dir string) (size uint64, note []byte) {
	t.Helper()
	st, cp := httpGet(t, base+"/"+lp+"/checkpoint")
	if st != 200 {
		t.Fatalf("checkpoint of %s: %d %s", lp, st, cp)
	}
	lines := strings.Split(string(cp), "\n")
	if len(lines) < 3 {
		t.Fatalf("checkpoint of %s: %q", lp, cp)
	}
	if _, err := fmt.Sscanf(lines[1], "%d", &size); err != nil {
		t.Fatal(err)
	}
	write := func(rel string, data []byte) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(lp+"/checkpoint", cp)
	keys, err := ledgerlog.Required(size)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		st, d := httpGet(t, base+"/"+lp+"/"+k.Path())
		if st != 200 {
			t.Fatalf("%s/%s: %d", lp, k.Path(), st)
		}
		write(lp+"/"+k.Path(), d)
	}
	return size, cp
}

// witnessTrustFile is the trust file of the cluster with the witness policy of the API added (the member an auditor adds by hand).
func witnessTrustFile(t *testing.T, leader *clustertest.Node, withPolicy bool) string {
	t.Helper()
	st, raw := rawGet(t, leader, "/ledger/signing/trust-file")
	if st != 200 {
		t.Fatalf("trust file: %d", st)
	}
	if withPolicy {
		var tf map[string]any
		if err := json.Unmarshal(raw, &tf); err != nil {
			t.Fatal(err)
		}
		pol := leader.Expect(200, "GET", "/ledger/witness-policy", nil)
		tf["witness_policy"] = pol["witnessPolicy"]
		var err error
		if raw, err = json.Marshal(tf); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(t.TempDir(), "trust.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// runVerify runs kingres-verify and returns its output and exit status.
func runVerify(t *testing.T, args ...string) (string, int) {
	t.Helper()
	out, err := exec.Command(verifierBinary(t), args...).CombinedOutput() //nolint:gosec // the verifier under test
	var ee *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0
	case errors.As(err, &ee):
		return string(out), ee.ExitCode()
	}
	t.Fatalf("kingres-verify %v: %v", args, err)
	return "", -1
}

// logKeysOf are the public keys (standard base64) of the trust file that sign logs.
func logKeysOf(t *testing.T, leader *clustertest.Node) []string {
	t.Helper()
	st, raw := rawGet(t, leader, "/ledger/signing/trust-file")
	if st != 200 {
		t.Fatalf("trust file: %d", st)
	}
	var tf struct {
		Keys []struct {
			PublicKey string `json:"public_key"`
			Revoked   bool   `json:"revoked"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(raw, &tf); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, k := range tf.Keys {
		if b, err := base64.StdEncoding.DecodeString(k.PublicKey); err == nil && len(b) == 32 && !k.Revoked {
			out = append(out, k.PublicKey)
		}
	}
	if len(out) == 0 {
		t.Fatal("the trust file has no key")
	}
	return out
}

// aggregateSummary reads the witness summary and the size of the aggregate of the database through the API.
func aggregateSummary(t *testing.T, n *clustertest.Node, db string) (size int64, cosigned, counted int) {
	t.Helper()
	a := n.Expect(200, "GET", "/databases/"+db+"/ledger/aggregate", nil)
	size = int64(a["size"].(float64))
	if ws, ok := a["witnessSummary"].(map[string]any); ok && ws != nil {
		cosigned, counted = int(ws["cosigned"].(float64)), int(ws["counted"].(float64))
	}
	return size, cosigned, counted
}

func TestLedgerWitnessesCosignARealPublicationAndTheVerifierAppliesThePolicy(t *testing.T) {
	_ = witnessBinary(t)
	_ = verifierBinary(t)
	const db = "wit_db"
	p := formPublishing(t, db)
	leader, follower := p.c.Nodes[0], p.c.Nodes[1]
	until(t, 90*time.Second, "both servers to be listed", func() bool { return len(leader.Servers()) == 2 })
	ledgerTable(t, leader, db, "t0", 4)
	ledgerTable(t, follower, db, "t1", 3)
	p.startPublishing(t)
	leader.Expect(201, "POST", "/databases/"+db+"/ledger/digests", nil)
	var agg pubLog
	until(t, 3*time.Minute, "the aggregate to be published", func() bool {
		l, ok := logOf(publicationLogs(t, leader), "aggregate", 0)
		agg = l
		return ok && l.Size > 0
	})
	lp := logPath(agg.Origin)
	if lp == "" {
		t.Fatalf("origin %q", agg.Origin)
	}

	// three real witnesses that follow the aggregate log
	keys := logKeysOf(t, leader)
	ws := []*witnessProc{newWitness(t, "w1.test/witness"), newWitness(t, "w2.test/witness"), newWitness(t, "w3.test/witness")}
	var cosigners []witness.Cosigner
	for _, w := range ws {
		w.start(agg.Origin, keys)
		c, err := witness.ParseVKey(w.vkey)
		if err != nil {
			t.Fatal(err)
		}
		cosigners = append(cosigners, c)
	}
	policy := witness.Policy{Witnesses: cosigners, Threshold: 3, MaxAge: 24 * time.Hour}
	if _, err := policy.Validate(); err != nil {
		t.Fatal(err)
	}

	// without a witness the list is empty and the policy cannot be asked for
	list := leader.Expect(200, "GET", "/ledger/witnesses", nil)
	if len(anyList(list["items"])) != 0 {
		t.Fatalf("witnesses before any was added: %v", list)
	}
	for _, w := range ws {
		leader.Expect(201, "POST", "/ledger/witnesses", map[string]any{
			"name": w.name, "submissionUrl": w.url, "vkey": w.vkey, "operator": "project test witness", "independentOfLogOperator": false, "enabled": true,
		})
	}
	leader.Expect(200, "PUT", "/ledger/witness-settings", map[string]any{"threshold": 3, "maxCosignatureAgeSeconds": 86400})
	list = leader.Expect(200, "GET", "/ledger/witnesses", nil)
	sum := asMap(list["summary"])
	if len(anyList(list["items"])) != 3 || sum["enabled"].(float64) != 3 || sum["independent"].(float64) != 0 || sum["policyValid"] != true {
		t.Fatalf("the list after the three were added: %v", list)
	}

	// the three cosign: the served checkpoint carries three lines that verify under the policy, through either server
	var served []byte
	until(t, 4*time.Minute, "the served checkpoint of the aggregate to carry three cosignatures", func() bool {
		for _, i := range []int{0, 1} {
			st, cp := httpGet(t, p.base(i)+"/"+lp+"/checkpoint")
			if st != 200 {
				return false
			}
			o, err := policy.EvaluateNote(cp, time.Now(), true)
			if err != nil || !o.Met {
				return false
			}
			served = cp
		}
		return true
	})
	if o, _ := policy.EvaluateNote(served, time.Now(), true); o.Counted != 3 {
		t.Fatalf("outcome %+v", o)
	}
	if size, cosigned, counted := aggregateSummary(t, leader, db); cosigned < 3 || counted < 3 || size < 1 {
		t.Errorf("the aggregate view: size %d cosigned %d counted %d", size, cosigned, counted)
	}
	list = leader.Expect(200, "GET", "/ledger/witnesses", nil)
	for _, it := range anyList(list["items"]) {
		if m := asMap(it); m["status"] != "ok" || m["refusal"] != nil {
			t.Errorf("a witness after it cosigned: %v", m)
		}
	}

	// the real verifier, with the policy: the checkpoint over the files of the publication is accepted and the output counts the witnesses
	trustPolicy := witnessTrustFile(t, leader, true)
	trustPlain := witnessTrustFile(t, leader, false)
	dir := t.TempDir()
	size, note := downloadRaw(t, p.base(1), lp, dir)
	flag := "aggregate:" + strings.Split(lp, "/")[1]
	common := []string{"--source", dir, "--log", flag, "--now", time.Now().UTC().Format(time.RFC3339), "--min-size", fmt.Sprint(size)}
	out, rc := runVerify(t, append([]string{"checkpoint", "--trust", trustPolicy}, common...)...)
	if rc != 0 || !strings.Contains(out, "VERIFIED") || !strings.Contains(out, "witnesses: 3 listed, 3 valid") {
		t.Fatalf("verify with the policy: status %d\n%s", rc, out)
	}
	// without a policy the same files only warn
	out, rc = runVerify(t, append([]string{"checkpoint", "--trust", trustPlain}, common...)...)
	if rc != 0 || !strings.Contains(out, "VERIFIED") || !strings.Contains(out, "witnesses: not checked") {
		t.Fatalf("verify without a policy: status %d\n%s", rc, out)
	}
	// the cosignature lines stripped: with the policy it fails with status 1 (and says it is the witnesses), without it still passes
	var kept []string
	for _, l := range strings.Split(string(note), "\n") {
		if strings.HasPrefix(l, "— ") && strings.Contains(l, ".test/witness ") {
			continue
		}
		kept = append(kept, l)
	}
	cpFile := filepath.Join(dir, filepath.FromSlash(lp), "checkpoint")
	if err := os.WriteFile(cpFile, []byte(strings.Join(kept, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	out, rc = runVerify(t, append([]string{"checkpoint", "--trust", trustPolicy}, common...)...)
	if rc != 1 || !strings.Contains(out, "witnesses") {
		t.Fatalf("verify with the policy of a checkpoint without cosignatures: status %d\n%s", rc, out)
	}
	if out, rc = runVerify(t, append([]string{"checkpoint", "--trust", trustPlain}, common...)...); rc != 0 {
		t.Fatalf("verify without the policy of a stripped checkpoint: status %d\n%s", rc, out)
	}

	// a bundle carries the cosignatures: the verifier accepts it under the policy
	task := follower.Expect(202, "POST", "/databases/"+db+"/ledger/bundles", map[string]any{"includeAnchors": false})
	done := leader.WaitTaskDone(clustertest.TaskID(task), 4*time.Minute)
	if done["state"] != "done" {
		t.Fatalf("the bundle task: %v", done)
	}
	m := bundleNumberRE.FindStringSubmatch(fmt.Sprint(done["detail"]))
	if m == nil {
		t.Fatalf("the task detail does not name the bundle: %v", done["detail"])
	}
	_, raw := rawGet(t, follower, "/databases/"+db+"/ledger/bundles/"+m[1])
	archive := filepath.Join(t.TempDir(), "bundle.tar.gz")
	if err := os.WriteFile(archive, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// the bundle's aggregate checkpoint may be a newer one than the one the witnesses have cosigned a moment ago: wait until it is not
	until(t, 3*time.Minute, "a bundle whose aggregate checkpoint is cosigned by all three", func() bool {
		ex := t.TempDir()
		names := untar(t, raw, ex)
		for _, n := range names {
			if strings.HasSuffix(n, lp+"/checkpoint") {
				b, _ := os.ReadFile(filepath.Join(ex, filepath.FromSlash(n)))
				if o, err := policy.EvaluateNote(b, time.Now(), true); err == nil && o.Met {
					return true
				}
			}
		}
		task := follower.Expect(202, "POST", "/databases/"+db+"/ledger/bundles", map[string]any{"includeAnchors": false})
		d := leader.WaitTaskDone(clustertest.TaskID(task), 4*time.Minute)
		if mm := bundleNumberRE.FindStringSubmatch(fmt.Sprint(d["detail"])); mm != nil {
			_, raw = rawGet(t, follower, "/databases/"+db+"/ledger/bundles/"+mm[1])
		}
		return false
	})
	if err := os.WriteFile(archive, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out, rc = runVerify(t, "bundle", "verify", "--trust", trustPolicy, archive)
	if rc != 0 || !strings.Contains(out, "VERIFIED") {
		t.Fatalf("bundle verify with the policy: status %d\n%s", rc, out)
	}

	// one witness is killed: the next checkpoint has two of three, which is below the threshold, and the verifier says so
	before, _, _ := aggregateSummary(t, leader, db)
	ws[2].stop()
	insertRows(t, leader, db, "t0", 100, 40)
	until(t, 4*time.Minute, "a checkpoint above the old one with two cosignatures", func() bool {
		size, cosigned, counted := aggregateSummary(t, leader, db)
		return size > before && cosigned == 2 && counted == 2
	})
	dir2 := t.TempDir()
	size2, note2 := downloadRaw(t, p.base(1), lp, dir2)
	if o, _ := policy.EvaluateNote(note2, time.Now(), true); o.Met || o.Counted != 2 {
		t.Fatalf("the checkpoint of size %d with one witness down: %+v", size2, o)
	}
	out, rc = runVerify(t, "checkpoint", "--trust", trustPolicy, "--source", dir2, "--log", flag, "--now", time.Now().UTC().Format(time.RFC3339), "--min-size", fmt.Sprint(size2))
	if rc != 1 || !strings.Contains(out, "witnesses") {
		t.Fatalf("verify with the policy and 2 of 3: status %d\n%s", rc, out)
	}
	until(t, time.Minute, "the list to show the dead witness as not ok", func() bool {
		for _, it := range anyList(leader.Expect(200, "GET", "/ledger/witnesses", nil)["items"]) {
			if m := asMap(it); m["name"] == ws[2].name && m["status"] != "ok" {
				return true
			}
		}
		return false
	})

	// the witness is started again with the same state directory: it keeps what it cosigned, and catches up through a consistency proof
	ws[2].start(agg.Origin, keys)
	until(t, 4*time.Minute, "the restarted witness to cosign the newest checkpoint", func() bool {
		_, cosigned, counted := aggregateSummary(t, leader, db)
		return cosigned == 3 && counted == 3
	})
	size3, note3 := downloadRaw(t, p.base(0), lp, t.TempDir())
	if o, _ := policy.EvaluateNote(note3, time.Now(), true); !o.Met || size3 < size2 {
		t.Fatalf("after the restart (size %d): %+v", size3, o)
	}
	for _, it := range anyList(leader.Expect(200, "GET", "/ledger/witnesses", nil)["items"]) {
		if m := asMap(it); m["status"] != "ok" {
			t.Errorf("a witness after the restart: %v", m)
		}
	}
}
