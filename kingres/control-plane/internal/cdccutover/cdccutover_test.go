// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdccutover

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmap"
)

// The state machine: an exhaustive table of edges. Every pair of state and event not in the table is refused.
func TestStateMachineExhaustive(t *testing.T) {
	want := map[[2]string]State{
		{"streaming", "cutover"}:  Cutover,
		{"cutover", "cancel"}:     Streaming,
		{"cutover", "committed"}:  Finishing,
		{"finishing", "finished"}: Finished,
		{"cutover", "lost"}:       Broken,
		{"finishing", "lost"}:     Broken,
	}
	events := []Event{EvCutover, EvCancel, EvCommitted, EvFinished, EvLost}
	for _, s := range AllStates {
		for _, ev := range events {
			got, err := Next(s, ev)
			w, ok := want[[2]string{string(s), string(ev)}]
			switch {
			case ok && (err != nil || got != w):
				t.Errorf("%s --%s--> %s (%v), want %s", s, ev, got, err, w)
			case !ok && err == nil:
				t.Errorf("%s --%s--> %s accepted, want refused", s, ev, got)
			case !ok && got != s:
				t.Errorf("%s --%s--> a refused edge moved the state to %s", s, ev, got)
			}
		}
	}
	if _, err := Next(Finishing, EvCancel); CodeOf(err) != CodeFinishCommit {
		t.Fatalf("cancel after Committed: %v", err)
	}
	if _, err := Next(Cutover, EvCutover); CodeOf(err) != CodeCutoverOpen {
		t.Fatalf("second cutover: %v", err)
	}
	// finished is an end state
	for _, ev := range events {
		if _, err := Next(Finished, ev); err == nil {
			t.Fatalf("finished has an edge on %s", ev)
		}
	}
}

func TestActive(t *testing.T) {
	inactive := map[State]bool{Draft: true, Preflight: true, Ready: true, Stopped: true, Finished: true, Failed: true}
	for _, s := range AllStates {
		if s.Active() == inactive[s] {
			t.Errorf("%s: Active() = %v", s, s.Active())
		}
	}
	for _, s := range []State{Paused, Broken, Cutover, Finishing} {
		if !s.Active() {
			t.Errorf("%s must count as active (rule C1)", s)
		}
	}
}

func TestAllowed(t *testing.T) {
	for _, r := range []Request{ReqPause, ReqStop, ReqResnapshot, ReqUpdate, ReqDelete} {
		if CodeOf(Allowed(Cutover, r)) != CodeCutoverOpen {
			t.Errorf("%s from cutover must be cutover_open", r)
		}
	}
	for _, r := range []Request{ReqCancel, ReqFinish, ReqRead, ReqSettings, ReqPlan} {
		if err := Allowed(Cutover, r); err != nil {
			t.Errorf("%s from cutover: %v", r, err)
		}
	}
	for _, r := range []Request{ReqPause, ReqStop, ReqCancel, ReqFinish, ReqDelete, ReqStopAll} {
		if CodeOf(Allowed(Finishing, r)) != CodeFinishCommit {
			t.Errorf("%s from finishing must be finish_committed", r)
		}
	}
	if Allowed(Finishing, ReqRead) != nil || Allowed(Finished, ReqDelete) != nil || Allowed(Streaming, ReqPause) != nil {
		t.Error("allowed requests refused")
	}
}

func goodFacts() Facts {
	return Facts{State: Streaming, Tables: []TableFacts{{"a", TableMirrored, 0}, {"b", TableExcluded, 0}}, RestoreEpochMatches: true, RecordPositionMatches: true,
		Durability: DurSync, EveryServerHasPackage: true, OwnerRoleExists: true}
}

