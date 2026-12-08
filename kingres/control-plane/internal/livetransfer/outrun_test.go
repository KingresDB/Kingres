// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The fakes record what was asked, in order, and fail where a test says so.

type fakeJournal struct {
	objs    []Object
	states  []string
	details []string
	log     *[]string
}

func (j *fakeJournal) find(o Object) int {
	for i, x := range j.objs {
		if x.key() == o.key() {
			return i
		}
	}
	return -1
}
func (j *fakeJournal) Objects(context.Context) ([]Object, error) {
	return append([]Object(nil), j.objs...), nil
}
func (j *fakeJournal) Plan(_ context.Context, o Object) error {
	if j.find(o) < 0 {
		j.objs = append(j.objs, o)
		*j.log = append(*j.log, "plan "+o.key())
	}
	return nil
}
func (j *fakeJournal) Mark(_ context.Context, o Object, state string) error {
	if i := j.find(o); i >= 0 {
		j.objs[i].State = state
		*j.log = append(*j.log, state+" "+o.key())
	}
	return nil
}
func (j *fakeJournal) SetOID(_ context.Context, o Object, oid uint32) error {
	if i := j.find(o); i >= 0 {
		j.objs[i].OID = oid
	}
	return nil
}
func (j *fakeJournal) Transition(_ context.Context, state, detail string) error {
	j.details = append(j.details, detail)
	j.states = append(j.states, state)
	return nil
}

type fakeSource struct {
	log      *[]string
	failOn   string // a substring of the statement that fails
	slots    map[int][]string
	confirm  []SlotState
	retained map[int]int64
	cuts     map[int]LSN
	counts   map[string]int64
	gone     map[string]bool
	seqs     map[int]map[string]SequenceState // the sequences of each group
	seqErr   map[int]error                    // a group that does not answer
	slotsErr map[int]error                    // a group whose slots cannot be listed
}

func (s *fakeSource) Exec(_ context.Context, g int, st Stmt) error {
	line := fmt.Sprintf("src g%d: %s %v", g, st.SQL, st.Args)
	*s.log = append(*s.log, line)
	if s.failOn != "" && strings.Contains(st.SQL, s.failOn) {
		return errors.New("failed")
	}
	return nil
}
func (s *fakeSource) Sequences(_ context.Context, g int, names []string) ([]SequenceState, error) {
	if err := s.seqErr[g]; err != nil {
		return nil, err
	}
	var out []SequenceState
	for _, n := range names {
		st, ok := s.seqs[g][n]
		st.Name = n
		st.Found = ok
		out = append(out, st)
	}
	return out, nil
}
func (s *fakeSource) ListSlots(_ context.Context, g int) ([]string, error) {
	if err := s.slotsErr[g]; err != nil {
		return nil, err
	}
	return s.slots[g], nil
}
func (s *fakeSource) SlotStates(context.Context) ([]SlotState, map[int]int64, error) {
	return s.confirm, s.retained, nil
}
func (s *fakeSource) RestorePoint(context.Context, string) (map[int]LSN, error) { return s.cuts, nil }
func (s *fakeSource) Count(_ context.Context, t Table) (int64, error)           { return s.counts[t.Name], nil }

type fakeTarget struct {
	log           *[]string
	down          bool
	states        []TableState
	counts        map[string]int64
	marker        string
	secret        int                      // the statements that carried the password, each on a session of its own
	failOn        string                   // a substring of the statement that fails
	qerr          error                    // the error of QueryText
	existsComment *string                  // the comment that Exists reports for a table that was made (nil: the marker)
	queryText     *string                  // the answer of QueryText (nil: the marker)
	tableSeqs     []string                 // what TableSequences answers
	have          map[string]string        // objects that are on the target already, kind/name to comment
	seqs          map[string]SequenceState // the sequences of the target
}

