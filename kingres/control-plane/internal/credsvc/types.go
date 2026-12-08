// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package credsvc is the cluster side of the shared credential store of 0.4.0 (design credential-store-040.md, ADR 0067): the records of the system database, the
// leader-only push of a secret to the servers of its audience, the two-phase rotation (stage, check, activate), the tombstone of a deletion, the refusal to delete a
// secret that an owner still references, the reconcile of the servers against the records, the wipe of a removed server and the alerts. The sealed files of one
// server are internal/secretstore; this package never holds a value longer than one call and never writes one anywhere but into that store.
//
// The owners of a secret (the backup repositories of phase 22, the transfer connections of phase 24, the access rules of phase 16) keep their own write-only calls,
// so that the owner record and the binding are checked by the code that understands them; they call Stage, Rotate or Activate here and Local.Open to use a secret.
package credsvc

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// Record is what the leader keeps of a secret in the system database (table kingres_cp.secret_ref): ids, kinds, generations, the digest of the binding and random
// version tokens. No value, no sealed value and no number derived from a value (design section 4, R-M1).
type Record struct {
	ID        string
	Kind      secretstore.Kind
	OwnerKind string
	OwnerID   string
	Audience  secretstore.Audience
	// ActiveGen is the generation that users read; StagedGen the one that waits for the activation; MaxGen the highest generation that was ever written, so that
	// a generation is never used twice, not even by a stage that failed half way.
	ActiveGen, StagedGen, MaxGen int64
	BindingDigest                string
	ActiveToken, StagedToken     string
	UpdatedAt                    time.Time
	UpdatedBy                    string
	LastUsedAt                   time.Time
	// Deleted marks a tombstoned secret; TombstoneGen is the generation of the tombstone (above every generation that existed).
	Deleted      bool
	TombstoneGen int64
	// Version is the version of the row that was read; Put writes only when it is still the stored one and raises it.
	Version int64
}

// RecordStore is the record table. The leader writes it; every server may read it (7.2 (d)).
type RecordStore interface {
	Get(ctx context.Context, id string) (Record, bool, error)
	// Put writes a record that was read at r.Version (0: a new one) and raises r.Version; ErrConflict when another writer was first.
	Put(ctx context.Context, r *Record) error
	// Touch brings last_used_at up without touching anything else and without a version check.
	Touch(ctx context.Context, id string, at time.Time) error
	List(ctx context.Context) ([]Record, error)
}

// RecordReader is the read side that a receiving server uses to check a pushed binding against the record when the system database is reachable.
type RecordReader interface {
	Get(ctx context.Context, id string) (Record, bool, error)
}

// WireSecret is one value on the wire between two servers. It prints as [redacted]; its JSON form is the base64 text of the bytes (the one place where a value is
// serialised, in the body of a leader-to-server call that is never logged).
type WireSecret []byte

// String, GoString and Format hide the value.
// MarshalJSON never writes the value: a PutWire that is marshalled by accident (a log call, a debug dump) holds no secret. The body of a call is made by
// PutWire.Wire.
func (WireSecret) MarshalJSON() ([]byte, error) { return []byte(`"[redacted]"`), nil }
func (WireSecret) String() string               { return "[redacted]" }
func (WireSecret) GoString() string             { return "[redacted]" }
func (WireSecret) Format(f fmt.State, _ rune)   { _, _ = f.Write([]byte("[redacted]")) }
func (w WireSecret) secret() secretstore.Secret { return secretstore.NewSecret(w) }

// PutWire is a slot as it travels from the leader to a server of the audience.
type PutWire struct {
	ID      string                `json:"id"`
	Kind    secretstore.Kind      `json:"kind"`
	Slot    string                `json:"slot"`
	Gen     int64                 `json:"gen"`
	Binding string                `json:"binding"`
	Fields  map[string]WireSecret `json:"fields"`
	Token   string                `json:"token"`
}

// RawPut is the body of the internal call: the one place where the value is serialised (base64). It is made by PutWire.Wire, only for the transport.
type RawPut struct {
	ID      string            `json:"id"`
	Kind    secretstore.Kind  `json:"kind"`
	Slot    string            `json:"slot"`
	Gen     int64             `json:"gen"`
	Binding string            `json:"binding"`
	Fields  map[string][]byte `json:"fields"`
	Token   string            `json:"token"`
}

