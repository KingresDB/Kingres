// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package server

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/witness"
	"github.com/KingresDB/Kingres/kingres/witness/internal/store"
	"github.com/KingresDB/Kingres/kingres/witness/internal/testutil"
)

const origin = "ledger.example/kingres/a/0001"

type env struct {
	t      *testing.T
	dir    string
	logKey ed25519.PrivateKey
	key    ed25519.PrivateKey
	svc    *Service
	srv    *httptest.Server
	st     *store.Store
	now    atomic.Int64
	after  func()
}

func newEnv(t *testing.T, dir string, epochs bool, mod func(*Options)) *env {
	t.Helper()
	e := &env{t: t, dir: dir, logKey: testutil.Key(1), key: testutil.Key(50)}
	e.now.Store(1_800_000_000)
	e.start(epochs, mod)
	return e
}

func (e *env) start(epochs bool, mod func(*Options)) {
	e.t.Helper()
	st, err := store.Open(e.dir, 1<<20)
	if err != nil {
		e.t.Fatal(err)
	}
	e.st = st
	o := Options{Config: testutil.Config("w.example/w1", e.dir, "", e.logKey, epochs, origin), Key: e.key, Store: st,
		Now: func() time.Time { return time.Unix(e.now.Load(), 0) }, AfterPersist: func() {
			if e.after != nil {
				e.after()
			}
		}}
	if mod != nil {
		mod(&o)
	}
	e.svc, err = New(o)
	if err != nil {
		e.t.Fatal(err)
	}
	e.srv = httptest.NewServer(e.svc.Handler())
}

func (e *env) stop() { e.srv.Close() }

