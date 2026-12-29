// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdccutover

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmap"
)

// PlanTable is one table of the plan.
type PlanTable struct {
	Name     string             `json:"name"`
	Excluded bool               `json:"excluded,omitempty"`
	Verify   cdcmap.VerifyLevel `json:"verify"`
	// NotCompared lists the columns left out by acknowledgement (never compared).
	NotCompared []string `json:"notCompared,omitempty"`
	// What the level cannot see, printed beside the level (section 6 (c)).
	CannotSee string `json:"cannotSee"`
	// EstimatedBytes is the read size the preflight measured, for the downtime estimate.
	EstimatedBytes int64 `json:"estimatedBytes"`
}

// PlanSequence is one sequence of the plan.
type PlanSequence struct {
	Name        string      `json:"name"`
	Disposition Disposition `json:"disposition"`
	Reason      string      `json:"reason,omitempty"`
	Value       int64       `json:"value,omitempty"`
	NeedsAck    string      `json:"needsAck,omitempty"`
}

// PlanFK is one foreign key of the plan.
type PlanFK struct {
	Name        string        `json:"name"`
	Disposition FKDisposition `json:"disposition"`
	Validate    bool          `json:"validate,omitempty"`
	NeedsAck    string        `json:"needsAck,omitempty"`
}

// PlanDefault is a column default of the source that the cutover sets on the target (issue 121).
type PlanDefault struct {
	// Table is the source table "schema.table" and Column the target column.
	Table  string `json:"table"`
	Column string `json:"column"`
	// Expression is written again by cdcmap.TranslateDefault from the text of the source; the source's text is never here.
	Expression string `json:"expression"`
}

// PlanGenerated is a generated column of the source whose values are not carried to the target (or are not shown to be): the request of the cutover names each.
type PlanGenerated struct {
	// Table is the source table "schema.table".
	Table  string `json:"table"`
	Column string `json:"column"`
	Reason string `json:"reason"`
}

// GeneratedAck is the acknowledgement of one such column.
func GeneratedAck(table, column string) string {
	return "generated_not_carried:" + table + "." + column
}

// Plan is the report of planCdcCutover: a read-only task that changes no state. Its Digest is what cutoverCdcMirror must carry, so that the administrator confirms
// the plan that was shown and not another.
type Plan struct {
	MirrorID  int64          `json:"mirrorId"`
	Kind      cdcmap.Kind    `json:"kind"`
	Tables    []PlanTable    `json:"tables"`
	Sequences []PlanSequence `json:"sequences"`
	FKs       []PlanFK       `json:"foreignKeys"`
	// Defaults are set after the verification, when no row is replicated any more that could take one.
	Defaults []PlanDefault `json:"columnDefaults,omitempty"`
	// DefaultsPlanned says that this plan decided about every column default. A plan stored by an older release does not have it and cannot be confirmed.
	DefaultsPlanned bool `json:"defaultsPlanned,omitempty"`
	// Listed by name and never made: the source's other indexes and constraints, triggers, the defaults that do not mean the same on the target, and the rest.
	NotCarried []string `json:"notCarried,omitempty"`
	// GeneratedNotCarried are the generated columns whose values do not reach the target, at every verification level.
	GeneratedNotCarried []PlanGenerated `json:"generatedNotCarried,omitempty"`
	// GeneratedPlanned says that this plan looked for them. A plan stored by an older release does not have it and cannot be confirmed.
	GeneratedPlanned bool `json:"generatedPlanned,omitempty"`
	// ByQuietWindow is set when the kind cannot prove the level and the fallback is used (acknowledge level_by_quiet_window).
	ByQuietWindow bool   `json:"byQuietWindow,omitempty"`
	QuietSeconds  int    `json:"quietSeconds"`
	Margin        int64  `json:"sequenceMargin"`
	Owner         string `json:"owner"`
	// WritersHowTo is the text printed for the source's administrator, never run by the product (section 6 (a)).
	WritersHowTo []string `json:"writersHowTo"`
}