// Wire returns the body of the call. The caller wipes the PutWire after the call.
func (w PutWire) Wire() RawPut {
	f := make(map[string][]byte, len(w.Fields))
	for n, v := range w.Fields {
		f[n] = []byte(v)
	}
	return RawPut{ID: w.ID, Kind: w.Kind, Slot: w.Slot, Gen: w.Gen, Binding: w.Binding, Fields: f, Token: w.Token}
}

// String and GoString print no value.
func (w PutWire) String() string {
	return fmt.Sprintf("slot %s %s %s generation %d", w.ID, w.Kind, w.Slot, w.Gen)
}

// GoString prints no value.
func (w PutWire) GoString() string { return w.String() }

// Ack is the answer of a server to a put: its generation and the token, never a value.
type Ack struct {
	ServerID string `json:"serverId"`
	Gen      int64  `json:"gen"`
	Token    string `json:"token"`
}

// ServerReport is what a server tells the leader: the state of each secret it holds, the secrets whose use was refused by the binding check since the last report,
// and what the check of its surroundings found. No value.
type ServerReport struct {
	ServerID   string                `json:"serverId"`
	Reports    []secretstore.Report  `json:"reports"`
	Mismatches []string              `json:"mismatches,omitempty"`
	Findings   []secretstore.Finding `json:"findings,omitempty"`
	KeyError   string                `json:"keyError,omitempty"`
}

// Node is one server's store as the leader sees it. The local server and a remote one answer the same calls.
type Node interface {
	Put(ctx context.Context, w PutWire) (Ack, error)
	Promote(ctx context.Context, id string, gen int64) error
	Discard(ctx context.Context, id string, gen int64) error
	Delete(ctx context.Context, id string, gen int64) error
	Forget(ctx context.Context, id string) error
	Wipe(ctx context.Context) error
	Report(ctx context.Context) (ServerReport, error)
}

// Peers returns the Node of a server by id.
type Peers interface {
	Node(server string) Node
}

// Servers are the servers of the cluster as the leader sees them now.
type Servers struct {
	All      []string
	MapGroup []string
}

// Directory lists the servers; the first call of a service that needs it asks it.
type Directory interface {
	Servers(ctx context.Context) (Servers, error)
}

// AudienceServers are the servers that hold a secret of the audience (design 7.3).
func (s Servers) AudienceServers(a secretstore.Audience) []string {
	if a == secretstore.AudienceMapGroup {
		return append([]string(nil), s.MapGroup...)
	}
	return append([]string(nil), s.All...)
}

// OwnerRef names the record that references a secret: a repository, a connection, a rule.
type OwnerRef struct {
	Kind string
	ID   string
}

// Owners is what the owners of the secrets provide (the repositories of phase 22, the connections of phase 24, the rules of phase 16). It is the seam that the
// phases fill in.
type Owners interface {
	// Binding is the binding that the owner record carries for a secret of the kind, and an error when the owner does not exist or cannot hold such a secret. A
	// stage whose binding differs from it is refused: a secret is written only for the place that its owner names (design R-C1, 7.2).
	Binding(ctx context.Context, owner OwnerRef, kind secretstore.Kind) (secretstore.Binding, error)
	// References lists the owner records that reference the secret (a repository, a connection, a rule), and for a connection an object of a transfer that is
	// left on the target (design 8.2). A secret that is referenced is not deleted.
	References(ctx context.Context, secretID string) ([]OwnerRef, error)
}