func (e *env) post(path string, body []byte) (int, string, string) {
	e.t.Helper()
	resp, err := http.Post(e.srv.URL+path, "text/plain", bytes.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var b bytes.Buffer
	b.ReadFrom(resp.Body)
	return resp.StatusCode, b.String(), resp.Header.Get("Content-Type")
}

func (e *env) add(tr *testutil.Tree, old, size int, ext ...string) (int, string, string) {
	e.t.Helper()
	b, err := witness.EncodeAddRequest(uint64(old), tr.Proof(old, size), testutil.Note(e.logKey, origin, size, tr.Root(size), ext...))
	if err != nil {
		e.t.Fatal(err)
	}
	return e.post(witness.PathAddCheckpoint, b)
}

func TestCosignsAndServesTheCheckpoint(t *testing.T) {
	e := newEnv(t, t.TempDir(), false, nil)
	defer e.stop()
	tr := testutil.NewTree(30, "x")
	st, body, _ := e.add(tr, 0, 10)
	if st != 200 {
		t.Fatalf("%d %s", st, body)
	}
	cs, err := witness.ParseLines([]byte(body))
	if err != nil || len(cs) != 1 || cs[0].Name != "w.example/w1" || cs[0].Time != 1_800_000_000 {
		t.Fatalf("%v %v", cs, err)
	}
	if st, _, _ := e.add(tr, 10, 25); st != 200 {
		t.Fatal(st)
	}
	// the monitoring call serves the latest cosigned checkpoint with the cosignature of the witness
	resp, err := http.Get(e.srv.URL + witness.MonitorPath(origin))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	b.ReadFrom(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(b.String(), origin+"\n25\n") || !strings.Contains(b.String(), "w.example/w1") {
		t.Fatalf("%d %q", resp.StatusCode, b.String())
	}
	cosigner, _ := witness.NewCosigner("w.example/w1", e.key.Public().(ed25519.PublicKey))
	n := cosigs(t, b.Bytes(), cosigner)
	if n != 1 {
		t.Fatal("the served checkpoint has no valid cosignature of the witness")
	}
	for path, want := range map[string]int{"/" + strings.Repeat("0", 64) + "/checkpoint": 404, "/healthz": 200} {
		r, _ := http.Get(e.srv.URL + path)
		r.Body.Close()
		if r.StatusCode != want {
			t.Errorf("%s: %d", path, r.StatusCode)
		}
	}
}

func cosigs(t *testing.T, note []byte, c witness.Cosigner) int {
	t.Helper()
	p := witness.Policy{Witnesses: []witness.Cosigner{c}, Threshold: 1, MaxAge: time.Hour}
	_ = p
	// ParseLines reads signature lines only; take them from the note
	i := bytes.LastIndex(note, []byte("\n\n"))
	var lines []byte
	for _, l := range bytes.SplitAfter(note[i+2:], []byte("\n")) {
		if bytes.Contains(l, []byte(c.Name)) {
			lines = append(lines, l...)
		}
	}
	cs, err := witness.ParseLines(lines)
	if err != nil {
		t.Fatal(err)
	}
	ok := 0
	for _, x := range cs {
		if x.ID == c.ID() {
			ok++
		}
	}
	return ok
}

func TestRestartKeepsTheStateAndRollbackStaysRefused(t *testing.T) {
	dir := t.TempDir()
	e := newEnv(t, dir, false, nil)
	tr := testutil.NewTree(40, "x")
	if st, _, _ := e.add(tr, 0, 30); st != 200 {
		t.Fatal(st)
	}
	e.stop()
	// a new process on the same directory
	e2 := newEnv(t, dir, false, nil)
	defer e2.stop()
	st, body, ct := e2.add(tr, 0, 12)
	if st != 409 || body != "30\n" || ct != witness.ContentTypeSize {
		t.Fatalf("after a restart the witness forgot its size: %d %q %q", st, body, ct)
	}
	if st, _, _ := e2.add(tr, 30, 12); st != 400 {
		t.Fatalf("rollback after a restart: %d", st)
	}
	other := testutil.NewTree(40, "y")
	if st, _, _ := e2.add(other, 30, 30); st != 422 {
		t.Fatalf("fork after a restart: %d", st)
	}
	if st, _, _ := e2.add(tr, 30, 35); st != 200 {
		t.Fatalf("growth after a restart: %d", st)
	}
}

func TestStateIsDurableBeforeTheAnswerIsSent(t *testing.T) {
	dir := t.TempDir()
	e := newEnv(t, dir, false, nil)
	tr := testutil.NewTree(40, "x")
	// the answer is lost after the state was written: the connection is cut by a panic in the handler
	e.after = func() { panic(http.ErrAbortHandler) }
	b, _ := witness.EncodeAddRequest(0, nil, testutil.Note(e.logKey, origin, 20, tr.Root(20)))
	if resp, err := http.Post(e.srv.URL+witness.PathAddCheckpoint, "text/plain", bytes.NewReader(b)); err == nil {
		resp.Body.Close()
		t.Fatal("the answer arrived")
	}
	e.stop()
	e2 := newEnv(t, dir, false, nil)
	defer e2.stop()
	// the client does not know that the witness moved: it learns, and the same checkpoint is cosigned again
	st, body, _ := e2.add(tr, 0, 20)
	if st != 409 || body != "20\n" {
		t.Fatalf("%d %q", st, body)
	}
	if st, _, _ := e2.add(tr, 20, 20); st != 200 {
		t.Fatalf("the repeat after the lost answer: %d", st)
	}
}

func TestAPutThatFailsAnswersNothing(t *testing.T) {
	dir := t.TempDir()
	e := newEnv(t, dir, false, nil)
	defer e.stop()
	tr := testutil.NewTree(10, "x")
	// the directory is gone: the write fails, and the witness must not answer 200
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := e.add(tr, 0, 5); st != 500 {
		t.Fatalf("%d", st)
	}
	if e.st.Get(origin) != nil {
		t.Fatal("the state moved although it was not durable")
	}
}

func TestRefusedRequestsLeaveEvidence(t *testing.T) {
	dir := t.TempDir()
	e := newEnv(t, dir, false, nil)
	defer e.stop()
	tr := testutil.NewTree(40, "x")
	e.add(tr, 0, 20)
	other := testutil.NewTree(40, "y")
	if st, _, _ := e.add(other, 20, 20); st != 422 {
		t.Fatal(st)
	}
	e.add(tr, 20, 10) // rollback
	// a request signed by another key is not evidence of the log (nobody proved it came from the log)
	b, _ := witness.EncodeAddRequest(20, nil, testutil.Note(testutil.Key(9), origin, 20, other.Root(20)))
	if st, _ := func() (int, string) { s, x, _ := e.post(witness.PathAddCheckpoint, b); return s, x }(); st != 403 {
		t.Fatal(st)
	}
	data, err := os.ReadFile(filepath.Join(dir, "evidence-fork.log"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], `"kind":"fork"`) {
		t.Fatalf("%q", data)
	}
	// a replay of an old public checkpoint proves nothing about the log and leaves no evidence at all (finding M3)
	if _, err := os.Stat(filepath.Join(dir, "evidence.log")); err == nil {
		t.Fatal("a replay left evidence")
	}
	if fi, _ := os.Stat(filepath.Join(dir, "evidence-fork.log")); runtimeHasModes() && fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("the evidence log has the mode %v", fi.Mode())
	}
}

func runtimeHasModes() bool { return filepath.Separator == '/' }

func TestRateLimits(t *testing.T) {
	dir := t.TempDir()
	e := newEnv(t, dir, true, func(o *Options) {
		o.Config.Rate.PerIPPerMinute = 3
		o.Config.Rate.PerOriginPerMinute = 100000
		o.Config.Rate.CloseLogPerHour = 100000
	})
	defer e.stop()
	tr := testutil.NewTree(10, "x")
	got := map[int]int{}
	for i := 0; i < 6; i++ {
		st, _, _ := e.add(tr, 0, 5)
		got[st]++
	}
	if got[429] != 3 {
		t.Fatalf("%v", got)
	}
	// time passes and the bucket refills
	e.now.Add(120)
	// (the limiter reads the same clock)
	if st, _, _ := e.add(tr, 5, 5); st != 200 && st != 409 {
		t.Fatalf("after a refill: %d", st)
	}
}

func TestPerOriginLimit(t *testing.T) {
	e := newEnv(t, t.TempDir(), false, func(o *Options) { o.Config.Rate.PerOriginPerMinute = 2 })
	defer e.stop()
	tr := testutil.NewTree(10, "x")
	got := map[int]int{}
	for _, r := range [][2]int{{0, 5}, {5, 6}, {6, 7}, {6, 7}, {6, 7}} { // each request moves the log forward and spends a token of the log
		st, _, _ := e.add(tr, r[0], r[1])
		got[st]++
	}
	if got[429] != 3 || got[200] != 2 {
		t.Fatalf("%v", got)
	}
	// an unknown origin costs the limit of nobody
	b, _ := witness.EncodeAddRequest(0, nil, testutil.Note(e.logKey, "other.example/log", 1, tr.Root(1)))
	if st, _, _ := e.post(witness.PathAddCheckpoint, b); st != 404 {
		t.Fatal(st)
	}
}

func TestBodyLimit(t *testing.T) {
	e := newEnv(t, t.TempDir(), false, nil)
	defer e.stop()
	big := bytes.Repeat([]byte("a"), witness.MaxRequestSize+10)
	if st, _, _ := e.post(witness.PathAddCheckpoint, big); st != 413 {
		t.Fatalf("%d", st)
	}
	if st, _, _ := e.post(witness.PathCloseLog, bytes.Repeat([]byte("a"), witness.MaxAnswerSize+10)); st != 413 {
		t.Fatalf("%d", st)
	}
	if st, _, _ := e.post(witness.PathAddCheckpoint, []byte("garbage")); st != 400 {
		t.Fatalf("%d", st)
	}
}

func TestConcurrentRequestsNeverRollBack(t *testing.T) {
	e := newEnv(t, t.TempDir(), false, nil)
	defer e.stop()
	tr := testutil.NewTree(200, "x")
	if st, _, _ := e.add(tr, 0, 1); st != 200 {
		t.Fatal(st)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var cosigned []int
	for size := 2; size <= 120; size++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// every client believes the witness holds 1 and retries once with what the 409 says
			old := 1
			for try := 0; try < 8; try++ {
				st, body, _ := e.add(tr, old, size)
				switch st {
				case 200:
					mu.Lock()
					cosigned = append(cosigned, size)
					mu.Unlock()
					return
				case 409:
					n := 0
					for _, c := range body {
						if c >= '0' && c <= '9' {
							n = n*10 + int(c-'0')
						}
					}
					old = n
				default:
					return // a rollback refusal: correct for a size below what is stored
				}
			}
		}()
	}
	wg.Wait()
	final := e.st.Get(origin).Size
	for _, s := range cosigned {
		if s > int(final) {
			t.Fatalf("a cosignature for size %d was given and the witness ended at %d", s, final)
		}
	}
	if final < 100 {
		t.Fatalf("final size %d", final)
	}
	// the stored size is the largest ever cosigned
	maxS := 0
	for _, s := range cosigned {
		maxS = max(maxS, s)
	}
	if int(final) != maxS {
		t.Fatalf("stored %d, largest cosigned %d", final, maxS)
	}
}

