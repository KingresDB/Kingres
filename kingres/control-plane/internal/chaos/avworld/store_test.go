// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

type fakeDB struct {
	mu      *sync.Mutex
	log     *[]string
	node    int
	failOn  string // a statement containing this fails
	failErr error
	ints    map[string][]int64
	pairs   [][2]int64
}

func (d *fakeDB) rec(s string) error {
	d.mu.Lock()
	*d.log = append(*d.log, fmt.Sprintf("n%d %s", d.node, s))
	d.mu.Unlock()
	if d.failOn != "" && strings.Contains(s, d.failOn) {
		return d.failErr
	}
	return nil
}
func (d *fakeDB) Exec(_ context.Context, s string) error { return d.rec(s) }
func (d *fakeDB) Ints(_ context.Context, s string) ([]int64, error) {
	if err := d.rec(s); err != nil {
		return nil, err
	}
	for k, v := range d.ints {
		if strings.Contains(s, k) {
			return v, nil
		}
	}
	return nil, nil
}
func (d *fakeDB) Pairs(_ context.Context, s string) ([][2]int64, error) {
	return d.pairs, d.rec(s)
}
func (d *fakeDB) Close() {}

type fakeKeys struct {
	n  int64
	by map[int][]int64
}

func (k *fakeKeys) Groups() []int { return []int{1, 2, 3} }
func (k *fakeKeys) Take(g int) (int64, error) {
	k.n++
	return int64(g)*1000 + k.n, nil
}

type sqlState string

func (s sqlState) Error() string    { return "server error " + string(s) }
func (s sqlState) SQLState() string { return string(s) }

func newStore() (*Store, *[]string, *fakeDB) {
	var log []string
	mu := &sync.Mutex{}
	proto := &fakeDB{mu: mu, log: &log, ints: map[string][]int64{"nextval": {7}}}
	s := NewStore(StoreConfig{Nodes: 3, Keys: &fakeKeys{}, Open: func(_ context.Context, n int) (DB, error) {
		d := *proto
		d.node = n
		return &d, nil
	}, OpenAt: func(_ context.Context, hp string) (DB, error) {
		d := *proto
		d.node = 9
		return &d, nil
	}, Primaries: func() []string { return []string{"127.0.0.1:1", "127.0.0.1:2"} }})
	return s, &log, proto
}

func TestSetupSpansGroups(t *testing.T) {
	s, log, _ := newStore()
	if err := s.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.acct) != 12 || !strings.Contains((*log)[0], "INSERT INTO public.chaos_bank") {
		t.Fatalf("accounts %v log %v", s.acct, *log)
	}
	// account i lives in group i%3: neighbours are in different groups
	for i := range s.acct {
		if s.acct[i]/1000 != int64(i%3)+1 {
			t.Fatalf("account %d key %d is not in group %d", i, s.acct[i], i%3+1)
		}
	}
}

func TestTransferIsOneTransaction(t *testing.T) {
	s, log, _ := newStore()
	_ = s.Setup(context.Background())
	*log = nil
	if err := s.Transfer(context.Background(), 0, 1, 7); err != nil {
		t.Fatal(err)
	}
	if len(*log) != 4 || !strings.HasSuffix((*log)[0], "BEGIN") || !strings.HasSuffix((*log)[3], "COMMIT") ||
		!strings.Contains((*log)[1], "bal - 7") || !strings.Contains((*log)[2], "bal + 7") {
		t.Fatalf("log %v", *log)
	}
	if err := s.Transfer(context.Background(), 0, 99, 1); err == nil {
		t.Fatal("an account that does not exist")
	}
}

func TestErrorClasses(t *testing.T) {
	dead := errors.New("write: connection reset by peer")
	cases := []struct {
		name string
		open Opener
		fail string
		err  error
		want chaos.OpType
		call func(s *Store) error
	}{
		{"dial", func(context.Context, int) (DB, error) { return nil, dead }, "", nil, chaos.Fail,
			func(s *Store) error { return s.Append(context.Background(), 1) }},
		{"autocommit rejected", nil, "chaos_append", sqlState("23505"), chaos.Fail,
			func(s *Store) error { return s.Append(context.Background(), 1) }},
		{"autocommit connection lost", nil, "chaos_append", dead, chaos.Info,
			func(s *Store) error { return s.Append(context.Background(), 1) }},
		{"statement before commit", nil, "bal - ", dead, chaos.Fail,
			func(s *Store) error { return s.Transfer(context.Background(), 0, 1, 1) }},
		{"commit lost", nil, "COMMIT", dead, chaos.Info,
			func(s *Store) error { return s.Transfer(context.Background(), 0, 1, 1) }},
		{"commit rejected", nil, "COMMIT", sqlState("40001"), chaos.Fail,
			func(s *Store) error { return s.Transfer(context.Background(), 0, 1, 1) }},
		{"twin commit unknown", nil, "COMMIT", sqlState("08006"), chaos.Info,
			func(s *Store) error { return s.TwinInsert(context.Background(), "t0-1") }},
		{"nextval commit lost", nil, "COMMIT", dead, chaos.Info,
			func(s *Store) error { _, err := s.NextVal(context.Background(), 1); return err }},
	}
	for _, c := range cases {
		s, _, proto := newStore()
		_ = s.Setup(context.Background())
		proto.failOn, proto.failErr = c.fail, c.err
		if c.open != nil {
			s.cfg.Open = c.open
		}
		got, _, _ := chaos.Classify(c.call(s))
		if got != c.want {
			t.Errorf("%s: classified %s, want %s", c.name, got, c.want)
		}
	}
}

