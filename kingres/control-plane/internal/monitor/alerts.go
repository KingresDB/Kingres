// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package monitor runs the periodic health checks (design D6) that raise and
// clear alerts in kingres_cp.alert, and samples metrics into a bounded ring
// buffer (metrics.go). Alert kinds are those of the contract: instance down
// (serverDown), diskSpaceLow, memoryPressure and replicationLagHigh.
package monitor

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/gather"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
)

// Thresholds of the checks.
const (
	DiskWarnPercent  = 90.0
	DiskCritPercent  = 95.0
	MemoryLowPercent = 10.0 // available memory below this share
	LagWarnSeconds   = 60.0
)

// Managed lists the alert kinds the checks own; others are never cleared by them.
var Managed = []string{"serverDown", "serverSuspect", "diskSpaceLow", "memoryPressure", "replicationLagHigh", "certificateExpiring", "ledgerPendingTooOld", "versionMismatch", "certificateRenewalFailed", "replicationPending", "leaseLost", "groupWithoutSynchronousStandby", "groupUnderReplicated", "unavailableBuckets", "clockDifference", "transferStagingLow", "extensionSchemaUntrusted", "walMoveIncomplete", "walDirectoryUnrecognised"}

// Readings are the inputs of the checks; nil means "not measured", which
// neither raises nor clears an alert.
type Readings struct {
	// Host is the server id of this server.
	Host string
	// InstanceUp is false when the managed instance is not running.
	InstanceUp bool
	// DiskUsedPercent, MemAvailPercent and LagSeconds are the measured values.
	DiskUsedPercent, MemAvailPercent, LagSeconds *float64
	// Certificates are the certificates of this server to check (nil: not
	// measured, certificateExpiring is neither raised nor cleared).
	Certificates []CertificateReading
	// LedgerChecked says that LedgerPending was measured (an empty list then
	// means that no database has a queue).
	LedgerChecked bool
	LedgerPending []LedgerPendingReading
	// ReplicationChecked says that Replication was read (an empty list then
	// means that no server is behind); Now is the time of the reading.
	// LeasesChecked says that Leases was read (an empty list then means that this
	// server runs no primary); Leases are the group leases this server holds or lost.
	LeasesChecked      bool
	Leases             []LeaseReading
	ReplicationChecked bool
	Replication        []ReplicationReading
	Now                time.Time
	// LedgerMaxAge is the age that raises ledgerPendingTooOld (0: LedgerPendingMaxAge).
	LedgerMaxAge time.Duration
	// ExtensionsChecked says that ExtensionsUntrusted was measured (an empty list then means that every extension of every database is trusted).
	// Kept are the snapshots and kept states that hold disk space on this server; diskSpaceLow names them (phase 23).
	Kept                []KeptReading
	ExtensionsChecked   bool
	ExtensionsUntrusted []ExtensionReading
}

// Condition is a problem that exists now.
type Condition struct {
	Kind, Severity, Subject, Message string
}