// Errors of the service. The texts are fixed and never repeat a value.
var (
	ErrKindUnavailable   = secretstore.ErrKindUnavailable
	ErrNotFound          = errors.New("credsvc: no such secret")
	ErrDeleted           = errors.New("credsvc: the secret was deleted; a new secret has a new id")
	ErrBindingChange     = errors.New("credsvc: a secret never changes its binding or its kind; make a new secret")
	ErrOwnerBinding      = errors.New("credsvc: the binding is not the binding of the owner record")
	ErrNothingStaged     = errors.New("credsvc: no staged generation of that number")
	ErrNoOwners          = errors.New("credsvc: no owner records are registered for this kind")
	ErrNoRecord          = errors.New("credsvc: no record of this secret in the system database")
	ErrNotInAudience     = errors.New("credsvc: this server is not in the audience of the kind")
	ErrBindingNotRecord  = errors.New("credsvc: the binding is not the binding of the record")
	ErrCheckFailed       = errors.New("credsvc: the check of the new value failed; the old value stays in force")
	ErrNothingToActivate = errors.New("credsvc: nothing is staged")
	ErrConflict          = errors.New("credsvc: the record was changed by another writer")
	ErrOwnerChange       = errors.New("credsvc: the secret belongs to another owner record")
	ErrRecordsUnreadable = errors.New("credsvc: the record cannot be read, so the push is refused")
	// ErrRecordsNotHosted is the answer of a record reader on a server whose instance has no copy of the system database (a server without an instance of the map group):
	// the record cannot be read there by design, so the other checks stand; any other failure to read the record is ErrRecordsUnreadable.
	ErrRecordsNotHosted = errors.New("credsvc: this server has no copy of the system database")
	ErrBadToken         = errors.New("credsvc: the version token is not valid")
)

// ServersError is a call that needs servers that did not answer or are not level; Servers names them (design 8.1 step 1: a server that cannot be reached blocks and is
// named).
type ServersError struct {
	Op      string
	Servers []string
	// Why says, for a server of Servers, what it answered (a fixed word or the code of its refusal, never a value); a server that is only not level has no entry.
	Why map[string]string
}

// Reason is the answer of a blocking server, or "" when it is not known.
func (e *ServersError) Reason(server string) string { return e.Why[server] }

func (e *ServersError) Error() string {
	return fmt.Sprintf("credsvc: %s is blocked by the servers %s", e.Op, strings.Join(e.Servers, ", "))
}

// ReferencedError is a delete that an owner still references.
type ReferencedError struct{ Owners []OwnerRef }

func (e *ReferencedError) Error() string {
	var s []string
	for _, o := range e.Owners {
		s = append(s, o.Kind+":"+o.ID)
	}
	sort.Strings(s)
	return "credsvc: the secret is still referenced by " + strings.Join(s, ", ")
}

// The numbers under which the calls of the store are fenced when they are not a step of a task run: the reconcile loop of the leader, and the calls of the REST
// operations and of the owners outside a task (discard, a stage that an owner makes in a request). The epoch is the term of the scheduler. The task ids of the
// engine count up from 1 and never reach them.
const (
	ReconcileFenceTask int64 = 1 << 40
	OpFenceTask        int64 = 1 << 41
)

// The alert kinds of the store (design 9.4) and the audit actions (design 9.1).
const (
	AlertSecretMissing         = "secretMissing"
	AlertSecretBehind          = "secretBehind"
	AlertSecretUnreadable      = "secretUnreadable"
	AlertSecretBindingMismatch = "secretBindingMismatch"
	AlertSecretReadableByRole  = "secretReadableByDbRole"
	AlertSecretRotationDue     = "secretRotationDue"
	AlertSecretKeyLocation     = "secretKeyLocationWarning"
)

// AlertKinds lists the kinds that Reconcile owns and clears; secretRotationDue is not among them (it stays until the administrator confirms).
func AlertKinds() []string {
	return []string{AlertSecretMissing, AlertSecretBehind, AlertSecretUnreadable, AlertSecretBindingMismatch, AlertSecretKeyLocation, AlertSecretReadableByRole, AlertSurroundings}
}

// The audit actions of the store (design 9.1). Every event carries the id, the kind, the owner, the generation, the servers, the actor and a result code; never a
// value or a number derived from one.
const (
	ActionStage       = "secret.stage"
	ActionActivate    = "secret.activate"
	ActionDiscard     = "secret.discard"
	ActionDelete      = "secret.delete"
	ActionRekey       = "secret.rekey"
	ActionUse         = "secret.use"
	ActionUnreadable  = "secret.unreadable"
	ActionMismatch    = "secret.bindingMismatch"
	ActionPushRefused = "secret.pushRefused"
)

// Event is one audit record of the store.
type Event struct {
	Action  string
	ID      string
	Kind    secretstore.Kind
	Owner   OwnerRef
	Gen     int64
	Servers []string
	Actor   string
	Result  string
	TaskID  int64
	IDs     []string // secret.use: the ids that one task opened
	Detail  string   // a fixed code, never a value
}
