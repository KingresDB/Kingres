// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgeraudit

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerkeys"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerreport"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerround"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

var bg = context.Background()

const (
	term   = scheduler.Term(1)
	prefix = "ledger.test/kingres"
)

// ---- a fake chain and a fake source, as the extension would answer ----

type chain struct {
	id     [32]byte
	blocks []ledgerlog.BlockEntry
	salt   byte
}

func newChain(id byte, n int) *chain {
	c := &chain{}
	for i := range c.id {
		c.id[i] = id + byte(i)
	}
	c.add(n)
	return c
}

func (c *chain) hashOf(i int) [32]byte {
	h, err := c.blocks[i].BlockHash()
	if err != nil {
		panic(err)
	}
	return h
}

func (c *chain) add(n int) {
	for i := 0; i < n; i++ {
		var b ledgerlog.BlockEntry
		b.HashVersion = 1
		b.Height = uint64(len(c.blocks))
		if len(c.blocks) == 0 {
			b.PrevHash = sha256.Sum256(c.id[:])
		} else {
			b.PrevHash = c.hashOf(len(c.blocks) - 1)
		}
		b.TxMerkleRoot = sha256.Sum256(binary.BigEndian.AppendUint64([]byte{c.salt}, b.Height))
		b.TxCount = uint32(b.Height%7) + 1
		b.ClosedAtUS = 1_000_000 * int64(b.Height+1)
		c.blocks = append(c.blocks, b)
	}
}

// rewrite changes block h and every block after it, keeping the chain valid (a restore that was made again with other content).
func (c *chain) rewrite(h int) {
	n := len(c.blocks)
	c.blocks = c.blocks[:h]
	c.salt++
	c.add(n - h)
}

func (c *chain) entry(i int) []byte {
	e, err := c.blocks[i].Marshal()
	if err != nil {
		panic(err)
	}
	return e
}

type source struct {
	mu     sync.Mutex
	chains map[int32]*chain
	err    error
	reads  int
	// extra makes an answer to a read of blocks longer than what was asked for.
	extra int
}

func (s *source) Groups(context.Context, string) ([]ledgerround.Group, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []ledgerround.Group
	for id := int32(0); int(id) < len(s.chains); id++ {
		out = append(out, ledgerround.Group{ID: id, Server: "srv"})
	}
	return out, nil
}

func (s *source) Read(_ context.Context, g ledgerround.Group, req ledgerround.ReadRequest) (ledgerround.ReadResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.err != nil {
		return ledgerround.ReadResponse{}, s.err
	}
	c := s.chains[g.ID]
	if req.Op == ledgerround.OpEntries {
		var out ledgerround.ReadResponse
		for i := int(req.From); i < len(c.blocks) && i < int(req.From)+req.Max+s.extra; i++ {
			out.Entries = append(out.Entries, ledgerround.EntryRow{Height: int64(i), Entry: c.entry(i)})
		}
		return out, nil
	}
	if len(c.blocks) == 0 {
		return ledgerround.ReadResponse{Empty: true}, nil
	}
	last := len(c.blocks) - 1
	h := c.hashOf(last)
	return ledgerround.ReadResponse{ChainID: fmt.Sprintf("%x", c.id), Height: int64(last), BlockHash: fmt.Sprintf("%x", h)}, nil
}

// ---- the environment ----

type alerts struct {
	mu   sync.Mutex
	open map[[2]string]string
}

func (a *alerts) Alert(_ context.Context, kind, severity, subject, _ string, raise bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if raise {
		a.open[[2]string{kind, subject}] = severity
	} else {
		delete(a.open, [2]string{kind, subject})
	}
}

func (a *alerts) Open(context.Context) ([]OpenAlert, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []OpenAlert
	for k, s := range a.open {
		out = append(out, OpenAlert{Kind: k[0], Subject: k[1], Severity: s})
	}
	return out, nil
}

