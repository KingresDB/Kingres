// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// deadWal is a WalRemote of a server that does not answer: every call fails after the context ends, or at once.
type deadWal struct{ hang bool }

func (d deadWal) fail(ctx context.Context) error {
	if d.hang {
		<-ctx.Done()
		return ctx.Err()
	}
	return errors.New("dial tcp: connection refused")
}
func (d deadWal) WalCheck(ctx context.Context, _ string, _ wire.WalCheckRequest) (wire.WalCheckResponse, error) {
	return wire.WalCheckResponse{}, d.fail(ctx)
}
func (d deadWal) WalPrepare(ctx context.Context, _ string, _ wire.WalPrepareRequest) (wire.WalPrepareResponse, error) {
	return wire.WalPrepareResponse{}, d.fail(ctx)
}
func (d deadWal) WalMove(ctx context.Context, _ string, _ wire.WalMoveRequest) (wire.WalMoveResponse, error) {
	return wire.WalMoveResponse{}, d.fail(ctx)
}
func (d deadWal) WalState(ctx context.Context, _ string, _ wire.WalMoveRequest) (wire.WalMoveResponse, error) {
	return wire.WalMoveResponse{}, d.fail(ctx)
}

// The WAL directory of a server that is down is answered quickly with server_unreachable and without Retry-After (C09: the page asked again every 5 seconds).
func TestWalDirectoryOfADeadServerIsServerUnreachable(t *testing.T) {
	for _, hang := range []bool{false, true} {
		o := &Ops{ServerHost: "s1", Wal: deadWal{hang: hang},
			preloadInstancesOverride: func(context.Context, string) ([]PreloadInstance, error) {
				return []PreloadInstance{{ID: 1}}, nil
			}}
		start := time.Now()
		_, err := o.GetWalDirectory(context.Background(), "s2")
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.ServerUnreachable {
			t.Fatalf("hang=%v: %v, want server_unreachable", hang, err)
		}
		rec := httptest.NewRecorder()
		problem.Write(rec, "/x", "r", p)
		if h := rec.Header().Get("Retry-After"); h != "" {
			t.Errorf("hang=%v: Retry-After %s invites a poll", hang, h)
		}
		if el := time.Since(start); el > walUnreachableAfter+2*time.Second {
			t.Errorf("hang=%v: took %s", hang, el)
		}
	}
}
