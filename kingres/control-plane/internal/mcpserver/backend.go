// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package mcpserver

import (
	"context"
	_ "embed" // the catalog
	"encoding/json"
	"fmt"
	"net/url"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/mcpcatalog"
)

//go:embed catalog.json.gz
var catalogGz []byte

var (
	catalogOnce sync.Once
	catalog     *mcpcatalog.Catalog
	catalogErr  error
)

// Catalog returns the embedded catalog of the operations.
func Catalog() (*mcpcatalog.Catalog, error) {
	catalogOnce.Do(func() { catalog, catalogErr = mcpcatalog.Load(catalogGz) })
	return catalog, catalogErr
}

// Request is one REST call.
type Request struct {
	Path  map[string]string
	Query url.Values
	// Body is a JSON value, or nil for no body.
	Body any
}

// Answer is the answer of success (2xx) of a call.
type Answer struct {
	Status      int
	ContentType string
	// Location is the Location header (the task of a 202).
	Location string
	Body     []byte
}

// CallError is an answer that is not a success: a problem document of the server.
type CallError struct {
	Status int
	// Problem is the problem document as received (RFC 9457), or nil.
	Problem json.RawMessage
	// Message is a short text of the error.
	Message string
}

func (e *CallError) Error() string {
	return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
}

// Backend makes the REST calls. kingres-cli gives its own client, which holds the
// token and checks every call against the contract.
type Backend interface {
	Call(ctx context.Context, operationID string, r Request) (*Answer, error)
}

// transientTaskCall tells whether a failed read of a task is an answer the server leaves by itself (503 of "cannot serve now": the instance that
// hosts the system database is stopped or restarting, a failover is running). The same set as the --wait follower of kingres-cli (cli.transientTaskRead).
func transientTaskCall(ce *CallError) bool {
	if ce == nil || ce.Status != 503 {
		return false
	}
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(ce.Problem, &p)
	switch p.Code {
	case "system_database_stopped", "leader_unavailable", "map_group_unavailable", "quorum_unavailable", "service_unavailable":
		return true
	}
	return false
}
