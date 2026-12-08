// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// standbyTopology is the topology of the rig with the ready standbys of the groups.
type standbyTopology struct {
	fakeTopology
	standbys map[int][]string
}

func (s standbyTopology) Standbys(context.Context) (map[int][]string, error) { return s.standbys, nil }

// standbyInstances is a server that runs the primary of some groups and a standby of others.
type standbyInstances struct {
	fakeInstances
	standby map[int]string
}

func (s standbyInstances) StandbyOf(_ context.Context, g int) (Primary, error) {
	id, ok := s.standby[g]
	if !ok {
		return Primary{}, ErrNoStandbyHere
	}
	return Primary{Ref: engine.InstanceRef{ID: 10 + g, Role: "standby"}, SystemIdentifier: id}, nil
}

// tagEngine is the engine of one server over a repository that both servers share: it logs what it was asked to do, and calls the segment switch that a backup of a standby
// is given, the way the real engine does while it waits for the end segment.
type tagEngine struct {
	*engine.Fake
	who string
	log *[]string
}

func (s *tagEngine) Backup(ctx context.Context, inst engine.InstanceRef, lin engine.Lineage, kind engine.BackupKind, opts engine.BackupOpts) (engine.BackupRef, error) {
	*s.log = append(*s.log, fmt.Sprintf("%s:Backup(%d,%s,%s)", s.who, lin.GroupID, kind, inst.Role))
	if opts.SwitchWAL != nil {
		_ = opts.SwitchWAL(ctx)
	}
	return s.Fake.Backup(ctx, inst, lin, kind, opts)
}

func (s *tagEngine) SwitchWAL(ctx context.Context, inst engine.InstanceRef) error {
	*s.log = append(*s.log, fmt.Sprintf("%s:SwitchWAL(%s)", s.who, inst.Role))
	return s.Fake.SwitchWAL(ctx, inst)
}

