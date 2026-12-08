// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package abandon

import (
	"context"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
)

// The alert kinds that the journal raises (design 23). The alert of an archive abandon stands until a new full backup of the lineage completes.
const (
	AlertArchiveAbandoned  = "archiveAbandoned"
	AlertSummarizerStopped = "summarizerStopped"
)

// Alerts is the sink of the alerts (the leader's).
type Alerts interface {
	Raise(ctx context.Context, kind, severity, subject, message string) error
	Clear(ctx context.Context, kind, subject string) error
}

// Handler records what the control plane does for one journal entry.
type Handler struct {
	DB catalog.DB
	// RepositoryID is the repository the lineages of this cluster are in.
	RepositoryID int64
	Alerts       Alerts
	// Audit writes the audit record of the act with the actor and reason of the journal (the action is abandonBackupArchiveLocal).
	Audit func(ctx context.Context, e Entry) error
	// Host is the id of the server whose journal is read, for the subject of the alert.
	Host string
}

// Subject is the subject of the alert of an entry.
func (h *Handler) Subject(e Entry) string {
	return fmt.Sprintf("server:%s|aspect:instance:%d", api.SubjectEscape(h.Host), e.Instance)
}

func (h *Handler) one(ctx context.Context, e Entry) error {
	if e.Kind == KindArchive {
		l, err := catalog.EnsureLineage(ctx, h.DB, h.RepositoryID, e.Lineage, "journal")
		if err != nil {
			return fmt.Errorf("the lineage of instance %d: %w", e.Instance, err)
		}
		if err := catalog.SetLineageState(ctx, h.DB, l.ID, "chain_broken"); err != nil {
			return fmt.Errorf("the lineage of instance %d: %w", e.Instance, err)
		}
	}
	if h.Alerts != nil {
		kind, msg := AlertArchiveAbandoned, fmt.Sprintf("The archive of instance %d on server %s was abandoned (%s): the WAL it held was dropped, the chain of its lineage is broken and a new full backup is required. Backups of the lineage can be restored to their own end only.", e.Instance, h.Host, e.Reason)
		if e.Kind == KindSummaries {
			kind, msg = AlertSummarizerStopped, fmt.Sprintf("The WAL summaries of instance %d on server %s were switched off (%s): the incremental chain is broken and the next backup of the group is a full one.", e.Instance, h.Host, e.Reason)
		}
		if err := h.Alerts.Raise(ctx, kind, "critical", h.Subject(e), msg); err != nil {
			return fmt.Errorf("the alert: %w", err)
		}
	}
	if h.Audit != nil {
		if err := h.Audit(ctx, e); err != nil {
			return fmt.Errorf("the audit record: %w", err)
		}
	}
	return nil
}

// Reconcile is the leader's step (design 9.5): it reads the journal of a server, marks the lineage chain_broken for every archive abandon that has not been handled, raises
// the critical alert, audits the act with the actor and reason of the journal, and acknowledges the entry. It stops at the first entry it cannot handle and leaves it (and
// the entries after it) for the next pass, so that nothing is acknowledged that was not recorded. It returns the entries it handled.
func (h *Handler) Reconcile(ctx context.Context, dataDir string) ([]Entry, error) {
	pending, total, err := Pending(dataDir)
	if err != nil {
		return nil, err
	}
	base := total - len(pending)
	var done []Entry
	for i, e := range pending {
		if err := h.one(ctx, e); err != nil {
			return done, err
		}
		if err := Ack(dataDir, base+i+1); err != nil {
			return done, err
		}
		done = append(done, e)
	}
	return done, nil
}

// ClearAbandoned clears the alerts of an instance when a new full backup of its lineage has completed.
func (h *Handler) ClearAbandoned(ctx context.Context, instanceID int) error {
	subject := fmt.Sprintf("server:%s|aspect:instance:%d", api.SubjectEscape(h.Host), instanceID)
	var first error
	for _, k := range []string{AlertArchiveAbandoned, AlertSummarizerStopped} {
		if err := h.Alerts.Clear(ctx, k, subject); err != nil && first == nil {
			first = err
		}
	}
	return first
}