// Evaluate returns the problems the readings show and the kinds that were
// actually evaluated (only those may be cleared).
func Evaluate(r Readings) (conds []Condition, evaluated map[string]bool) {
	subject := "server:" + r.Host
	evaluated = map[string]bool{"serverDown": true}
	if !r.InstanceUp {
		conds = append(conds, Condition{"serverDown", "critical", subject, "The PostgreSQL instance of server " + r.Host + " is not running."})
	}
	if r.DiskUsedPercent != nil {
		evaluated["diskSpaceLow"] = true
		switch p := *r.DiskUsedPercent; {
		case p >= DiskCritPercent:
			conds = append(conds, Condition{"diskSpaceLow", "critical", subject, fmt.Sprintf("The data disk of server %s is %.0f%% full.%s", r.Host, p, keptSentence(r.Kept))})
		case p >= DiskWarnPercent:
			conds = append(conds, Condition{"diskSpaceLow", "warning", subject, fmt.Sprintf("The data disk of server %s is %.0f%% full.%s", r.Host, p, keptSentence(r.Kept))})
		}
	}
	if r.MemAvailPercent != nil {
		evaluated["memoryPressure"] = true
		if p := *r.MemAvailPercent; p < MemoryLowPercent {
			conds = append(conds, Condition{"memoryPressure", "warning", subject, fmt.Sprintf("Only %.0f%% of the memory of server %s is available.", p, r.Host)})
		}
	}
	if r.LagSeconds != nil {
		evaluated["replicationLagHigh"] = true
		if l := *r.LagSeconds; l > LagWarnSeconds {
			conds = append(conds, Condition{"replicationLagHigh", "warning", subject, fmt.Sprintf("A standby of server %s is %.0f seconds behind.", r.Host, l)})
		}
	}
	if r.Certificates != nil {
		evaluated["certificateExpiring"] = true
		conds = append(conds, r.certificateConditions()...)
	}
	if r.LedgerChecked {
		evaluated["ledgerPendingTooOld"] = true
		conds = append(conds, r.ledgerConditions()...)
	}
	if r.ExtensionsChecked {
		evaluated["extensionSchemaUntrusted"] = true
		conds = append(conds, r.extensionConditions()...)
	}
	if r.LeasesChecked {
		evaluated["leaseLost"] = true
		conds = append(conds, r.leaseConditions()...)
	}
	if r.ReplicationChecked {
		evaluated["replicationPending"] = true
		conds = append(conds, r.replicationConditions()...)
	}
	return conds, evaluated
}

// Reconcile makes the alert table match the conditions of server host: a
// condition without an open alert raises one (severity and message of an open
// alert are updated), an open alert of an evaluated kind without a condition is
// resolved. An open alert survives a restart of kingresd. The conditions must
// be about host (their subject is "server:<host>", optionally followed by
// "|database:<name>" or "|ca").
//
// When the database refuses the write because it is a standby (SQLSTATE 25006), the change goes to the local store
// of the process (SetLocal) when there is one.
func Reconcile(ctx context.Context, c *pgx.Conn, host string, conds []Condition, evaluated map[string]bool, now time.Time) error {
	_, err := ReconcileLocal(ctx, c, defaultLocal.Load(), "server:"+host, conds, evaluated, now)
	return err
}

// ReconcileScope is Reconcile for a scope: "server:<host>" or "cluster" (the
// alerts about the cluster as a whole, such as versionMismatch). Only the alerts
// of the scope are raised, updated or resolved.
func ReconcileScope(ctx context.Context, c *pgx.Conn, scope string, conds []Condition, evaluated map[string]bool, now time.Time) error {
	active := map[string][]string{} // kind -> subjects with a condition
	for _, cd := range conds {
		if cd.Subject != scope && !strings.HasPrefix(cd.Subject, scope+"|") {
			return fmt.Errorf("monitor: the condition %s about %q is not about %q", cd.Kind, cd.Subject, scope)
		}
		active[cd.Kind] = append(active[cd.Kind], cd.Subject)
		_, err := c.Exec(ctx, `INSERT INTO kingres_cp.alert (severity, kind, subject, message, raised_at)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (kind, subject) WHERE cleared_at IS NULL DO UPDATE SET severity = EXCLUDED.severity, message = EXCLUDED.message`,
			cd.Severity, cd.Kind, cd.Subject, cd.Message, now)
		if err != nil {
			return err
		}
	}
	for kind := range evaluated {
		subjects := active[kind]
		if subjects == nil {
			subjects = []string{}
		}
		if _, err := c.Exec(ctx, `UPDATE kingres_cp.alert SET cleared_at = $3
			WHERE kind = $1 AND (subject = $2 OR left(subject, length($2) + 1) = $2 || '|') AND cleared_at IS NULL AND NOT (subject = ANY($4::text[]))`,
			kind, scope, now, subjects); err != nil {
			return err
		}
	}
	return nil
}

// RecordOutage stores an outage that ended: the instance was down from since
// until now, a time in which nothing could be written to the database.
func RecordOutage(ctx context.Context, c *pgx.Conn, host string, since, now time.Time) error {
	_, err := c.Exec(ctx, `INSERT INTO kingres_cp.alert (severity, kind, subject, message, raised_at, cleared_at)
		VALUES ('critical', 'serverDown', $1, $2, $3, $4)`, "server:"+host,
		"The PostgreSQL instance of server "+host+" was not running.", since, now)
	return err
}