func (a *alerts) sev(kind, subject string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.open[[2]string{kind, subject}]
}

func (a *alerts) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.open)
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type env struct {
	t       *testing.T
	pub     *ledgerpub.MemStore
	pubView pubView
	src     *source
	store   *Mem
	reports *ledgerreport.Mem
	alerts  *alerts
	clock   *clock
	svc     *Service
	signer  ledgerkeys.Signer
	keys    []ledgerkeys.TrustKey
	keysErr error
	gone    map[string]bool
	dbs     []string
	chains  map[string]*chain
	logs    map[string]ledgerpub.LogRow
	budget  int64
	// repWrap, when set, is the report store the service uses (a store that fails).
	repWrap ledgerreport.Store
}

// pubView lets a test make the publication unreadable.
type pubView struct {
	*ledgerpub.MemStore
	tilesErr error
	// logsHook and cpHook change what the audit is told about the publication (a wiped or rolled back one) without touching the stored tiles.
	logsHook func([]ledgerpub.LogRow) []ledgerpub.LogRow
	cpHook   func(ledgerpub.Checkpoint, error) (ledgerpub.Checkpoint, error)
}

type failingTiles struct{ err error }

func (f failingTiles) GetTile(context.Context, ledgerlog.TileKey) ([]byte, error) { return nil, f.err }
func (f failingTiles) PutTile(context.Context, ledgerlog.TileKey, []byte) error   { return f.err }
func (f failingTiles) Widths(context.Context, int, uint64) ([]int, error)         { return nil, f.err }

func (p *pubView) Tiles(id int64, t scheduler.Term) ledgerlog.Store {
	if p.tilesErr != nil {
		return failingTiles{p.tilesErr}
	}
	return p.MemStore.Tiles(id, t)
}

func newEnv(t *testing.T, budget int64) *env {
	t.Helper()
	seed := make([]byte, ledgerkeys.SeedSize)
	for i := range seed {
		seed[i] = byte(i + 3)
	}
	sg, err := ledgerkeys.NewFileSigner(seed)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, pub: ledgerpub.NewMemStore(term), src: &source{chains: map[int32]*chain{}}, store: NewMem(), reports: &ledgerreport.Mem{},
		alerts: &alerts{open: map[[2]string]string{}}, clock: &clock{t: time.Unix(1_800_000_000, 0).UTC()}, signer: sg, keys: []ledgerkeys.TrustKey{{Name: "k1", Public: sg.Public(), NotBefore: ptr(time.Unix(1_800_000_000, 0).UTC().Add(-24 * time.Hour))}},
		dbs: []string{"shop"}, chains: map[string]*chain{}, logs: map[string]ledgerpub.LogRow{}, budget: budget}
	e.pub.Clock = e.clock.Now
	e.pubView = pubView{MemStore: e.pub}
	e.build()
	return e
}

// build makes the service again over the same stores (a restart, or another server that became the leader).
func (e *env) build() {
	var rs ledgerreport.Store = e.reports
	if e.repWrap != nil {
		rs = e.repWrap
	}
	cfg := Config{
		Store: e.store, Pub: &e.pubView, Source: e.src, Reports: rs,
		Databases:      func(context.Context) ([]string, error) { return e.dbs, nil },
		DatabaseExists: func(_ context.Context, db string) (bool, error) { return !e.gone[db], nil },
		Keys:           func(context.Context) ([]ledgerkeys.TrustKey, error) { return e.keys, e.keysErr },
		Term:           func() (scheduler.Term, bool) { return term, true },
		Clock:          e.clock.Now, Alert: e.alerts.Alert, OpenAlerts: e.alerts.Open, Budget: e.budget,
		PublishInterval: func(context.Context) (time.Duration, error) { return time.Minute, nil },
	}
	svc, err := New(cfg)
	if err != nil {
		e.t.Fatal(err)
	}
	e.svc = svc
}

