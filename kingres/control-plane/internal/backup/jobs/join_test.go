// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/enable"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
)

type putPeer struct {
	err   error
	calls []string
	got   enable.ServerConfig
}

func (p *putPeer) PutState(_ context.Context, server string, cfg enable.ServerConfig) error {
	p.calls = append(p.calls, server)
	p.got = cfg
	return p.err
}

func onOff(on bool) func(context.Context) (bool, error) {
	return func(context.Context) (bool, error) { return on, nil }
}

func TestAServerThatJoinsAfterTheSwitchOnGetsTheFileOfTheArchive(t *testing.T) {
	dir := t.TempDir()
	cfg := enable.ServerConfig{Repository: archive.RepoRef{Kind: "directory", Path: "/r"}, ClusterID: "c1", Compression: "gzip", DeadlineSeconds: 30, Helper: "/usr/bin/kingres-backup"}
	if err := enable.WriteServerConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	p := &putPeer{}
	if err := PutStateToJoiner(context.Background(), p, dir, "s9", onOff(true)); err != nil {
		t.Fatal(err)
	}
	if len(p.calls) != 1 || p.calls[0] != "s9" || p.got.ClusterID != "c1" || p.got.Repository.Path != "/r" {
		t.Fatalf("%+v", p)
	}

	// while backup is off nothing is sent
	p = &putPeer{}
	if err := PutStateToJoiner(context.Background(), p, dir, "s9", onOff(false)); err != nil || len(p.calls) != 0 {
		t.Fatalf("off: %v %v", err, p.calls)
	}
	// and a server that has no file to give has nothing to send
	p = &putPeer{}
	if err := PutStateToJoiner(context.Background(), p, t.TempDir(), "s9", onOff(true)); err != nil || len(p.calls) != 0 {
		t.Fatalf("no file: %v %v", err, p.calls)
	}
}

func TestAServerThatDoesNotKnowTheCallIsRefusedAtTheJoin(t *testing.T) {
	dir := t.TempDir()
	if err := enable.WriteServerConfig(dir, enable.ServerConfig{ClusterID: "c1", Repository: archive.RepoRef{Kind: "directory", Path: "/r"}}); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"the internal API of the call": &internalapi.CallError{Status: http.StatusNotFound, Code: "not_found", Message: "no such call"},
		"the client of the call":       &peerclient.APIError{Status: http.StatusNotFound, Code: "not_found", Message: "no such call"},
	} {
		got := PutStateToJoiner(context.Background(), &putPeer{err: err}, dir, "old", onOff(true))
		var re *RequirementError
		if !errors.As(got, &re) || re.TaskCode() != "server_requirement_missing" || re.TaskRetryable() {
			t.Errorf("%s: %v", name, got)
		}
	}
	// another failure is not a refusal for a missing requirement
	got := PutStateToJoiner(context.Background(), &putPeer{err: errors.New("connection reset")}, dir, "s2", onOff(true))
	var re *RequirementError
	if got == nil || errors.As(got, &re) {
		t.Errorf("a broken connection: %v", got)
	}
}
