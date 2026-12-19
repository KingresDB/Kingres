// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package ledgernotary is the side of the notary (kingres-notary, design phase8-multinode-ledger.md 5.2, 23 and 26) that lives in kingresd: the
// supervision of the validator process, the client of its local API, and the submitter that sends the signed aggregate checkpoints to it from the
// manager leader and keeps the registration proof it gets back for the publication.
//
// What this package does not do, on purpose: it imports no consensus code (the notary is its own module and binary, so that CometBFT stays out of
// kingresd), it decides nothing about a checkpoint (the registry of the notary does, with the code of the witness), and it trusts nothing the notary
// answers beyond what it needs to act: a proof is stored and served as received, and an auditor checks it against the validator set he pinned.
package ledgernotary

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits on what is read from the notary.
const (
	maxAnswer = 2 << 20
	// MaxProof is the largest proof that is stored: the rows of the table allow 1 MiB.
	MaxProof = 1 << 20
)

// ErrNotYet is a proof that the notary cannot build yet (the log is not registered at the size asked for, or no block has passed since).
var ErrNotYet = errors.New("ledgernotary: the notary has no proof for this yet")

// NodeStatus is the answer of GET /v1/status.
type NodeStatus struct {
	ChainID          string `json:"chain_id"`
	NodeID           string `json:"node_id"`
	Height           int64  `json:"height"`
	AppHash          string `json:"app_hash"`
	CatchingUp       bool   `json:"catching_up"`
	ValidatorAddress string `json:"validator_address"`
	VotingPower      int64  `json:"voting_power"`
	AppHeight        int64  `json:"app_height"`
}

// RegisteredLog is one entry of GET /v1/logs.
type RegisteredLog struct {
	Origin       string `json:"origin"`
	Size         uint64 `json:"size"`
	Root         string `json:"root"`
	Epoch        int    `json:"epoch"`
	Height       int64  `json:"height"`
	Closed       bool   `json:"closed"`
	Equivocating bool   `json:"equivocating"`
	Refusals     int    `json:"refusals"`
	// what the closing of the log recorded (a closed log only): its successor and the head the closing statement named
	Successor  string `json:"successor"`
	ClosedSize uint64 `json:"closed_size"`
	ClosedRoot string `json:"closed_root"`
}

// TxResult is what the notary answered to a transaction.
type TxResult struct {
	Code   int    `json:"code"`
	Log    string `json:"log"`
	Data   string `json:"data"`
	Noop   bool   `json:"noop"`
	Height int64  `json:"height"`
}

// OK says whether the transaction was accepted (or was an idempotent repeat).
func (r TxResult) OK() bool { return r.Code == 0 }

// Client is the client of the local API of one notary node.
type Client struct {
	// Base is the address of the API, "http://127.0.0.1:26658" (no path).
	Base string
	HTTP *http.Client
}

// CheckBase validates the address of an API: http or https, a host and a port, no user, path, query or fragment.
func CheckBase(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.Port() == "" {
		return "", errors.New("the notary API address must be http://HOST:PORT")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("the notary API address must start with http:// or https://")
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", errors.New("the notary API address has no user, path, query or fragment")
	}
	if u.Scheme == "http" && !loopbackHost(u.Hostname()) {
		return "", errors.New("the notary API has no authentication: http is for a loopback address only (127.0.0.1, ::1, localhost); another host needs https")
	}
	return u.Scheme + "://" + u.Host, nil
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	// no redirect: the notary API answers where it is, and a redirect is a different service
	return &http.Client{Timeout: 100 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (c *Client) do(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.Base, "/")+path, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if len(b) > maxAnswer {
		return resp.StatusCode, nil, errors.New("the notary answered more than 2 MiB")
	}
	return resp.StatusCode, b, nil
}

func apiError(code int, b []byte) error {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && e.Error != "" {
		return fmt.Errorf("the notary answered %d: %s", code, clip(e.Error, 200))
	}
	return fmt.Errorf("the notary answered %d", code)
}

func clip(s string, n int) string {
	if len(s) > n {
		// cut on a rune boundary: the limit stays in bytes, a character is not split
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		return s[:n] + "..."
	}
	return s
}

// Status reads the status of the node.
func (c *Client) Status(ctx context.Context) (NodeStatus, error) {
	code, b, err := c.do(ctx, http.MethodGet, "/v1/status", nil)
	if err != nil {
		return NodeStatus{}, err
	}
	if code != http.StatusOK {
		return NodeStatus{}, apiError(code, b)
	}
	var st NodeStatus
	if err := json.Unmarshal(b, &st); err != nil {
		return NodeStatus{}, errors.New("the status of the notary is not JSON")
	}
	return st, nil
}

// Logs lists the registered logs.
func (c *Client) Logs(ctx context.Context) ([]RegisteredLog, error) {
	code, b, err := c.do(ctx, http.MethodGet, "/v1/logs", nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, apiError(code, b)
	}
	var out []RegisteredLog
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, errors.New("the list of logs of the notary is not JSON")
	}
	return out, nil
}