// publish publishes the blocks of a chain as the chain log of a group, with a signed checkpoint, as the collector does.
func (e *env) publish(db string, group int32, c *chain) ledgerpub.LogRow {
	e.t.Helper()
	var id [32]byte
	copy(id[:], c.id[:])
	origin, err := ledgerlog.ChainOrigin(prefix, id, 1)
	if err != nil {
		e.t.Fatal(err)
	}
	e.src.chains[group] = c
	g := group
	row, err := e.pub.CreateLog(bg, term, ledgerpub.LogRow{Kind: ledgerpub.KindChain, Database: db, ShardGroupID: &g, ChainID: c.id[:], Epoch: 1, Origin: origin})
	if err != nil {
		e.t.Fatal(err)
	}
	e.extend(row, c)
	e.chains[origin] = c
	return row
}

// extend appends the blocks of c that are not published yet and signs a checkpoint of the new size.
func (e *env) extend(row ledgerpub.LogRow, c *chain) {
	e.t.Helper()
	tiles := e.pub.Tiles(row.ID, term)
	var lg *ledgerlog.Log
	var err error
	if row.Size == 0 {
		lg, err = ledgerlog.Create(bg, row.Origin, tiles)
	} else {
		var root ledgerlog.Hash
		copy(root[:], row.Root)
		lg, err = ledgerlog.Open(bg, row.Origin, tiles, row.Frontier, uint64(row.Size), root, ledgerlog.Options{})
	}
	if err != nil {
		e.t.Fatal(err)
	}
	var leaves [][]byte
	for i := int(row.Size); i < len(c.blocks); i++ {
		leaves = append(leaves, c.entry(i))
	}
	app, err := lg.Append(bg, leaves)
	if err != nil {
		e.t.Fatal(err)
	}
	h := c.hashOf(len(c.blocks) - 1)
	if err := e.pub.SaveFrontier(bg, term, row.ID, int64(app.Size), app.Root[:], app.Frontier, h[:]); err != nil {
		e.t.Fatal(err)
	}
	note, err := ledgerlog.SignCheckpoint(bg, lg.Checkpoint(), e.signer)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.pub.PutCheckpoint(bg, term, ledgerpub.Checkpoint{LogID: row.ID, Size: int64(app.Size), Root: app.Root[:], Note: note, SignedAt: e.clock.Now()}, 0, true, prefix); err != nil {
		e.t.Fatal(err)
	}
	row.Size, row.Root, row.Frontier = int64(app.Size), app.Root[:], app.Frontier
	e.logs[row.Origin] = row
}

// pass runs passes until the cycle of the database ends (or n passes were made) and returns how many were needed.
func (e *env) cycle(db string) (passes int) {
	e.t.Helper()
	for passes < 100 {
		if err := e.svc.Pass(bg, term); err != nil {
			e.t.Fatal(err)
		}
		passes++
		cs, _ := e.store.Cycles(bg)
		for _, c := range cs {
			if c.Database == db && !c.Running() {
				return passes
			}
		}
	}
	e.t.Fatal("the cycle did not end")
	return passes
}

func (e *env) lastReport() api.LedgerCheckReport {
	e.t.Helper()
	rs, _ := e.reports.List(bg, ledgerreport.Filter{Database: "shop", Limit: 1})
	if len(rs) == 0 {
		e.t.Fatal("no report")
	}
	return rs[0]
}

func (e *env) logCheck(r api.LedgerCheckReport, finding string) api.LedgerPublicationLogCheck {
	e.t.Helper()
	for _, l := range r.Publication.Logs {
		if l.Finding == finding {
			return l
		}
	}
	e.t.Fatalf("no log with the finding %q in %+v", finding, r.Publication.Logs)
	return api.LedgerPublicationLogCheck{}
}

func (e *env) nextCycle(db string) {
	e.t.Helper()
	e.clock.Add(25 * time.Hour)
	e.cycle(db)
}