// ErrNotFound and ErrResolved are the outcomes of Acknowledge.
var (
	ErrNotFound = errors.New("alert not found")
	ErrResolved = errors.New("alert already resolved")
)

const alertCols = `id, kind, severity, subject, message, raised_at, acknowledged_at, acknowledged_by, cleared_at`

var titles = map[string]string{
	"serverDown": "Server down", "serverSuspect": "Server not answering", "diskSpaceLow": "Disk space low", "memoryPressure": "Memory pressure",
	"replicationLagHigh": "Replication lag high", "certificateExpiring": "Certificate expiring",
	"ledgerPendingTooOld": "Ledger entries pending for too long", "versionMismatch": "KingresDB versions differ",
	"certificateRenewalFailed": "Certificate renewal failed", "replicationPending": "A server is behind on role and grant changes", "leaseLost": "A group lease was lost",
	// The key of the certificate authority (issue 123); raised by internal/membership.
	"certificateAuthorityNotEscrowed": "No copy of the CA key outside the manager leader",
	"groupWithoutSynchronousStandby":  "A shard group runs without a synchronous standby", "groupUnderReplicated": "A shard group has too few standbys", "unavailableBuckets": "A shard group has no primary that answers", "clockDifference": "A server's clock is off", "transferStagingLow": "The staging area of the data transfer is nearly full",
	"clusterSlotMissing": "A slot that the cluster needs is missing", "slotHeadroomLow": "A server is short of replication slots", "foreignSlotRetainsWal": "A slot of another user holds back WAL",
	"transferSlotUntracked": "A slot looks like one of a transfer but belongs to none", "liveTransferStructureChanged": "A published table of a transfer changed", "liveTransferConnectionHint": "A transfer needs its connection updated",
	"liveTransferBehind": "A live transfer lags", "liveTransferSlotBehind": "A slot of a live transfer holds back WAL", "liveTransferBroken": "A live transfer is broken",
	"liveTransferWaiting": "The target of a live transfer has not connected", "liveTransferCleanupLeft": "A live transfer left objects behind", "liveTransferSequencesFailed": "The sequences of a live transfer's target could not be set", "liveTransferExpiring": "A live transfer is running out of time",
	"liveTransferUnusedLogin": "A target connection is not used", "liveTransferSecretUnsealed": "A server cannot hold a secret of the live transfer",
	"walMoveIncomplete": "The move of the WAL of an instance is not finished", "walDirectoryUnrecognised": "The WAL directory of an instance is not recognised",
	"extensionSchemaUntrusted": "The schema of a KingresDB extension cannot be trusted", "extensionSkipped": "An extension was not installed in a database on a server",
	"primaryHeldBack": "A primary is held back", "oldPrimaryNotStopped": "An old primary could not be stopped", "oldPrimaryRunning": "An old primary is running", "oldPrimaryNotRebuilt": "An old primary has not been turned into a standby",
	"ledgerPublicationAltered": "The published ledger was altered", "ledgerPublicationBehind": "The ledger publication is behind the database", "ledgerPublicationUnreadable": "The audit of the ledger publication cannot read it",
	// Phase 8, atomic visibility (contract 0.51.0, not released); raised by internal/atomicvis, which keeps the same list.
	"dtxMemberBacklog": "The evidence table of distributed transactions is growing", "atomicVisibilityWaitHigh": "Reads wait long for distributed transactions",
	"inDoubtDecidedTransaction": "A decided distributed transaction is not complete everywhere", "atomicVisibilityErrorsHigh": "Atomic visibility fails many statements",
	"atomicVisibilityGroupNotReady": "Atomic visibility cannot read a group", "dtxWindowOverrun": "A prepare phase was longer than dtx_window",
	"dtxIncident": "A distributed transaction lost a part", "monotonicClockAnomaly": "The monotonic clock of a node is not steady",
	"secretKeyLocationWarning": "The key of the secrets lies beside the files that a backup carries",
	// Phase 25, change data capture (contract 0.56.0); raised by internal/cdckeeper.
	"cdcBehind": "A mirror lags behind its source", "cdcRetentionRisk": "A mirror may lose its position at the source", "cdcRetentionLost": "A mirror lost its position at the source",
	"cdcBroken": "A mirror is broken", "cdcStructureChanged": "A table of the source changed its structure", "cdcTableBlocked": "A table of a mirror is blocked",
	"cdcCutoverBlocked": "A cutover of a mirror cannot go on", "mirrorGuardBroken": "The write guard of a mirror is broken",
	"cdcRunnerFailing": "The runner of a mirror keeps failing", "cdcPackageMissing": "A server lacks the package a mirror needs",
	"cdcSlotBehind":     "The slot of a mirror holds back WAL at the source",
	"cdcSecretUnsealed": "A server cannot hold the secret of a mirror source", "cdcConnectionHint": "A mirror needs its source connection updated", "systemMigrationPending": "The system database of a server has migrations that are not applied", "cdcReferenceWritable": "A mirrored reference table can be written by a role",
}