func (t *fakeTarget) Exec(_ context.Context, st Stmt) error {
	*t.log = append(*t.log, "tgt: "+st.SQL)
	if t.down {
		return errors.New("down")
	}
	if t.failOn != "" && strings.Contains(st.SQL, t.failOn) {
		return errors.New("failed")
	}
	return nil
}
func (t *fakeTarget) ExecSecret(ctx context.Context, session []Stmt, st Stmt) error {
	t.secret++
	for _, s := range session {
		if err := t.Exec(ctx, s); err != nil {
			return err
		}
	}
	return t.Exec(ctx, st)
}
func (t *fakeTarget) QueryOID(context.Context, Stmt) (uint32, error) { return 16400, nil }
func (t *fakeTarget) QueryText(context.Context, Stmt) (string, error) {
	if t.queryText != nil {
		return *t.queryText, t.qerr
	}
	return t.marker, t.qerr
}
func (t *fakeTarget) TableStates(context.Context, Identity) ([]TableState, error) {
	return t.states, nil
}
func (t *fakeTarget) Sequences(_ context.Context, names []string) ([]SequenceState, error) {
	var out []SequenceState
	for _, n := range names {
		st, ok := t.seqs[n]
		st.Name = n
		st.Found = ok
		out = append(out, st)
	}
	return out, nil
}
func (t *fakeTarget) TableSequences(context.Context, []string) ([]string, error) {
	return t.tableSeqs, nil
}
func (t *fakeTarget) Count(_ context.Context, tb Table) (int64, error) { return t.counts[tb.Name], nil }

func newRun() (*OutRun, *fakeJournal, *fakeSource, *fakeTarget, *[]string) {
	log := &[]string{}
	j := &fakeJournal{log: log}
	s := &fakeSource{log: log, slots: map[int][]string{}, counts: map[string]int64{}}
	tg := &fakeTarget{log: log, counts: map[string]int64{}}
	r := &OutRun{
		Identity: testIdent, Database: "app",
		Tables: []Table{{Schema: "public", Name: "orders", Kind: KindHash}, {Schema: "public", Name: "countries", Kind: KindReference}},
		Groups: []GroupPlan{
			{Group: 0, Major: 18, Endpoints: []Endpoint{{"10.0.0.1", 5432}}},
			{Group: 1, Major: 18, Endpoints: []Endpoint{{"10.0.0.2", 5432}}},
		},
		MapGroup: 1, Verifier: verifier, Password: "pw", ValidUntil: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC),
		SyncWorkers: 2, RootCert: "system", TargetMajor: 18, TargetSuper: true, MaxRetained: 100,
		Structure: func(t Table) ([]Stmt, error) { return []Stmt{{SQL: "CREATE TABLE " + t.Name}}, nil },
		Journal:   j, Source: s, Target: tg,
	}
	return r, j, s, tg, log
}

func index(log []string, sub string) int {
	for i, l := range log {
		if strings.Contains(l, sub) {
			return i
		}
	}
	return -1
}

func TestPrepareOrderAndRecordsBeforeMaking(t *testing.T) {
	r, j, _, _, log := newRun()
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(j.states, []string{StatePreparing, StateCopying}) {
		t.Errorf("states %v", j.states)
	}
	// the role, then the publication, then the slot, on each group; the tables on the target before the subscriptions
	order := []string{"CREATE ROLE", "CREATE PUBLICATION", "pg_create_logical_replication_slot", "CREATE TABLE orders", "COMMENT ON TABLE", "CREATE SUBSCRIPTION"}
	last := -1
	for _, o := range order {
		i := index(*log, o)
		if i < 0 || i < last {
			t.Fatalf("%q at %d after %d:\n%s", o, i, last, strings.Join(*log, "\n"))
		}
		last = i
	}
	// every object is planned before it is made and created after
	for _, o := range j.objs {
		if o.State != ObjCreated {
			t.Errorf("%s is %s", o.key(), o.State)
		}
		p, c := index(*log, "plan "+o.key()), index(*log, "created "+o.key())
		if p < 0 || c < p {
			t.Errorf("%s: plan %d, created %d", o.key(), p, c)
		}
	}
	// the OID of each subscription is recorded; the hardening ran before the subscription
	for _, o := range j.objs {
		if o.Kind == KindSubscription && o.OID != 16400 {
			t.Errorf("%s OID %d", o.Name, o.OID)
		}
	}
	if index(*log, "SET log_statement") > index(*log, "CREATE SUBSCRIPTION") {
		t.Error("the session was hardened after the statement with the password")
	}
	// the reference table is published on the map group only
	pubs := 0
	for _, l := range *log {
		if strings.Contains(l, "CREATE PUBLICATION") && strings.Contains(l, `"countries"`) {
			pubs++
			if !strings.HasPrefix(l, "src g1:") {
				t.Errorf("the reference table is published on %s", l[:7])
			}
		}
	}
	if pubs != 1 {
		t.Errorf("%d publications of the reference table", pubs)
	}
}