func TestCheckReady(t *testing.T) {
	if err := CheckReady(goodFacts()); err != nil {
		t.Fatal(err)
	}
	mut := []struct {
		name string
		f    func(*Facts)
		item string
	}{
		{"degraded", func(f *Facts) { f.State = Degraded }, "state:degraded"},
		{"paused", func(f *Facts) { f.State = Paused }, "state:paused"},
		{"blocked", func(f *Facts) { f.Tables[0].State = TableBlocked }, "table_blocked:a"},
		{"snapshotting", func(f *Facts) { f.Tables[0].State = TableSnapshotting }, "table_snapshotting:a"},
		{"skipped", func(f *Facts) { f.Tables[0].SkippedEvents = 3 }, "table_skipped_events:a"},
		{"excluded skipped", func(f *Facts) { f.Tables[1].SkippedEvents = 1 }, "table_skipped_events:b"},
		{"truncate", func(f *Facts) { f.TruncateDecisionWaiting = true }, "truncate_decision_waiting"},
		{"epoch", func(f *Facts) { f.RestoreEpochMatches = false }, "restore_epoch_changed"},
		{"record", func(f *Facts) { f.RecordPositionMatches = false }, "progress_behind_record"},
		{"async", func(f *Facts) { f.Durability = DurAsync }, "durability_async"},
		{"package", func(f *Facts) { f.EveryServerHasPackage = false }, "package_missing"},
		{"owner", func(f *Facts) { f.OwnerRoleExists = false }, "owner_role_missing"},
	}
	for _, m := range mut {
		f := goodFacts()
		f.Tables = append([]TableFacts(nil), f.Tables...)
		m.f(&f)
		err := CheckReady(f)
		var e *Error
		if !errors.As(err, &e) || e.Code != CodeNotReady || e.Detail != m.item {
			t.Errorf("%s: %v, want cutover_not_ready %s", m.name, err, m.item)
		}
	}
	f := goodFacts()
	f.Durability = DurSyncApply
	if CheckReady(f) != nil {
		t.Error("syncApply is accepted")
	}
}

func TestQuietWindow(t *testing.T) {
	q := 30 * time.Second
	if QuietWindow(cdcmap.MySQL, q, 5*time.Second, time.Second) != q || QuietWindow(cdcmap.Postgres, q, time.Minute, time.Minute) != q {
		t.Fatal("other kinds use the quiet window")
	}
	if got := QuietWindow(cdcmap.SQLServer, q, 5*time.Second, 500*time.Millisecond); got != q {
		t.Fatalf("sqlserver default: %v", got)
	}
	if got := QuietWindow(cdcmap.DB2, q, 30*time.Second, time.Second); got != 61*time.Second {
		t.Fatalf("db2 floor 2x capture + poll: %v", got)
	}
	if got := FallbackWindow(cdcmap.DB2, 10*time.Second, 30*time.Second, 0); got < 60*time.Second {
		t.Fatalf("fallback is at least twice the capture interval: %v", got)
	}
	if RaiseVerification(cdcmap.LevelKeys, true) != cdcmap.LevelChecksums || RaiseVerification(cdcmap.LevelKeys, false) != cdcmap.LevelKeys {
		t.Fatal("RaiseVerification")
	}
}

