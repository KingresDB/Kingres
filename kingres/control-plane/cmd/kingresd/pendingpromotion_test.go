// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
)

type pendingRig struct {
	lease.Reverter
	up, signal bool
	stopErr    error
	did        []string
}

func (r *pendingRig) Running(context.Context, int) (bool, error) { return r.up, nil }
func (r *pendingRig) Stop(context.Context, int) error {
	r.did = append(r.did, "stop")
	return r.stopErr
}
func (r *pendingRig) StandbySignal(int) bool { r.did = append(r.did, "look"); return r.signal }
func (r *pendingRig) MakeStandby(int) error  { r.did = append(r.did, "standby"); return nil }
func (r *pendingRig) Start(context.Context, int) error {
	r.did = append(r.did, "start")
	return nil
}

// A promotion that may still be pending is ended by stopping the instance before the directory is looked at.
func TestEndPendingPromotion(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, c := range []struct {
		name       string
		up, signal bool
		stopErr    error
		want       bool
		did        string
	}{
		{"running standby", true, true, nil, true, "stop look standby start"},
		{"stopped standby", false, true, nil, true, "look standby"},
		{"it was promoted", true, false, nil, false, "stop look start"},
		{"it cannot be stopped", true, true, errors.New("no"), false, "stop"},
	} {
		r := &pendingRig{up: c.up, signal: c.signal, stopErr: c.stopErr}
		got, err := endPendingPromotion(context.Background(), r, 101, log)
		if got != c.want || (err != nil) != (c.stopErr != nil) || strings.Join(r.did, " ") != c.did {
			t.Errorf("%s: %t %v, did %v", c.name, got, err, r.did)
		}
	}
}
