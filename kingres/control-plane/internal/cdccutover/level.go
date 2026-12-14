// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdccutover

import (
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmap"
)

// ConfirmText is the text of the confirmation of cutoverCdcMirror: the administrator says the writers of the source are stopped (section 6 (a)).
const ConfirmText = "the writers of the source are stopped"

// Reasons of a cutover_not_level answer.
const (
	ReasonWritersActive    = "writers_active"
	ReasonOpenTransaction  = "open_transaction"
	ReasonLevelLate        = "level_late"
	ReasonSourceNotReading = "source_lag"
)

// QuietWindow is the length of the quiet part of the proof of the level (section 6 (b), part 3): cdc.cutover.quietSeconds, and for SQL Server and DB2, whose capture can
// deliver a straggler's commit up to one capture cycle late, at least twice the capture's own interval plus the connector's polling interval, in every path.
func QuietWindow(kind cdcmap.Kind, quiet, captureInterval, connectorPoll time.Duration) time.Duration {
	switch kind {
	case cdcmap.SQLServer, cdcmap.DB2:
		floor := 2*captureInterval + connectorPoll
		if floor > quiet {
			return floor
		}
	}
	return quiet
}

// FallbackWindow is the window of a kind that cannot prove the level (trial R7 or X6 failed): the quiet window alone, at least twice the capture's own interval for
// SQL Server and DB2. The request must then carry acknowledge level_by_quiet_window and the verification is raised to checksums (RaiseVerification).
func FallbackWindow(kind cdcmap.Kind, quiet, captureInterval, connectorPoll time.Duration) time.Duration {
	w := QuietWindow(kind, quiet, captureInterval, connectorPoll)
	switch kind {
	case cdcmap.SQLServer, cdcmap.DB2:
		if w < 2*captureInterval {
			w = 2 * captureInterval
		}
	}
	return w
}

// AckLevelByQuietWindow is the acknowledgement of the fallback.
const AckLevelByQuietWindow = "level_by_quiet_window"

// RaiseVerification applies the rule that a level proved only by a quiet window makes the verification at least checksums.
func RaiseVerification(l cdcmap.VerifyLevel, byQuietWindow bool) cdcmap.VerifyLevel {
	if byQuietWindow {
		return cdcmap.LevelChecksums
	}
	return l
}

// Proof is the proof of the level of one attempt: the point P was read once after the confirmation, the applier sent Level{P}, the producer answered LevelReached, and
// for the quiet window no transaction of a selected table above P arrived while the stream was alive. P is never compared with a later head (an idle head moves by
// itself). The type holds no clock; the caller passes the time of each observation, so that the proof is testable and a restart of the keeper can rebuild it.
type Proof struct {
	nonce      string
	window     time.Duration
	reachedAt  time.Time
	reached    bool
	lastAlive  time.Time
	writer     *Writer
	openBefore bool
}

// Writer is a transaction of a selected table above P that arrived after the level: a writer that was not stopped.
type Writer struct {
	Table      string
	CommitTime time.Time
}

// NewProof starts a proof for the nonce of the Level message with the window the kind needs.
func NewProof(nonce string, window time.Duration) *Proof {
	return &Proof{nonce: nonce, window: window}
}

// Reached records the producer's LevelReached. A nonce that is not the proof's is ignored (an answer to an older attempt) and reported false. openBeforeP is true when the
// source still shows a transaction that began before P and is open (Oracle's v$transaction, SQL Server's dm_tran_database_transactions, INNODB_TRX): the level is not
// reached while it lasts.
func (p *Proof) Reached(nonce string, at time.Time, openBeforeP bool) bool {
	if nonce != p.nonce || p.reached {
		return false
	}
	p.openBefore = openBeforeP
	if openBeforeP {
		return true
	}
	p.reached, p.reachedAt, p.lastAlive = true, at, at
	return true
}

// Alive records a keepalive frame of the stream (Alive, or a heartbeat that moved): the window counts only while the stream is alive.
func (p *Proof) Alive(at time.Time) {
	if p.reached && at.After(p.lastAlive) {
		p.lastAlive = at
	}
}

// Txn records a transaction that the stream delivered. aboveP says that it is above P in the order of the kind and selected that it touches a selected table. Such a
// transaction after the level means a writer was not stopped.
func (p *Proof) Txn(table string, commit time.Time, aboveP, selected bool) {
	if !p.reached || !aboveP || !selected || p.writer != nil {
		return
	}
	p.writer = &Writer{Table: table, CommitTime: commit}
}

// Status is the state of a proof at a moment.
type Status int

// The statuses.
const (
	// Waiting: the level is not reached yet.
	Waiting Status = iota
	// Quiet: reached, and the window is still running.
	Quiet
	// Proven: the window passed with the stream alive and no writer.
	Proven
	// Writers: a writer was seen; the answer is cutover_not_level with reason writers_active.
	Writers
	// OpenTxn: a transaction that began before P is still open.
	OpenTxn
)

// Check returns the status of the proof at now. The window counts from LevelReached and only while the stream is alive: a keepalive older than aliveGrace before now
// is a dead stream and the proof stays Quiet (never Proven) until it is alive again.
func (p *Proof) Check(now time.Time, aliveGrace time.Duration) (Status, *Writer) {
	if p.writer != nil {
		return Writers, p.writer
	}
	if p.openBefore {
		return OpenTxn, nil
	}
	if !p.reached {
		return Waiting, nil
	}
	if now.Sub(p.reachedAt) < p.window {
		return Quiet, nil
	}
	if now.Sub(p.lastAlive) > aliveGrace {
		return Quiet, nil
	}
	return Proven, nil
}

// Error turns a negative status into the 409 answer; nil for Proven.
func (s Status) Error(w *Writer) error {
	switch s {
	case Writers:
		d := "writers_active"
		if w != nil {
			var parts []string
			if w.Table != "" {
				parts = append(parts, "table "+w.Table)
			}
			if !w.CommitTime.IsZero() {
				parts = append(parts, "source commit time "+w.CommitTime.UTC().Format(time.RFC3339Nano))
			}
			d = ReasonWritersActive
			if len(parts) > 0 {
				d += ": " + strings.Join(parts, ", ")
			}
		}
		return &Error{CodeNotLevel, d}
	case OpenTxn:
		return &Error{CodeNotLevel, ReasonOpenTransaction}
	case Waiting:
		return &Error{CodeNotLevel, ReasonLevelLate}
	case Quiet:
		return &Error{CodeNotLevel, "quiet window running"}
	}
	return nil
}

// ReProofNeeded says whether the finish must ask for a fresh proof (step 1 of the finish): the last accepted proof is older than cdc.cutover.readyMaxMinutes.
func ReProofNeeded(provenAt, now time.Time, readyMax time.Duration) bool {
	return provenAt.IsZero() || now.Sub(provenAt) > readyMax
}
