// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsource"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// cdcSecretSweepAge is how long a secret of a source stays on the list before the sweep removes it when no row names it: longer than any write of a login takes (the same
// reasoning as liveSecretSweepAge).
const cdcSecretSweepAge = 20 * time.Minute

// wireCdcSecrets puts the sources of mirrors (phase 25) on the shared credential store (rule C12, design F4): the owner of the kind cdc-source is registered with the store and the
// kind is opened. A process that runs no store (nil o.Creds) leaves the kind closed, so no source can be saved there. It returns the records of the feature.
func wireCdcSecrets(o *ops.Ops) cdcstore.Records {
	records := cdcstore.Records{Run: o.SystemTx}
	if o.Creds == nil || o.CredOwners == nil {
		return records
	}
	o.CredOwners.Register(cdcsource.OwnerKind, cdcsource.OwnerProvider{Records: records})
	secretstore.SetKindAvailable(secretstore.KindCDCSource, true)
	return records
}

// sweepCdcSecrets removes the secrets that were put on the list and that no source names (the keeper's pass calls it); what cannot be removed stays for the next pass.
func sweepCdcSecrets(ctx context.Context, o *ops.Ops, records cdcstore.Records, log *slog.Logger) {
	if o.Creds == nil {
		return
	}
	removed, failed, err := cdcsource.Sweep(ctx, cdcsource.Pending{Records: records}, cdcSecretSweepAge, func(ctx context.Context, id string) error {
		if _, err := o.Creds.Delete(ctx, "system", id); err != nil && !errors.Is(err, credsvc.ErrNotFound) && !errors.Is(err, credsvc.ErrDeleted) {
			return err
		}
		return nil
	})
	if err != nil {
		log.Warn("the sweep of the secrets of the sources failed", "error", err)
		return
	}
	if removed > 0 || len(failed) > 0 {
		log.Info("the sweep of the secrets of the sources", "removed", removed, "left", len(failed))
	}
}