func TestEpochFlowOverHTTP(t *testing.T) {
	dir := t.TempDir()
	e := newEnv(t, dir, true, nil)
	tr := testutil.NewTree(40, "x")
	if st, _, _ := e.add(tr, 0, 20); st != 200 {
		t.Fatal(st)
	}
	succ1, succ2 := origin+"/e2", origin+"/e2b"
	stmt := func(size int, to string) []byte {
		c := witness.Closing{Old: origin, Size: uint64(size), Root: tr.Root(size), New: to, Epoch: 2}
		return witness.SignNote(e.logKey, origin, []byte(c.Text()))
	}
	if st, body, _ := e.post(witness.PathCloseLog, stmt(19, succ1)); st != 422 {
		t.Fatalf("%d %s", st, body)
	}
	if st, body, _ := e.post(witness.PathCloseLog, stmt(20, succ1)); st != 200 {
		t.Fatalf("%d %s", st, body)
	}
	if st, _, _ := e.post(witness.PathCloseLog, stmt(20, succ1)); st != 200 {
		t.Fatalf("repeat %d", st)
	}
	if st, _, _ := e.post(witness.PathCloseLog, stmt(20, succ2)); st != 422 {
		t.Fatalf("second successor %d", st)
	}
	if st, _, _ := e.add(tr, 20, 25); st != 422 {
		t.Fatalf("growth of a closed log %d", st)
	}
	// the successor exists and survives a restart
	e.stop()
	e = newEnv(t, dir, true, nil)
	defer e.stop()
	nt := testutil.NewTree(8, "z")
	cl := witness.Closing{Old: origin, Size: 20, Root: tr.Root(20), New: succ1, Epoch: 2}
	post := func(old, size int, ext ...string) int {
		b, _ := witness.EncodeAddRequest(uint64(old), nt.Proof(old, size), testutil.Note(e.logKey, succ1, size, nt.Root(size), ext...))
		st, _, _ := e.post(witness.PathAddCheckpoint, b)
		return st
	}
	if st := post(0, 3); st != 422 {
		t.Fatalf("first checkpoint without the closing lines: %d", st)
	}
	if st := post(0, 3, cl.Extensions()...); st != 200 {
		t.Fatalf("first checkpoint of the epoch: %d", st)
	}
	if st := post(3, 8, "epoch 2"); st != 200 {
		t.Fatalf("growth of the successor: %d", st)
	}
	// the closed log is still served by the monitoring call
	r, _ := http.Get(e.srv.URL + witness.MonitorPath(origin))
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
}