// Proof asks for the registration proof of a log, waiting up to wait for a log that is not yet registered at minSize. The proof is returned as
// the notary wrote it: it is JSON, at most MaxProof bytes.
func (c *Client) Proof(ctx context.Context, origin string, minSize uint64, wait time.Duration) ([]byte, error) {
	q := url.Values{"origin": {origin}, "min_size": {strconv.FormatUint(minSize, 10)}}
	if wait > 0 {
		q.Set("wait", wait.String())
	}
	code, b, err := c.do(ctx, http.MethodGet, "/v1/proof?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	switch code {
	case http.StatusOK:
		if len(b) > MaxProof || !json.Valid(b) {
			return nil, errors.New("the proof of the notary is not JSON of at most 1 MiB")
		}
		return b, nil
	case http.StatusNotFound:
		return nil, ErrNotYet
	}
	return nil, apiError(code, b)
}

// Submit sends a transaction; the notary answers when it is in a block. A refusal of the registry (422) is a result with its code, not an error.
func (c *Client) Submit(ctx context.Context, tx []byte) (TxResult, error) {
	code, b, err := c.do(ctx, http.MethodPost, "/v1/tx", tx)
	if err != nil {
		return TxResult{}, err
	}
	switch code {
	case http.StatusOK, http.StatusUnprocessableEntity:
		var r TxResult
		if err := json.Unmarshal(b, &r); err != nil {
			return TxResult{}, errors.New("the answer to a transaction is not JSON")
		}
		if code == http.StatusUnprocessableEntity && r.Code == 0 {
			r.Code = http.StatusUnprocessableEntity
		}
		r.Log = clip(r.Log, 300)
		return r, nil
	}
	return TxResult{}, apiError(code, b)
}

// submitTx is the transaction of a submission with the spelling the notary accepts: its fields in this order, no spaces, no extra fields
// (the notary refuses any other spelling so that one valid note cannot be replayed under other bytes). A test pins the bytes.
type submitTx struct {
	V     int      `json:"v"`
	Kind  string   `json:"kind"`
	Old   uint64   `json:"old,omitempty"`
	Proof []string `json:"proof,omitempty"`
	Note  string   `json:"note,omitempty"`
}

// SubmitTx builds the transaction that moves the registered head from the size old to the checkpoint in note, with the consistency proof between them.
func SubmitTx(old uint64, proof [][32]byte, note []byte) []byte {
	t := submitTx{V: 1, Kind: "submit", Old: old, Note: base64.StdEncoding.EncodeToString(note)}
	for _, h := range proof {
		t.Proof = append(t.Proof, base64.StdEncoding.EncodeToString(h[:]))
	}
	b, _ := json.Marshal(t) //nolint:errchkjson // fixed types
	return b
}

// loopbackHost says whether a host of a URL is the loopback interface of this machine.
func loopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	a, err := netip.ParseAddr(h)
	return err == nil && a.IsLoopback()
}
