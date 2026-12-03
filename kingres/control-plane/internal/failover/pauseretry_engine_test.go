// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// enginePorts is a PauseRetryPorts over a real task engine with the memory store, so that the details and the times of the pauses are the ones the engine
// records and the resume is the conditional one of the store.
type enginePorts struct {
	eng       *task.Engine
	mu        sync.Mutex
	audits    []map[string]any
	giveUps   []string
	settled   []int64
	resumed   []int64
	afterList func()
}

func (p *enginePorts) Paused(ctx context.Context) ([]PausedTask, error) {
	ts, err := p.eng.List(ctx, 100)
	if err != nil {
		return nil, err
	}
	var out []PausedTask
	for _, t := range ts {
		if t.State == task.Paused {
			out = append(out, PausedTask{ID: t.ID, Kind: t.Kind, Server: t.SubjectID, Detail: t.Detail, PausedAt: t.UpdatedAt})
		}
	}
	if p.afterList != nil {
		p.afterList()
	}
	return out, nil
}

func (p *enginePorts) Resume(ctx context.Context, t PausedTask) error {
	if err := p.eng.ResumeIf(ctx, t.ID, t.PausedAt, t.Detail); err != nil {
		return err
	}
	p.mu.Lock()
	p.resumed = append(p.resumed, t.ID)
	p.mu.Unlock()
	return nil
}

func (p *enginePorts) Audit(_ context.Context, _ PausedTask, d map[string]any) {
	p.mu.Lock()
	p.audits = append(p.audits, d)
	p.mu.Unlock()
}

func (p *enginePorts) GiveUp(ctx context.Context, t PausedTask, msg string) {
	_ = p.eng.SetPausedDetailIf(ctx, t.ID, t.PausedAt, t.Detail, EndedDetail(t.Detail, msg))
	p.mu.Lock()
	p.giveUps = append(p.giveUps, msg)
	p.mu.Unlock()
}

func (p *enginePorts) Settled(_ context.Context, t PausedTask) {
	p.mu.Lock()
	p.settled = append(p.settled, t.ID)
	p.mu.Unlock()
}

func (p *enginePorts) Log(string, ...any) {}