func scanAlert(r pgx.Row) (api.Alert, error) {
	a, _, err := scanAlertRaw(r)
	return a, err
}

// scanAlertRaw is scanAlert that also returns the stored subject.
func scanAlertRaw(r pgx.Row) (api.Alert, string, error) {
	var id int64
	var kind, severity, subject, message string
	var raised time.Time
	var ack, cleared *time.Time
	var ackBy *string
	if err := r.Scan(&id, &kind, &severity, &subject, &message, &raised, &ack, &ackBy, &cleared); err != nil {
		return api.Alert{}, "", err
	}
	return makeAlert(id, kind, severity, subject, message, raised, ack, ackBy, cleared), subject, nil
}

// makeAlert builds the alert of the contract from the stored columns; the system database and the local store hold the same.
func makeAlert(id int64, kind, severity, subject, message string, raised time.Time, ack *time.Time, ackBy *string, cleared *time.Time) api.Alert {
	a := api.Alert{ID: id, Kind: kind, Severity: severity, Message: message, AcknowledgedBy: ackBy}
	a.Title = titleOf(a.Kind)
	a.Subject = parseSubject(subject)
	a.ServerID, a.DatabaseName = a.Subject.ServerID, a.Subject.DatabaseName
	a.RaisedAt = raised.UTC()
	switch {
	case cleared != nil:
		a.State = "resolved"
	case ack != nil:
		a.State = "acknowledged"
	default:
		a.State = "open"
	}
	if ack != nil {
		u := ack.UTC()
		a.AcknowledgedAt = &u
	}
	if cleared != nil {
		u := cleared.UTC()
		a.ResolvedAt = &u
	}
	return a
}

// List returns alerts newest first with a keyset cursor on the id.
func List(ctx context.Context, c *pgx.Conn, state, severity string, p store.Page) (api.AlertPage, error) {
	page := api.AlertPage{Items: []api.Alert{}}
	before, bounded, err := store.DecodeKey(p.Cursor)
	if err != nil {
		return page, err
	}
	var bound any
	if bounded {
		bound = before
	}
	rows, err := c.Query(ctx, `SELECT `+alertCols+` FROM kingres_cp.alert
		WHERE ($1::bigint IS NULL OR id < $1) AND ($2 = '' OR severity = $2)
		  AND ($3 = '' OR ($3 = 'resolved' AND cleared_at IS NOT NULL)
		       OR ($3 = 'acknowledged' AND cleared_at IS NULL AND acknowledged_at IS NOT NULL)
		       OR ($3 = 'open' AND cleared_at IS NULL AND acknowledged_at IS NULL))
		ORDER BY id DESC LIMIT $4`, bound, severity, state, p.Limit+1)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return page, err
		}
		page.Items = append(page.Items, a)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(page.Items) > p.Limit {
		next := store.EncodeKey(page.Items[p.Limit-1].ID)
		page.NextCursor = &next
		page.Items = page.Items[:p.Limit]
	}
	return page, nil
}

