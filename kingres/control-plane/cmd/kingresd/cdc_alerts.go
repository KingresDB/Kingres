// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdckeeper"
)

// cdcAlerts adapts the alert table of the leader to the sink of the keeper of mirrors.
type cdcAlerts struct{ sysAlerts }

func (a cdcAlerts) Open(ctx context.Context, kinds []string) ([]cdckeeper.OpenAlert, error) {
	open, err := a.sysAlerts.Open(ctx, kinds)
	if err != nil {
		return nil, err
	}
	out := make([]cdckeeper.OpenAlert, len(open))
	for i, o := range open {
		out[i] = cdckeeper.OpenAlert{Kind: o.Kind, Subject: o.Subject}
	}
	return out, nil
}
