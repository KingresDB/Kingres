// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// jobPeers keeps jobs by key: the job of an earlier attempt is failed, a job under another key is unknown until it is started and then done.
type jobPeers struct {
	Peers
	jobs    map[string]RunStatus
	started []string
}

func (p *jobPeers) Status(_ context.Context, _ string, r StatusRequest) (RunStatus, error) {
	if st, ok := p.jobs[r.Key]; ok {
		return st, nil
	}
	return RunStatus{State: JobUnknown}, nil
}

func (p *jobPeers) Start(_ context.Context, _ string, r RunRequest) (RunStatus, error) {
	p.started = append(p.started, r.Key)
	st := RunStatus{State: JobDone, Record: &repo.BackupRecord{Label: "L"}}
	p.jobs[r.Key] = st
	return st, nil
}

// A step that runs again after the lease of its task was lost must not adopt the failed job that the cut attempt left under the same key: it takes a backup of its
// own. Seen live: the run ended partial with "unexpected EOF" and "context canceled" of the first attempt although the second one had nothing wrong.
func TestARunOnAfterACutAttemptDoesNotAdoptItsFailedJob(t *testing.T) {
	p := &jobPeers{jobs: map[string]RunStatus{"t7-g1": {State: JobFailed, Error: "context canceled"}}}
	tk := &Tasks{Peers: p, Sys: func(context.Context, func(*pgx.Conn) error) error { return errors.New("no catalogue") }}
	out := tk.runOn(context.Background(), &task.Env{}, RepoSpec{}, 1, "full", RunOptions{}, "s2", "primary", "s2", "t7-g1")
	if out.err != nil {
		t.Fatalf("the second attempt failed with the first one's error: %v", out.err)
	}
	if len(p.started) != 1 || !strings.HasPrefix(p.started[0], "t7-g1-r") {
		t.Fatalf("a new job under a key of its own was expected, started: %v", p.started)
	}
}

// A step that runs again after a crash while its retry job exists must find that job under the same numbered key, not start a third one under a key that
// holds the time (review of pull request #93).
func TestARunOnFindsTheRetryJobOfAnEarlierCrash(t *testing.T) {
	p := &jobPeers{jobs: map[string]RunStatus{
		"t7-g1":    {State: JobFailed, Error: "context canceled"},
		"t7-g1-r1": {State: JobDone, Record: &repo.BackupRecord{Label: "R1"}},
	}}
	tk := &Tasks{Peers: p, Sys: func(context.Context, func(*pgx.Conn) error) error { return errors.New("no catalogue") }}
	out := tk.runOn(context.Background(), &task.Env{}, RepoSpec{}, 1, "full", RunOptions{}, "s2", "primary", "s2", "t7-g1")
	if out.err != nil {
		t.Fatal(out.err)
	}
	if len(p.started) != 0 {
		t.Fatalf("a second job was started although the retry job exists: %v", p.started)
	}
}

// Retries are numbered in order: with the first retry failed too, the second one is started, and a repeat of the step finds it.
func TestARunOnNumbersItsRetriesInOrder(t *testing.T) {
	p := &jobPeers{jobs: map[string]RunStatus{
		"t7-g1":    {State: JobFailed},
		"t7-g1-r1": {State: JobFailed},
	}}
	tk := &Tasks{Peers: p, Sys: func(context.Context, func(*pgx.Conn) error) error { return errors.New("no catalogue") }}
	for i := 0; i < 2; i++ {
		if out := tk.runOn(context.Background(), &task.Env{}, RepoSpec{}, 1, "full", RunOptions{}, "s2", "primary", "s2", "t7-g1"); out.err != nil {
			t.Fatal(out.err)
		}
	}
	if len(p.started) != 1 || p.started[0] != "t7-g1-r2" {
		t.Fatalf("started: %v", p.started)
	}
}