// RequiredAcks is every acknowledgement item the plan needs the request to name, sorted.
func (p Plan) RequiredAcks() []string {
	set := map[string]bool{}
	for _, s := range p.Sequences {
		if s.NeedsAck != "" {
			set[s.NeedsAck] = true
		}
	}
	for _, g := range p.GeneratedNotCarried {
		set[GeneratedAck(g.Table, g.Column)] = true
	}
	for _, f := range p.FKs {
		if f.NeedsAck != "" {
			set[f.NeedsAck] = true
		}
	}
	for _, t := range p.Tables {
		if t.Verify == cdcmap.LevelCounts {
			set[AckVerificationCountsOnly] = true
		}
	}
	if p.ByQuietWindow {
		set[AckLevelByQuietWindow] = true
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// AckVerificationCountsOnly is the acknowledgement of the level counts.
const AckVerificationCountsOnly = "verification_counts_only"

// ErrPlan is returned for a plan that cannot be confirmed.
var ErrPlan = errors.New("invalid cutover plan")

// Normalize sorts the lists so that the same plan has the same digest, and refuses a plan that cannot be right (a verification level that skips the check, a
// level of a kind that must be raised and was not).
func (p *Plan) Normalize() error {
	if !p.Kind.Valid() {
		return fmt.Errorf("%w: kind", ErrPlan)
	}
	for i := range p.Tables {
		t := &p.Tables[i]
		if !t.Verify.Valid() {
			return fmt.Errorf("%w: table %s: %v", ErrPlan, t.Name, cdcmap.ErrNoVerifyLevel)
		}
		if p.ByQuietWindow && !t.Excluded && t.Verify != cdcmap.LevelChecksums {
			return fmt.Errorf("%w: table %s: a level proved by the quiet window needs checksums", ErrPlan, t.Name)
		}
		sort.Strings(t.NotCompared)
	}
	sort.Slice(p.Tables, func(i, j int) bool { return p.Tables[i].Name < p.Tables[j].Name })
	sort.Slice(p.Sequences, func(i, j int) bool { return p.Sequences[i].Name < p.Sequences[j].Name })
	sort.Slice(p.FKs, func(i, j int) bool { return p.FKs[i].Name < p.FKs[j].Name })
	sort.Strings(p.NotCarried)
	sort.Slice(p.GeneratedNotCarried, func(i, j int) bool {
		a, b := p.GeneratedNotCarried[i], p.GeneratedNotCarried[j]
		return a.Table < b.Table || a.Table == b.Table && a.Column < b.Column
	})
	sort.Slice(p.Defaults, func(i, j int) bool {
		a, b := p.Defaults[i], p.Defaults[j]
		return a.Table < b.Table || a.Table == b.Table && a.Column < b.Column
	})
	return nil
}

// Digest is the SHA-256 of the normalised plan's JSON text, in hex. Go's encoder writes struct fields in declaration order, so the text is stable.
func (p Plan) Digest() (string, error) {
	if err := p.Normalize(); err != nil {
		return "", err
	}
	b, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// CutoverRequest is cutoverCdcMirror.
type CutoverRequest struct {
	Confirm    string
	PlanDigest string
	Acks       map[string]bool
}

// CheckRequest verifies a request against the plan it confirms: the confirmation text, the digest and every acknowledgement the plan needs. A 409 cutover_not_ready
// names the first item.
func CheckRequest(p Plan, r CutoverRequest) error {
	if r.Confirm != ConfirmText {
		return &Error{CodeNotReady, "confirmation text"}
	}
	d, err := p.Digest()
	if err != nil {
		return err
	}
	if r.PlanDigest != d {
		return &Error{CodeNotReady, "plan_digest"}
	}
	for _, a := range p.RequiredAcks() {
		if !r.Acks[a] {
			return &Error{CodeNotReady, "acknowledge:" + a}
		}
	}
	return nil
}

// CannotSee is the sentence printed beside a verification level (section 6 (c)).
func CannotSee(l cdcmap.VerifyLevel) string {
	switch l {
	case cdcmap.LevelCounts:
		return "does not see a changed value, a delete plus an insert that keeps the count, or an update that was missed"
	case cdcmap.LevelKeys:
		return "does not see a changed value outside the key"
	case cdcmap.LevelChecksums:
		return "sees changed values; its read of the whole table on both sides is downtime"
	}
	return ""
}

// WritersHowTo returns the usual ways to stop the writers of a source, as text for the source's administrator (never run by the product).
func WritersHowTo(k cdcmap.Kind) []string {
	switch k {
	case cdcmap.Postgres:
		return []string{"ALTER DATABASE <db> SET default_transaction_read_only = on; then end the sessions that are writing", "revoke the application's rights", "stop the application"}
	case cdcmap.MySQL, cdcmap.MariaDB:
		return []string{"SET GLOBAL read_only = ON (and super_read_only on MySQL); then end the sessions that are writing", "revoke the application's rights", "stop the application"}
	case cdcmap.SQLServer:
		return []string{"ALTER DATABASE <db> SET READ_ONLY WITH ROLLBACK IMMEDIATE", "revoke the application's rights", "stop the application"}
	case cdcmap.Oracle:
		return []string{"ALTER TABLESPACE <ts> READ ONLY for the tablespaces of the mirrored tables, or ALTER SYSTEM ENABLE RESTRICTED SESSION", "revoke the application's rights", "stop the application"}
	case cdcmap.DB2:
		return []string{"QUIESCE DATABASE IMMEDIATE (then UNQUIESCE after the cutover is cancelled)", "revoke the application's rights", "stop the application"}
	}
	return nil
}