func TestPrepareResumesWhereItStopped(t *testing.T) {
	r, j, s, _, log := newRun()
	s.failOn = "CREATE PUBLICATION"
	if err := r.Prepare(context.Background()); err == nil {
		t.Fatal("the failure was swallowed")
	}
	if len(j.states) != 1 {
		t.Errorf("states %v", j.states)
	}
	// the role of group 0 was made and is recorded; the publication is planned and not created
	created := map[string]bool{}
	for _, o := range j.objs {
		created[o.Kind+fmt.Sprint(o.Group)] = o.State == ObjCreated
	}
	if !created["role0"] || created["publication0"] {
		t.Errorf("%v", created)
	}
	s.failOn = ""
	*log = (*log)[:0]
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, l := range *log {
		if strings.Contains(l, "CREATE ROLE") && strings.HasPrefix(l, "src g0:") {
			t.Error("the role of group 0 was made twice")
		}
	}
	if j.states[len(j.states)-1] != StateCopying {
		t.Errorf("states %v", j.states)
	}
}

func TestPrepareNeedsTheStructure(t *testing.T) {
	r, _, _, _, _ := newRun()
	r.Structure = nil
	if err := r.Prepare(context.Background()); err == nil {
		t.Fatal("tables were skipped")
	}
	r, _, _, _, log := newRun()
	r.Adopt = map[string]bool{"public.orders": true, "public.countries": true}
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if index(*log, "CREATE TABLE") >= 0 || index(*log, "COMMENT ON TABLE") >= 0 {
		t.Error("an adopted table was made or marked")
	}
}

func TestObserveSeparatesCopyingFromStreamingAndFindsTheCap(t *testing.T) {
	r, _, s, tg, _ := newRun()
	s.confirm = []SlotState{{0, 10, true}, {1, 20, true}}
	s.retained = map[int]int64{0: 10, 1: 60}
	tg.states = []TableState{{0, "public", "orders", 'r'}, {1, "public", "orders", 'd'}}
	st, err := r.Observe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !st.Copying || len(st.NotReady) != 1 || st.Retention[0] != CapOK || st.Retention[1] != CapWarn || len(st.Stop) != 0 {
		t.Errorf("%+v", st)
	}
	s.retained[1] = 100
	tg.states[1].State = 'r'
	st, _ = r.Observe(context.Background())
	if st.Copying || !reflect.DeepEqual(st.Stop, []int{1}) {
		t.Errorf("%+v", st)
	}
}

func TestCutAndLevel(t *testing.T) {
	r, _, s, tg, _ := newRun()
	s.cuts = map[int]LSN{0: 100, 1: 200}
	cuts, err := r.Cut(context.Background())
	if err != nil || len(cuts) != 2 {
		t.Fatal(cuts, err)
	}
	s.confirm = []SlotState{{0, 100, true}, {1, 150, true}}
	for _, g := range []int{0, 1} {
		tg.states = append(tg.states, TableState{g, "public", "orders", 'r'})
	}
	tg.states = append(tg.states, TableState{1, "public", "countries", 'r'})
	lv, _ := r.LevelNow(context.Background(), cuts)
	if lv.Level || !reflect.DeepEqual(lv.Reasons, []string{"behind:group 1"}) {
		t.Errorf("%+v", lv)
	}
	s.confirm[1].Confirmed = 200
	if lv, _ = r.LevelNow(context.Background(), cuts); !lv.Level {
		t.Errorf("%+v", lv)
	}
	s.cuts = nil
	if _, err := r.Cut(context.Background()); err == nil {
		t.Error("an empty restore point was accepted")
	}
}

func TestCompareNamesTheTablesThatDiffer(t *testing.T) {
	r, _, s, tg, _ := newRun()
	s.counts = map[string]int64{"orders": 10, "countries": 3}
	tg.counts = map[string]int64{"orders": 9, "countries": 3}
	m, err := r.Compare(context.Background())
	if err != nil || len(m) != 1 || m[0].Table != "public.orders" || m[0].Source != 10 || m[0].Found != 9 {
		t.Fatalf("%+v %v", m, err)
	}
	tg.counts["orders"] = 10
	if m, _ = r.Compare(context.Background()); len(m) != 0 {
		t.Errorf("%+v", m)
	}
}