func (s *tagEngine) count(prefix string) (n int) {
	for _, l := range *s.log {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

// sourceRig is two servers: group 0 has its primary on a and a ready standby on b; group 1 has its primary on b and no standby.
func sourceRig(t *testing.T, shared *engine.Fake) (*rig, *tagEngine, *tagEngine) {
	t.Helper()
	var log []string
	engA, engB := &tagEngine{Fake: shared, who: "a", log: &log}, &tagEngine{Fake: shared, who: "b", log: &log}
	r := newRig(t, engA, engB, engA, map[int]string{0: "a", 1: "b"})
	r.workers["a"].Instances = standbyInstances{fakeInstances: fakeInstances{map[int]string{0: "7000"}}}
	r.workers["b"].Instances = standbyInstances{fakeInstances: fakeInstances{map[int]string{1: "7001"}}, standby: map[int]string{0: "7000"}}
	d := r.tasks.Peers.(*Dispatcher)
	d.Topology = standbyTopology{fakeTopology{map[int]string{0: "a", 1: "b"}}, map[int][]string{0: {"b"}}}
	r.workers["a"].RemoteSwitch = d.Switch
	r.workers["b"].RemoteSwitch = d.Switch
	if err := engA.RepositoryInit(context.Background(), r.workers["a"].repository(r.spec), engine.Identity{ClusterID: "c1"}); err != nil {
		t.Fatal(err)
	}
	return r, engA, engB
}

func (r *rig) setSource(source string) {
	r.t.Helper()
	tx, err := r.sys.Begin(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := catalog.PatchSettings(context.Background(), tx, []byte(`{"backup":{"source":"`+source+`"}}`)); err != nil {
		_ = tx.Rollback(context.Background())
		r.t.Fatal(err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

func groupDocOf(t *testing.T, r *rig, taskID int64, group int) groupDoc {
	t.Helper()
	run, err := catalog.RunOfTask(context.Background(), r.sys, taskID)
	if err != nil {
		t.Fatal(err)
	}
	groups, _ := catalog.RunGroups(context.Background(), r.sys, run.ID)
	var d groupDoc
	if err := json.Unmarshal(groups[group], &d); err != nil {
		t.Fatalf("group %d: %v", group, err)
	}
	return d
}

func runSource(r *rig, kind string, groups ...int) task.Task {
	return r.run(KindRun, SubjectRun, RunSubjectID, RunInput{RepositoryID: r.repoID, Kind: kind, Groups: groups, Trigger: "manual"})
}

func newShared() *engine.Fake {
	f := engine.NewFake()
	f.Clock = steppingClock()
	return f
}

// A full backup is taken from a ready standby when the setting prefers one, an incremental backup always from the primary, and a group with no standby from its primary.
func TestAFullBackupIsTakenFromAStandbyAndAnIncrementalOneFromThePrimary(t *testing.T) {
	r, a, b := sourceRig(t, newShared())

	tk := runSource(r, "full", 0, 1)
	if tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if d := groupDocOf(t, r, tk.ID, 0); d.Server != "b" || d.Source != "standby" || d.Instance != 10 {
		t.Fatalf("group 0 has a ready standby on b: %+v", d)
	}
	if d := groupDocOf(t, r, tk.ID, 1); d.Server != "b" || d.Source != "primary" {
		t.Fatalf("group 1 has none: %+v", d)
	}
	if a.count("a:Backup(0") != 0 || b.count("b:Backup(0,full,standby)") != 1 || b.count("b:Backup(1,full,primary)") != 1 {
		t.Fatalf("%v", *a.log)
	}
	// the lineage is the system identifier of the standby, which is the one of the primary
	if lins, _ := catalog.ListLineages(context.Background(), r.sys); len(lins) != 2 || lins[0].SystemIdentifier != "7000" {
		t.Fatalf("%+v", lins)
	}
	// the incremental backup of group 0 comes from its primary, on a, although a standby exists
	tk = runSource(r, "incremental", 0)
	if d := groupDocOf(t, r, tk.ID, 0); tk.State != task.Done || d.Server != "a" || d.Source != "primary" {
		t.Fatalf("%s %+v %+v", tk.State, tk.Error, d)
	}
	// primaryOnly leaves the standby alone
	r.setSource("primaryOnly")
	tk = runSource(r, "full", 0)
	if d := groupDocOf(t, r, tk.ID, 0); tk.State != task.Done || d.Server != "a" || d.Source != "primary" {
		t.Fatalf("%s %+v %+v", tk.State, tk.Error, d)
	}
}

// Under standbyOnly a group with no ready standby gets no backup, and says why; under standbyPreferred it gets one from its primary. A standby that is not there any more is
// given up for the primary only under the second; a backup that fails for its own reasons is not tried again on the primary.
func TestTheSourceSettingDecidesWhatHappensWhenThereIsNoStandby(t *testing.T) {
	shared := newShared()
	r, a, b := sourceRig(t, shared)

	r.setSource("standbyOnly")
	tk := runSource(r, "full", 1) // group 1 has no standby
	d := groupDocOf(t, r, tk.ID, 1)
	if tk.State != task.Failed || d.State != "failed" || !strings.Contains(d.Error, "standbyOnly") || len(r.backups()) != 0 || len(*a.log) != 0 {
		t.Fatalf("%s %+v %+v backups %d, log %v", tk.State, tk.Error, d, len(r.backups()), *a.log)
	}

	// the standby that the topology names is gone from the server (it was promoted or removed): the primary under standbyPreferred, nothing under standbyOnly
	r.workers["b"].Instances = standbyInstances{fakeInstances: fakeInstances{map[int]string{1: "7001"}}, standby: map[int]string{}}
	r.setSource("standbyPreferred")
	tk = runSource(r, "full", 0)
	d = groupDocOf(t, r, tk.ID, 0)
	if tk.State != task.Done || d.Server != "a" || d.Source != "primary" || !strings.Contains(d.Note, "taken from the primary") {
		t.Fatalf("%s %+v %+v", tk.State, tk.Error, d)
	}
	r.setSource("standbyOnly")
	*a.log = nil
	tk = runSource(r, "full", 0)
	if d = groupDocOf(t, r, tk.ID, 0); tk.State != task.Failed || d.Source == "primary" || a.count("a:Backup(") != 0 {
		t.Fatalf("standbyOnly used the primary: %s %+v %v", tk.State, d, *a.log)
	}

	// a backup that fails for its own reason on the standby is not repeated on the primary
	r.workers["b"].Instances = standbyInstances{fakeInstances: fakeInstances{map[int]string{1: "7001"}}, standby: map[int]string{0: "7000"}}
	r.setSource("standbyPreferred")
	*a.log = nil
	shared.FailOn["Backup(0,"] = engine.Errorf(engine.CodeWALMissing, "the end segment never came")
	tk = runSource(r, "full", 0)
	d = groupDocOf(t, r, tk.ID, 0)
	if tk.State != task.Failed || d.Code != engine.CodeWALMissing || d.Server != "b" || b.count("b:Backup(0,full,standby)") == 0 || a.count("a:Backup(") != 0 {
		t.Fatalf("%s %+v %+v %v", tk.State, tk.Error, d, *a.log)
	}
}

// A backup of a standby closes the segment on the primary of the group, which runs on another server: the worker of the standby asks the server of the primary.
func TestTheSegmentSwitchOfAStandbyBackupGoesToTheServerOfThePrimary(t *testing.T) {
	r, a, b := sourceRig(t, newShared())
	tk := runSource(r, "full", 0)
	if tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if a.count("a:SwitchWAL(primary)") != 1 || b.count("b:SwitchWAL") != 0 {
		t.Fatalf("the switch was not made once, on the primary: %v", *a.log)
	}
	// a worker whose Instances cannot name a standby answers the request with its code
	r.workers["b"].Instances = fakeInstances{map[int]string{1: "7001"}}
	if _, err := r.workers["b"].HandleCall(context.Background(), CallRun, []byte(`{"key":"k","repo":{"id":1,"name":"main","kind":"directory","directory":"`+r.spec.Directory+`","clusterId":"c1"},"group":0,"kind":"full","source":"standby"}`)); err == nil || !strings.Contains(err.Error(), "no ready standby") {
		t.Fatalf("%v", err)
	}
}