func TestTwinFinalMapsBackToKeys(t *testing.T) {
	s, log, proto := newStore()
	_ = s.Setup(context.Background())
	*log = nil
	if err := s.TwinInsert(context.Background(), "t0-5"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains((*log)[1], "av_rows") || strings.Count((*log)[1], "(") < 3 {
		t.Fatalf("two rows in one statement: %v", *log)
	}
	proto.pairs = [][2]int64{{1, 2}, {77, 1}}
	got, err := s.TwinFinal(context.Background())
	if err != nil || got["t0-5"] != 2 || got["tx77"] != 1 {
		t.Fatalf("%v %v", got, err)
	}
}

func TestProbeAndFinal(t *testing.T) {
	s, log, proto := newStore()
	if err := s.Probe(context.Background(), "127.0.0.1:55", 0, 42); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains((*log)[0], "statement_timeout") || !strings.Contains((*log)[1], "chaos_probe") {
		t.Fatalf("%v", *log)
	}
	proto.ints["chaos_probe"] = []int64{1, 2}
	v, err := s.ProbeFinal(context.Background())
	if err != nil || len(v) != 2 {
		t.Fatalf("the union over the primaries has each value once: %v %v", v, err)
	}
}

type fakeAdmin struct {
	calls []string
	task  string
	diff  float64
	empty bool // the product answers 409: the ledger has no entry yet
}

func (a *fakeAdmin) Do(method, path string, _ any, _ map[string]string) (int, map[string]any) {
	a.calls = append(a.calls, method+" "+path)
	switch {
	case method == "POST" && strings.HasSuffix(path, "/digests") && a.empty:
		return 409, map[string]any{"detail": "The ledger is empty: there is nothing to build a digest of."}
	case method == "POST" && strings.HasSuffix(path, "/digests"):
		return 201, map[string]any{"chains": []any{map[string]any{"shardGroupId": 2.0, "blockHeight": 17.0}}}
	case method == "POST" && strings.HasSuffix(path, "/verifications"):
		return 202, map[string]any{"id": 5.0}
	case strings.Contains(path, "/verifications?"):
		return 200, map[string]any{"items": []any{map[string]any{"inconsistencies": a.diff}}}
	case strings.HasPrefix(path, "/alerts"):
		return 200, map[string]any{"items": []any{}}
	}
	return 404, nil
}
func (a *fakeAdmin) WaitTask(any, time.Duration) map[string]any {
	return map[string]any{"state": a.task}
}

func TestLedger(t *testing.T) {
	s, _, proto := newStore()
	a := &fakeAdmin{task: "done"}
	s.cfg.Admin = func() Admin { return a }
	proto.ints["chaos_ledger"] = []int64{5, 6, 7}
	n, err := s.LedgerExport(context.Background(), 1) // group index 1 is group id 2
	if err != nil || n != 17 {
		t.Fatalf("export %d %v", n, err)
	}
	ch, err := s.LedgerFinal(context.Background(), 1)
	if err != nil || !ch.VerifyOK || ch.Alert || len(ch.Values) != 3 {
		t.Fatalf("%+v %v", ch, err)
	}
	a.diff = 2
	if ch, _ = s.LedgerFinal(context.Background(), 1); ch.VerifyOK {
		t.Fatal("inconsistencies make the chain not verified")
	}
	a.diff, a.task = 0, "failed"
	if ch, _ = s.LedgerFinal(context.Background(), 1); ch.VerifyOK {
		t.Fatal("a verification task that failed is not ok")
	}
	if _, err := s.LedgerExport(context.Background(), 9); err == nil {
		t.Fatal("a group outside the layout")
	}
	s.cfg.Admin = nil
	if _, err := s.LedgerExport(context.Background(), 1); err == nil {
		t.Fatal("no REST API")
	}
}

// the Store drives the real Suite end to end on the fake DB, finals included
func TestSuiteOnTheStore(t *testing.T) {
	s, _, proto := newStore()
	proto.ints["sum(bal)"], proto.ints["chaos_probe"], proto.ints["chaos_append"] = []int64{12000}, nil, nil
	if err := s.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec := chaos.NewRecorder()
	suite, err := chaos.NewSuite(chaos.SuiteConfig{Duration: 300 * time.Millisecond, Seed: 1, Groups: 3, Clients: 1, Rate: 20, ProbeRate: 5, OpTimeout: time.Second,
		Accounts: 12, Workloads: []string{chaos.WAppend, chaos.WBank, chaos.WSeq, chaos.WTwin}, Host: "entry"}, s, rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := suite.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	obs, err := suite.Finals(context.Background(), 1)
	if err != nil || len(obs) < 3 {
		t.Fatalf("%d observations, %v", len(obs), err)
	}
}

// the digest before the first write is refused by the product (409, the ledger is empty): the chain has height 0, the final has nothing to verify
func TestLedgerEmpty(t *testing.T) {
	s, _, proto := newStore()
	a := &fakeAdmin{task: "done", empty: true}
	s.cfg.Admin = func() Admin { return a }
	proto.ints["chaos_ledger"] = nil
	if n, err := s.LedgerExport(context.Background(), 1); err != nil || n != 0 {
		t.Fatalf("export %d %v", n, err)
	}
	ch, err := s.LedgerFinal(context.Background(), 1)
	if err != nil || !ch.VerifyOK || len(ch.Values) != 0 {
		t.Fatalf("%+v %v", ch, err)
	}
	for _, c := range a.calls {
		if strings.HasSuffix(c, "/verifications") {
			t.Fatalf("an empty chain is not verified: %v", a.calls)
		}
	}
}
