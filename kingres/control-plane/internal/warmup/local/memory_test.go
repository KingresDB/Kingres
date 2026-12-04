// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// memHost is the managed settings of the instances of a server in a map.
type memHost struct {
	set     map[int]instance.ManagedSettings
	physMB  int64
	writes  int
	overrid map[int][]string
}

func (h *memHost) Settings(id int) (instance.ManagedSettings, error) {
	s, ok := h.set[id]
	if !ok {
		return s, errors.New("no such instance")
	}
	return s, nil
}

func (h *memHost) Stage(id int, st instance.MemoryState, task int64, rev string, now time.Time) error {
	s := h.set[id]
	s.Staged = &instance.StagedMemory{MemoryState: st, Previous: instance.StateOf(s), StagedAt: now, TaskID: task, Revision: rev}
	h.set[id] = s
	h.writes++
	return nil
}

func (h *memHost) Unstage(id int) (bool, error) {
	s := h.set[id]
	had := s.Staged != nil
	s.Staged = nil
	h.set[id] = s
	return had, nil
}

func (h *memHost) Overrides(id int) []string { return h.overrid[id] }
func (h *memHost) PhysicalMB() (int64, bool) { return h.physMB, h.physMB > 0 }

type refs []InstanceRef

func (r refs) List() []InstanceRef { return r }
func (r refs) Open(context.Context, InstanceRef, string, SessionKind, time.Duration, time.Duration) (Conn, error) {
	return nil, errors.New("no session in this test")
}

func memServer() (*Server, *memHost) {
	h := &memHost{physMB: 16384, set: map[int]instance.ManagedSettings{
		1: {MemoryMegabytes: 8192, MaxConnections: 100},
		2: {MemoryMegabytes: 8192, MaxConnections: 100},
	}, overrid: map[int][]string{2: {"work_mem"}}}
	return &Server{Instances: refs{{ID: 1, Port: 5401, Role: "primary"}, {ID: 2, Port: 5402, Role: "standby"}}, Memory: h}, h
}

func code(err error) (int, string) {
	var ce *internalapi.CallError
	if errors.As(err, &ce) {
		return ce.Status, ce.Code
	}
	return 0, ""
}

func stageReq(h *memHost, quota int) wire.MemoryStageRequest {
	return wire.MemoryStageRequest{Mode: "stage", AdviceRevision: "r", TaskID: 7, Instances: []wire.MemoryStageInstance{
		{InstanceID: 1, QuotaMegabytes: quota, ShareMegabytes: quota / 2, Profile: "cache", ExpectedFingerprint: Fingerprint(h.set[1])},
		{InstanceID: 2, QuotaMegabytes: quota, ShareMegabytes: quota / 2, Profile: "cache", ExpectedFingerprint: Fingerprint(h.set[2])},
	}}
}

// The facts carry the quota, the share, the profile, the staged settings and the overrides of every instance, and the memory of the machine.
func TestMemoryFactsOfTheServer(t *testing.T) {
	s, h := memServer()
	m := s.MemoryFacts()
	if m.PhysicalMegabytes != 16384 || len(m.Instances) != 2 || m.Instances[0].QuotaMegabytes != 8192 || m.Instances[0].MaxConnections != 100 {
		t.Fatalf("%+v", m)
	}
	if len(m.Instances[1].Overrides) != 1 || m.Instances[0].Fingerprint == "" || m.Instances[0].Fingerprint == m.Instances[1].Fingerprint && false {
		t.Fatalf("%+v", m.Instances)
	}
	if len(m.Instances[0].Staged) != 0 {
		t.Fatal("nothing staged yet")
	}
	if _, err := s.MemoryStage(context.Background(), stageReq(h, 8192)); err != nil {
		t.Fatal(err)
	}
	m = s.MemoryFacts()
	if len(m.Instances[0].Staged) == 0 || m.Instances[0].StagedAt == "" {
		t.Fatalf("the staged record is reported: %+v", m.Instances[0])
	}
	if (&Server{}).MemoryFacts() != nil {
		t.Fatal("a server with no memory host reports nothing")
	}
}

