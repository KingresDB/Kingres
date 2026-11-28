// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package witness

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/merkle"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
)

// ---- a reference tree written from RFC 9162 only ----

func h2(prefix byte, parts ...[]byte) merkle.Hash {
	h := sha256.New()
	h.Write([]byte{prefix})
	for _, p := range parts {
		h.Write(p)
	}
	var out merkle.Hash
	h.Sum(out[:0])
	return out
}

type tree struct{ leaves []merkle.Hash }

func newTree(n int, tag string) *tree {
	t := &tree{}
	for i := 0; i < n; i++ {
		t.leaves = append(t.leaves, h2(0, []byte(tag+strconv.Itoa(i))))
	}
	return t
}

func mth(l []merkle.Hash) merkle.Hash {
	switch len(l) {
	case 0:
		return sha256.Sum256(nil)
	case 1:
		return l[0]
	}
	k := 1
	for k*2 < len(l) {
		k *= 2
	}
	a, b := mth(l[:k]), mth(l[k:])
	return h2(1, a[:], b[:])
}

func sub(m int, l []merkle.Hash, b bool) []merkle.Hash {
	if m == len(l) {
		if b {
			return nil
		}
		return []merkle.Hash{mth(l)}
	}
	k := 1
	for k*2 < len(l) {
		k *= 2
	}
	if m <= k {
		return append(sub(m, l[:k], b), mth(l[k:]))
	}
	return append(sub(m-k, l[k:], false), mth(l[:k]))
}

func (t *tree) root(n int) merkle.Hash { return mth(t.leaves[:n]) }
func (t *tree) proof(m, n int) []merkle.Hash {
	if m == 0 || m >= n {
		return nil
	}
	return sub(m, t.leaves[:n], true)
}

// ---- keys and notes ----

const origin = "ledger.example/kingres/a/0001"

func seedKey(b byte) ed25519.PrivateKey {
	s := make([]byte, ed25519.SeedSize)
	for i := range s {
		s[i] = b
	}
	return ed25519.NewKeyFromSeed(s)
}

func cpText(o string, size int, root merkle.Hash, ext ...string) []byte {
	s := o + "\n" + strconv.Itoa(size) + "\n" + base64.StdEncoding.EncodeToString(root[:]) + "\n"
	for _, e := range ext {
		s += e + "\n"
	}
	return []byte(s)
}

func logNote(priv ed25519.PrivateKey, o string, size int, root merkle.Hash, ext ...string) []byte {
	return SignNote(priv, o, cpText(o, size, root, ext...))
}

// memWitness is a witness in memory: the same logic the service runs, without the disk.
type memWitness struct {
	mu     sync.Mutex
	name   string
	priv   ed25519.PrivateKey
	logs   map[string]*Log
	states map[string]*State
	now    time.Time
	events []string
}

func newMemWitness(name string, seed byte, lg ...*Log) *memWitness {
	w := &memWitness{name: name, priv: seedKey(seed), logs: map[string]*Log{}, states: map[string]*State{}, now: time.Unix(1_800_000_000, 0)}
	for _, l := range lg {
		w.logs[l.Origin] = l
	}
	return w
}

func (w *memWitness) cosigner() Cosigner {
	c, err := NewCosigner(w.name, w.priv.Public().(ed25519.PublicKey))
	if err != nil {
		panic(err)
	}
	return c
}

func (w *memWitness) logFor(o string) *Log {
	if l := w.logs[o]; l != nil {
		return l
	}
	if st := w.states[o]; st != nil {
		if l, err := LogOf(st); err == nil {
			return l
		}
	}
	return nil
}

func (w *memWitness) add(body []byte) (int, []byte, string) {
	req, err := ParseAddRequest(body)
	if err != nil {
		return 400, []byte(err.Error()), ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	d := AddCheckpoint(w.logFor(req.Origin()), w.states[req.Origin()], req, w.now)
	if d.Evidence != "" {
		w.events = append(w.events, d.Evidence)
	}
	if !d.Cosign {
		return d.Status, d.Body, d.ContentType
	}
	c, _ := Sign(w.priv, w.name, d.Text, d.Next.CosignedAt)
	full, _ := Attach(req.Raw, []Cosignature{c})
	d.Next.Note = string(full)
	w.states[d.Next.Origin] = d.Next
	return 200, []byte(c.Line()), ""
}

func (w *memWitness) close(note []byte) (int, string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	parsed, err := signednote.Parse(note)
	if err != nil {
		return 400, ""
	}
	first := strings.Split(string(parsed.Text), "\n")[1]
	c, _ := ParseClosing(parsed.Text)
	d := CloseLog(w.logFor(first), w.states[first], w.states[c.New], note, w.now)
	if d.Evidence != "" {
		w.events = append(w.events, d.Evidence)
	}
	if d.Next != nil {
		w.states[d.Next.Origin] = d.Next
	}
	if d.Also != nil {
		w.states[d.Also.Origin] = d.Also
	}
	return d.Status, d.Reason
}

func (w *memWitness) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+PathAddCheckpoint, func(rw http.ResponseWriter, r *http.Request) {
		b := make([]byte, MaxRequestSize+1)
		n, _ := r.Body.Read(b)
		st, body, ct := w.add(b[:n])
		if ct != "" {
			rw.Header().Set("Content-Type", ct)
		}
		rw.WriteHeader(st)
		rw.Write(body)
	})
	return mux
}