func TestProof(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	grace := 15 * time.Second

	// the happy path
	p := NewProof("n1", 30*time.Second)
	if s, _ := p.Check(t0, grace); s != Waiting {
		t.Fatal("waiting")
	}
	if p.Reached("other", t0, false) {
		t.Fatal("a foreign nonce was accepted")
	}
	p.Reached("n1", t0, false)
	p.Alive(t0.Add(10 * time.Second))
	if s, _ := p.Check(t0.Add(10*time.Second), grace); s != Quiet {
		t.Fatal("quiet window running")
	}
	p.Alive(t0.Add(25 * time.Second))
	p.Alive(t0.Add(31 * time.Second))
	if s, _ := p.Check(t0.Add(31*time.Second), grace); s != Proven {
		t.Fatal("proven")
	}
	// a dead stream never proves
	p2 := NewProof("n", 30*time.Second)
	p2.Reached("n", t0, false)
	if s, _ := p2.Check(t0.Add(5*time.Minute), grace); s != Quiet {
		t.Fatal("a stream that is not alive must not prove the level")
	}
	// a writer
	p3 := NewProof("n", 30*time.Second)
	p3.Reached("n", t0, false)
	p3.Txn("t1", t0.Add(time.Second), false, true) // not above P: ignored
	p3.Txn("t1", t0.Add(time.Second), true, false) // not selected: ignored
	if s, _ := p3.Check(t0.Add(time.Second), grace); s != Quiet {
		t.Fatal("ignored transactions")
	}
	p3.Txn("orders", t0.Add(2*time.Second), true, true)
	s, w := p3.Check(t0.Add(time.Minute), grace)
	if s != Writers || w.Table != "orders" {
		t.Fatalf("writer: %v %v", s, w)
	}
	err := s.Error(w)
	if CodeOf(err) != CodeNotLevel || !strings.Contains(err.Error(), "writers_active") || !strings.Contains(err.Error(), "orders") {
		t.Fatalf("answer: %v", err)
	}
	// a transaction before the level answer is not a writer (the stream still delivers what was committed before P)
	p4 := NewProof("n", time.Second)
	p4.Txn("orders", t0, true, true)
	p4.Reached("n", t0, false)
	if s, _ := p4.Check(t0.Add(time.Hour), time.Hour*2); s != Proven {
		t.Fatalf("a transaction delivered before LevelReached counted as a writer: %v", s)
	}
	// an open transaction from before P
	p5 := NewProof("n", time.Second)
	p5.Reached("n", t0, true)
	if s, _ := p5.Check(t0.Add(time.Minute), grace); s != OpenTxn {
		t.Fatal("open transaction")
	}
	p5.Reached("n", t0.Add(2*time.Minute), false)
	p5.Alive(t0.Add(2*time.Minute + 5*time.Second))
	if s, _ := p5.Check(t0.Add(2*time.Minute+5*time.Second), grace); s != Proven {
		t.Fatalf("after the open transaction ended: %v", s)
	}
	if Proven.Error(nil) != nil {
		t.Fatal("proven is no error")
	}
	if !ReProofNeeded(time.Time{}, t0, time.Minute) || ReProofNeeded(t0, t0.Add(10*time.Second), time.Minute) || !ReProofNeeded(t0, t0.Add(2*time.Minute), time.Minute) {
		t.Fatal("ReProofNeeded")
	}
}

func i64(v int64) *int64 { return &v }