// pausedFailover runs the real failover task of the world through a real engine until its first pause and returns the engine, the task id and the port.
func pausedFailover(t *testing.T, w *world, cause error) (*task.Engine, int64) {
	t.Helper()
	w.readStep, w.readForever = StepRepoint, cause
	r := w.runner()
	r.CatalogReadWait = 20 * r.LeasePoll
	w.fakeClock(r)
	eng, err := task.NewEngine(task.NewMemStore(), []task.Definition{r.Definition(nil)}, task.Options{Holder: "A", Lease: 30 * time.Second, StoreTries: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tk, err := eng.Submit(ctx, KindFailover, task.Subject{Type: SubjectType, ID: "s1"}, hardInput(), "tester")
	if err != nil {
		t.Fatal(err)
	}
	if ran, err := eng.RunOnce(ctx); !ran || err != nil {
		t.Fatalf("%v %v", ran, err)
	}
	got, _ := eng.Get(ctx, tk.ID)
	if got.State != task.Paused {
		t.Fatalf("state %s, want paused (%s)", got.State, got.Detail)
	}
	return eng, tk.ID
}

// The pauses that the real runner and the real engine record are repeated only when their cause is a connection: the transient one carries the mark and is
// resumed by the loop; the others (a refusal of a role, the answers of promote_node that ask for a decision) are never touched, however long they stand.
func TestOnlyTheRecordedTransientPauseIsRepeated(t *testing.T) {
	// the reasons that RunPromoteNode itself makes for a decision, taken from its real answers
	decision := func(err error) error {
		_, e := RunPromoteNode(context.Background(), &scripted{answers: []any{err}}, fast(PromoteOptions{}))
		var pe *PauseError
		if !errors.As(e, &pe) {
			t.Fatalf("want a pause, got %v", e)
		}
		if pe.Transient {
			t.Fatalf("a pause of promote_node that asks for a decision is marked transient: %s", pe.Reason)
		}
		return e
	}
	for _, c := range []struct {
		name      string
		start     func(t *testing.T) (*task.Engine, int64)
		transient bool
	}{
		{"an instance that is not up", func(t *testing.T) (*task.Engine, int64) { return pausedFailover(t, newWorld(), startingUp()) }, true},
		{"a refused privilege", func(t *testing.T) (*task.Engine, int64) {
			return pausedFailover(t, newWorld(), &pgconn.PgError{Code: "42501", Message: "permission denied"})
		}, false},
		{"the node is not safe to promote (KS012)", nil, false},
		{"a secret that no node has (KS014)", nil, false},
		{"another refusal", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var eng *task.Engine
			var id int64
			if c.start != nil {
				eng, id = c.start(t)
			} else {
				var err error
				switch {
				case strings.Contains(c.name, "KS012"):
					err = decision(sql("KS012", "x"))
				case strings.Contains(c.name, "KS014"):
					err = decision(sql("KS014", "x"))
				default:
					err = decision(sql("55000", "something else"))
				}
				d := task.Definition{Kind: KindFailover, Steps: []task.Step{{Name: "s", Run: func(context.Context, *task.Env) error { return err }}}}
				var e error
				eng, e = task.NewEngine(task.NewMemStore(), []task.Definition{d}, task.Options{Holder: "A", Lease: 30 * time.Second, StoreTries: 1})
				if e != nil {
					t.Fatal(e)
				}
				tk, _ := eng.Submit(context.Background(), KindFailover, task.Subject{Type: SubjectType, ID: "s1"}, nil, "tester")
				id = tk.ID
				if ran, e := eng.RunOnce(context.Background()); !ran || e != nil {
					t.Fatalf("%v %v", ran, e)
				}
			}
			got, _ := eng.Get(context.Background(), id)
			if task.IsTransientPause(got.Detail) != c.transient {
				t.Fatalf("detail %q: transient should be %v", got.Detail, c.transient)
			}
			now := time.Unix(1_000_000, 0)
			p := &enginePorts{eng: eng}
			r := &PauseRetry{P: p, Now: func() time.Time { return now }}
			for i := 0; i < 400; i++ {
				if _, err := r.Step(context.Background()); err != nil {
					t.Fatal(err)
				}
				now = now.Add(10 * time.Second)
				if c.transient {
					break
				}
			}
			if c.transient {
				// the first repetition is due after the first delay
				for i := 0; i < 20 && len(p.resumed) == 0; i++ {
					now = now.Add(10 * time.Second)
					if _, err := r.Step(context.Background()); err != nil {
						t.Fatal(err)
					}
				}
				after, _ := eng.Get(context.Background(), id)
				if len(p.resumed) != 1 || after.State != task.Pending {
					t.Fatalf("resumed %v, state %s", p.resumed, after.State)
				}
				return
			}
			after, _ := eng.Get(context.Background(), id)
			if len(p.resumed) != 0 || len(p.audits) != 0 || after.State != task.Paused || after.Detail != got.Detail {
				t.Fatalf("resumed %v audits %v state %s detail %q", p.resumed, p.audits, after.State, after.Detail)
			}
		})
	}
}

// The race: the loop read a transient pause, an operator resumed the task, and the step paused again for a cause that needs a decision. The loop's resume is
// bound to the pause that it read, so it is refused: the new pause stays, nothing is audited and no repetition is counted.
func TestAnOperatorResumeBetweenTheListAndTheResumeIsNotOverridden(t *testing.T) {
	w := newWorld()
	eng, id := pausedFailover(t, w, startingUp())
	ctx := context.Background()
	now := time.Unix(1_000_000, 0)
	p := &enginePorts{eng: eng}
	r := &PauseRetry{P: p, Now: func() time.Time { return now }}
	// the first look sets the clock of the task; the second finds it due, and in between the list and the resume the operator acts
	if _, err := r.Step(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	p.afterList = func() {
		p.afterList = nil
		if err := eng.Resume(ctx, id); err != nil {
			t.Errorf("the operator's resume: %v", err)
		}
		w.readForever = &pgconn.PgError{Code: "42501", Message: "permission denied"}
		time.Sleep(2 * time.Millisecond) // the time of the new pause differs from the old one
		if ran, err := eng.RunOnce(ctx); !ran || err != nil {
			t.Errorf("%v %v", ran, err)
		}
	}
	got, err := r.Step(ctx)
	if err != nil || len(got) != 0 {
		t.Fatalf("resumed %v, %v", got, err)
	}
	after, _ := eng.Get(ctx, id)
	if after.State != task.Paused || task.IsTransientPause(after.Detail) {
		t.Fatalf("the new pause was overridden: state %s detail %q", after.State, after.Detail)
	}
	if len(p.audits) != 0 || len(p.resumed) != 0 {
		t.Errorf("audits %v resumed %v", p.audits, p.resumed)
	}
	if st := r.tasks[id]; st != nil && st.tries != 0 {
		t.Errorf("a refused repetition was counted: %d", st.tries)
	}
	// and the loop goes on to ignore the ordinary pause
	for i := 0; i < 100; i++ {
		now = now.Add(time.Minute)
		if _, err := r.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(p.resumed) != 0 {
		t.Fatalf("the ordinary pause was resumed: %v", p.resumed)
	}
}

// When the repetitions end, the detail of the pause says so and no longer carries the mark; a pause that changed meanwhile is not rewritten; and the alert
// that the give-up raised itself is ended when the task is not paused any more.
func TestTheEndOfTheRepetitionsIsWrittenIntoTheDetail(t *testing.T) {
	w := newWorld()
	eng, id := pausedFailover(t, w, startingUp())
	ctx := context.Background()
	now := time.Unix(1_000_000, 0)
	p := &enginePorts{eng: eng}
	r := &PauseRetry{P: p, Now: func() time.Time { return now }, MaxTries: 1, First: time.Second, Max: time.Second}
	for i := 0; i < 5; i++ {
		now = now.Add(2 * time.Second)
		if _, err := r.Step(ctx); err != nil {
			t.Fatal(err)
		}
		if len(p.resumed) == 1 && i == 1 {
			// the repeated step paused again for the same cause
			if ran, err := eng.RunOnce(ctx); !ran || err != nil {
				t.Fatalf("%v %v", ran, err)
			}
		}
	}
	got, _ := eng.Get(ctx, id)
	if len(p.giveUps) != 1 || got.State != task.Paused || task.IsTransientPause(got.Detail) || !strings.HasPrefix(got.Detail, "[automatic repetitions ended]") {
		t.Fatalf("give-ups %v, state %s, detail %q", p.giveUps, got.State, got.Detail)
	}
	// The task is still paused with the rewritten detail: the alert of the give-up stays, however many looks follow.
	for i := 0; i < 6; i++ {
		now = now.Add(15 * time.Second)
		if _, err := r.Step(ctx); err != nil {
			t.Fatal(err)
		}
		if len(p.settled) != 0 {
			t.Fatalf("look %d: the alert was ended while the task is still paused: %v", i, p.settled)
		}
	}
	// the operator goes on; the next look settles the alert
	if err := eng.Resume(ctx, id); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if _, err := r.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if len(p.settled) != 1 || p.settled[0] != id {
		t.Errorf("settled %v", p.settled)
	}
}

// A repetition that fails is not counted and not audited; one that the operator pre-empted is not either; a server that is no longer the leader stops the pass.
func TestOnlyAcceptedRepetitionsAreCountedAndAudited(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	boom := errors.New("the system database is not reachable")
	n := 0
	f := &fakeRetryPorts{paused: []PausedTask{transientTask(7), transientTask(8)}}
	f.resumeFn = func(t PausedTask) error {
		n++
		switch {
		case n == 1:
			return boom
		case n == 2:
			return task.ErrNotPaused
		}
		return nil
	}
	r := newRetry(f, &now)
	now = now.Add(time.Second)
	r.Step(context.Background())
	now = now.Add(time.Minute)
	got, _ := r.Step(context.Background()) // 7 fails, 8 is pre-empted
	if len(got) != 0 || len(f.audits) != 0 || r.tasks[7].tries != 0 || r.tasks[8].tries != 0 {
		t.Fatalf("resumed %v audits %v tries %d %d", got, f.audits, r.tasks[7].tries, r.tasks[8].tries)
	}
	now = now.Add(time.Minute)
	got, _ = r.Step(context.Background()) // both accepted now
	if len(got) != 2 || len(f.audits) != 2 || r.tasks[7].tries != 1 || f.audits[0]["retry"] != 1 {
		t.Fatalf("resumed %v audits %v", got, f.audits)
	}
	// the leadership is lost between the list and the resume: the rest of the pass is dropped
	f.resumeFn = func(PausedTask) error { return ErrAutoNotLeader }
	now = now.Add(6 * time.Minute)
	f.paused = []PausedTask{transientTask(7), transientTask(8)}
	before := len(f.audits)
	if got, _ = r.Step(context.Background()); len(got) != 0 || len(f.audits) != before {
		t.Fatalf("resumed %v audits %d", got, len(f.audits))
	}
}

// ResumeAutomatic of the service resumes the paused task that the caller read, keeps its input, runs it, and refuses a pause that is not the one read.
func TestResumeAutomaticActsOnlyOnTheReadPause(t *testing.T) {
	steps := 0
	pauses := []error{task.Pause("one"), nil}
	d := task.Definition{Kind: KindFailover, Steps: []task.Step{{Name: "s", Run: func(context.Context, *task.Env) error {
		steps++
		e := pauses[0]
		if len(pauses) > 1 {
			pauses = pauses[1:]
		}
		return e
	}}}}
	eng, err := task.NewEngine(task.NewMemStore(), []task.Definition{d}, task.Options{Holder: "A", Lease: 30 * time.Second, StoreTries: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tk, _ := eng.Submit(ctx, KindFailover, task.Subject{Type: SubjectType, ID: "s1"}, nil, "tester")
	if ran, err := eng.RunOnce(ctx); !ran || err != nil {
		t.Fatalf("%v %v", ran, err)
	}
	paused, _ := eng.Get(ctx, tk.ID)
	var audited []audit.Event
	s := &Service{Engine: func() *task.Engine { return eng }, Audit: func(_ context.Context, ev audit.Event) { audited = append(audited, ev) },
		Background: func(f func()) { f() }, BGFn: func() context.Context { return ctx }}
	read := PausedTask{ID: tk.ID, Kind: KindFailover, Server: "s1", Detail: paused.Detail, PausedAt: paused.UpdatedAt}

	stale := read
	stale.Detail = "another reason"
	if err := s.ResumeAutomatic(ctx, stale); !errors.Is(err, task.ErrNotPaused) {
		t.Fatalf("a pause that is not the one read: %v", err)
	}
	if err := s.ResumeAutomatic(ctx, read); err != nil {
		t.Fatal(err)
	}
	done, _ := eng.Get(ctx, tk.ID)
	if steps != 2 || done.State != task.Done {
		t.Fatalf("steps %d state %s (the resumed task is run to its end)", steps, done.State)
	}
	if err := s.ResumeAutomatic(ctx, read); !errors.Is(err, task.ErrNotPaused) {
		t.Fatalf("a task that is not paused: %v", err)
	}

	s.AuditPauseRetry(ctx, read, map[string]any{"retry": 1})
	if len(audited) != 1 || audited[0].Action != "autoFailover" || audited[0].ResourceType != "server" || audited[0].ResourceID != "s1" || audited[0].Actor != "system" {
		t.Errorf("audit: %+v", audited)
	}
}

// EndPauseRepetitions rewrites only the pause that was read.
func TestEndPauseRepetitionsRewritesOnlyTheReadPause(t *testing.T) {
	d := task.Definition{Kind: KindFailover, Steps: []task.Step{{Name: "s", Run: func(context.Context, *task.Env) error {
		return &task.PauseError{Reason: "could not connect to node 6", Transient: true}
	}}}}
	eng, _ := task.NewEngine(task.NewMemStore(), []task.Definition{d}, task.Options{Holder: "A", Lease: 30 * time.Second, StoreTries: 1})
	ctx := context.Background()
	tk, _ := eng.Submit(ctx, KindFailover, task.Subject{Type: SubjectType, ID: "s1"}, nil, "tester")
	if _, err := eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	p, _ := eng.Get(ctx, tk.ID)
	s := &Service{Engine: func() *task.Engine { return eng }}
	read := PausedTask{ID: tk.ID, Detail: p.Detail, PausedAt: p.UpdatedAt}
	other := read
	other.Detail = "not the reason"
	if err := s.EndPauseRepetitions(ctx, other, "ended."); err != nil {
		t.Fatal(err)
	}
	if got, _ := eng.Get(ctx, tk.ID); got.Detail != p.Detail {
		t.Fatalf("a pause that was not read was rewritten: %q", got.Detail)
	}
	if err := s.EndPauseRepetitions(ctx, read, "The automatic repetitions ended after 3 repetitions."); err != nil {
		t.Fatal(err)
	}
	got, _ := eng.Get(ctx, tk.ID)
	if task.IsTransientPause(got.Detail) || !strings.Contains(got.Detail, "could not connect to node 6") || !strings.Contains(got.Detail, "ended after 3") {
		t.Fatalf("detail %q", got.Detail)
	}
}

// The text that EndPauseRepetitions writes is valid UTF-8 even when the cut falls inside a character.
func TestEndPauseRepetitionsKeepsTheDetailValidText(t *testing.T) {
	long := task.TransientPausePrefix + strings.Repeat("é", 600)
	d := task.Definition{Kind: KindFailover, Steps: []task.Step{{Name: "s", Run: func(context.Context, *task.Env) error { return task.Pause("x") }}}}
	eng, _ := task.NewEngine(task.NewMemStore(), []task.Definition{d}, task.Options{Holder: "A", Lease: 30 * time.Second, StoreTries: 1})
	ctx := context.Background()
	tk, _ := eng.Submit(ctx, KindFailover, task.Subject{Type: SubjectType, ID: "s1"}, nil, "tester")
	if _, err := eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	p, _ := eng.Get(ctx, tk.ID)
	// a pause with a long detail, as the store holds it
	if err := eng.SetPausedDetailIf(ctx, tk.ID, p.UpdatedAt, p.Detail, long); err != nil {
		t.Fatal(err)
	}
	s := &Service{Engine: func() *task.Engine { return eng }}
	if err := s.EndPauseRepetitions(ctx, PausedTask{ID: tk.ID, Detail: long, PausedAt: p.UpdatedAt}, "ended."); err != nil {
		t.Fatal(err)
	}
	got, _ := eng.Get(ctx, tk.ID)
	if !utf8.ValidString(got.Detail) || len(got.Detail) > 1000 || task.IsTransientPause(got.Detail) {
		t.Fatalf("%d bytes, valid %v", len(got.Detail), utf8.ValidString(got.Detail))
	}
}
