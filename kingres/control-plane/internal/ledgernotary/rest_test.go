// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgernotary

import (
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

func TestUpdateSettingsNeedsTheMemberAndTheTermOfTheLeader(t *testing.T) {
	e := newEnv(t)
	if err := e.store.SetEnabled(bg, 1, false); err != nil {
		t.Fatal(err)
	}
	var p *problem.Problem
	if _, err := e.svc.UpdateSettings(bg, api.LedgerNotarySettingsUpdate{}); !errors.As(err, &p) || p.Code != problem.ValidationFailed {
		t.Fatalf("no member: %v", err)
	}
	on := true
	out, err := e.svc.UpdateSettings(bg, api.LedgerNotarySettingsUpdate{Enabled: &on})
	if err != nil || !out.Enabled {
		t.Fatalf("%+v %v", out, err)
	}
	if got, _ := e.store.Enabled(bg); !got {
		t.Fatal("the switch did not reach the store")
	}
	// a server that is not the leader, and a leader that has been deposed, change nothing and say to try again
	e.svc.cfg.Term = func() (scheduler.Term, bool) { return 0, false }
	off := false
	if _, err := e.svc.UpdateSettings(bg, api.LedgerNotarySettingsUpdate{Enabled: &off}); !errors.As(err, &p) || p.Code != problem.ServiceUnavailable {
		t.Fatalf("a server without a term: %v", err)
	}
	e.svc.cfg.Term = func() (scheduler.Term, bool) { return 2, true }
	if _, err := e.svc.UpdateSettings(bg, api.LedgerNotarySettingsUpdate{Enabled: &off}); !errors.As(err, &p) || p.Code != problem.ServiceUnavailable {
		t.Fatalf("a deposed leader: %v", err)
	}
	if got, _ := e.store.Enabled(bg); !got {
		t.Fatal("a deposed leader switched the notary off")
	}
}

func TestGetShowsWhatThePassSawAndNothingWhileTheSwitchIsOff(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(5, e.clk.Now())
	e.pass()
	got, err := e.svc.Get(bg)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || !got.Configured || got.Node == nil || got.Node.ChainID != "kingres-notary-test" || got.Supervisor != nil || got.Statement != Statement {
		t.Fatalf("%+v", got)
	}
	if len(got.Logs) != 1 || got.Logs[0].Database != "shop" || got.Logs[0].Phase != PhaseCurrent || got.Logs[0].RegisteredSize != 5 || got.Logs[0].ProofSize != 5 || got.Logs[0].LastSubmitAt == nil || got.Logs[0].ProofAt == nil {
		t.Fatalf("%+v", got.Logs)
	}
	if err := e.store.SetEnabled(bg, 1, false); err != nil {
		t.Fatal(err)
	}
	got, _ = e.svc.Get(bg)
	if got.Enabled || len(got.Logs) != 0 || got.NodeError != "" || got.DownSeconds != 0 || got.NodeCheckedAt != nil {
		t.Fatalf("with the switch off the status still shows what was seen: %+v", got)
	}
	// the supervisor of this server, when there is one
	sup, err := NewSupervisor(SupervisorConfig{Command: helperCommand("exit 1", ""), Min: 1})
	if err != nil {
		t.Fatal(err)
	}
	e.svc.cfg.Supervisor = sup
	if err := e.store.SetEnabled(bg, 1, true); err != nil {
		t.Fatal(err)
	}
	got, _ = e.svc.Get(bg)
	if got.Supervisor == nil || got.Supervisor.Running || got.Supervisor.Held {
		t.Fatalf("%+v", got.Supervisor)
	}
}
