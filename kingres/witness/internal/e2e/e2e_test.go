// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package e2e tests real service instances (own directories, own keys, own HTTP servers) against a publisher that uses the client
// of the witness library, the way kingresd does.
package e2e

import (
	"crypto/ed25519"
	"errors"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/witness"
	"github.com/KingresDB/Kingres/kingres/witness/internal/server"
	"github.com/KingresDB/Kingres/kingres/witness/internal/store"
	"github.com/KingresDB/Kingres/kingres/witness/internal/testutil"
)

const origin = "ledger.example/kingres/a/0001"

type node struct {
	name   string
	srv    *httptest.Server
	cosign witness.Cosigner
	cl     *witness.Client
}

func startNodes(t *testing.T, n int, logKey ed25519.PrivateKey) []*node {
	t.Helper()
	var out []*node
	for i := 0; i < n; i++ {
		dir := t.TempDir()
		key := testutil.Key(byte(60 + i))
		st, err := store.Open(dir, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		name := "w" + strconv.Itoa(i) + ".example/witness"
		svc, err := server.New(server.Options{Config: testutil.Config(name, dir, "", logKey, true, origin), Key: key, Store: st, Now: func() time.Time { return time.Now() }})
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(svc.Handler())
		t.Cleanup(srv.Close)
		c, err := witness.NewCosigner(name, key.Public().(ed25519.PublicKey))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, &node{name: name, srv: srv, cosign: c, cl: &witness.Client{Submission: srv.URL, HTTP: srv.Client()}})
	}
	return out
}

func policy(t *testing.T, nodes []*node, k int) witness.Policy {
	p := witness.Policy{Threshold: k, MaxAge: time.Hour}
	for _, n := range nodes {
		p.Witnesses = append(p.Witnesses, n.cosign)
	}
	if _, err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	return p
}

// publish is what the publisher does after a checkpoint: ask every witness and attach what comes back.
func publish(t *testing.T, nodes []*node, tr *testutil.Tree, logKey ed25519.PrivateKey, size int, known map[string]uint64) ([]byte, map[string]error) {
	t.Helper()
	note := testutil.Note(logKey, origin, size, tr.Root(size))
	var cs []witness.Cosignature
	errs := map[string]error{}
	for _, n := range nodes {
		got, err := n.cl.AddCheckpoint(t.Context(), note, known[n.name], func(old, sz uint64) ([][32]byte, error) { return tr.Proof(int(old), int(sz)), nil })
		if err != nil {
			errs[n.name] = err
			continue
		}
		known[n.name] = uint64(size)
		cs = append(cs, got...)
	}
	full, err := witness.Attach(note, cs)
	if err != nil {
		t.Fatal(err)
	}
	return full, errs
}

func TestThreeWitnessesAllRequired(t *testing.T) {
	logKey := testutil.Key(1)
	nodes := startNodes(t, 3, logKey)
	pol := policy(t, nodes, 3)
	tr := testutil.NewTree(40, "x")
	known := map[string]uint64{}
	for _, size := range []int{5, 12, 20, 33} {
		full, errs := publish(t, nodes, tr, logKey, size, known)
		if len(errs) != 0 {
			t.Fatalf("size %d: %v", size, errs)
		}
		o := ev(t, pol, full)
		if !o.Met || o.Counted != 3 || o.Spread > time.Minute {
			t.Fatalf("size %d: %+v", size, o)
		}
	}
	// a publisher that lost track of what the witnesses hold learns it from the 409 and goes on
	full, errs := publish(t, nodes, tr, logKey, 40, map[string]uint64{})
	if len(errs) != 0 || !ev(t, pol, full).Met {
		t.Fatalf("%v", errs)
	}
	// stripped of its cosignatures the checkpoint fails the policy
	bare := testutil.Note(logKey, origin, 40, tr.Root(40))
	if o := ev(t, pol, bare); o.Met || o.Counted != 0 {
		t.Fatalf("%+v", o)
	}
	// the monitoring call of a witness gives the checkpoint it cosigned last
	latest, err := nodes[0].cl.Latest(t.Context(), origin)
	if err != nil {
		t.Fatal(err)
	}
	if o := ev(t, pol, latest); o.Counted < 1 {
		t.Fatalf("%+v", o)
	}
	if _, err := nodes[0].cl.Latest(t.Context(), "never.example/log"); !errors.Is(err, witness.ErrNeverCosigned) {
		t.Fatalf("%v", err)
	}
}

