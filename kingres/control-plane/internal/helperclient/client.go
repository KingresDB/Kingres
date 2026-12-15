// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package helperclient is the client of the root-owned upgrade helper (phase 19, ADR 0038): one connection to the Unix socket is one request and one answer, a frame is a 4
// byte big-endian length and that many bytes of JSON, and the package files go as open file descriptors in the same message as the first bytes (SCM_RIGHTS), one for each
// name of Files, in the same order. kingresd runs as an unprivileged user; this client is how it asks the helper to verify and install. The wire is the one of
// kingres/verifier/internal/upgrade (wire_linux.go); a cross check of the two is part of the container tests (H1).
package helperclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// DefaultSocket is where the socket unit of the helper listens.
const DefaultSocket = "/run/kingres-upgrade/helper.sock"

// Limits of the wire.
const (
	MaxFrame = 256 << 10
	// MaxFiles is the most descriptors of one request: a set of eight and, for a verify, the manifest.
	MaxFiles = 9
)

// The operations.
const (
	OpVerify    = "verify"
	OpInstall   = "install"
	OpStatus    = "status"
	OpKeyAdd    = "key-add"
	OpKeyRetire = "key-retire"
)

// Codes of the helper that the control plane acts on (the full list is in the helper).
const (
	CodeOK      = "ok"
	CodeBusy    = "E_BUSY"
	CodeTimeout = "E_TIMEOUT"
	CodeHash    = "E_HASH"
)

// SignedSums is a sums file and its signed note.
type SignedSums struct {
	Sums []byte `json:"sums"`
	Note []byte `json:"note"`
}

// Request is what the unprivileged service sends. The field names are the names of the helper.
type Request struct {
	Op         string   `json:"op"`
	RequestKey string   `json:"request_key,omitempty"`
	Files      []string `json:"files,omitempty"`
	Sums       []byte   `json:"sums,omitempty"`
	Note       []byte   `json:"note,omitempty"`
	// More are further signed sums files (the parts of the checksums of a release of 0.5.0 or later), each verified by the helper on its own.
	More        []SignedSums `json:"more,omitempty"`
	Key         string       `json:"key,omitempty"`
	Endorsement []byte       `json:"endorsement,omitempty"`
	Statement   []byte       `json:"statement,omitempty"`
	Fingerprint string       `json:"fingerprint,omitempty"`
	// Check, on a verify only: the helper also has the package manager check the set (the dependency check and the dry run) on a private copy; nothing is installed.
	Check bool `json:"check,omitempty"`
}

// KeyInfo is one key of the set of a server, as the helper reports it.
type KeyInfo struct {
	Fingerprint string `json:"fingerprint"`
	Source      string `json:"source"`
	How         string `json:"how,omitempty"`
	EndorsedBy  string `json:"endorsed_by,omitempty"`
	Retired     bool   `json:"retired"`
	// KeyString is the key itself. Only a server that runs from the image fills it, from its key file (ADR 0083); a helper does not.
	KeyString string `json:"key_string,omitempty"`
}

// Response is the answer.
type Response struct {
	OK        bool      `json:"ok"`
	Code      string    `json:"code"`
	Message   string    `json:"message"`
	Helper    string    `json:"helper,omitempty"`
	Installed string    `json:"installed,omitempty"`
	Candidate string    `json:"candidate,omitempty"`
	State     string    `json:"state,omitempty"`
	Keys      []KeyInfo `json:"keys,omitempty"`
	Strays    []string  `json:"strays,omitempty"`
	Output    string    `json:"output,omitempty"`
	SignedBy  []string  `json:"signed_by,omitempty"`
}

// Error is a refusal of the helper: the code and the fixed message it gave. Server is the id of the server, for the messages of the task.
type Error struct {
	Server  string
	Code    string
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("the helper of server %s refused (%s): %s", e.Server, e.Code, e.Message)
}

// ErrUnsupported is what a platform without Unix sockets and descriptor passing answers.
var ErrUnsupported = errors.New("the upgrade helper is reached over a Unix socket on Linux only")

// Client talks to the helper of this server.
type Client struct {
	// Socket is the path of the socket; empty is DefaultSocket.
	Socket string
	// Timeout bounds one call (an install takes long: the caller gives the time it can wait; default 30 minutes).
	Timeout time.Duration
	// Server is the id of this server, for the errors.
	Server string
}

func (c *Client) socket() string {
	if c.Socket != "" {
		return c.Socket
	}
	return DefaultSocket
}

func (c *Client) timeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return 30 * time.Minute
}

// Do sends a request with its descriptors and returns the answer. A refusal of the helper (ok false) is returned as the answer and as an *Error, so that a caller can read
// both; a transport failure is an error without an answer. The files are not closed: they belong to the caller.
func (c *Client) Do(ctx context.Context, req Request, files []*os.File) (*Response, error) {
	if len(files) > MaxFiles || len(files) != len(req.Files) {
		return nil, errors.New("a request carries one file descriptor for each name of its files, at most nine")
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 || len(body) > MaxFrame {
		return nil, fmt.Errorf("the request is %d bytes, the limit is %d", len(body), MaxFrame)
	}
	resp, err := c.exchange(ctx, body, files)
	if err != nil {
		return nil, err
	}
	var r Response
	if err := json.Unmarshal(resp, &r); err != nil {
		return nil, fmt.Errorf("the answer of the helper does not read: %w", err)
	}
	if !r.OK {
		return &r, &Error{Server: c.Server, Code: r.Code, Message: r.Message}
	}
	return &r, nil
}

// Status asks for the installed packages, the key set and, when requestKey is given, the state of an install request key.
func (c *Client) Status(ctx context.Context, requestKey string) (*Response, error) {
	return c.Do(ctx, Request{Op: OpStatus, RequestKey: requestKey}, nil)
}

// Verify asks the helper to check the files against the signed sums without installing. names and files are the set (and, last, the manifest).
func (c *Client) Verify(ctx context.Context, names []string, files []*os.File, sums, note []byte, more ...SignedSums) (*Response, error) {
	return c.Do(ctx, Request{Op: OpVerify, Files: names, Sums: sums, Note: note, More: more}, files)
}

// Check is Verify that also has the package manager check the set (the dependency check and the dry run): E_DEPENDENCIES when it would not install it.
func (c *Client) Check(ctx context.Context, names []string, files []*os.File, sums, note []byte, more ...SignedSums) (*Response, error) {
	return c.Do(ctx, Request{Op: OpVerify, Files: names, Sums: sums, Note: note, More: more, Check: true}, files)
}

// Install asks the helper to install the set under the request key.
func (c *Client) Install(ctx context.Context, requestKey string, names []string, files []*os.File, sums, note []byte, more ...SignedSums) (*Response, error) {
	return c.Do(ctx, Request{Op: OpInstall, RequestKey: requestKey, Files: names, Sums: sums, Note: note, More: more}, files)
}
