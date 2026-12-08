// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

// The settings of one server (design 7): a PUT sets, null removes, only a server of the cluster has them, the document of the settings shows them, the servers are told after the
// change (once for each PUT, with the settings of the cluster), and what the server runs with is the cluster's value with its override over it.
func TestTheSettingsOfOneServerAreSetShownAndSent(t *testing.T) {
	s, _, _ := newService(t)
	ctx := context.Background()
	s.Topology = topo{0: "a", 1: "b"}
	var told []int
	s.OnSettings = func(_ context.Context, st settings.Settings) { told = append(told, st.Archive.PushParallelism) }

	got, err := s.SetServerSettings(ctx, "a", []byte(`{"pushParallelism":7,"rateLimitMegabytesPerSecond":10}`))
	if err != nil {
		t.Fatal(err)
	}
	eff := got["effective"].(map[string]int)
	if eff["pushParallelism"] != 7 || eff["rateLimitMegabytesPerSecond"] != 10 || eff["scratchMemoryMegabytes"] != 1024 {
		t.Fatalf("%v", got)
	}
	if len(told) != 1 || told[0] != 2 {
		t.Fatalf("the servers were told %v: once, with the settings of the cluster", told)
	}
	doc, err := s.SettingsDocument(ctx)
	if err != nil {
		t.Fatal(err)
	}
	servers, ok := doc["servers"].(map[string]any)
	if !ok || len(servers) != 1 || servers["a"] == nil || doc["archive"] == nil {
		t.Fatalf("the document of the settings: %v", doc)
	}
	// a change of the cluster value shows in the server that has no override of its own and not in the one that has
	if _, err := s.UpdateSettings(ctx, []byte(`{"archive":{"pushParallelism":4}}`)); err != nil {
		t.Fatal(err)
	}
	a, _ := s.ServerSettings(ctx, "a")
	b, _ := s.ServerSettings(ctx, "b")
	if a["effective"].(map[string]int)["pushParallelism"] != 7 || b["effective"].(map[string]int)["pushParallelism"] != 4 {
		t.Fatalf("a %v b %v", a, b)
	}
	if _, err := s.SetServerSettings(ctx, "a", []byte(`{"pushParallelism":null,"rateLimitMegabytesPerSecond":null}`)); err != nil {
		t.Fatal(err)
	}
	if a, _ = s.ServerSettings(ctx, "a"); a["effective"].(map[string]int)["pushParallelism"] != 4 {
		t.Fatalf("null did not give the cluster value back: %v", a)
	}
	if doc, _ = s.SettingsDocument(ctx); len(doc["servers"].(map[string]any)) != 0 {
		t.Fatalf("an empty override stayed in the document: %v", doc["servers"])
	}
	// the refusals change nothing and tell nobody
	told = nil
	if _, err := s.SetServerSettings(ctx, "zz", []byte(`{"pushParallelism":3}`)); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("a server that is not in the cluster: %v", err)
	}
	var ve *service.ValidationError
	for _, body := range []string{`{"pushParallelism":99}`, `{"helperDeadlineSeconds":30}`, `[1]`} {
		if _, err := s.SetServerSettings(ctx, "a", []byte(body)); !errors.As(err, &ve) {
			t.Errorf("%s: %v", body, err)
		}
	}
	if len(told) != 0 {
		t.Fatalf("a refused change told the servers: %v", told)
	}
}
