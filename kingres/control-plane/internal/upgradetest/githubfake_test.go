// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradetest

import (
	"context"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/githubrel"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

// The fake GitHub is a server that the real client of the releases can list and download from, over TLS that is checked against the authority of the fake, and that the client
// of production does not trust.
func TestTheFakeGitHubServesTheRealClient(t *testing.T) {
	r, err := NewRelease(Spec{})
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewFakeGitHub(t.TempDir(), r)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// the client of production does not trust the authority of the fake, and its allowlist does not name the address
	prod := githubrel.New()
	prod.API = g.URL
	if _, _, _, err := prod.List(ctx, r.Spec.Major, "0.1.0", ""); err == nil {
		t.Error("the client of production listed the releases of the fake")
	}
	c := fakeClient(t, g)
	rels, _, _, err := c.List(ctx, r.Spec.Major, "0.1.0", "")
	if err != nil || len(rels) != 1 || rels[0].Tag == "" {
		t.Fatalf("%v %+v", err, rels)
	}
	key, _ := r.Trusted()
	st := &upgradestore.Store{Root: t.TempDir()}
	if _, _, _, err := c.Fetch(ctx, rels[0], []string{"deb-amd64"}, []upgradestore.Key{key}, st); err != nil {
		t.Fatalf("the fetch of the release: %v", err)
	}
}