// Acknowledge marks an open alert acknowledged by user; an acknowledged alert
// is returned as it is, a resolved one is ErrResolved.
func Acknowledge(ctx context.Context, c *pgx.Conn, id int64, user string, now time.Time) (api.Alert, error) {
	if id >= LocalIDBase {
		// An alert of the local store (see LocalStore).
		if l := defaultLocal.Load(); l != nil {
			return l.Acknowledge(id, user, now)
		}
		return api.Alert{}, ErrNotFound
	}
	var cleared *time.Time
	if err := c.QueryRow(ctx, "SELECT cleared_at FROM kingres_cp.alert WHERE id = $1", id).Scan(&cleared); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return api.Alert{}, ErrNotFound
		}
		return api.Alert{}, err
	}
	if cleared != nil {
		return api.Alert{}, ErrResolved
	}
	if _, err := c.Exec(ctx, "UPDATE kingres_cp.alert SET acknowledged_at = $2, acknowledged_by = $3 WHERE id = $1 AND acknowledged_at IS NULL", id, now, user); err != nil {
		return api.Alert{}, err
	}
	return scanAlert(c.QueryRow(ctx, "SELECT "+alertCols+" FROM kingres_cp.alert WHERE id = $1", id))
}

// OpenCounts returns the number of open alerts by severity.
func OpenCounts(ctx context.Context, c *pgx.Conn) (map[string]int, error) {
	rows, err := c.Query(ctx, "SELECT severity, count(*) FROM kingres_cp.alert WHERE cleared_at IS NULL GROUP BY 1")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var s string
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			return nil, err
		}
		out[s] = n
	}
	return out, rows.Err()
}

// ListAfter returns at most limit alerts of this server, newest first, that come
// after the position after (all of them when nil), the larger id first among
// alerts raised at the same time. The ids are the cluster-wide ids
// (gather.AlertID) made from ordinal, which is also what after holds. state and
// severity filter as in List.
func ListAfter(ctx context.Context, c *pgx.Conn, state, severity string, after *gather.AlertKey, limit, ordinal int) ([]api.Alert, error) {
	var t any
	var gid int64
	if after != nil {
		t, gid = after.Time, after.ID
	}
	// The open alerts of the table that the local store replaces (it holds an alert of the same kind and subject, open or resolved: a copy of
	// the table's alert made when the system database became a standby, and what has happened since) are left out in the query, so that
	// the page keeps its size. Resolved alerts of the table are history and are never left out.
	heldKinds, heldSubjects := []string{}, []string{}
	l := defaultLocal.Load()
	if l != nil {
		heldKinds, heldSubjects = l.keyLists()
	}
	rows, err := c.Query(ctx, `SELECT `+alertCols+` FROM kingres_cp.alert
		WHERE ($1::timestamptz IS NULL OR (raised_at, ($3::bigint * 4294967296 + id)) < ($1::timestamptz, $2::bigint))
		  AND ($4 = '' OR severity = $4)
		  AND ($5 = '' OR ($5 = 'resolved' AND cleared_at IS NOT NULL)
		       OR ($5 = 'acknowledged' AND cleared_at IS NULL AND acknowledged_at IS NOT NULL)
		       OR ($5 = 'open' AND cleared_at IS NULL AND acknowledged_at IS NULL))
		  AND NOT (cleared_at IS NULL AND (kind, subject) IN (SELECT * FROM unnest($7::text[], $8::text[])))
		ORDER BY raised_at DESC, id DESC LIMIT $6`, t, gid, int64(ordinal), severity, state, limit, heldKinds, heldSubjects)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []api.Alert{}
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		a.ID = gather.AlertID(ordinal, a.ID)
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if l == nil || l.Len() == 0 {
		return out, nil
	}
	// Each source gives its newest limit alerts after the position, so the newest limit of the two together are right.
	merged := out
	for _, a := range l.Alerts(state, severity, after, limit, ordinal) {
		a.ID = gather.AlertID(ordinal, a.ID)
		merged = append(merged, a)
	}
	sort.SliceStable(merged, func(i, j int) bool {
		return gather.AlertKey{Time: merged[i].RaisedAt, ID: merged[i].ID}.Before(gather.AlertKey{Time: merged[j].RaisedAt, ID: merged[j].ID})
	})
	if len(merged) > limit {
		merged = merged[:limit]
	}
	return merged, nil
}

// maxOpenCounted bounds the open alerts that CountOpen reads. The open alerts are one per kind and subject, so the number is small; the bound
// only keeps a damaged table from being read whole.
const maxOpenCounted = 100000