func TestSequenceValue(t *testing.T) {
	cases := []struct {
		last   int64
		max    *int64
		margin int64
		typ    string
		want   int64
		code   string
	}{
		{100, i64(90), 1000, "bigint", 1100, ""},
		{100, i64(250), 1000, "bigint", 1250, ""},
		{0, nil, 0, "integer", 0, ""},
		{100, nil, 1000, "integer", 1100, ""},
		{32000, nil, 1000, "smallint", 0, CodeSequenceOutOfRange},
		{2147483000, nil, 1000, "integer", 0, CodeSequenceOutOfRange},
		{9223372036854775000, nil, 1000, "bigint", 0, CodeSequenceOutOfRange},
		{5, nil, 10, "numeric(20,0)", 15, ""},
		{5, nil, 10, "text", 0, CodeSequenceOutOfRange},
		{-5, nil, 10, "bigint", 10, ""},
	}
	for _, c := range cases {
		got, err := SequenceValue(c.last, c.max, c.margin, c.typ)
		if c.code != "" {
			if CodeOf(err) != c.code {
				t.Errorf("%+v: %v, want %s", c, err, c.code)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%+v: %d, %v; want %d", c, got, err, c.want)
		}
	}
	if _, err := SequenceValue(1, nil, -1, "bigint"); !errors.Is(err, ErrMargin) {
		t.Fatal("negative margin")
	}
	if _, err := SequenceValue(1, nil, MaxSequenceMargin+1, "bigint"); !errors.Is(err, ErrMargin) {
		t.Fatal("margin above the bound")
	}
}

func TestSourceSequence(t *testing.T) {
	// MySQL AUTO_INCREMENT is the next value; SQL Server IDENT_CURRENT is the last used
	m := SourceSequence{Kind: cdcmap.MySQL, Value: i64(101), IsNext: true, Increment: 1, UsedByMirroredColumn: true}
	if m.LastUsed() != 100 {
		t.Fatalf("mysql: %d", m.LastUsed())
	}
	o := SourceSequence{Kind: cdcmap.Oracle, Value: i64(1000), IsNext: true, Increment: 10, UsedByMirroredColumn: true}
	if o.LastUsed() != 990 {
		t.Fatalf("oracle: %d", o.LastUsed())
	}
	s := SourceSequence{Kind: cdcmap.SQLServer, Value: i64(7), Increment: 1, UsedByMirroredColumn: true}
	if s.LastUsed() != 7 {
		t.Fatal("sqlserver")
	}
	if (SourceSequence{}).LastUsed() != 0 {
		t.Fatal("never used")
	}
	if d, _ := ClassifySequence(m); d != DispSet {
		t.Fatal("set")
	}
	for name, sq := range map[string]SourceSequence{
		"unused":   {Value: i64(1), Increment: 1},
		"cycle":    {Value: i64(1), Increment: 1, Cycle: true, UsedByMirroredColumn: true},
		"negative": {Value: i64(1), Increment: -1, UsedByMirroredColumn: true},
		"nullable": {Value: i64(1), Increment: 1, UsedByMirroredColumn: true, Nullable: true},
	} {
		if d, why := ClassifySequence(sq); d != DispReported || why == "" {
			t.Errorf("%s: %v %q", name, d, why)
		}
	}
	if SkipAck("s.q") != "sequence_skipped:s.q" {
		t.Fatal("SkipAck")
	}
}

func TestFK(t *testing.T) {
	ctx := FKContext{
		Kind:          cdcmap.MySQL,
		Mirrored:      func(t string) bool { return t != "audit" },
		IsPrimaryKey:  func(t string, cols []string) bool { return len(cols) == 1 && cols[0] == "id" },
		RouterAccepts: func(fk SourceFK) bool { return fk.Name != "fk_router" },
	}
	base := SourceFK{Name: "fk1", Table: "orders", Columns: []string{"cust"}, RefTable: "cust", RefColumns: []string{"id"}, OnDelete: "CASCADE", OnUpdate: "NO ACTION", EnforcedBySource: true}
	d := ClassifyFK(base, ctx)
	if d.Disposition != FKCreate || d.OnDelete != ActCascade || !d.Validate || d.NeedsAck != "" {
		t.Fatalf("create: %+v", d)
	}
	q := func(s string) string { return `"` + s + `"` }
	if got := d.AddStatement(q, "public", "fk1"); got != `ALTER TABLE "public"."orders" ADD CONSTRAINT "fk1" FOREIGN KEY ("cust") REFERENCES "public"."cust" ("id") ON DELETE CASCADE ON UPDATE NO ACTION NOT VALID` {
		t.Fatalf("statement: %s", got)
	}
	nm := base
	nm.RefTable = "audit"
	if d := ClassifyFK(nm, ctx); d.Disposition != FKNotMirrored || d.NeedsAck != "" {
		t.Fatalf("not mirrored: %+v", d)
	}
	un := base
	un.RefColumns = []string{"code"}
	if d := ClassifyFK(un, ctx); d.Disposition != FKNeedsUnique || d.NeedsAck != "fk_skipped:fk1" {
		t.Fatalf("unique: %+v", d)
	}
	rt := base
	rt.Name = "fk_router"
	if d := ClassifyFK(rt, ctx); d.Disposition != FKNotSupported || d.NeedsAck != "fk_skipped:fk_router" {
		t.Fatalf("router: %+v", d)
	}
	ac := base
	ac.OnDelete = "WEIRD"
	if d := ClassifyFK(ac, ctx); d.Disposition != FKActionUnmapped || d.NeedsAck == "" {
		t.Fatalf("action: %+v", d)
	}
	ne := base
	ne.EnforcedBySource = false
	if d := ClassifyFK(ne, ctx); d.Disposition != FKCreate || d.Validate {
		t.Fatalf("not enforced by the source stays unvalidated: %+v", d)
	}
}

func TestMapAction(t *testing.T) {
	cases := []struct {
		k    cdcmap.Kind
		in   string
		want FKAction
		ok   bool
	}{
		{cdcmap.SQLServer, "SET_NULL", ActSetNull, true},
		{cdcmap.SQLServer, "NO_ACTION", ActNoAction, true},
		{cdcmap.SQLServer, "SET_DEFAULT", ActSetDefault, true},
		{cdcmap.Oracle, "", ActNoAction, true},
		{cdcmap.Oracle, "SET NULL", ActSetNull, true},
		{cdcmap.Oracle, "RESTRICT", "", false},
		{cdcmap.DB2, "A", ActNoAction, true},
		{cdcmap.DB2, "C", ActCascade, true},
		{cdcmap.DB2, "N", ActSetNull, true},
		{cdcmap.DB2, "R", ActRestrict, true},
		{cdcmap.DB2, "Z", "", false},
		// the runner's observer names the rules of Db2 in words (found by the end-to-end trial on Db2: every foreign key was fk_action_unmapped)
		{cdcmap.DB2, "NO ACTION", ActNoAction, true},
		{cdcmap.DB2, "CASCADE", ActCascade, true},
		{cdcmap.DB2, "SET NULL", ActSetNull, true},
		{cdcmap.DB2, "RESTRICT", ActRestrict, true},
		{cdcmap.MariaDB, "restrict", ActRestrict, true},
		{cdcmap.MySQL, "SET DEFAULT", ActSetDefault, true},
	}
	for _, c := range cases {
		got, ok := MapAction(c.k, c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("%s %q: %q %v", c.k, c.in, got, ok)
		}
	}
}

func TestPlanDigestAndRequest(t *testing.T) {
	mk := func() Plan {
		return Plan{MirrorID: 7, Kind: cdcmap.Oracle, QuietSeconds: 30, Margin: 1000, Owner: "app",
			Tables:    []PlanTable{{Name: "b", Verify: cdcmap.LevelKeys, CannotSee: CannotSee(cdcmap.LevelKeys)}, {Name: "a", Verify: cdcmap.LevelCounts, CannotSee: CannotSee(cdcmap.LevelCounts)}},
			Sequences: []PlanSequence{{Name: "s2", Disposition: DispReported, NeedsAck: SkipAck("s2")}, {Name: "s1", Disposition: DispSet, Value: 1100}},
			FKs:       []PlanFK{{Name: "fk1", Disposition: FKNeedsUnique, NeedsAck: "fk_skipped:fk1"}},
		}
	}
	p1, p2 := mk(), mk()
	p2.Tables[0], p2.Tables[1] = p2.Tables[1], p2.Tables[0]
	d1, err := p1.Digest()
	if err != nil {
		t.Fatal(err)
	}
	d2, _ := p2.Digest()
	if d1 != d2 || len(d1) != 64 {
		t.Fatalf("the digest depends on the order: %s %s", d1, d2)
	}
	p3 := mk()
	p3.Margin = 5
	if d3, _ := p3.Digest(); d3 == d1 {
		t.Fatal("a changed plan has the same digest")
	}
	need := p1.RequiredAcks()
	want := []string{"fk_skipped:fk1", "sequence_skipped:s2", "verification_counts_only"}
	if strings.Join(need, ",") != strings.Join(want, ",") {
		t.Fatalf("acks: %v", need)
	}
	acks := map[string]bool{}
	for _, a := range want {
		acks[a] = true
	}
	ok := CutoverRequest{Confirm: ConfirmText, PlanDigest: d1, Acks: acks}
	if err := CheckRequest(p1, ok); err != nil {
		t.Fatal(err)
	}
	bad := ok
	bad.Confirm = "yes"
	if CodeOf(CheckRequest(p1, bad)) != CodeNotReady {
		t.Fatal("confirmation text")
	}
	bad = ok
	bad.PlanDigest = strings.Repeat("0", 64)
	if err := CheckRequest(p1, bad); CodeOf(err) != CodeNotReady || !strings.Contains(err.Error(), "plan_digest") {
		t.Fatalf("digest: %v", err)
	}
	bad = ok
	bad.Acks = map[string]bool{}
	if err := CheckRequest(p1, bad); !strings.Contains(err.Error(), "acknowledge:") {
		t.Fatalf("acks: %v", err)
	}
	// no level that skips the check
	p4 := mk()
	p4.Tables[0].Verify = "none"
	if _, err := p4.Digest(); !errors.Is(err, ErrPlan) {
		t.Fatalf("verify none: %v", err)
	}
	// the fallback raises every non-excluded table to checksums and needs its acknowledgement
	p5 := mk()
	p5.ByQuietWindow = true
	if _, err := p5.Digest(); !errors.Is(err, ErrPlan) {
		t.Fatalf("fallback with keys: %v", err)
	}
	for i := range p5.Tables {
		p5.Tables[i].Verify = cdcmap.LevelChecksums
	}
	if _, err := p5.Digest(); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range p5.RequiredAcks() {
		found = found || a == AckLevelByQuietWindow
	}
	if !found {
		t.Fatal("level_by_quiet_window not required")
	}
	if len(WritersHowTo(cdcmap.DB2)) == 0 || WritersHowTo(cdcmap.Kind("x")) != nil {
		t.Fatal("WritersHowTo")
	}
}

// Every query of the package is one read statement (rule C20: nothing the cutover does on a source is a write).
func TestQueriesAreReadOnly(t *testing.T) {
	for _, k := range cdcmap.Kinds {
		qs := map[string]string{"sequence": SequenceQuery(k), "fk": FKQuery(k), "open": OpenWritersQuery(k)}
		for _, mode := range []HeadMode{HeadGTID, HeadNoGTID} {
			for _, v := range []int{80, 84} {
				h, err := HeadQuery(k, mode, v)
				if k == cdcmap.DB2 {
					if !errors.Is(err, ErrNoHead) {
						t.Fatalf("db2 head: %v", err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("%s head: %v", k, err)
				}
				qs["head"+string(mode)] = h
			}
		}
		for name, q := range qs {
			if q == "" {
				if name == "open" && k == cdcmap.DB2 {
					continue
				}
				t.Errorf("%s %s: empty", k, name)
				continue
			}
			if !IsReadOnly(q) {
				t.Errorf("%s %s is not a read-only statement: %s", k, name, q)
			}
		}
	}
	if h, _ := HeadQuery(cdcmap.MySQL, HeadNoGTID, 84); h != "SHOW BINARY LOG STATUS" {
		t.Fatal("8.4 spelling")
	}
	if h, _ := HeadQuery(cdcmap.MySQL, HeadNoGTID, 80); h != "SHOW MASTER STATUS" {
		t.Fatal("8.0 spelling")
	}
	for _, bad := range []string{
		"INSERT INTO t VALUES (1)", "SELECT 1; DROP TABLE t", "SELECT pg_logical_emit_message(true, 'x', 'y')", "SELECT * INTO t2 FROM t",
		"UPDATE t SET a = 1", "SELECT 1 FROM t FOR UPDATE", "EXEC sp_cdc_enable_table", "  delete from t", "SELECT pg_create_logical_replication_slot('s', 'pgoutput')",
	} {
		if IsReadOnly(bad) {
			t.Errorf("IsReadOnly accepted %q", bad)
		}
	}
	if !IsReadOnly("SELECT 'update' AS w, delete_rule FROM x") {
		t.Error("a word inside a literal or an identifier is not a write")
	}
}

// A writer whose table the stream does not name (the activity of the stream carries no table) is said without an empty "table ,".
func TestTheWritersActiveAnswerNeverNamesAnEmptyTable(t *testing.T) {
	at := time.Date(2026, 12, 1, 3, 4, 5, 0, time.UTC)
	for _, c := range []struct {
		w    *Writer
		want string
	}{
		{&Writer{CommitTime: at}, "writers_active: source commit time 2026-12-01T03:04:05Z"},
		{&Writer{Table: "orders", CommitTime: at}, "writers_active: table orders, source commit time 2026-12-01T03:04:05Z"},
		{&Writer{Table: "orders"}, "writers_active: table orders"},
		{nil, "writers_active"},
	} {
		if got := Writers.Error(c.w).Error(); !strings.Contains(got, c.want) || strings.Contains(got, "table ,") {
			t.Fatalf("%q does not hold %q", got, c.want)
		}
	}
}
