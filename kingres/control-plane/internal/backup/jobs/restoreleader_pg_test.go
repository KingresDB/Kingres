// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
)

type abTopology struct{}

func (abTopology) Servers(context.Context) ([]string, error) { return []string{"a", "b"}, nil }
func (abTopology) Primaries(context.Context) (map[int]string, error) {
	return map[int]string{0: "a", 1: "b"}, nil
}

// Two servers behind a real internal API: only the manager leader can ask the other server and end a restore that was rolled back (a server that was rolled back holds no
// marker, so it takes these calls from the leader alone and with its fence). Another server waits in silence and, once the restore has ended, has nothing more to do.
func TestARolledBackRestoreOfTwoServersIsEndedByTheLeader(t *testing.T) {
	f := newRIFixture(t)
	ctx := context.Background()
	ca, err := pki.CreateCA(filepath.Join(t.TempDir(), "pki"), "t", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cert := func(cn string) tls.Certificate {
		n := pki.Names{CommonName: cn}
		key, csr, err := pki.NewKeyAndCSR(n)
		if err != nil {
			t.Fatal(err)
		}
		crt, _, err := ca.Sign(csr, n, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		pair, err := tls.X509KeyPair(crt, key)
		if err != nil {
			t.Fatal(err)
		}
		return pair
	}
	da, db := t.TempDir(), t.TempDir()
	wb := &Worker{Self: "b", DataDir: db}
	leader := "a"
	srv := httptest.NewUnstartedServer(internalapi.New(ca, internalapi.Backend{
		Self: "b", Leader: func() string { return leader },
		State: func(context.Context) internalapi.State {
			return internalapi.State{ServerID: "b", NodeState: "clustered"}
		},
		Fence:  fence.NewRegistry(),
		Member: func(context.Context, string) (bool, error) { return true, nil },
		RestoreExecutor: func() string {
			if _, ok, _ := restorestate.ReadMarker(db); !ok {
				return ""
			}
			j, _, _ := restorestate.ReadJournal(db)
			return j.Executor
		},
		Handle: func(ctx context.Context, key, _ string, body []byte) (any, error) {
			return wb.HandleCall(ctx, key, body)
		},
	}, nil, nil))
	srv.TLS = internalapi.TLSConfig(cert("b"))
	srv.StartTLS()
	defer srv.Close()
	ac := cert("a")
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: ca.Pool(), ServerName: "b", Certificates: []tls.Certificate{ac}}}, Timeout: 10 * time.Second}
	call := func(ctx context.Context, _, method, path string, in, out any) error {
		b, _ := json.Marshal(in)
		req, err := http.NewRequestWithContext(ctx, method, srv.URL+internalapi.Prefix+path, bytes.NewReader(b))
		if err != nil {
			return err
		}
		req.Header.Set(internalapi.HeaderVersion, internalapi.Version)
		req.Header.Set("Content-Type", "application/json")
		if tok, ok := fence.From(ctx); ok {
			req.Header.Set(fence.Header, tok.String())
		}
		resp, err := hc.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if resp.StatusCode/100 != 2 {
			return fmt.Errorf("%d %s", resp.StatusCode, data)
		}
		return json.Unmarshal(data, out)
	}
	disp := &Dispatcher{Self: "a", Worker: &Worker{Self: "a", DataDir: da}, Call: call, Topology: abTopology{}}
	leads := true
	tasks := &Tasks{Sys: f.tasks.Sys, Peers: disp, Restore: disp, Self: "a", DataDir: da, LeaderTerm: func() (int64, bool) { return 3, leads }}

	row, err := catalog.CreateRestore(ctx, f.sys, "cluster", map[string]any{}, map[string]any{}, "d", "alice")
	if err != nil {
		t.Fatal(err)
	}
	var taskID int64
	if err := f.sys.QueryRow(ctx, `INSERT INTO kingres_cp.task (kind, subject_type, subject_id, state, input, created_by, lease_holder, lease_epoch, lease_expires_at)
		VALUES ($1, 'restore', 'cluster', 'running', '{}', 'alice', 'a', 1, now() + interval '6 hours') RETURNING id`, KindRestoreCluster).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.sys.Exec(ctx, `UPDATE kingres_cp.backup_restore SET task_id = $1, state = 'planned' WHERE id = $2`, taskID, row.ID); err != nil {
		t.Fatal(err)
	}
	// server a is rolled back; server b is still held by the restore
	j := restorestate.Journal{RestoreID: row.ID, Kind: "cluster", Executor: "a", TaskID: taskID}
	held := j
	j.Mark(restorestate.StepRolledBackLocally, "", time.Now())
	if err := restorestate.WriteJournal(da, &j, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := restorestate.WriteJournal(db, &held, time.Now()); err != nil {
		t.Fatal(err)
	}
	marker := restorestate.Marker{RestoreID: row.ID, Scope: restorestate.ScopeCluster}
	if err := restorestate.WriteMarker(db, marker); err != nil {
		t.Fatal(err)
	}
	ran, err := tasks.ContinueWindow(ctx)
	if ran || err == nil || errors.Is(err, ErrEndsOnTheLeader) || !strings.HasSuffix(err.Error(), " on b") {
		t.Fatalf("with b not rolled back: %v %v", ran, err)
	}
	// b is rolled back too: a server that does not lead waits and asks nobody
	if err := restorestate.RemoveMarker(db, row.ID); err != nil {
		t.Fatal(err)
	}
	held.Mark(restorestate.StepRolledBackLocally, "", time.Now())
	if err := restorestate.WriteJournal(db, &held, time.Now()); err != nil {
		t.Fatal(err)
	}
	leads = false
	if ran, err := tasks.ContinueWindow(ctx); ran || !errors.Is(err, ErrEndsOnTheLeader) {
		t.Fatalf("not the leader: %v %v", ran, err)
	}
	// the calls of the leader carry its fence, without which b refuses them now that it holds no marker
	if _, err := disp.Fence(ctx, "b", RestoreFenceRequest{Op: FenceGet, RestoreID: row.ID}); err == nil {
		t.Fatal("a call without a fence was taken")
	}
	leads = true
	if ran, err := tasks.ContinueWindow(ctx); !ran || err != nil {
		t.Fatalf("the end: %v %v", ran, err)
	}
	got, err := catalog.GetRestore(ctx, f.sys, row.ID)
	if err != nil || got.State != "rolledBack" {
		t.Fatal(got.State, err)
	}
	// afterwards no server has anything to do, leader or not, and says nothing
	leads = false
	if ran, err := tasks.ContinueWindow(ctx); ran || err != nil {
		t.Fatal("after the end:", ran, err)
	}
}