func preparedRun(t *testing.T) (*OutRun, *fakeJournal, *fakeSource, *fakeTarget, *[]string) {
	r, j, s, tg, log := newRun()
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.slots = map[int][]string{
		0: {"kingres_xfer_7_g0", "pg_16400_sync_16385_111", "pg_99999_sync_1_2", "other_slot"},
		1: {"kingres_xfer_7_g1", "pg_16400_sync_16386_111"},
	}
	*log = (*log)[:0]
	return r, j, s, tg, log
}

func TestAbandonOrderKeepsTheGroupsSafeFirst(t *testing.T) {
	r, j, _, tg, log := preparedRun(t)
	tg.marker = "kingres-transfer:c-9f3.example:7:a1b2c3d4"
	rem, err := r.Teardown(context.Background(), TeardownOptions{RemoveTargetTables: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(rem.Slots) != 0 || len(rem.Target) != 0 || !reflect.DeepEqual(rem.Untracked, []string{"group 0: pg_99999_sync_1_2"}) {
		t.Fatalf("%+v", rem)
	}
	if j.states[len(j.states)-1] != StateAbandoned {
		t.Errorf("an untracked slot kept the transfer from ending: %v", j.states)
	}
	order := []string{"ALTER SUBSCRIPTION", "DISABLE", "NOLOGIN", "pg_drop_replication_slot", "SET (slot_name = NONE)", "DROP SUBSCRIPTION", "DROP TABLE", "DROP PUBLICATION", "DROP ROLE"}
	last := -1
	for _, o := range order {
		i := index((*log)[last+1:], o)
		if i < 0 {
			t.Fatalf("%q not after position %d:\n%s", o, last, strings.Join(*log, "\n"))
		}
		last += 1 + i
	}
	// the untracked slot is never dropped, the foreign one never touched, the recorded tablesync slot is dropped
	all := strings.Join(*log, "\n")
	if strings.Contains(all, "pg_99999_sync_1_2") && strings.Contains(all, "pg_drop_replication_slot") && strings.Contains(all, "[pg_99999") {
		t.Error("an untracked slot was dropped")
	}
	if strings.Contains(all, "other_slot") {
		t.Error("a foreign slot was touched")
	}
	if !strings.Contains(all, "[pg_16400_sync_16385_111]") {
		t.Error("the tablesync slot of the recorded subscription was not dropped")
	}
}

func TestAbandonDropsUntrackedOnlyWhenNamed(t *testing.T) {
	r, _, _, _, log := preparedRun(t)
	if _, err := r.Teardown(context.Background(), TeardownOptions{DropUntracked: []string{"pg_99999_sync_1_2"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(*log, "\n"), "[pg_99999_sync_1_2]") {
		t.Error("the named slot was not dropped")
	}
}

func TestAbandonKeepsTablesWithoutTheMarkerAndByDefault(t *testing.T) {
	// by default nothing is dropped on the target
	r, j, _, _, log := preparedRun(t)
	if _, err := r.Teardown(context.Background(), TeardownOptions{}); err != nil {
		t.Fatal(err)
	}
	if index(*log, "DROP TABLE") >= 0 {
		t.Error("a table was dropped without being asked")
	}
	left := 0
	for _, o := range j.objs {
		if o.Kind == KindTable && o.State == ObjLeft {
			left++
		}
	}
	if left != 2 {
		t.Errorf("%d tables left", left)
	}
	// asked, but the comment is another transfer's
	r, _, _, tg, log := preparedRun(t)
	tg.marker = "kingres-transfer:other:7:a1b2c3d4"
	if _, err := r.Teardown(context.Background(), TeardownOptions{RemoveTargetTables: true}); err != nil {
		t.Fatal(err)
	}
	if index(*log, "DROP TABLE") >= 0 {
		t.Error("a table with another marker was dropped")
	}
}

func TestAbandonWithTheTargetDownStillMakesTheGroupsSafe(t *testing.T) {
	r, j, _, tg, log := preparedRun(t)
	tg.down = true
	rem, err := r.Teardown(context.Background(), TeardownOptions{RemoveTargetTables: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(rem.Target) != 2 {
		t.Errorf("%+v", rem)
	}
	all := strings.Join(*log, "\n")
	for _, want := range []string{"NOLOGIN", "pg_drop_replication_slot", "DROP ROLE"} {
		if !strings.Contains(all, want) {
			t.Errorf("%s did not run on the groups", want)
		}
	}
	// the transfer is not ended while subscriptions are left on the target
	for _, s := range j.states {
		if s == StateAbandoned {
			t.Error("ended with objects left on the target")
		}
	}
}

func TestAbandonKeepsTheRoleWhileASlotIsStillThere(t *testing.T) {
	r, j, s, _, log := preparedRun(t)
	s.failOn = "pg_drop_replication_slot"
	rem, err := r.Teardown(context.Background(), TeardownOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rem.Slots) == 0 {
		t.Fatalf("%+v", rem)
	}
	if index(*log, "DROP ROLE") >= 0 || index(*log, "DROP PUBLICATION") >= 0 {
		t.Error("the role or the publication was dropped while a slot is left")
	}
	for _, st := range j.states {
		if st == StateAbandoned {
			t.Error("ended with a slot left")
		}
	}
}

func TestFinishEndsFinishedAndNeverRemovesTables(t *testing.T) {
	r, j, _, tg, log := preparedRun(t)
	tg.marker = "kingres-transfer:c-9f3.example:7:a1b2c3d4"
	rem, err := r.Teardown(context.Background(), TeardownOptions{Finished: true, RemoveTargetTables: true})
	if err != nil || len(rem.Slots)+len(rem.Target) != 0 {
		t.Fatalf("%+v %v", rem, err)
	}
	if index(*log, "DROP TABLE") >= 0 {
		t.Error("a finish dropped a table")
	}
	if j.states[len(j.states)-1] != StateFinished {
		t.Errorf("states %v", j.states)
	}
}

// The fakes answer Exists from the statements that were run, so a test can crash a step half way and ask Recover what is there.
func (s *fakeSource) Exists(_ context.Context, g int, kind, name string) (bool, error) {
	if s.gone[fmt.Sprintf("%d/%s/%s", g, kind, name)] {
		return false, nil
	}
	for _, l := range *s.log {
		if !strings.HasPrefix(l, fmt.Sprintf("src g%d: ", g)) {
			continue
		}
		switch kind {
		case KindRole:
			if strings.Contains(l, "CREATE ROLE \""+name+"\"") {
				return true, nil
			}
		case KindPublication:
			if strings.Contains(l, "CREATE PUBLICATION \""+name+"\"") {
				return true, nil
			}
		case KindSlot:
			if strings.Contains(l, "pg_create_logical_replication_slot") && strings.Contains(l, "["+name) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (t *fakeTarget) Exists(_ context.Context, kind, name string) (bool, string, error) {
	if c, ok := t.have[kind+"/"+name]; ok {
		return true, c, nil
	}
	for _, l := range *t.log {
		switch kind {
		case KindSubscription:
			if strings.Contains(l, "CREATE SUBSCRIPTION \""+name+"\"") {
				return true, "", nil
			}
		case KindTable:
			_, tb := splitTable(name)
			if strings.Contains(l, "CREATE TABLE "+tb) {
				if t.existsComment != nil {
					return true, *t.existsComment, nil
				}
				return true, t.marker, nil
			}
		}
	}
	return false, "", nil
}

// The statement that carries the replication password goes through ExecSecret, once for each subscription, with the five settings of the credential store design
// before it; a login that is not a superuser sends no settings and still sends the statement the same way.
func TestTheSubscriptionStatementTravelsOnASessionOfItsOwn(t *testing.T) {
	r, _, _, tg, log := newRun()
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	subs := 0
	for _, l := range *log {
		if strings.Contains(l, "CREATE SUBSCRIPTION") {
			subs++
		}
	}
	if subs == 0 || tg.secret != subs {
		t.Fatalf("%d subscriptions, %d statements on a session of their own", subs, tg.secret)
	}
	for _, set := range []string{"SET log_statement = 'none'", "SET log_min_error_statement = 'panic'", "SET track_activities = off", "SET log_parameter_max_length_on_error = 0"} {
		if i := index(*log, set); i < 0 || i > index(*log, "CREATE SUBSCRIPTION") {
			t.Errorf("%q is missing or after the statement with the password", set)
		}
	}
	r2, _, _, tg2, log2 := newRun()
	r2.TargetSuper = false
	if err := r2.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if index(*log2, "SET log_") >= 0 || index(*log2, "CREATE SUBSCRIPTION") < 0 || tg2.secret == 0 {
		t.Errorf("a login that cannot set them:\n%s", strings.Join(*log2, "\n"))
	}
}

type lateJournal struct {
	*fakeJournal
	calls int
	late  Object
}

func (l *lateJournal) Objects(ctx context.Context) ([]Object, error) {
	l.calls++
	if l.calls == 2 {
		l.fakeJournal.objs = append(l.fakeJournal.objs, l.late)
	}
	return l.fakeJournal.Objects(ctx)
}

// A role that a rotation recorded after the teardown listed the objects is disabled and dropped with the others (review M7).
func TestTeardownDropsARoleThatARotationRecordedAfterTheListing(t *testing.T) {
	r, j, _, _, log := preparedRun(t)
	r.Journal = &lateJournal{fakeJournal: j, late: Object{Side: SideSource, Kind: KindRole, Name: "kingres_xfer_7_r2", Group: 0, State: ObjPlanned}}
	if _, err := r.Teardown(context.Background(), TeardownOptions{}); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(*log, "\n")
	if index(*log, `ALTER ROLE "kingres_xfer_7_r2" NOLOGIN`) < 0 || index(*log, `DROP ROLE "kingres_xfer_7_r2"`) < 0 {
		t.Fatalf("the late role was left:\n%s", all)
	}
}

// A step that makes the tables on the target is not one transaction: a run that stopped after the CREATE finds its own table and makes it again; a table that is not
// the transfer's stops the step (review M4).
func TestMakingTheTablesOnTheTargetCanBeRunAgainAfterAHalfMadeTable(t *testing.T) {
	r, _, _, tg, log := newRun()
	mk, _ := Marker(testIdent)
	tg.marker = mk
	if err := r.PrepareRoles(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := r.PrepareSource(context.Background()); err != nil {
		t.Fatal(err)
	}
	tg.failOn = "COMMENT ON TABLE"
	if err := r.PreparePush(context.Background()); err == nil {
		t.Fatal("the marker statement was meant to fail")
	}
	tg.failOn = ""
	before := len(*log)
	if err := r.PreparePush(context.Background()); err != nil {
		t.Fatalf("the retry stopped: %v", err)
	}
	after := (*log)[before:]
	if index(after, "DROP TABLE") < 0 || index(after, "CREATE TABLE") < 0 || index(after, "CREATE SUBSCRIPTION") < 0 {
		t.Fatalf("the half-made table was not made again: %v", after)
	}

	// a table with no comment is never this transfer's, empty or not: the table, its statements and the marker are one command (review N8)
	r2, _, _, tg2, log2 := newRun()
	_ = r2.PrepareRoles(context.Background())
	_ = r2.PrepareSource(context.Background())
	empty, none := "true", ""
	tg2.failOn = "COMMENT ON TABLE"
	_ = r2.PreparePush(context.Background())
	tg2.failOn, tg2.existsComment, tg2.queryText = "", &none, &empty
	b2 := len(*log2)
	if err := r2.PreparePush(context.Background()); err == nil || index((*log2)[b2:], "DROP TABLE") >= 0 {
		t.Fatalf("an unmarked empty table was dropped or accepted: %v", err)
	}
	r4, _, _, _, log4 := newRun()
	_ = r4.PrepareRoles(context.Background())
	_ = r4.PrepareSource(context.Background())
	if err := r4.PreparePush(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, l := range *log4 {
		if strings.Contains(l, "CREATE TABLE") && !strings.Contains(l, "COMMENT ON TABLE") {
			t.Errorf("the table is made apart from its marker: %s", l)
		}
	}

	// a table that holds rows, or is marked by someone else, is never dropped
	for name, c := range map[string]struct{ comment, rows string }{"rows": {"", "false"}, "other marker": {"kingres-transfer:other:1:ffffffff", "true"}} {
		r3, _, _, tg3, log3 := newRun()
		_ = r3.PrepareRoles(context.Background())
		_ = r3.PrepareSource(context.Background())
		tg3.failOn = "COMMENT ON TABLE"
		_ = r3.PreparePush(context.Background())
		cm, rows := c.comment, c.rows
		tg3.failOn, tg3.existsComment, tg3.queryText = "", &cm, &rows
		b3 := len(*log3)
		if err := r3.PreparePush(context.Background()); err == nil || index((*log3)[b3:], "DROP TABLE") >= 0 {
			t.Errorf("%s: a table that is not ours was dropped or accepted: %v", name, err)
		}
	}
}

// Fifth review N1: a subscription left behind (the target was gone) still names the tablesync slots of this transfer, so a later sweep drops them and
// does not list them as untracked.
func TestSweepRecognisesTheTablesyncSlotsOfLeftSubscriptions(t *testing.T) {
	r, j, _, _, log := preparedRun(t)
	for i := range j.objs {
		if j.objs[i].Kind == KindSubscription {
			j.objs[i].State = ObjLeft
		}
	}
	rem, err := r.Teardown(context.Background(), TeardownOptions{Sweep: true, TargetGone: true})
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(*log, "\n")
	if !strings.Contains(all, "[pg_16400_sync_16385_111]") {
		t.Errorf("the tablesync slot of a left subscription was not dropped:\n%s", all)
	}
	for _, u := range rem.Untracked {
		if strings.Contains(u, "pg_16400_sync_") {
			t.Errorf("a tablesync slot of a left subscription is listed as untracked: %v", rem.Untracked)
		}
	}
	if strings.Contains(all, "ALTER SUBSCRIPTION") {
		t.Errorf("a left subscription was contacted again:\n%s", all)
	}
}

// Fifth review N2: the record of a slot that the group does not list is closed only while it is planned or created; a record that says left is kept.
func TestAbsentSlotIsClosedOnlyWhilePlannedOrCreated(t *testing.T) {
	for _, st := range []string{ObjPlanned, ObjCreated, ObjLeft, ObjDropped} {
		want := st == ObjPlanned || st == ObjCreated
		if got := slotClosable(st); got != want {
			t.Errorf("slotClosable(%q) = %v", st, got)
		}
	}
	r, j, s, _, _ := preparedRun(t)
	s.slots = map[int][]string{0: {}, 1: {}}
	j.objs = append(j.objs, Object{Side: SideSource, Kind: KindSlot, Name: "kingres_xfer_7_gone", Group: 0, State: ObjLeft})
	if _, err := r.Teardown(context.Background(), TeardownOptions{Sweep: true}); err != nil {
		t.Fatal(err)
	}
	for _, o := range j.objs {
		if o.Name == "kingres_xfer_7_gone" && o.State != ObjLeft {
			t.Errorf("a left slot record was overwritten: %s", o.State)
		}
		if o.Side == SideSource && o.Kind == KindSlot && o.Name != "kingres_xfer_7_gone" && o.State != ObjDropped {
			t.Errorf("an absent created slot was not closed: %s %s", o.Name, o.State)
		}
	}
}

// The endpoints that a subscription is made with are handed to the recorder before it is made, once per subscription that is really made (not for one that a run finds made).
func TestPrepareTellsTheRecorderTheEndpointsOfEachSubscriptionItMakes(t *testing.T) {
	r, _, _, _, log := newRun()
	r.Groups[0].Endpoints = []Endpoint{{"10.0.0.1", 5432}, {"10.0.0.3", 5432}}
	got := map[int][]Endpoint{}
	r.OnSubscribed = func(_ context.Context, g GroupPlan) error {
		if index(*log, "CREATE SUBSCRIPTION") != -1 && len(got) == 0 {
			t.Error("the first subscription was made before the recorder was told")
		}
		got[g.Group] = g.Endpoints
		return nil
	}
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got[0]) != 2 || len(got[1]) != 1 {
		t.Fatalf("recorded %v", got)
	}
	got = map[int][]Endpoint{}
	if err := r.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("a subscription that was made already was recorded again: %v", got)
	}
}