func codesOf(l api.LedgerPublicationLogCheck) string {
	var cs []string
	for _, p := range l.Problems {
		cs = append(cs, p.Code)
	}
	return strings.Join(cs, ",")
}

// ---- the tests ----

func TestAnIntactPublicationAuditsOkAndRaisesNothing(t *testing.T) {
	e := newEnv(t, 0)
	e.publish("shop", 0, newChain(1, 700)) // more than one tile (256 entries per tile)
	e.publish("shop", 1, newChain(9, 5))
	e.cycle("shop")
	r := e.lastReport()
	if r.Result != api.CheckOK || r.Source != api.CheckSourceScheduled || r.Kind != api.CheckKindPublication || len(r.Publication.Logs) != 2 {
		t.Fatalf("%+v", r)
	}
	l := r.Publication.Logs[0]
	if l.Finding != "" || l.BlocksCompared != 700 || l.CheckedSize != 700 || len(l.Checked) < 3 || len(l.Problems) != 0 {
		t.Errorf("%+v", l)
	}
	text := strings.Join(l.Checked, "\n")
	for _, want := range []string{"every tile and entry bundle", "signed by a key of the cluster", "byte for byte"} {
		if !strings.Contains(text, want) {
			t.Errorf("the evidence lacks %q:\n%s", want, text)
		}
	}
	if len(r.Publication.NotProved) == 0 {
		t.Error("the report does not say what it does not prove")
	}
	if e.alerts.count() != 0 {
		t.Errorf("alerts on an intact publication: %v", e.alerts.open)
	}
	st, err := e.svc.Status(bg)
	if err != nil || st.Databases[0].LastResult != "ok" || st.Databases[0].State != "idle" || st.Databases[0].LastReportID == nil {
		t.Errorf("%+v %v", st, err)
	}
}

func TestAlteredTileRaisesACriticalAlertAndFailsTheReport(t *testing.T) {
	e := newEnv(t, 0)
	row := e.publish("shop", 0, newChain(1, 300))
	raw := e.pub.RawTiles(row.ID)
	var key ledgerlog.TileKey
	var good []byte
	for _, k := range raw.Keys() {
		if k.Level < 0 { // an entry bundle
			key = k
			break
		}
	}
	good, _ = raw.GetTile(bg, key)
	bad := append([]byte(nil), good...)
	bad[len(bad)/2] ^= 0xff
	raw.Corrupt(key, bad)
	e.cycle("shop")
	r := e.lastReport()
	if r.Result != api.CheckFailed {
		t.Fatalf("%+v", r)
	}
	l := e.logCheck(r, FindingAltered)
	if !strings.Contains(codesOf(l), "tiles_altered") || l.Result != api.CheckFailed {
		t.Errorf("%+v", l)
	}
	if got := e.alerts.sev(AlertAltered, "database:shop|group:0"); got != "critical" {
		t.Fatalf("alert severity %q, open %v", got, e.alerts.open)
	}
	// the tile is back: the finding is sticky, the alert stays critical and the report says why, until an administrator acknowledges it (H2)
	raw.Corrupt(key, good)
	e.nextCycle("shop")
	r = e.lastReport()
	if r.Result != api.CheckFailed || !strings.Contains(codesOf(r.Publication.Logs[0]), "altered_unacknowledged") || e.alerts.sev(AlertAltered, "database:shop|group:0") != "critical" {
		t.Fatalf("a clean audit after an altered one cleared it: %+v %v", r, e.alerts.open)
	}
	st, _ := e.svc.Status(bg)
	if st.Databases[0].Altered != 1 {
		t.Errorf("the status: %+v", st.Databases[0])
	}
	if _, err := e.svc.Acknowledge(bg, "shop", nil, " ", "admin"); err == nil {
		t.Error("an acknowledgement without a reason was accepted")
	}
	e.clock.Add(time.Second)
	if _, err := e.svc.Acknowledge(bg, "shop", nil, "the tile was restored from the backup of Monday", "admin"); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(time.Second)
	e.cycle("shop")
	if r := e.lastReport(); r.Result != api.CheckOK || r.Source != api.CheckSourceRequested || e.alerts.count() != 0 {
		t.Errorf("after the acknowledgement: %+v %v", r, e.alerts.open)
	}
	if _, err := e.svc.Acknowledge(bg, "shop", nil, "again", "admin"); err == nil {
		t.Error("an acknowledgement with nothing to acknowledge was accepted")
	}
}

