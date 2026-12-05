// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archmon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restartcard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
)

// The report of a server that cannot write the system database (design 9.4, 9.3): only the server that runs the primary of the map group can raise an alert there, so
// every other server tells the manager leader what its last pass found, and the leader raises and clears the alerts as if its own pass had found it and keeps what
// the instances wait for, which the restart card is made from. The report is the whole picture of the server, not a change to it: a report that is lost is made up by
// the next one, and a leader that has none for a server keeps the alerts that are open.
const (
	// CallReport is the internal call; any member may make it and only the leader answers.
	CallReport = "POST /backup/report"
	// PathReport is the path of the call for the client of the internal API.
	PathReport = "/backup/report"
)

// WireFinding is a Finding on the wire.
type WireFinding struct {
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	Subject  string `json:"subject"`
	Message  string `json:"message"`
}

// WireRestart is a RestartItem on the wire.
type WireRestart struct {
	Instance       int      `json:"instance"`
	Group          int32    `json:"group"`
	Role           string   `json:"role"`
	ArchivePending bool     `json:"archivePending"`
	Pending        []string `json:"pending"`
	// BehindSegments and LastSuccessUnix are the numbers of the archive of the instance (metrics, design 23).
	BehindSegments  int   `json:"behindSegments,omitempty"`
	LastSuccessUnix int64 `json:"lastSuccessUnix,omitempty"`
}

// Snapshot is what one server reports after a pass.
type Snapshot struct {
	Server string `json:"server"`
	// Instances are all the instances of the server that have the backup block: an alert of one of them that the findings no longer hold is cleared, unless the
	// instance is in Unread.
	Instances []int         `json:"instances"`
	Findings  []WireFinding `json:"findings"`
	Restarts  []WireRestart `json:"restarts"`
	Unread    []int         `json:"unread"`
}

// SnapshotOf makes the report of a pass. ids are the instances that the pass looked at.
func SnapshotOf(host string, ids []int, rep Report) Snapshot {
	s := Snapshot{Server: host, Instances: append([]int{}, ids...), Findings: []WireFinding{}, Restarts: []WireRestart{}, Unread: append([]int{}, rep.Unread...)}
	for _, f := range rep.Findings {
		s.Findings = append(s.Findings, WireFinding{f.Kind, f.Severity, f.Subject, f.Message})
	}
	for _, r := range rep.Restarts {
		s.Restarts = append(s.Restarts, WireRestart{r.Instance, r.Group, r.Role, r.ArchivePending, append([]string{}, r.Pending...), r.BehindSegments, r.LastSuccessUnix})
	}
	return s
}

// Limits of a report: a server has a handful of instances, and a report that is larger than this is not one.
const (
	maxInstances = 64
	maxFindings  = 1024
	maxText      = 4000
)

// Validate checks what the leader relies on before it acts on a report: whose it is, that every alert is one of the kinds of this feature and about an instance of the
// reporting server, and that nothing is out of size. A report that fails is refused whole.
func (s Snapshot) Validate(peer string) error {
	if s.Server == "" || s.Server != peer {
		return errors.New("a server reports about itself only")
	}
	if len(s.Instances) > maxInstances || len(s.Findings) > maxFindings || len(s.Restarts) > maxInstances || len(s.Unread) > maxInstances {
		return errors.New("the report is too large")
	}
	known := map[string]bool{}
	for _, k := range Kinds {
		known[k] = true
	}
	mine := map[string]bool{}
	for _, id := range s.Instances {
		mine[SubjectOf(s.Server, id)] = true
	}
	for _, f := range s.Findings {
		switch {
		case !known[f.Kind]:
			return fmt.Errorf("%q is not a kind of alert of the archive", f.Kind)
		case f.Severity != "info" && f.Severity != "warning" && f.Severity != "critical":
			return fmt.Errorf("%q is not a severity", f.Severity)
		case !mine[f.Subject]:
			return fmt.Errorf("the subject %q is not an instance of %s", f.Subject, s.Server)
		case len(f.Message) > maxText:
			return errors.New("an alert text is too long")
		}
	}
	for _, r := range s.Restarts {
		if !containsInt(s.Instances, r.Instance) || len(r.Pending) > maxInstances || (r.Role != instance.RolePrimary && r.Role != instance.RoleStandby) {
			return errors.New("a restart reading is not about an instance of the server")
		}
		if r.BehindSegments < 0 || r.LastSuccessUnix < 0 {
			return errors.New("the numbers of the archive of an instance are not negative")
		}
		for _, p := range r.Pending {
			if p == "" || len(p) > 128 || strings.ContainsAny(p, "\r\n") {
				return errors.New("the name of a setting is not valid")
			}
		}
	}
	for _, id := range s.Unread {
		if !containsInt(s.Instances, id) {
			return errors.New("an unread instance is not an instance of the server")
		}
	}
	return nil
}

func containsInt(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// Items converts the restart readings of a snapshot to the items of the card.
func (s Snapshot) Items() []restartcard.Item {
	out := make([]restartcard.Item, 0, len(s.Restarts))
	for _, r := range s.Restarts {
		out = append(out, restartcard.Item{ServerID: s.Server, Instance: r.Instance, Group: r.Group, Role: r.Role, ArchivePending: r.ArchivePending, Pending: append([]string{}, r.Pending...),
			BehindSegments: r.BehindSegments, LastSuccessUnix: r.LastSuccessUnix})
	}
	return out
}

// Receiver is the leader's side: it applies the report of a server.
type Receiver struct {
	// Alerts is the alert table of the system database.
	Alerts partsched.Alerts
	// Save keeps the restart readings of a server (the cluster setting that the overview reads).
	Save func(ctx context.Context, server string, at time.Time, items []restartcard.Item) error
	Now  func() time.Time
}

// Apply raises and clears the alerts as the report says and keeps the restart readings. The report was validated.
func (r *Receiver) Apply(ctx context.Context, s Snapshot) error {
	rep := Report{Unread: s.Unread}
	for _, f := range s.Findings {
		rep.Findings = append(rep.Findings, Finding{Kind: f.Kind, Severity: f.Severity, Subject: f.Subject, Message: f.Message})
	}
	err := Publish(ctx, r.Alerts, s.Server, s.Instances, rep)
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	if r.Save != nil {
		if serr := r.Save(ctx, s.Server, now().UTC(), s.Items()); serr != nil && err == nil {
			err = serr
		}
	}
	return err
}

// HandleCall answers CallReport: peer is the verified server id of the caller.
func (r *Receiver) HandleCall(ctx context.Context, peer string, body []byte) (any, error) {
	var s Snapshot
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, &internalapi.CallError{Status: http.StatusBadRequest, Code: "bad_request", Message: "the report is not valid"}
	}
	if err := s.Validate(peer); err != nil {
		return nil, &internalapi.CallError{Status: http.StatusBadRequest, Code: "bad_request", Message: err.Error()}
	}
	if err := r.Apply(ctx, s); err != nil {
		return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "report_failed", Message: "the report could not be recorded"}
	}
	return map[string]any{}, nil
}
