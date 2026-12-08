// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package catalog_test

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
)

func patch(t *testing.T, e *env, server, body string) (map[string]int, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := e.sys.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, all, err := catalog.PatchServerOverride(ctx, tx, server, []byte(body))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for id, o := range all {
		n := 0
		for _, v := range []*int{o.PushParallelism, o.RateLimitMBps, o.ScratchMemoryMegabytes, o.ScratchReservePercent} {
			if v != nil {
				n++
			}
		}
		out[id] = n
	}
	return out, nil
}

// The overrides of the servers are one document in cluster_setting: a PUT of one server changes that server alone, a null removes a value, an override that is empty
// afterwards is removed from the document, and a refused body changes nothing.
func TestServerOverridesAreStoredPerServer(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if got, err := catalog.LoadServerOverrides(ctx, e.sys); err != nil || len(got) != 0 {
		t.Fatalf("no row is no override: %v %v", got, err)
	}
	if got, err := patch(t, e, "a", `{"pushParallelism":6,"rateLimitMegabytesPerSecond":20}`); err != nil || got["a"] != 2 || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := patch(t, e, "b", `{"scratchMemoryMegabytes":2048}`); err != nil || got["a"] != 2 || got["b"] != 1 {
		t.Fatalf("a PUT of one server changed another: %v %v", got, err)
	}
	if got, err := patch(t, e, "a", `{"pushParallelism":null}`); err != nil || got["a"] != 1 {
		t.Fatalf("null did not remove: %v %v", got, err)
	}
	if _, err := patch(t, e, "a", `{"pushParallelism":99}`); err == nil {
		t.Fatal("a value out of its range was stored")
	}
	if _, err := patch(t, e, "a", `{"helperDeadlineSeconds":30}`); err == nil {
		t.Fatal("a setting that cannot be overridden was stored")
	}
	got, err := catalog.LoadServerOverrides(ctx, e.sys)
	if err != nil || len(got) != 2 || got["a"].RateLimitMBps == nil || *got["a"].RateLimitMBps != 20 || got["a"].PushParallelism != nil {
		t.Fatalf("what is stored: %+v %v", got, err)
	}
	if out, err := patch(t, e, "a", `{"rateLimitMegabytesPerSecond":null}`); err != nil || len(out) != 1 {
		t.Fatalf("an empty override must leave the document: %v %v", out, err)
	}
}
