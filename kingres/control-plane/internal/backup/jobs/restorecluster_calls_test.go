// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/clusterhooks"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
)

type fakeSequenceHost struct {
	read   map[int][]clusterhooks.Sequence
	raised map[int][]clusterhooks.Sequence
}

func (f *fakeSequenceHost) Read(_ context.Context, g int) ([]clusterhooks.Sequence, error) {
	return f.read[g], nil
}
func (f *fakeSequenceHost) Raise(_ context.Context, g int, to []clusterhooks.Sequence) error {
	f.raised[g] = to
	return nil
}

// The calls of the restore of a cluster that act on one server: the sequences of a group, read and raised, and the exit of the manager.
func TestTheCallsOfTheClusterRestoreAnswerForTheSequencesAndTheExit(t *testing.T) {
	w, _ := newWorker(t, engine.NewFake(), nil)
	ctx := context.Background()
	body := func(v any) []byte { b, _ := json.Marshal(v); return b }
	var ce *internalapi.CallError

	// no host: the call says so and nothing is exited
	if _, err := w.HandleCall(ctx, CallRestoreSequences, body(SequencesRequest{Op: SequencesRead, Group: 1})); !errors.As(err, &ce) || ce.Code != "sequences_unavailable" || ce.Status != http.StatusConflict {
		t.Fatalf("%v", err)
	}
	if _, err := w.HandleCall(ctx, CallRestoreExit, body(RestoreExitRequest{})); !errors.As(err, &ce) || ce.Code != "exit_unavailable" {
		t.Fatalf("%v", err)
	}

	host := &fakeSequenceHost{read: map[int][]clusterhooks.Sequence{1: {{Database: "shop", Schema: "public", Name: "orders_id_seq", Value: 250}}}, raised: map[int][]clusterhooks.Sequence{}}
	exits := 0
	w.Sequences, w.Exit = host, func() { exits++ }
	r, err := w.HandleCall(ctx, CallRestoreSequences, body(SequencesRequest{Op: SequencesRead, Group: 1}))
	if rep, ok := r.(SequencesReply); err != nil || !ok || rep.Server != "a" || len(rep.Sequences) != 1 || rep.Sequences[0].Value != 250 {
		t.Fatalf("%+v %v", r, err)
	}
	to := []clusterhooks.Sequence{{Database: "shop", Schema: "public", Name: "orders_id_seq", Value: 1750}}
	if _, err := w.HandleCall(ctx, CallRestoreSequences, body(SequencesRequest{Op: SequencesRaise, Group: 1, Sequences: to})); err != nil || len(host.raised[1]) != 1 || host.raised[1][0].Value != 1750 {
		t.Fatalf("%v %+v", err, host.raised)
	}
	r, err = w.HandleCall(ctx, CallRestoreExit, body(RestoreExitRequest{}))
	if rep, ok := r.(RestoreExitReply); err != nil || !ok || !rep.Exits || exits != 1 {
		t.Fatalf("%+v %v (%d exits)", r, err, exits)
	}
	// an operation that does not exist, a negative group and a member that is not part of the call are refused whole, and nothing exits
	for _, b := range []string{`{"op":"drop","group":1}`, `{"op":"read","group":-1}`, `{"op":"read","group":1,"bogus":1}`} {
		if _, err := w.HandleCall(ctx, CallRestoreSequences, []byte(b)); !errors.As(err, &ce) || ce.Status != http.StatusBadRequest {
			t.Errorf("%s: %v", b, err)
		}
	}
	if _, err := w.HandleCall(ctx, CallRestoreExit, []byte(`{"bogus":1}`)); !errors.As(err, &ce) || ce.Status != http.StatusBadRequest || exits != 1 {
		t.Errorf("%v (%d exits)", err, exits)
	}

	// the dispatcher answers its own server directly and never exits itself
	d := &Dispatcher{Self: "a", Worker: w}
	if rows, err := d.ReadSequences(ctx, "a", 1); err != nil || len(rows) != 1 {
		t.Fatalf("%v %v", rows, err)
	}
	if err := d.ExitManager(ctx, "a"); err == nil {
		t.Fatal("the dispatcher asked this server to exit before the others")
	}
	if err := d.RaiseSequences(ctx, "b", 1, to); err == nil {
		t.Fatal("a call for another server was made with no connection")
	}
}
