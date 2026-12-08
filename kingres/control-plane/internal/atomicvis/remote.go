// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// The transport between servers. A node that another server runs is reached by an internal call to that server (the way the ledger reads reach the groups), which
// opens the local connection and runs the same SQL (PGExt). Remote is the Ext that makes the call; Agent answers it. The set of operations is closed: the body names one
// of the methods of Ext and nothing else.

// CallPath is the path of the internal call (with the method "POST"); its policy is LeaderOnly.
const CallPath = "/atomicvis/call"

// CallKey is the key of the call in the table of the internal API.
const CallKey = "POST " + CallPath

// The operations of the call, one per method of Ext.
const (
	OpStatus          = "status"
	OpMetrics         = "metrics"
	OpPrepared        = "prepared"
	OpSetMode         = "setMode"
	OpSetWindowAction = "setWindowAction"
	OpSetKill         = "setKill"
	OpSetGroupReady   = "setGroupReady"
	OpPushCluster     = "pushCluster"
)

// Request is the body of the call.
type Request struct {
	Op       string `json:"op"`
	Node     Node   `json:"node"`
	Database string `json:"database,omitempty"`
	Mode     string `json:"mode,omitempty"`
	Scope    string `json:"scope,omitempty"`
	Action   string `json:"action,omitempty"`
	MinAgeMs int64  `json:"minAgeMs,omitempty"`
	On       bool   `json:"on,omitempty"`
	Ready    bool   `json:"ready,omitempty"`
	Note     string `json:"note,omitempty"`
	Hash     string `json:"hash,omitempty"`
	Version  int64  `json:"version,omitempty"`
}

// Response is the answer of the call.
type Response struct {
	Status   *NodeStatus  `json:"status,omitempty"`
	Metrics  []MetricRow  `json:"metrics,omitempty"`
	Prepared []PreparedTx `json:"prepared,omitempty"`
}

// ErrBadCall is the answer to a body that names no operation of the closed set or is not valid.
var ErrBadCall = errors.New("atomicvis: the call is not valid")

// Agent answers the call on the server that runs the node: it runs the operation on its local Ext.
type Agent struct {
	Ext Ext
	// Self is the server id of this server; a call about a node of another server is refused.
	Self string
}

// Handle runs one call; the body is raw JSON.
func (a *Agent) Handle(ctx context.Context, body []byte) (any, error) {
	var req Request
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadCall, err)
	}
	if a.Self == "" {
		return nil, fmt.Errorf("%w: this server has no name to check the node against", ErrBadCall)
	}
	if req.Node.Host != a.Self {
		return nil, fmt.Errorf("%w: the node is not run by this server", ErrBadCall)
	}
	n := req.Node
	switch req.Op {
	case OpStatus:
		st, err := a.Ext.Status(ctx, n, req.Database)
		return Response{Status: &st}, err
	case OpMetrics:
		rows, err := a.Ext.Metrics(ctx, n, req.Database)
		return Response{Metrics: rows}, err
	case OpPrepared:
		tx, err := a.Ext.Prepared(ctx, n, req.Database, time.Duration(req.MinAgeMs)*time.Millisecond)
		return Response{Prepared: tx}, err
	case OpSetMode:
		m, s := Mode(req.Mode), Scope(req.Scope)
		if !m.Valid() || !s.Valid() {
			return nil, fmt.Errorf("%w: mode or scope", ErrBadCall)
		}
		return Response{}, a.Ext.SetMode(ctx, n, req.Database, m, s)
	case OpSetWindowAction:
		ac := Action(req.Action)
		if !ac.Valid() {
			return nil, fmt.Errorf("%w: action", ErrBadCall)
		}
		return Response{}, a.Ext.SetWindowAction(ctx, n, ac)
	case OpSetKill:
		return Response{}, a.Ext.SetKill(ctx, n, req.On)
	case OpSetGroupReady:
		return Response{}, a.Ext.SetGroupReady(ctx, n, req.Database, req.Ready, req.Note)
	case OpPushCluster:
		return Response{}, a.Ext.PushCluster(ctx, n, req.Database, ClusterState{Ready: req.Ready, SettingsHash: req.Hash, CatalogVersion: req.Version, Note: req.Note})
	}
	return nil, fmt.Errorf("%w: unknown operation", ErrBadCall)
}

