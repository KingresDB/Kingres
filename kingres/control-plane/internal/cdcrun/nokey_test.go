// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

type noKeyStore struct {
	structStore
	to     []cdcmirror.State
	detail []string
}

func (s *noKeyStore) SystemTransition(_ context.Context, _ int64, to cdcmirror.State, _, detail string) (cdcstore.Mirror, error) {
	s.to = append(s.to, to)
	s.detail = append(s.detail, detail)
	return cdcstore.Mirror{}, nil
}

// A mirror that 0.6.0 started with a table without a key restarted every 30 s: no restart can copy the table, so it is blocked, and the mirror pauses (or goes on
// without it).
func TestATableWithoutAKeyBlocksItInsteadOfRestarting(t *testing.T) {
	failure := fmt.Errorf("cdcnative: a chunk of src.nk cannot be read: %w", &cdcnative.NoKeyError{Table: "src.nk"})
	for _, c := range []struct {
		policy cdcmirror.OnBlocked
		open   bool
	}{{cdcmirror.BlockedPause, false}, {cdcmirror.BlockedPause, true}, {cdcmirror.BlockedSkip, false}} {
		fs := &noKeyStore{}
		r := &Runner{Store: fs, MirrorID: 5}
		st := &state{m: cdcstore.Mirror{OnBlockedTable: string(c.policy), State: "snapshotting"}}
		var err error
		if c.open {
			err = r.classifyOpen(context.Background(), st, failure)
		} else {
			err = r.settle(context.Background(), st, failure)
		}
		if len(fs.blocked) != 1 || fs.blocked[0] != "src.nk tables_without_key" || len(fs.events) != 1 {
			t.Fatalf("%v: blocked %v, events %v", c, fs.blocked, fs.events)
		}
		if c.policy == cdcmirror.BlockedSkip {
			if !errors.Is(err, ErrRestart) || len(fs.to) != 0 {
				t.Fatalf("skip: %v %v", err, fs.to)
			}
			continue
		}
		if err != nil || len(fs.to) != 1 || fs.to[0] != cdcmirror.Paused || fs.detail[0] != "src.nk tables_without_key" {
			t.Fatalf("pause: %v %v %v", err, fs.to, fs.detail)
		}
	}
}