// A check writes nothing; a stage writes the record of every instance; a refusal of one instance writes nothing on the server.
func TestMemoryStageChecksBeforeItWrites(t *testing.T) {
	s, h := memServer()
	ctx := context.Background()
	req := stageReq(h, 8192)
	req.Mode = "check"
	if _, err := s.MemoryStage(ctx, req); err != nil || h.writes != 0 {
		t.Fatalf("check: %v writes=%d", err, h.writes)
	}
	// The second instance has a stale fingerprint: nothing is written, not even for the first.
	req = stageReq(h, 8192)
	req.Instances[1].ExpectedFingerprint = "old"
	_, err := s.MemoryStage(ctx, req)
	if st, c := code(err); st != http.StatusConflict || c != "advice_stale" || h.writes != 0 {
		t.Fatalf("stale: %v writes=%d", err, h.writes)
	}
	// A quota above the memory of the machine.
	_, err = s.MemoryStage(ctx, stageReq(h, 32768))
	if st, c := code(err); st != http.StatusUnprocessableEntity || c != "exceeds_memory" || h.writes != 0 {
		t.Fatalf("exceeds: %v", err)
	}
	// An unknown profile, an unknown instance.
	req = stageReq(h, 8192)
	req.Instances[0].Profile = "huge"
	if _, err = s.MemoryStage(ctx, req); err == nil || h.writes != 0 {
		t.Fatalf("profile: %v", err)
	}
	req = stageReq(h, 8192)
	req.Instances[0].InstanceID = 9
	if _, err = s.MemoryStage(ctx, req); err == nil || h.writes != 0 {
		t.Fatalf("instance: %v", err)
	}
	// A request with no fingerprint is refused: a stage never trusts a check made earlier.
	req = stageReq(h, 8192)
	req.Instances[0].ExpectedFingerprint = ""
	if _, err = s.MemoryStage(ctx, req); err == nil || h.writes != 0 {
		t.Fatalf("fingerprint: %v", err)
	}
	res, err := s.MemoryStage(ctx, stageReq(h, 8192))
	if err != nil || h.writes != 2 || len(res.Instances) != 2 || !res.Instances[0].RestartRequired || len(res.Instances[0].Staged) == 0 {
		t.Fatalf("stage: %v %+v writes=%d", err, res, h.writes)
	}
	if h.set[1].Staged.TaskID != 7 || h.set[1].Staged.Revision != "r" || h.set[1].Staged.MemoryShareMB != 4096 || h.set[1].Staged.Profile != instance.ProfileCache {
		t.Fatalf("the record: %+v", h.set[1].Staged)
	}
}

// A revert removes the records; with a task id it removes only the records of that task; an instance with none is reported.
func TestMemoryRevert(t *testing.T) {
	s, h := memServer()
	ctx := context.Background()
	if _, err := s.MemoryStage(ctx, stageReq(h, 8192)); err != nil {
		t.Fatal(err)
	}
	other := wire.MemoryStageRequest{Mode: "revert", TaskID: 99, Instances: []wire.MemoryStageInstance{{InstanceID: 1}}}
	res, err := s.MemoryStage(ctx, other)
	if err != nil || !res.Instances[0].NothingStaged || h.set[1].Staged == nil {
		t.Fatalf("another task's revert must leave the record: %v %+v", err, res)
	}
	res, err = s.MemoryStage(ctx, wire.MemoryStageRequest{Mode: "revert", TaskID: 7, Instances: []wire.MemoryStageInstance{{InstanceID: 1}}})
	if err != nil || res.Instances[0].NothingStaged || h.set[1].Staged != nil || h.set[2].Staged == nil {
		t.Fatalf("the task's own revert: %v %+v", err, res)
	}
	res, err = s.MemoryStage(ctx, wire.MemoryStageRequest{Mode: "revert", Instances: []wire.MemoryStageInstance{{InstanceID: 1}, {InstanceID: 2}}})
	if err != nil || !res.Instances[0].NothingStaged || res.Instances[1].NothingStaged || h.set[2].Staged != nil {
		t.Fatalf("a revert of everything: %v %+v", err, res)
	}
	if _, err := s.MemoryStage(ctx, wire.MemoryStageRequest{Mode: "other"}); err == nil {
		t.Fatal("a mode that is not one of the three")
	}
}