// Remote is the Ext that reaches every node: the nodes of this server through Local, the others through the internal call to their server.
type Remote struct {
	Self  string
	Local Ext
	// Call is the internal call to another server (method, path without /internal/v1, body, answer).
	Call func(ctx context.Context, server, method, path string, in, out any) error
}

func (r *Remote) do(ctx context.Context, req Request) (Response, error) {
	var out Response
	if r.Call == nil {
		return out, errors.New("this server cannot call other servers")
	}
	err := r.Call(ctx, req.Node.Host, "POST", CallPath, req, &out)
	return out, err
}

// Status implements Ext.
func (r *Remote) Status(ctx context.Context, n Node, db string) (NodeStatus, error) {
	if n.Host == r.Self {
		return r.Local.Status(ctx, n, db)
	}
	out, err := r.do(ctx, Request{Op: OpStatus, Node: n, Database: db})
	if err != nil {
		return NodeStatus{}, err
	}
	if out.Status == nil {
		return NodeStatus{}, errors.New("the answer holds no status")
	}
	return *out.Status, nil
}

// Metrics implements Ext.
func (r *Remote) Metrics(ctx context.Context, n Node, db string) ([]MetricRow, error) {
	if n.Host == r.Self {
		return r.Local.Metrics(ctx, n, db)
	}
	out, err := r.do(ctx, Request{Op: OpMetrics, Node: n, Database: db})
	return out.Metrics, err
}

// Prepared implements Ext.
func (r *Remote) Prepared(ctx context.Context, n Node, db string, minAge time.Duration) ([]PreparedTx, error) {
	if n.Host == r.Self {
		return r.Local.Prepared(ctx, n, db, minAge)
	}
	out, err := r.do(ctx, Request{Op: OpPrepared, Node: n, Database: db, MinAgeMs: minAge.Milliseconds()})
	return out.Prepared, err
}

// SetMode implements Ext.
func (r *Remote) SetMode(ctx context.Context, n Node, db string, mode Mode, scope Scope) error {
	if n.Host == r.Self {
		return r.Local.SetMode(ctx, n, db, mode, scope)
	}
	_, err := r.do(ctx, Request{Op: OpSetMode, Node: n, Database: db, Mode: string(mode), Scope: string(scope)})
	return err
}

// SetWindowAction implements Ext.
func (r *Remote) SetWindowAction(ctx context.Context, n Node, action Action) error {
	if n.Host == r.Self {
		return r.Local.SetWindowAction(ctx, n, action)
	}
	_, err := r.do(ctx, Request{Op: OpSetWindowAction, Node: n, Action: string(action)})
	return err
}

// SetKill implements Ext.
func (r *Remote) SetKill(ctx context.Context, n Node, on bool) error {
	if n.Host == r.Self {
		return r.Local.SetKill(ctx, n, on)
	}
	_, err := r.do(ctx, Request{Op: OpSetKill, Node: n, On: on})
	return err
}

// SetGroupReady implements Ext.
func (r *Remote) SetGroupReady(ctx context.Context, n Node, db string, ready bool, note string) error {
	if n.Host == r.Self {
		return r.Local.SetGroupReady(ctx, n, db, ready, note)
	}
	_, err := r.do(ctx, Request{Op: OpSetGroupReady, Node: n, Database: db, Ready: ready, Note: note})
	return err
}

// PushCluster implements Ext.
func (r *Remote) PushCluster(ctx context.Context, n Node, db string, c ClusterState) error {
	if n.Host == r.Self {
		return r.Local.PushCluster(ctx, n, db, c)
	}
	_, err := r.do(ctx, Request{Op: OpPushCluster, Node: n, Database: db, Ready: c.Ready, Hash: c.SettingsHash, Version: c.CatalogVersion, Note: c.Note})
	return err
}

var _ Ext = (*Remote)(nil)