func TestOneOfFourDown(t *testing.T) {
	logKey := testutil.Key(1)
	nodes := startNodes(t, 4, logKey)
	pol := policy(t, nodes, 3)
	tr := testutil.NewTree(40, "x")
	known := map[string]uint64{}
	if full, errs := publish(t, nodes, tr, logKey, 10, known); len(errs) != 0 || !ev(t, pol, full).Met {
		t.Fatalf("%v", errs)
	}
	nodes[3].srv.Close()
	full, errs := publish(t, nodes, tr, logKey, 25, known)
	if len(errs) != 1 {
		t.Fatalf("%v", errs)
	}
	o := ev(t, pol, full)
	if !o.Met || o.Counted != 3 || len(o.Missing) != 1 || o.Missing[0] != nodes[3].name {
		t.Fatalf("%+v", o)
	}
	// two down: below the threshold, and the policy says why
	nodes[2].srv.Close()
	full, _ = publish(t, nodes, tr, logKey, 30, known)
	if o := ev(t, pol, full); o.Met || o.Counted != 2 {
		t.Fatalf("%+v", o)
	}
}

func TestAForkedLogIsRefusedByEveryWitnessThatSawTheFirst(t *testing.T) {
	logKey := testutil.Key(1)
	nodes := startNodes(t, 3, logKey)
	pol := policy(t, nodes, 3)
	a := testutil.NewTree(40, "A")
	known := map[string]uint64{}
	if _, errs := publish(t, nodes, a, logKey, 20, known); len(errs) != 0 {
		t.Fatal(errs)
	}
	// the operator signs a different history of the same size and of a larger one
	b := testutil.NewTree(40, "B")
	for _, size := range []int{20, 30} {
		full, errs := publish(t, nodes, b, logKey, size, map[string]uint64{nodes[0].name: 20, nodes[1].name: 20, nodes[2].name: 20})
		if len(errs) != 3 {
			t.Fatalf("size %d: %v", size, errs)
		}
		for name, err := range errs {
			var r *witness.Refused
			if !errors.As(err, &r) || !r.IsFork() {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if o := ev(t, pol, full); o.Met || o.Counted != 0 {
			t.Fatalf("%+v", o)
		}
	}
	// the honest history still goes on
	if full, errs := publish(t, nodes, a, logKey, 35, known); len(errs) != 0 || !ev(t, pol, full).Met {
		t.Fatal(errs)
	}
}

func TestEpochChangeThroughTheClient(t *testing.T) {
	logKey := testutil.Key(1)
	nodes := startNodes(t, 3, logKey)
	tr := testutil.NewTree(40, "x")
	known := map[string]uint64{}
	publish(t, nodes, tr, logKey, 20, known)
	c := witness.Closing{Old: origin, Size: 20, Root: tr.Root(20), New: origin + "/e2", Epoch: 2}
	stmt := witness.SignNote(logKey, origin, []byte(c.Text()))
	for _, n := range nodes {
		if err := n.cl.CloseLog(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	other := witness.Closing{Old: origin, Size: 20, Root: tr.Root(20), New: origin + "/e2-fork", Epoch: 2}
	err := nodes[0].cl.CloseLog(t.Context(), witness.SignNote(logKey, origin, []byte(other.Text())))
	var r *witness.Refused
	if !errors.As(err, &r) || r.Status != 422 {
		t.Fatalf("a second successor: %v", err)
	}
}

func ev(t *testing.T, p witness.Policy, note []byte) witness.Outcome {
	t.Helper()
	o, err := p.EvaluateNote(note, time.Now(), true)
	if err != nil {
		t.Fatal(err)
	}
	return o
}