func TestADeletedTileIsAlteredAndAnUnreadableStoreIsNot(t *testing.T) {
	e := newEnv(t, 0)
	row := e.publish("shop", 0, newChain(1, 300))
	raw := e.pub.RawTiles(row.ID)
	k := raw.Keys()[0]
	raw.Delete(k)
	e.cycle("shop")
	if l := e.logCheck(e.lastReport(), FindingAltered); !strings.Contains(codesOf(l), "tiles_altered") {
		t.Errorf("%+v", l)
	}
	// a store that cannot be read says nothing of the tiles
	e2 := newEnv(t, 0)
	e2.publish("shop", 0, newChain(1, 10))
	e2.pubView.tilesErr = errors.New("connection refused")
	e2.cycle("shop")
	l := e2.logCheck(e2.lastReport(), FindingUnreadable)
	if l.Result != api.CheckIncomplete || !strings.Contains(codesOf(l), "tiles_unreadable") {
		t.Errorf("%+v", l)
	}
	if got := e2.alerts.sev(AlertUnreadable, "database:shop|group:0"); got != "warning" {
		t.Errorf("severity %q", got)
	}
	if e2.alerts.sev(AlertAltered, "database:shop|group:0") != "" {
		t.Error("an unreadable store was reported as altered")
	}
}

func TestADatabaseThatDiffersFromWhatWasPublishedIsAltered(t *testing.T) {
	e := newEnv(t, 0)
	c := newChain(1, 40)
	e.publish("shop", 0, c)
	c.rewrite(25) // the database was rewritten from block 25 and relinked
	e.cycle("shop")
	l := e.logCheck(e.lastReport(), FindingAltered)
	if !strings.Contains(codesOf(l), "block_mismatch") || !strings.Contains(l.Problems[0].Detail, "block 25") {
		t.Errorf("%+v", l)
	}
	if e.alerts.sev(AlertAltered, "database:shop|group:0") != "critical" {
		t.Errorf("%v", e.alerts.open)
	}
}

func TestARolledBackDatabaseIsAltered(t *testing.T) {
	e := newEnv(t, 0)
	c := newChain(1, 40)
	e.publish("shop", 0, c)
	c.blocks = c.blocks[:30]
	e.cycle("shop")
	if l := e.logCheck(e.lastReport(), FindingAltered); !strings.Contains(codesOf(l), "chain_rolled_back") {
		t.Errorf("%+v", l)
	}
	// another chain id under the same group
	e2 := newEnv(t, 0)
	e2.publish("shop", 0, newChain(1, 10))
	e2.src.chains[0] = newChain(77, 10)
	e2.cycle("shop")
	if l := e2.logCheck(e2.lastReport(), FindingAltered); !strings.Contains(codesOf(l), "chain_replaced") {
		t.Errorf("%+v", l)
	}
}