// TallyOpen counts alerts per severity. It counts what it is given; the caller passes the open alerts.
func TallyOpen(alerts []api.Alert) api.OpenAlerts {
	var out api.OpenAlerts
	for _, a := range alerts {
		switch a.Severity {
		case "critical":
			out.Critical++
		case "warning":
			out.Warning++
		case "info":
			out.Info++
		}
	}
	return out
}

// CountOpen counts the open alerts of this server (not acknowledged, not resolved) per severity. It reads the same set as ListAfter with the
// state "open": the table without the alerts that the local store replaces, plus the local store (ADR 0065). It is not a second query, so the
// count and the list cannot disagree.
func CountOpen(ctx context.Context, c *pgx.Conn, ordinal int) (api.OpenAlerts, error) {
	open, err := ListOpen(ctx, c, ordinal)
	if err != nil {
		return api.OpenAlerts{}, err
	}
	return TallyBounded(open), nil
}

// ListOpen returns the alerts that CountOpen counts.
func ListOpen(ctx context.Context, c *pgx.Conn, ordinal int) ([]api.Alert, error) {
	return ListAfter(ctx, c, "open", "", nil, maxOpenCounted, ordinal)
}

// TallyBounded counts the alerts of ListOpen.
func TallyBounded(open []api.Alert) api.OpenAlerts { return tallyBounded(open, maxOpenCounted) }

// tallyBounded counts the alerts read under a bound of max. When the read reached the bound the count may be truncated, so the result is marked
// Partial (the caller names this server as not completely counted) instead of being presented as complete.
func tallyBounded(open []api.Alert, max int) api.OpenAlerts {
	out := TallyOpen(open)
	out.Partial = len(open) >= max
	return out
}

// parseSubject reads the stored subject ("server:<id>|behind:<id>|group:<n>|
// database:<name>|task:<id>|<aspect>", segments in any order) into the typed subject of
// the contract. A segment it does not know is the aspect; "cluster" is none.
func parseSubject(subject string) api.AlertSubject {
	var out api.AlertSubject
	if subject == "" || subject == "cluster" {
		return out
	}
	for _, seg := range strings.Split(subject, "|") {
		switch {
		case strings.HasPrefix(seg, "server:"):
			v := seg[len("server:"):]
			out.ServerID = &v
		case strings.HasPrefix(seg, "behind:"):
			v := seg[len("behind:"):]
			out.BehindServerID = &v
		case strings.HasPrefix(seg, "group:"):
			if n, err := strconv.ParseInt(seg[len("group:"):], 10, 32); err == nil {
				g := int32(n)
				out.ShardGroupID = &g
			}
		case strings.HasPrefix(seg, "tableschema:"):
			v := api.SubjectUnescape(seg[len("tableschema:"):])
			out.TableSchema = &v
		case strings.HasPrefix(seg, "tablename:"):
			v := api.SubjectUnescape(seg[len("tablename:"):])
			out.TableName = &v
		case strings.HasPrefix(seg, "database:"):
			v := api.SubjectUnescape(seg[len("database:"):])
			out.DatabaseName = &v
		case strings.HasPrefix(seg, "task:"):
			if n, err := strconv.ParseInt(seg[len("task:"):], 10, 64); err == nil && n > 0 {
				out.TaskID = &n
			}
		default:
			v := seg
			out.Aspect = &v
		}
	}
	return out
}

// Title returns the title that the alert table shows for a kind, false for a kind it does not know.
func Title(kind string) (string, bool) {
	t, ok := titles[kind]
	return t, ok
}

// titleOf is the title of an alert of a kind: the one of the table, and for a kind that it does not list the kind written as a sentence
// ("secretKeyLocationWarning" is "Secret key location warning"), never the raw kind (the open alerts of the dashboard showed it).
func titleOf(kind string) string {
	if t, ok := titles[kind]; ok && t != "" {
		return t
	}
	var b strings.Builder
	for i, r := range kind {
		switch {
		case r >= 'A' && r <= 'Z':
			if i > 0 {
				b.WriteByte(' ')
				b.WriteRune(r + ('a' - 'A'))
			} else {
				b.WriteRune(r)
			}
		case i == 0 && r >= 'a' && r <= 'z':
			b.WriteRune(r - ('a' - 'A'))
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