func logCfg(priv ed25519.PrivateKey, epochs bool) *Log {
	l := &Log{Origin: origin, Keys: []ed25519.PublicKey{priv.Public().(ed25519.PublicKey)}, Epochs: epochs}
	if epochs {
		l.Successors = []string{origin + "/e2", origin + "/e2-other"}
	}
	return l
}

func addBody(t *testing.T, tr *tree, priv ed25519.PrivateKey, old, size int, ext ...string) []byte {
	t.Helper()
	b, err := EncodeAddRequest(uint64(old), tr.proof(old, size), logNote(priv, origin, size, tr.root(size), ext...))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// ---- tests ----

// The example of tlog-cosignature: the message that is signed.
func TestSignedMessageIsTheSpecExample(t *testing.T) {
	text := []byte("example.com/behind-the-sofa\n20852163\nCsUYapGGPo4dkMgIAUqom/Xajj7h2fB2MPA3j2jxq2I=\n")
	want := "cosignature/v1\ntime 1679315147\nexample.com/behind-the-sofa\n20852163\nCsUYapGGPo4dkMgIAUqom/Xajj7h2fB2MPA3j2jxq2I=\n"
	if got := string(SignedMessage(text, 1679315147)); got != want {
		t.Fatalf("%q", got)
	}
}

func TestCosignatureRoundTripAndKeyId(t *testing.T) {
	priv := seedKey(7)
	c, err := NewCosigner("witness.example/w1", priv.Public().(ed25519.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	// key id = SHA-256(name 0x0A 0x04 key)[:4]
	sum := sha256.Sum256(append(append([]byte(c.Name), 0x0A, 0x04), c.Public...))
	if c.ID() != uint32(sum[0])<<24|uint32(sum[1])<<16|uint32(sum[2])<<8|uint32(sum[3]) {
		t.Fatal("key id")
	}
	k2, err := ParseVKey(c.VKey())
	if err != nil || k2.Name != c.Name || !k2.Public.Equal(c.Public) {
		t.Fatalf("%v %v", k2, err)
	}
	tr := newTree(5, "x")
	note := logNote(seedKey(1), origin, 5, tr.root(5), "ext one")
	cos, _ := Sign(priv, c.Name, mustNote(t, note).Text, 1_800_000_000)
	full, err := Attach(note, []Cosignature{cos})
	if err != nil {
		t.Fatal(err)
	}
	n := mustNote(t, full)
	valid, wrong := Verify(n, []Cosigner{c})
	if len(valid) != 1 || len(wrong) != 0 || valid[0].Time != 1_800_000_000 {
		t.Fatalf("%v %v", valid, wrong)
	}
	// the log's own signature line is untouched and a plain verifier still accepts the note
	lk, _ := signednote.NewKey(origin, seedKey(1).Public().(ed25519.PublicKey))
	if _, err := signednote.Verify(n, []signednote.Key{lk}); err != nil {
		t.Fatalf("plain verification of a note with a cosignature: %v", err)
	}
	// a changed text, a changed time and a flipped byte do not verify
	tampered := strings.Replace(string(full), "ext one", "ext two", 1)
	if v, w := Verify(mustNote(t, []byte(tampered)), []Cosigner{c}); len(v) != 0 || len(w) != 1 {
		t.Fatalf("tampered text: %v %v", v, w)
	}
	bad := cos
	bad.Time++
	nb, _ := Attach(note, []Cosignature{bad})
	if v, w := Verify(mustNote(t, nb), []Cosigner{c}); len(v) != 0 || len(w) != 1 {
		t.Fatalf("changed time: %v %v", v, w)
	}
}

func mustNote(t *testing.T, b []byte) *signednote.Note {
	t.Helper()
	n, err := signednote.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestVKeyOfAnotherTypeIsRefusedWithItsType(t *testing.T) {
	_, err := ParseVKey("w+00000000+" + base64.StdEncoding.EncodeToString(append([]byte{0x06}, make([]byte, 32)...)))
	if err == nil || !strings.Contains(err.Error(), "0x06") {
		t.Fatalf("%v", err)
	}
	if _, err := NewCosigner("w", make([]byte, 32)); err == nil { // the all-zero key is not a valid point of the right order
		t.Fatal("a weak key was accepted")
	}
}

func TestAttachKeepsTheNewerAndRefusesTooMany(t *testing.T) {
	tr := newTree(3, "x")
	note := logNote(seedKey(1), origin, 3, tr.root(3))
	text := mustNote(t, note).Text
	old, _ := Sign(seedKey(2), "w", text, 100)
	newer, _ := Sign(seedKey(2), "w", text, 200)
	a, _ := Attach(note, []Cosignature{newer})
	b, err := Attach(a, []Cosignature{old})
	if err != nil || string(a) != string(b) {
		t.Fatalf("an older cosignature replaced a newer one: %v", err)
	}
	var many []Cosignature
	for i := 0; i < signednote.MaxSignatures; i++ {
		c, _ := Sign(seedKey(byte(10+i)), "w"+strconv.Itoa(i), text, 1)
		many = append(many, c)
	}
	if _, err := Attach(note, many); err == nil {
		t.Fatal("more signatures than a note may hold")
	}
}

func policyOf(t *testing.T, ws []*memWitness, k int, age time.Duration) Policy {
	t.Helper()
	p := Policy{Threshold: k, MaxAge: age}
	for _, w := range ws {
		p.Witnesses = append(p.Witnesses, w.cosigner())
	}
	return p
}

func TestPolicyValidate(t *testing.T) {
	ws := []*memWitness{newMemWitness("a", 11), newMemWitness("b", 12), newMemWitness("c", 13), newMemWitness("d", 14)}
	day := 24 * time.Hour
	for _, tc := range []struct {
		name    string
		k, f    int
		n       int
		wantErr string
		warn    bool
	}{
		{"k = n/2 is two disjoint quorums", 2, 0, 4, "refused", false},
		{"k below n/2", 1, 0, 4, "refused", false},
		{"k = 3 of 4 is recommended", 3, 0, 4, "", false},
		{"k = 3 of 4 against f = 1", 3, 1, 4, "", false},
		{"k = 3 of 4 against f = 2", 3, 2, 4, "colluding", false},
		{"k above n", 5, 0, 4, "threshold", false},
		{"k = 2 of 3 is allowed but below the recommended 3", 2, 0, 3, "", true},
		{"k = 2 of 3 against f = 1", 2, 1, 3, "colluding", false},
		{"one witness", 1, 0, 1, "", false},
	} {
		p := policyOf(t, ws[:tc.n], tc.k, day)
		p.AssumedColluding = tc.f
		w, err := p.Validate()
		if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%s: %v", tc.name, err)
		}
		if err == nil && (len(w) > 0) != tc.warn {
			t.Errorf("%s: warnings %v", tc.name, w)
		}
	}
	p := policyOf(t, ws, 3, 0)
	if _, err := p.Validate(); err == nil {
		t.Error("no maximum age")
	}
	p = policyOf(t, ws, 3, 400*day)
	if _, err := p.Validate(); err == nil {
		t.Error("a maximum age of more than a year")
	}
	dup := policyOf(t, ws[:3], 3, day)
	dup.Witnesses = append(dup.Witnesses, Cosigner{Name: "other", Public: ws[0].cosigner().Public})
	if _, err := dup.Validate(); err == nil || !strings.Contains(err.Error(), "same key") {
		t.Errorf("one key under two names: %v", err)
	}
	same := policyOf(t, ws[:3], 3, day)
	same.Witnesses = append(same.Witnesses, ws[0].cosigner())
	if _, err := same.Validate(); err == nil {
		t.Error("a witness listed twice")
	}
}

func cosigned(t *testing.T, ws []*memWitness, note []byte, times []int64) []byte {
	t.Helper()
	text := mustNote(t, note).Text
	var cs []Cosignature
	for i, w := range ws {
		c, _ := Sign(w.priv, w.name, text, times[i])
		cs = append(cs, c)
	}
	out, err := Attach(note, cs)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestEvaluate(t *testing.T) {
	ws := []*memWitness{newMemWitness("a", 11), newMemWitness("b", 12), newMemWitness("c", 13), newMemWitness("d", 14)}
	p := policyOf(t, ws, 3, time.Hour)
	p.Witnesses[0].Independent, p.Witnesses[1].Independent = true, true
	tr := newTree(9, "x")
	note := logNote(seedKey(1), origin, 9, tr.root(9))
	now := time.Unix(1_800_000_000, 0)
	at := now.Unix()

	// three of four, fresh
	o := p.Evaluate(mustNote(t, cosigned(t, ws[:3], note, []int64{at - 10, at - 20, at - 30})), now, true)
	if !o.Met || o.Counted != 3 || o.Independent != 2 || o.ListedIndependent != 2 || len(o.Missing) != 1 || o.Missing[0] != "d" {
		t.Fatalf("%+v", o)
	}
	// below the threshold
	o = p.Evaluate(mustNote(t, cosigned(t, ws[:2], note, []int64{at, at})), now, true)
	if o.Met || !strings.Contains(o.Reason(), "2 of the 3") {
		t.Fatalf("%+v %s", o, o.Reason())
	}
	// stripped: no cosignature at all
	o = p.Evaluate(mustNote(t, note), now, true)
	if o.Met || o.Counted != 0 || !strings.Contains(o.Reason(), "stripped") {
		t.Fatalf("%+v", o)
	}
	// stale: one cosignature is older than the maximum age and does not count
	o = p.Evaluate(mustNote(t, cosigned(t, ws[:3], note, []int64{at, at, at - 7200})), now, true)
	if o.Met || o.Counted != 2 || !strings.Contains(o.Reason(), "older") {
		t.Fatalf("%+v", o)
	}
	// the same archive judged as of the time of its cosignatures
	asOf := time.Unix(at-3600, 0)
	o = p.Evaluate(mustNote(t, cosigned(t, ws[:3], note, []int64{at - 3600, at - 3700, at - 7200})), asOf, true)
	if !o.Met || o.Newest != at-3600 {
		t.Fatalf("as of: %+v", o)
	}
	// not judged for age at all, still bound to the stated time
	o = p.Evaluate(mustNote(t, cosigned(t, ws[:3], note, []int64{at - 100000, at - 100001, at - 100002})), now, false)
	if !o.Met || o.AgeChecked {
		t.Fatalf("%+v", o)
	}
	// a cosignature later than the stated time contradicts the statement
	o = p.Evaluate(mustNote(t, cosigned(t, ws[:3], note, []int64{at - 1000, at - 1000, at - 1000})), time.Unix(at-2000, 0), false)
	if o.Met || !o.LaterThanRef {
		t.Fatalf("%+v", o)
	}
	// from the future (beyond the skew) in a current check
	o = p.Evaluate(mustNote(t, cosigned(t, ws[:3], note, []int64{at, at, at + 7200})), now, true)
	if o.Met || o.Counted != 2 {
		t.Fatalf("%+v", o)
	}
	// clocks of the witnesses that differ by more than max_cosignature_skew
	o = p.Evaluate(mustNote(t, cosigned(t, ws[:3], note, []int64{at, at - 1000, at - 10})), now, true)
	if !o.Met || !o.SkewWarning {
		t.Fatalf("%+v", o)
	}
	// a line that names a witness and does not verify counts for nothing and is reported
	forged := strings.Replace(string(cosigned(t, ws[:3], note, []int64{at, at, at})), "\n\n", "\n\n", 1)
	n := mustNote(t, []byte(forged))
	n.Signatures[2].Sig[10] ^= 1
	o = p.Evaluate(n, now, true)
	if o.Met || len(o.Wrong) != 1 {
		t.Fatalf("%+v", o)
	}
	// a cosignature by a key that is not in the policy is ignored
	stranger := newMemWitness("e", 99)
	o = p.Evaluate(mustNote(t, cosigned(t, []*memWitness{ws[0], ws[1], stranger}, note, []int64{at, at, at})), now, true)
	if o.Met || o.Counted != 2 {
		t.Fatalf("%+v", o)
	}
}

func TestAddCheckpointDecisions(t *testing.T) {
	logKey := seedKey(1)
	tr := newTree(40, "x")
	w := newMemWitness("w", 11, logCfg(logKey, false))

	if st, _, _ := w.add(addBody(t, tr, logKey, 0, 5)); st != 200 {
		t.Fatalf("first: %d", st)
	}
	if st, _, _ := w.add(addBody(t, tr, logKey, 5, 17)); st != 200 {
		t.Fatalf("extension: %d", st)
	}
	// the same checkpoint again is idempotent
	if st, _, _ := w.add(addBody(t, tr, logKey, 17, 17)); st != 200 {
		t.Fatalf("repeat: %d", st)
	}
	// a client with a wrong old size learns the right one
	st, body, ct := w.add(addBody(t, tr, logKey, 5, 30))
	if st != 409 || ct != ContentTypeSize || string(body) != "17\n" {
		t.Fatalf("%d %q %q", st, body, ct)
	}
	// rollback: a validly signed smaller checkpoint
	if st, _, _ := w.add(addBody(t, tr, logKey, 17, 12)); st != 400 || len(w.events) != 0 {
		t.Fatalf("rollback: %d %v", st, w.events)
	}
	// fork: same size, other root
	other := newTree(40, "y")
	b, _ := EncodeAddRequest(17, nil, logNote(logKey, origin, 17, other.root(17)))
	if st, _, _ := w.add(b); st != 422 || w.events[len(w.events)-1] != "fork" {
		t.Fatalf("same size fork: %d %v", st, w.events)
	}
	// fork: a larger tree of another history with a proof that cannot reach the old root
	b, _ = EncodeAddRequest(17, other.proof(17, 30), logNote(logKey, origin, 30, other.root(30)))
	if st, _, _ := w.add(b); st != 422 {
		t.Fatalf("larger fork: %d", st)
	}
	// a proof with a hash flipped
	p := tr.proof(17, 30)
	p[0][0] ^= 1
	b, _ = EncodeAddRequest(17, p, logNote(logKey, origin, 30, tr.root(30)))
	if st, _, _ := w.add(b); st != 422 {
		t.Fatalf("bad proof: %d", st)
	}
	// nothing of that changed the state
	if w.states[origin].Size != 17 {
		t.Fatalf("state moved to %d", w.states[origin].Size)
	}
	// wrong key, unknown origin, no signature of a trusted key
	if st, _, _ := w.add(addBody(t, tr, seedKey(2), 17, 30)); st != 403 {
		t.Fatalf("wrong key: %d", st)
	}
	b, _ = EncodeAddRequest(0, nil, SignNote(logKey, "other.example/log", cpText("other.example/log", 3, tr.root(3))))
	if st, _, _ := w.add(b); st != 404 {
		t.Fatalf("unknown origin: %d", st)
	}
	// old larger than size
	b, _ = EncodeAddRequest(40, nil, logNote(logKey, origin, 30, tr.root(30)))
	if st, _, _ := w.add(b); st != 400 {
		t.Fatalf("old above size: %d", st)
	}
	// size 0: the empty root is accepted, another root is 422; a proof from 0 is 422
	w2 := newMemWitness("w2", 12, logCfg(logKey, false))
	empty := sha256.Sum256(nil)
	b, _ = EncodeAddRequest(0, nil, logNote(logKey, origin, 0, empty))
	if st, _, _ := w2.add(b); st != 200 {
		t.Fatalf("empty tree: %d", st)
	}
	b, _ = EncodeAddRequest(0, nil, logNote(logKey, origin, 0, tr.root(3)))
	if st, _, _ := w2.add(b); st != 422 {
		t.Fatalf("size 0 with a root: %d", st)
	}
	b, _ = EncodeAddRequest(0, []merkle.Hash{{1}}, logNote(logKey, origin, 5, tr.root(5)))
	if st, _, _ := w2.add(b); st != 422 {
		t.Fatalf("proof from empty: %d", st)
	}
}

func TestParseAddRequestRefusals(t *testing.T) {
	tr := newTree(8, "x")
	note := logNote(seedKey(1), origin, 8, tr.root(8))
	good, _ := EncodeAddRequest(3, tr.proof(3, 8), note)
	if _, err := ParseAddRequest(good); err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string]string{
		"no old line":      "\n" + string(note),
		"leading zero":     "old 03\n\n" + string(note),
		"no blank line":    "old 3\n" + string(note),
		"short proof line": "old 3\nAAAA\n\n" + string(note),
		"no checkpoint":    "old 3\n\n",
		"a sign":           "old +3\n\n" + string(note),
	} {
		if _, err := ParseAddRequest([]byte(b)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	var many strings.Builder
	many.WriteString("old 3\n")
	for i := 0; i < 64; i++ {
		many.WriteString(base64.StdEncoding.EncodeToString(make([]byte, 32)) + "\n")
	}
	many.WriteString("\n" + string(note))
	if _, err := ParseAddRequest([]byte(many.String())); err == nil {
		t.Error("64 proof lines accepted")
	}
}

// The adversary of the design: an operator with the log key shows fork A to some witnesses and fork B to others.
func TestForkedLogToDisjointWitnessSets(t *testing.T) {
	logKey := seedKey(1)
	a, b := newTree(40, "A"), newTree(40, "B") // two histories that share no leaf
	ws := []*memWitness{}
	for i := 0; i < 5; i++ {
		ws = append(ws, newMemWitness("w"+strconv.Itoa(i), byte(20+i), logCfg(logKey, false)))
	}
	// both forks start from the same published size 10 (a common prefix)
	common := newTree(10, "C")
	common.leaves = append(common.leaves, a.leaves[10:]...)
	aa := common
	bb := &tree{leaves: append(append([]merkle.Hash{}, common.leaves[:10]...), b.leaves[10:]...)}
	for _, w := range ws {
		if st, _, _ := w.add(addBody(t, common, logKey, 0, 10)); st != 200 {
			t.Fatal(st)
		}
	}
	// fork A goes to w0 w1 w2, fork B to w2 w3 w4: w2 sees both
	sets := map[string][]int{"A": {0, 1, 2}, "B": {2, 3, 4}}
	got := map[string]int{}
	for name, tr := range map[string]*tree{"A": aa, "B": bb} {
		for _, i := range sets[name] {
			if name == "B" && i == 2 {
				continue // the operator tries B at w2 after A: below
			}
			if st, _, _ := ws[i].add(addBody(t, tr, logKey, 10, 30)); st == 200 {
				got[name]++
			}
		}
	}
	if st, _, _ := ws[2].add(addBody(t, bb, logKey, 30, 30)); st != 409 {
		// w2 holds A at 30: the operator's request with old size 10 gets a 409, and one with old 30 and root B a 422
		t.Logf("status of B at w2 with old 30: %d", st)
	}
	b30, _ := EncodeAddRequest(30, nil, logNote(logKey, origin, 30, bb.root(30)))
	if st, _, _ := ws[2].add(b30); st != 422 {
		t.Fatalf("w2 cosigned both forks: %d", st)
	}
	if got["A"] != 3 || got["B"] != 2 {
		t.Fatalf("%v", got)
	}
	// the policy: n = 5, k = 4 (recommended floor(10/3)+1 = 4), two forks cannot both have 4 cosignatures
	pol := policyOf(t, ws, 4, time.Hour)
	if _, err := pol.Validate(); err != nil {
		t.Fatal(err)
	}
	now := ws[0].now
	build := func(tr *tree, who []int) Outcome {
		note := logNote(logKey, origin, 30, tr.root(30))
		var cs []Cosignature
		for _, i := range who {
			if s := ws[i].states[origin]; s != nil && s.RootHash() == tr.root(30) {
				n := mustNote(t, []byte(s.Note))
				for _, c := range Cosignatures(n) {
					cs = append(cs, c)
				}
			}
		}
		full, err := Attach(note, cs)
		if err != nil {
			t.Fatal(err)
		}
		return pol.Evaluate(mustNote(t, full), now, true)
	}
	oa, ob := build(aa, []int{0, 1, 2, 3, 4}), build(bb, []int{0, 1, 2, 3, 4})
	if oa.Met || ob.Met {
		t.Fatalf("a fork reached the threshold: A %d B %d", oa.Counted, ob.Counted)
	}
	// with k = 2 of 4 the verifier refuses to trust such a policy at all, because two disjoint quorums do exist
	weak := policyOf(t, ws[:4], 2, time.Hour)
	if _, err := weak.Validate(); err == nil {
		t.Fatal("k = n/2 accepted")
	}
	// and what that policy would have accepted, for the record: both forks meet it with disjoint witnesses
	if got["A"] < 2 || got["B"] < 2 {
		t.Fatal("test setup")
	}
}

func TestEpochClosingRules(t *testing.T) {
	logKey := seedKey(1)
	tr := newTree(40, "x")
	w := newMemWitness("w", 11, logCfg(logKey, true))
	if st, _, _ := w.add(addBody(t, tr, logKey, 0, 20)); st != 200 {
		t.Fatal(st)
	}
	succ1, succ2 := "ledger.example/kingres/a/0001/e2", "ledger.example/kingres/a/0001/e2-other"
	stmt := func(size int, root merkle.Hash, newOrigin string, epoch int) []byte {
		c := Closing{Old: origin, Size: uint64(size), Root: root, New: newOrigin, Epoch: epoch}
		return SignNote(logKey, origin, []byte(c.Text()))
	}
	// the statement must name the head the witness holds
	if st, _ := w.close(stmt(19, tr.root(19), succ1, 2)); st != 422 {
		t.Fatalf("a head the witness does not hold: %d", st)
	}
	if st, _ := w.close(stmt(20, tr.root(20), succ1, 3)); st != 422 {
		t.Fatalf("a wrong epoch number: %d", st)
	}
	// signed by another key
	c := Closing{Old: origin, Size: 20, Root: tr.root(20), New: succ1, Epoch: 2}
	if st, _ := w.close(SignNote(seedKey(2), origin, []byte(c.Text()))); st != 403 {
		t.Fatalf("a statement of another key: %d", st)
	}
	if st, reason := w.close(stmt(20, tr.root(20), succ1, 2)); st != 200 {
		t.Fatalf("%d %s", st, reason)
	}
	// idempotent for the same successor, refused for another (N8)
	if st, _ := w.close(stmt(20, tr.root(20), succ1, 2)); st != 200 {
		t.Fatalf("repeat: %d", st)
	}
	if st, _ := w.close(stmt(20, tr.root(20), succ2, 2)); st != 422 || w.events[len(w.events)-1] != "second-successor" {
		t.Fatalf("a second successor: %d %v", st, w.events)
	}
	// the closed log does not grow; the same checkpoint is still served
	if st, _, _ := w.add(addBody(t, tr, logKey, 20, 25)); st != 422 || w.events[len(w.events)-1] != "closed-log" {
		t.Fatalf("growth after the close: %d", st)
	}
	if st, _, _ := w.add(addBody(t, tr, logKey, 20, 20)); st != 200 {
		t.Fatalf("the head of a closed log: %d", st)
	}
	// the successor: its first checkpoint must carry the closing lines
	nt := newTree(8, "z")
	nb := func(ext ...string) []byte {
		b, _ := EncodeAddRequest(0, nil, logNote(logKey, succ1, 3, nt.root(3), ext...))
		return b
	}
	// the log key signs the successor under the successor's origin; the witness inherited the key through the statement
	if st, _, _ := w.add(nb()); st != 422 {
		t.Fatalf("the first checkpoint without the closing lines: %d", st)
	}
	cl := Closing{Old: origin, Size: 20, Root: tr.root(20), New: succ1, Epoch: 2}
	wrong := Closing{Old: origin, Size: 20, Root: tr.root(19), New: succ1, Epoch: 2}
	if st, _, _ := w.add(nb(wrong.Extensions()...)); st != 422 {
		t.Fatalf("closing lines of another head: %d", st)
	}
	if st, _, _ := w.add(nb(cl.Extensions()...)); st != 200 {
		t.Fatalf("the first checkpoint of the epoch: %d", st)
	}
	// afterwards the closing lines are not needed again, but the epoch line must stay and may not change
	b, _ := EncodeAddRequest(3, nt.proof(3, 8), logNote(logKey, succ1, 8, nt.root(8)))
	if st, _, _ := w.add(b); st != 422 {
		t.Fatalf("growth of the successor that drops its epoch line: %d", st)
	}
	b, _ = EncodeAddRequest(3, nt.proof(3, 8), logNote(logKey, succ1, 8, nt.root(8), "epoch 3"))
	if st, _, _ := w.add(b); st != 422 {
		t.Fatalf("growth of the successor that changes its epoch line: %d", st)
	}
	b, _ = EncodeAddRequest(3, nt.proof(3, 8), logNote(logKey, succ1, 8, nt.root(8), "epoch 2"))
	if st, _, _ := w.add(b); st != 200 {
		t.Fatalf("growth of the successor: %d", st)
	}
	// a witness that follows the log without epochs refuses the statement
	w2 := newMemWitness("w2", 12, logCfg(logKey, false))
	w2.add(addBody(t, tr, logKey, 0, 20))
	if st, _ := w2.close(stmt(20, tr.root(20), succ1, 2)); st != 403 {
		t.Fatalf("epochs not allowed: %d", st)
	}
	// a witness that never saw the log
	w3 := newMemWitness("w3", 13, logCfg(logKey, true))
	if st, _ := w3.close(stmt(20, tr.root(20), succ1, 2)); st != 422 {
		t.Fatalf("no head: %d", st)
	}
	// extension lines
	info, err := ParseExtensions(cl.Extensions())
	if err != nil || info.Epoch != 2 || info.Closes == nil || info.Closes.Size != 20 {
		t.Fatalf("%+v %v", info, err)
	}
	for _, bad := range [][]string{{"epoch 02"}, {"epoch 2", "epoch 3"}, {"closes a 1 AA=="}, {"epoch 2", "closes a 1 AA=="}, {"closes a 1 " + b64(tr.root(1))}} {
		if _, err := ParseExtensions(bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	if _, err := ParseClosing([]byte(cl.Text())); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseClosing([]byte(strings.Replace(cl.Text(), "\n2\n", "\n1\n", 1))); err == nil {
		t.Error("epoch 1 as a successor")
	}
}

func TestClientAgainstAWitness(t *testing.T) {
	logKey := seedKey(1)
	tr := newTree(40, "x")
	w := newMemWitness("w", 11, logCfg(logKey, false))
	srv := httptest.NewServer(w.handler())
	defer srv.Close()
	c := &Client{Submission: srv.URL, HTTP: srv.Client()}
	proof := func(old, size uint64) ([]merkle.Hash, error) { return tr.proof(int(old), int(size)), nil }
	submit := func(old, size int) ([]Cosignature, error) {
		return c.AddCheckpoint(t.Context(), logNote(logKey, origin, size, tr.root(size)), uint64(old), proof)
	}
	if _, err := submit(0, 5); err != nil {
		t.Fatal(err)
	}
	// the client believes the witness holds 0 and learns 5 from the 409
	cs, err := submit(0, 12)
	if err != nil || len(cs) != 1 || cs[0].Name != "w" {
		t.Fatalf("%v %v", cs, err)
	}
	// a rollback is a refusal that says so
	_, err = submit(12, 7)
	var r *Refused
	if !asRefused(err, &r) || !r.IsFork() {
		t.Fatalf("%v", err)
	}
	// the cosignature in the answer verifies
	note, _ := Attach(logNote(logKey, origin, 12, tr.root(12)), cs)
	if v, _ := Verify(mustNote(t, note), []Cosigner{w.cosigner()}); len(v) != 1 {
		t.Fatal("the answer of the witness does not verify")
	}
}

func asRefused(err error, r **Refused) bool {
	for err != nil {
		if x, ok := err.(*Refused); ok {
			*r = x
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func FuzzParseAddRequest(f *testing.F) {
	tr := newTree(8, "x")
	good, _ := EncodeAddRequest(3, tr.proof(3, 8), logNote(seedKey(1), origin, 8, tr.root(8)))
	f.Add(good)
	f.Add([]byte("old 0\n\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if r, err := ParseAddRequest(b); err == nil {
			_ = r.Origin()
		}
	})
}

func FuzzParseLinesAndEpoch(f *testing.F) {
	c, _ := Sign(seedKey(2), "w", []byte("o\n1\nAAAA\n"), 5)
	f.Add([]byte(c.Line()), "epoch 2", "closes a 1 "+base64.StdEncoding.EncodeToString(make([]byte, 32)))
	f.Fuzz(func(t *testing.T, b []byte, e1, e2 string) {
		if cs, err := ParseLines(b); err == nil && len(cs) == 0 {
			t.Fatal("no lines and no error")
		}
		_, _ = ParseExtensions([]string{e1, e2})
		_, _ = ParseClosing(b)
		_, _ = ParseSize(b)
		_, _ = ParseVKey(string(b))
	})
}

// M2: a closing statement names only a successor the operator of the witness declared for that log, and never poisons another log.
func TestAClosingStatementCannotNameAnUndeclaredOrConfiguredSuccessor(t *testing.T) {
	keyX, keyY := seedKey(1), seedKey(2)
	originY := "ledger.example/kingres/a/0002"
	x := logCfg(keyX, true)
	y := &Log{Origin: originY, Keys: []ed25519.PublicKey{keyY.Public().(ed25519.PublicKey)}}
	w := newMemWitness("w", 11, x, y)
	tr := newTree(40, "x")
	if st, _, _ := w.add(addBody(t, tr, keyX, 0, 20)); st != 200 {
		t.Fatal(st)
	}
	stmt := func(newOrigin string) []byte {
		c := Closing{Old: origin, Size: 20, Root: tr.root(20), New: newOrigin, Epoch: 2}
		return SignNote(keyX, origin, []byte(c.Text()))
	}
	// the origin of another configured log, and an origin nobody declared
	for _, bad := range []string{originY, "ledger.example/kingres/a/9999"} {
		if st, _ := w.close(stmt(bad)); st != 403 {
			t.Fatalf("successor %s: %d", bad, st)
		}
	}
	if w.states[originY] != nil || w.states[origin].Closed != nil {
		t.Fatal("a refused statement changed the state")
	}
	// the other log's first checkpoint is not touched by it
	ty := newTree(5, "y")
	by, _ := EncodeAddRequest(0, nil, SignNote(keyY, originY, cpText(originY, 3, ty.root(3))))
	if st, _, _ := w.add(by); st != 200 {
		t.Fatalf("the first checkpoint of the other log: %d", st)
	}
	// the declared one works, and the child keeps the rest of the list
	if st, _ := w.close(stmt(origin + "/e2")); st != 200 {
		t.Fatalf("declared successor: %d", st)
	}
	if got := w.states[origin+"/e2"].Successors; len(got) != 1 || got[0] != origin+"/e2-other" {
		t.Fatalf("%v", got)
	}
}

// M5: epoch and closes lines are cosigned only for a recorded successor.
func TestEpochLinesNeedARecordedClosingStatement(t *testing.T) {
	logKey := seedKey(1)
	tr := newTree(40, "x")
	w := newMemWitness("w", 11, logCfg(logKey, true))
	cl := Closing{Old: "other.example/log", Size: 4, Root: tr.root(4), New: origin, Epoch: 2}
	for _, ext := range [][]string{{"epoch 2"}, cl.Extensions(), {"closes other.example/log 4 " + b64(tr.root(4))}} {
		if st, _, _ := w.add(addBody(t, tr, logKey, 0, 5, ext...)); st == 200 {
			t.Fatalf("epoch lines %v cosigned for a log with no predecessor", ext)
		}
	}
	if st, _, _ := w.add(addBody(t, tr, logKey, 0, 5, "epoch 1")); st != 200 {
		t.Fatalf("epoch 1 line: %d", st)
	}
}

// L8: an answer with an empty line is not a list of signature lines.
func TestParseLinesRefusesAnEmptyLine(t *testing.T) {
	c, _ := Sign(seedKey(2), "w", []byte("o\n1\nAAAA\n"), 5)
	if _, err := ParseLines([]byte(c.Line())); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseLines([]byte(c.Line() + "\n" + c.Line())); err == nil {
		t.Fatal("an empty line between lines")
	}
	if _, err := ParseLines([]byte("\n" + c.Line())); err == nil {
		t.Fatal("a leading empty line")
	}
}

// L7: the time of the cosignatures of a log never goes back, even when the clock of the witness does.
func TestCosignatureTimeIsMonotone(t *testing.T) {
	logKey := seedKey(1)
	tr := newTree(40, "x")
	w := newMemWitness("w", 11, logCfg(logKey, false))
	w.add(addBody(t, tr, logKey, 0, 5))
	first := w.states[origin].CosignedAt
	w.now = w.now.Add(-time.Hour)
	if st, _, _ := w.add(addBody(t, tr, logKey, 5, 9)); st != 200 {
		t.Fatal(st)
	}
	if got := w.states[origin].CosignedAt; got != first {
		t.Fatalf("the time went from %d to %d", first, got)
	}
}
