// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/enable"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
)

// A server that joins after the switch-on must have the archive from the first start of its first instance (design 9.3): the leader gives it the file of what the archive of
// the cluster is before the instance is made, and the join is refused when the server does not know the call (a package set without this feature), because an instance
// made there would run with no archive and break the chain of its group without a word.

// RequirementError is the refusal of a join: the server lacks what the feature needs. Its code is server_requirement_missing.
type RequirementError struct{ Server, Text string }

func (e *RequirementError) Error() string {
	return fmt.Sprintf("server %s cannot join while backup is on: %s", e.Server, e.Text)
}

// TaskCode implements task.Coded.
func (e *RequirementError) TaskCode() string { return "server_requirement_missing" }

// TaskRetryable implements task.Coded.
func (e *RequirementError) TaskRetryable() bool { return false }

// StatePutPeers is what the join needs of the servers (Dispatcher implements it).
type StatePutPeers interface {
	PutState(ctx context.Context, server string, cfg enable.ServerConfig) error
}

// PutStateToJoiner gives the server that joins the file of the archive of the cluster, read from this server's own (the leader switched on with it). It does nothing while
// backup is off, or while this server has no file (it was switched off, or the leader joined before the switch-on and was never staged). It returns a *RequirementError for a
// server that does not know the call.
func PutStateToJoiner(ctx context.Context, p StatePutPeers, dataDir, server string, enabled func(ctx context.Context) (bool, error)) error {
	on, err := enabled(ctx)
	if err != nil {
		return fmt.Errorf("reading whether backup is on: %w", err)
	}
	if !on {
		return nil
	}
	cfg, err := enable.ReadServerConfig(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	err = p.PutState(ctx, server, cfg)
	if err == nil {
		return nil
	}
	var ce *internalapi.CallError
	var ae *peerclient.APIError
	if (errors.As(err, &ce) && ce.Status == http.StatusNotFound) || (errors.As(err, &ae) && ae.Status == http.StatusNotFound) {
		return &RequirementError{Server: server, Text: "it runs a package set that has no backup and restore (an older version), so an instance made there would have no archive. Nothing was changed on the new server's instances; update its packages and add it again"}
	}
	return fmt.Errorf("giving the new server the settings of the backup: %w", err)
}