func TestAPublicationBehindTheDatabaseRaisesAWarning(t *testing.T) {
	e := newEnv(t, 0)
	c := newChain(1, 20)
	e.publish("shop", 0, c)
	c.add(10) // the database moved on and nothing was published
	e.clock.Add(10 * time.Minute)
	e.cycle("shop")
	r := e.lastReport()
	l := e.logCheck(r, FindingBehind)
	if r.Result != api.CheckIncomplete || l.Result != api.CheckIncomplete || !strings.Contains(codesOf(l), "publication_behind") {
		t.Errorf("%+v %+v", r, l)
	}
	if got := e.alerts.sev(AlertBehind, "database:shop|group:0"); got != "warning" {
		t.Errorf("severity %q", got)
	}
	// the collector catches up: the next audit clears it
	for _, row := range e.logs {
		_ = row
	}
	cur, _ := e.pub.LogByOrigin(bg, mustOrigin(t, c))
	e.extend(cur, c)
	e.nextCycle("shop")
	if e.alerts.count() != 0 || e.lastReport().Result != api.CheckOK {
		t.Errorf("%v %+v", e.alerts.open, e.lastReport())
	}
}

func mustOrigin(t *testing.T, c *chain) string {
	t.Helper()
	o, err := ledgerlog.ChainOrigin(prefix, c.id, 1)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestAShardGroupThatCannotBeReadIsUnreadableAndTheAlertTurnsCritical(t *testing.T) {
	e := newEnv(t, 0)
	e.publish("shop", 0, newChain(1, 10))
	e.src.err = &ledgerround.ReadError{Group: 0, Transport: true, Message: "timeout"}
	for i := 1; i <= 4; i++ {
		if i == 1 {
			e.cycle("shop")
		} else {
			e.nextCycle("shop")
		}
		want := "warning"
		if i >= UnreadableCritical {
			want = "critical"
		}
		if got := e.alerts.sev(AlertUnreadable, "database:shop|group:0"); got != want {
			t.Fatalf("audit %d: severity %q, want %q", i, got, want)
		}
		if r := e.lastReport(); r.Result != api.CheckIncomplete {
			t.Fatalf("audit %d: %s", i, r.Result)
		}
	}
	// the group answers again
	e.src.err = nil
	e.nextCycle("shop")
	if e.alerts.count() != 0 {
		t.Errorf("%v", e.alerts.open)
	}
}

func TestACheckpointSignedByAKeyOfNoOneIsAltered(t *testing.T) {
	e := newEnv(t, 0)
	e.publish("shop", 0, newChain(1, 10))
	pub, _, _ := ed25519.GenerateKey(nil)
	e.keys = []ledgerkeys.TrustKey{{Name: "other", Public: pub}}
	e.cycle("shop")
	if l := e.logCheck(e.lastReport(), FindingAltered); !strings.Contains(codesOf(l), "checkpoint_signature_invalid") {
		t.Errorf("%+v", l)
	}
}

// M5: no key set, an unreadable one or a missing one is never a pass; a signature counts only for a key that was not revoked, was active when it was signed
// and is not retired below the size.
func TestAKeySetThatCannotBeReadIsNotAPassAndOnlyAKeyThatCountsVouches(t *testing.T) {
	for name, set := range map[string]func(e *env){
		"empty":   func(e *env) { e.keys = nil },
		"error":   func(e *env) { e.keysErr = errors.New("the system database is down") },
		"nilconf": func(e *env) { e.svc.cfg.Keys = nil },
	} {
		e := newEnv(t, 0)
		e.publish("shop", 0, newChain(1, 10))
		set(e)
		e.cycle("shop")
		r := e.lastReport()
		l := e.logCheck(r, FindingUnreadable)
		if r.Result != api.CheckIncomplete || !strings.Contains(codesOf(l), "keys_unreadable") {
			t.Errorf("%s: %s %+v", name, r.Result, l)
		}
		if got := e.alerts.sev(AlertUnreadable, "database:shop|group:0"); got != "warning" {
			t.Errorf("%s: alert %q", name, got)
		}
	}
	notYet := time.Unix(1_800_000_000, 0).UTC().Add(48 * time.Hour)
	small := uint64(3)
	for name, mut := range map[string]func(k *ledgerkeys.TrustKey){
		"revoked":     func(k *ledgerkeys.TrustKey) { k.Revoked = true },
		"not yet":     func(k *ledgerkeys.TrustKey) { k.NotBefore = &notYet },
		"retired low": func(k *ledgerkeys.TrustKey) { k.MaxTreeSize = &small },
	} {
		e := newEnv(t, 0)
		e.publish("shop", 0, newChain(1, 10))
		mut(&e.keys[0])
		e.cycle("shop")
		l := e.logCheck(e.lastReport(), FindingBehind)
		if !strings.Contains(codesOf(l), "checkpoint_signature_not_trusted") {
			t.Errorf("%s: %+v", name, l)
		}
	}
}

func TestWorkIsBoundedPerPassAndAnotherLeaderContinues(t *testing.T) {
	e := newEnv(t, 100)
	e.publish("shop", 0, newChain(1, 450))
	// stage A audits 100 leaves a pass and keeps the frontier; stage B starts after it, so the first passes read nothing of the database
	for i := 0; i < 5; i++ {
		if err := e.svc.Pass(bg, term); err != nil {
			t.Fatal(err)
		}
	}
	if e.src.reads > 3 {
		t.Errorf("the first passes read the database %d times: the work is not bounded", e.src.reads)
	}
	st, _ := e.store.LogStates(bg, "shop")
	if st[0].AuditPos != 450 || !st[0].StageADone {
		t.Fatalf("stage A after five passes of 100: %+v", st[0])
	}
	if err := e.svc.Pass(bg, term); err != nil {
		t.Fatal(err)
	}
	cs, _ := e.store.Cycles(bg)
	if len(cs) != 1 || !cs[0].Running() {
		t.Fatalf("the cycle should still run: %+v", cs)
	}
	st, _ = e.store.LogStates(bg, "shop")
	if st[0].Compared == 0 || st[0].Compared >= 450 {
		t.Fatalf("progress %d of 450", st[0].Compared)
	}
	before := st[0].Compared
	// a new leader: the same stored state, a new service
	e.build()
	n := e.cycle("shop")
	if n < 2 {
		t.Errorf("the rest took %d pass(es)", n)
	}
	r := e.lastReport()
	if r.Result != api.CheckOK || r.Publication.Logs[0].BlocksCompared != 450 {
		t.Errorf("%+v", r)
	}
	if st, _ := e.store.LogStates(bg, "shop"); st[0].Compared != 450 || st[0].Compared <= before {
		t.Errorf("progress after %d", st[0].Compared)
	}
	// a cycle ran once, not once per leader
	if reps, _ := e.reports.List(bg, ledgerreport.Filter{Database: "shop"}); len(reps) != 1 {
		t.Errorf("%d reports", len(reps))
	}
}

func TestADeposedLeaderWritesNothingAndRaisesNothing(t *testing.T) {
	e := newEnv(t, 0)
	row := e.publish("shop", 0, newChain(1, 300))
	raw := e.pub.RawTiles(row.ID)
	k := raw.Keys()[0]
	raw.Delete(k)
	e.store.Fail = scheduler.ErrDeposed
	err := e.svc.Pass(bg, term)
	if !errors.Is(err, scheduler.ErrDeposed) {
		t.Fatalf("want ErrDeposed, got %v", err)
	}
	if e.alerts.count() != 0 {
		t.Errorf("a deposed leader raised %v", e.alerts.open)
	}
	if reps, _ := e.reports.List(bg, ledgerreport.Filter{Database: "shop"}); len(reps) != 0 {
		t.Errorf("a deposed leader stored %d report(s)", len(reps))
	}
	e.store.Fail = nil
	e.cycle("shop")
	if e.alerts.sev(AlertAltered, "database:shop|group:0") != "critical" {
		t.Errorf("the new leader did not find it: %v", e.alerts.open)
	}
}

func TestTheScheduleTheSettingsAndTheRequest(t *testing.T) {
	e := newEnv(t, 0)
	e.publish("shop", 0, newChain(1, 5))
	e.cycle("shop")
	n := len(mustList(t, e))
	// not due before the interval
	e.clock.Add(time.Hour)
	_ = e.svc.Pass(bg, term)
	if len(mustList(t, e)) != n {
		t.Fatal("a cycle started before the interval")
	}
	// a shorter interval makes it due
	iv := 1800
	if _, err := e.svc.Update(bg, api.LedgerPublicationAuditUpdate{IntervalSeconds: &iv}); err != nil {
		t.Fatal(err)
	}
	e.cycle("shop")
	if len(mustList(t, e)) != n+1 {
		t.Fatal("no cycle after the interval was shortened")
	}
	// switched off: nothing runs by itself
	off := false
	if _, err := e.svc.Update(bg, api.LedgerPublicationAuditUpdate{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(48 * time.Hour)
	_ = e.svc.Pass(bg, term)
	if len(mustList(t, e)) != n+1 {
		t.Fatal("a cycle ran while the audit was off")
	}
	st, _ := e.svc.Status(bg)
	if st.Enabled || st.Databases[0].State != "disabled" || st.NextRunAt != nil {
		t.Errorf("%+v", st)
	}
	// "audit now" runs once, even when it is off, and says it was requested
	st, err := e.svc.RunNow(bg)
	if err != nil || st.RunRequestedAt == nil {
		t.Fatalf("%+v %v", st, err)
	}
	e.clock.Add(time.Second)
	e.cycle("shop")
	reps := mustList(t, e)
	if len(reps) != n+2 || reps[0].Source != api.CheckSourceRequested {
		t.Fatalf("%d reports, newest %+v", len(reps), reps[0])
	}
	e.clock.Add(time.Hour)
	_ = e.svc.Pass(bg, term)
	if len(mustList(t, e)) != n+2 {
		t.Fatal("a request ran twice")
	}
	// the range of the interval
	for _, bad := range []int{10, 299, 604801} {
		bad := bad
		if _, err := e.svc.Update(bg, api.LedgerPublicationAuditUpdate{IntervalSeconds: &bad}); err == nil {
			t.Errorf("interval %d accepted", bad)
		}
	}
}

func mustList(t *testing.T, e *env) []api.LedgerCheckReport {
	t.Helper()
	rs, err := e.reports.List(bg, ledgerreport.Filter{Database: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

func TestADatabaseWithoutPublishedLogsIsSkippedAndAGoneDatabaseClearsItsAlerts(t *testing.T) {
	e := newEnv(t, 0)
	e.dbs = []string{"shop", "empty"}
	row := e.publish("shop", 0, newChain(1, 300))
	e.pub.RawTiles(row.ID).Delete(e.pub.RawTiles(row.ID).Keys()[0])
	e.cycle("shop")
	if e.alerts.count() != 1 {
		t.Fatalf("%v", e.alerts.open)
	}
	cs, _ := e.store.Cycles(bg)
	for _, c := range cs {
		if c.Database == "empty" {
			t.Error("a cycle for a database with no log")
		}
	}
	// the database no longer has the ledger on: an altered finding is not cleared by that (L8), and a finding that is not sticky would go with the log
	e.dbs = []string{"empty"}
	_ = e.svc.Pass(bg, term)
	if e.alerts.count() != 1 {
		t.Errorf("switching the ledger off cleared the alert: %v", e.alerts.open)
	}
}

func TestMetricsCountCyclesAndFindings(t *testing.T) {
	e := newEnv(t, 0)
	e.publish("shop", 0, newChain(1, 5))
	e.cycle("shop")
	var sb strings.Builder
	e.svc.Metrics(&sb)
	for _, want := range []string{"kingres_ledger_audit_cycles_total 1", `kingres_ledger_audit_findings_total{finding="altered"} 0`} {
		if !strings.Contains(sb.String(), want) {
			t.Errorf("missing %q in\n%s", want, sb.String())
		}
	}
}