func TestEpochChangesHaveADailyCapAndRepeatsAreFree(t *testing.T) {
	dir := t.TempDir()
	e := newEnv(t, dir, true, func(o *Options) { o.Config.Rate.CloseLogPerDay = 1 })
	defer e.stop()
	tr := testutil.NewTree(40, "x")
	e.add(tr, 0, 20)
	stmt := func(to string) []byte {
		c := witness.Closing{Old: origin, Size: 20, Root: tr.Root(20), New: to, Epoch: 2}
		return witness.SignNote(e.logKey, origin, []byte(c.Text()))
	}
	if st, _, _ := e.post(witness.PathCloseLog, stmt(origin+"/e2")); st != 200 {
		t.Fatal(st)
	}
	if st, _, _ := e.post(witness.PathCloseLog, stmt(origin+"/e2")); st != 200 {
		t.Fatalf("a repeat is not an epoch change: %d", st)
	}
	if st, _, _ := e.post(witness.PathCloseLog, stmt(origin+"/e2b")); st != 422 {
		t.Fatalf("a second successor is refused and spends no daily count: %d", st)
	}
}

func TestACrashBetweenTheClosedLogAndTheSuccessorIsCompleted(t *testing.T) {
	dir := t.TempDir()
	e := newEnv(t, dir, true, nil)
	tr := testutil.NewTree(40, "x")
	e.add(tr, 0, 20)
	succ := origin + "/e2"
	c := witness.Closing{Old: origin, Size: 20, Root: tr.Root(20), New: succ, Epoch: 2}
	stmt := witness.SignNote(e.logKey, origin, []byte(c.Text()))
	e.after = func() { panic(http.ErrAbortHandler) } // after the closed log was written, before the successor
	if resp, err := http.Post(e.srv.URL+witness.PathCloseLog, "text/plain", bytes.NewReader(stmt)); err == nil {
		resp.Body.Close()
	}
	e.stop()
	e2 := newEnv(t, dir, true, nil)
	defer e2.stop()
	if e2.st.Get(succ) != nil || e2.st.Get(origin).Closed == nil {
		t.Fatal("setup: expected a closed log without a successor")
	}
	if st, body, _ := e2.post(witness.PathCloseLog, stmt); st != 200 {
		t.Fatalf("%d %s", st, body)
	}
	if s := e2.st.Get(succ); s == nil || s.Epoch != 2 || s.Predecessor == nil || len(s.Keys) != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestWitnessWithoutEpochsRefusesTheStatement(t *testing.T) {
	e := newEnv(t, t.TempDir(), false, nil)
	defer e.stop()
	tr := testutil.NewTree(40, "x")
	e.add(tr, 0, 20)
	c := witness.Closing{Old: origin, Size: 20, Root: tr.Root(20), New: origin + "/e2", Epoch: 2}
	if st, _, _ := e.post(witness.PathCloseLog, witness.SignNote(e.logKey, origin, []byte(c.Text()))); st != 403 {
		t.Fatal(st)
	}
	if st, _, _ := e.post(witness.PathCloseLog, []byte("no blank line")); st != 400 {
		t.Fatal(st)
	}
}

// M1: nobody without the log key can spend what belongs to the log.
func TestUnsignedRequestsDoNotSpendTheLogsBucket(t *testing.T) {
	e := newEnv(t, t.TempDir(), false, func(o *Options) { o.Config.Rate.PerOriginPerMinute = 2 })
	defer e.stop()
	tr := testutil.NewTree(40, "x")
	other := testutil.NewTree(40, "y")
	for i := 0; i < 20; i++ {
		b, _ := witness.EncodeAddRequest(0, nil, testutil.Note(testutil.Key(9), origin, 5, other.Root(5)))
		if st, _, _ := e.post(witness.PathAddCheckpoint, b); st != 403 {
			t.Fatalf("garbage %d: %d", i, st)
		}
	}
	if st, _, _ := e.add(tr, 0, 5); st != 200 {
		t.Fatalf("the log after the flood: %d", st)
	}
	if st, _, _ := e.add(tr, 5, 9); st != 200 {
		t.Fatalf("the log after the flood, second: %d", st)
	}
}

// M1 and M3: a replay of a public checkpoint (the head again, an old size) does not use the log's tokens either.
func TestReplaysDoNotSpendTheLogsBucket(t *testing.T) {
	e := newEnv(t, t.TempDir(), false, func(o *Options) { o.Config.Rate.PerOriginPerMinute = 2 })
	defer e.stop()
	tr := testutil.NewTree(40, "x")
	if st, _, _ := e.add(tr, 0, 20); st != 200 {
		t.Fatal(st)
	}
	for i := 0; i < 15; i++ {
		if st, _, _ := e.add(tr, 20, 20); st != 200 {
			t.Fatalf("the head again: %d", st)
		}
		if st, _, _ := e.add(tr, 20, 10); st != 400 {
			t.Fatalf("an old checkpoint: %d", st)
		}
	}
	if st, _, _ := e.add(tr, 20, 25); st != 200 {
		t.Fatalf("progress after the replays: %d", st)
	}
}

func TestAnUnsignedClosingStatementSpendsNoDailyCount(t *testing.T) {
	e := newEnv(t, t.TempDir(), true, func(o *Options) { o.Config.Rate.CloseLogPerDay = 1 })
	defer e.stop()
	tr := testutil.NewTree(40, "x")
	e.add(tr, 0, 20)
	c := witness.Closing{Old: origin, Size: 20, Root: tr.Root(20), New: origin + "/e2", Epoch: 2}
	for i := 0; i < 5; i++ {
		if st, _, _ := e.post(witness.PathCloseLog, witness.SignNote(testutil.Key(9), origin, []byte(c.Text()))); st != 403 {
			t.Fatalf("unsigned %d: %d", i, st)
		}
	}
	if st, _, _ := e.post(witness.PathCloseLog, witness.SignNote(e.logKey, origin, []byte(c.Text()))); st != 200 {
		t.Fatalf("the real statement after the flood: %d", st)
	}
}

// M1: behind a trusted proxy the source is read from X-Forwarded-For; from any other peer the header is ignored.
func TestSourceAddressBehindATrustedProxy(t *testing.T) {
	get := func(trusted []string, header string) int {
		e := newEnv(t, t.TempDir(), false, func(o *Options) { o.Config.Rate.PerIPPerMinute = 2; o.Config.TrustedProxies = trusted })
		defer e.stop()
		got := 0
		for i := 0; i < 6; i++ {
			req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/healthz", nil)
			req.Header.Set("X-Forwarded-For", "203.0.113."+strings.Repeat("1", i%3+1)+", 10.0.0.1")
			_ = header
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode == 200 {
				got++
			}
		}
		return got
	}
	_ = get
	// healthz is not limited: use the monitoring call, which is
	count := func(trusted []string) int {
		e := newEnv(t, t.TempDir(), false, func(o *Options) { o.Config.Rate.PerIPPerMinute = 2; o.Config.TrustedProxies = trusted })
		defer e.stop()
		ok := 0
		for i := 0; i < 6; i++ {
			req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/"+witness.OriginHash(origin)+"/checkpoint", nil)
			req.Header.Set("X-Forwarded-For", "203.0.113."+string(rune('1'+i))+", 10.0.0.1")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 429 {
				ok++
			}
		}
		return ok
	}
	if got := count(nil); got != 2 {
		t.Fatalf("without a trusted proxy the header is ignored and one source has 2 tokens: %d", got)
	}
	if got := count([]string{"127.0.0.0/8", "10.0.0.0/8"}); got != 6 {
		t.Fatalf("behind a trusted proxy every client has its own bucket: %d", got)
	}
}

// L1: a statement cannot replace the state of a log that has one.
func TestAClosingStatementDoesNotOverwriteALogThatCosignedMeanwhile(t *testing.T) {
	dir := t.TempDir()
	e := newEnv(t, dir, true, nil)
	defer e.stop()
	tr := testutil.NewTree(40, "x")
	e.add(tr, 0, 20)
	succ := origin + "/e2"
	if err := e.st.Put(&witness.State{Origin: succ, Size: 5, Root: b64h(testutil.NewTree(5, "z").Root(5)), CosignedAt: 1}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.PutNew(&witness.State{Origin: succ, Epoch: 2}); err == nil {
		t.Fatal("PutNew replaced a state")
	}
	c := witness.Closing{Old: origin, Size: 20, Root: tr.Root(20), New: succ, Epoch: 2}
	if st, _, _ := e.post(witness.PathCloseLog, witness.SignNote(e.logKey, origin, []byte(c.Text()))); st != 422 {
		t.Fatalf("a successor that already has a state: %d", st)
	}
	if got := e.st.Get(succ); got == nil || got.Size != 5 {
		t.Fatalf("the state of the successor was replaced: %+v", got)
	}
}

func b64h(h testutil.Hash) string { return base64.StdEncoding.EncodeToString(h[:]) }

// N6: unsigned closing statements make no lock for their successor name.
func TestUnsignedClosingStatementsDoNotGrowTheLockTable(t *testing.T) {
	e := newEnv(t, t.TempDir(), true, nil)
	defer e.stop()
	tr := testutil.NewTree(40, "x")
	e.add(tr, 0, 20)
	before := e.st.LockCount()
	for i := 0; i < 50; i++ {
		c := witness.Closing{Old: origin, Size: 20, Root: tr.Root(20), New: origin + "/n" + string(rune('a'+i%26)) + string(rune('a'+i/26)), Epoch: 2}
		if st, _, _ := e.post(witness.PathCloseLog, witness.SignNote(testutil.Key(9), origin, []byte(c.Text()))); st != 403 {
			t.Fatalf("%d: %d", i, st)
		}
	}
	if got := e.st.LockCount(); got != before {
		t.Fatalf("the lock table grew from %d to %d", before, got)
	}
}

// N7: the head again inside the refresh interval writes nothing and answers with the stored cosignature; junk lines of the requester are
// not stored; after the interval the witness cosigns again with a new time.
func TestTheHeadAgainWritesNothingAndJunkLinesAreNotStored(t *testing.T) {
	writes := 0
	e := newEnv(t, t.TempDir(), false, nil)
	defer e.stop()
	e.after = func() { writes++ }
	tr := testutil.NewTree(40, "x")
	st, first, _ := e.add(tr, 0, 20)
	if st != 200 || writes != 1 {
		t.Fatalf("%d %d", st, writes)
	}
	// junk lines added by the requester
	junk, _ := witness.Sign(testutil.Key(77), "junk.example/j", []byte("x\n1\nAAAA\n"), 5)
	noteWithJunk, _ := witness.Attach(testutil.Note(e.logKey, origin, 20, tr.Root(20)), []witness.Cosignature{junk})
	b, _ := witness.EncodeAddRequest(20, nil, noteWithJunk)
	st, again, _ := e.post(witness.PathAddCheckpoint, b)
	if st != 200 || writes != 1 || again != first {
		t.Fatalf("the head again: %d writes %d answer %q first %q", st, writes, again, first)
	}
	if n := e.st.Get(origin).Note; strings.Contains(n, "junk.example") {
		t.Fatalf("a junk line was stored: %q", n)
	}
	e.now.Add(int64(witness.RefreshInterval/time.Second) + 1)
	st, later, _ := e.add(tr, 20, 20)
	if st != 200 || writes != 2 || later == first {
		t.Fatalf("after the interval: %d writes %d", st, writes)
	}
}

// N7: the same refused fork is recorded once.
func TestTheSameForkIsRecordedOnce(t *testing.T) {
	dir := t.TempDir()
	e := newEnv(t, dir, false, nil)
	defer e.stop()
	tr := testutil.NewTree(40, "x")
	e.add(tr, 0, 20)
	other := testutil.NewTree(40, "y")
	for i := 0; i < 5; i++ {
		if st, _, _ := e.add(other, 20, 20); st != 422 {
			t.Fatal(st)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "evidence-fork.log"))
	if err != nil || strings.Count(string(data), "\n") != 1 {
		t.Fatalf("%q %v", data, err)
	}
}

// N9: the dry run of a closing statement gives the decision of the real call and records nothing: no state, no daily count, no per-address
// close count, no evidence.
func TestTheDryRunOfAClosingStatementRecordsNothingAndSpendsNoLimit(t *testing.T) {
	e := newEnv(t, t.TempDir(), true, func(o *Options) { o.Config.Rate.CloseLogPerDay = 1; o.Config.Rate.CloseLogPerHour = 2 })
	defer e.stop()
	tr := testutil.NewTree(40, "x")
	e.add(tr, 0, 20)
	stmt := func(size int, to string) []byte {
		c := witness.Closing{Old: origin, Size: uint64(size), Root: tr.Root(size), New: to, Epoch: 2}
		return witness.SignNote(e.logKey, origin, []byte(c.Text()))
	}
	// five dry runs of an acceptable statement: more than the close-log limits of the real call allow
	for i := 0; i < 5; i++ {
		st, body, _ := e.post(witness.PathCloseLogCheck, stmt(20, origin+"/e2"))
		if st != 200 || strings.TrimSpace(body) != witness.CheckWouldRecord {
			t.Fatalf("dry run %d: %d %q", i, st, body)
		}
	}
	if s := e.st.Get(origin); s == nil || s.Closed != nil || e.st.Get(origin+"/e2") != nil {
		t.Fatalf("the dry run recorded the statement: %+v", s)
	}
	// the refusals of the real call, without evidence
	if st, _, _ := e.post(witness.PathCloseLogCheck, stmt(19, origin+"/e2")); st != 422 {
		t.Fatalf("a head that is not held: %d", st)
	}
	if st, _, _ := e.post(witness.PathCloseLogCheck, witness.SignNote(testutil.Key(9), origin, []byte((witness.Closing{Old: origin, Size: 20, Root: tr.Root(20), New: origin + "/e2", Epoch: 2}).Text()))); st != 403 {
		t.Fatalf("not signed by the log: %d", st)
	}
	if ev, err := os.ReadDir(filepath.Join(e.dir)); err == nil {
		for _, f := range ev {
			if strings.HasPrefix(f.Name(), "evidence") {
				if info, _ := f.Info(); info != nil && info.Size() > 0 {
					t.Fatalf("a dry run left evidence in %s", f.Name())
				}
			}
		}
	}
	// the real call still works (the dry runs spent nothing), and then the dry run says "already recorded"
	if st, body, _ := e.post(witness.PathCloseLog, stmt(20, origin+"/e2")); st != 200 {
		t.Fatalf("%d %s", st, body)
	}
	if st, body, _ := e.post(witness.PathCloseLogCheck, stmt(20, origin+"/e2")); st != 200 || strings.TrimSpace(body) != witness.CheckAlreadyRecorded {
		t.Fatalf("%d %q", st, body)
	}
	// another successor of a closed log: a refusal
	if st, _, _ := e.post(witness.PathCloseLogCheck, stmt(20, origin+"/e2b")); st != 422 {
		t.Fatalf("a second successor: %d", st)
	}
}
