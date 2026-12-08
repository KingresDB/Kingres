// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
)

// switchPeers answers the question of the switch-on for the servers a and b.
type switchPeers struct{ checks map[string]jobs.SwitchCheck }

func (p switchPeers) Check(_ context.Context, server string) (jobs.SwitchCheck, error) {
	c := p.checks[server]
	c.Server = server
	if len(c.Problems) == 0 {
		c.HelperOK = true
	}
	return c, nil
}
func (switchPeers) Enable(context.Context, string, jobs.EnableRequest) (jobs.SwitchReply, error) {
	return jobs.SwitchReply{}, errors.New("the service never stages: the task does")
}
func (switchPeers) Disable(context.Context, string) (jobs.SwitchReply, error) {
	return jobs.SwitchReply{}, errors.New("the service never switches off: the task does")
}

func pct(n int) *int { return &n }

// The switch-on works with a repository that has never been probed and while the feature is off (the repository must exist before the switch-on, and the task probes it); it
// asks every server, and answers what it can answer at once: a server that lacks the requirement (nothing is started), a server on the shared WAL device without a choice,
// the restore points that were not chosen. What it starts has the subject of design 6.4 and carries the lowest level that was chosen.
func TestTheSwitchOnChecksTheServersAndTheChoicesBeforeItStartsTheTask(t *testing.T) {
	s, sys, dataDir := newService(t)
	ctx := context.Background()
	rec := &recorder{}
	peers := switchPeers{checks: map[string]jobs.SwitchCheck{"a": {Instances: 2}, "b": {Instances: 2}}}
	s.Tasks, s.Topology, s.Switch = rec, topo{0: "a", 1: "b"}, peers

	// no repository yet; the feature is off
	good := service.EnableRequest{AcknowledgeReload: true, RestorePointSchedule: &jobs.RestorePointChoice{Mode: "aroundBackupsOnly"}}
	var ve *service.ValidationError
	if _, err := s.StartEnable(ctx, good, "t"); !errors.As(err, &ve) || ve.Field != "repositoryId" {
		t.Fatalf("no repository: %v", err)
	}
	dir := filepath.Join(dataDir, "repo1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "main", Kind: "directory", Directory: dir, AcknowledgePlainDirectory: true}, "t")
	if err != nil {
		t.Fatalf("a repository is made while the feature is off: %v", err)
	}
	id := r["id"].(int64)
	if _, err := s.Repositories(ctx, 10, ""); err != nil {
		t.Fatalf("the list of repositories while off: %v", err)
	}
	if _, err := s.Repository(ctx, id); err != nil {
		t.Fatalf("one repository while off: %v", err)
	}
	if _, err := s.StartDisable(ctx, service.DisableRequest{Confirm: "disable", AcknowledgeChainBreak: true}, "t"); !errors.Is(err, service.ErrDisabled) {
		t.Fatalf("a switch-off while off: %v", err)
	}

	bad := map[string]service.EnableRequest{
		"no acknowledgement":     {RestorePointSchedule: good.RestorePointSchedule},
		"no restore point mode":  {AcknowledgeReload: true},
		"an interval of 7":       {AcknowledgeReload: true, RestorePointSchedule: &jobs.RestorePointChoice{Mode: "interval", EveryMinutes: 7}},
		"minutes without a mode": {AcknowledgeReload: true, RestorePointSchedule: &jobs.RestorePointChoice{Mode: "aroundBackupsOnly", EveryMinutes: 30}},
		"a level of 20":          {AcknowledgeReload: true, RestorePointSchedule: good.RestorePointSchedule, WalDevicePolicy: []service.WalDevicePolicy{{ServerID: "a", AutoAbandonPercent: pct(20)}}},
		"two choices":            {AcknowledgeReload: true, RestorePointSchedule: good.RestorePointSchedule, WalDevicePolicy: []service.WalDevicePolicy{{ServerID: "a", AutoAbandonPercent: pct(80), AcknowledgeSharedDevice: true}}},
		"no choice":              {AcknowledgeReload: true, RestorePointSchedule: good.RestorePointSchedule, WalDevicePolicy: []service.WalDevicePolicy{{ServerID: "a"}}},
		"a server twice":         {AcknowledgeReload: true, RestorePointSchedule: good.RestorePointSchedule, WalDevicePolicy: []service.WalDevicePolicy{{ServerID: "a", AcknowledgeSharedDevice: true}, {ServerID: "a", AcknowledgeSharedDevice: true}}},
	}
	for name, req := range bad {
		if _, err := s.StartEnable(ctx, req, "t"); !errors.As(err, &ve) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(rec.got) != 0 {
		t.Fatalf("a task was started by a request that is not valid: %+v", rec.got)
	}

	// a server that lacks the requirement: refused, nothing started
	peers.checks["b"] = jobs.SwitchCheck{Problems: []string{"it runs a package set that has no backup and restore (an older version)"}}
	var re *service.RequirementError
	if _, err := s.StartEnable(ctx, good, "t"); !errors.As(err, &re) || len(re.Problems) != 1 || re.Problems[0][:2] != "b:" || len(rec.got) != 0 {
		t.Fatalf("%v %+v", err, rec.got)
	}
	peers.checks["b"] = jobs.SwitchCheck{HelperOK: false}
	// a server that says nothing about a problem but has no helper is refused too
	pb := peers.checks["b"]
	pb.Problems = []string{"the helper /opt/kingres/bin/kingres-backup is not there"}
	peers.checks["b"] = pb
	if _, err := s.StartEnable(ctx, good, "t"); !errors.As(err, &re) {
		t.Fatalf("%v", err)
	}

	// the shared WAL device needs a choice for each server that has it
	peers.checks["b"] = jobs.SwitchCheck{SharedWALDevice: true}
	var we *service.WalChoiceError
	if _, err := s.StartEnable(ctx, good, "t"); !errors.As(err, &we) || len(we.Servers) != 1 || we.Servers[0] != "b" || len(rec.got) != 0 {
		t.Fatalf("%v", err)
	}
	withA := good
	withA.WalDevicePolicy = []service.WalDevicePolicy{{ServerID: "a", AutoAbandonPercent: pct(70)}}
	if _, err := s.StartEnable(ctx, withA, "t"); !errors.As(err, &we) {
		t.Fatalf("a choice for another server does not answer for b: %v", err)
	}
	both := good
	both.WalDevicePolicy = []service.WalDevicePolicy{{ServerID: "b", AutoAbandonPercent: pct(90)}, {ServerID: "a", AutoAbandonPercent: pct(75)}}
	if tk, err := s.StartEnable(ctx, both, "tester"); err != nil || tk.Kind != "backup.enable" {
		t.Fatalf("%+v %v", tk, err)
	}
	st := rec.got[0]
	in := st.input.(jobs.EnableInput)
	if st.subjType != "cluster" || st.subjID != "backup-enable" || st.actor != "tester" || in.RepositoryID != id || in.AutoAbandonPercent != 75 || in.RestorePoints.Mode != "aroundBackupsOnly" {
		t.Fatalf("%+v %+v", st, in)
	}

	// an interval is kept as asked; a repository that does not exist is not found
	peers.checks["b"] = jobs.SwitchCheck{}
	iv := service.EnableRequest{AcknowledgeReload: true, RestorePointSchedule: &jobs.RestorePointChoice{Mode: "interval", EveryMinutes: 30}}
	if _, err := s.StartEnable(ctx, iv, "t"); err != nil {
		t.Fatal(err)
	}
	if in := rec.got[1].input.(jobs.EnableInput); in.RestorePoints.EveryMinutes != 30 || in.AutoAbandonPercent != 0 {
		t.Fatalf("%+v", in)
	}
	other := int64(99)
	iv.RepositoryID = &other
	if _, err := s.StartEnable(ctx, iv, "t"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("%v", err)
	}

	// the switch-off needs the word, the acknowledgement and a feature that is on
	if _, err := s.StartDisable(ctx, service.DisableRequest{Confirm: "yes", AcknowledgeChainBreak: true}, "t"); !errors.As(err, &ve) {
		t.Fatalf("%v", err)
	}
	if _, err := s.StartDisable(ctx, service.DisableRequest{Confirm: "disable"}, "t"); !errors.As(err, &ve) {
		t.Fatalf("%v", err)
	}
	if err := catalog.SetEnabled(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	rec.got = nil
	if tk, err := s.StartDisable(ctx, service.DisableRequest{Confirm: "disable", AcknowledgeChainBreak: true}, "tester"); err != nil || tk.Kind != "backup.disable" || rec.got[0].subjID != "backup-enable" {
		t.Fatalf("%+v %v %+v", tk, err, rec.got)
	}
}
