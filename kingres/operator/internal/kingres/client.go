// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package kingres

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/KingresDB/Kingres/kingres/operator/internal/formation"
)

// ErrNotAllowed is returned, before any request is made, for an operation that
// is not in the closed table (design K1).
var ErrNotAllowed = errors.New("the operation is not in the operator's closed table")

// MaxResponse is the largest answer the client reads.
const MaxResponse = 4 << 20

// Client is the REST client of kingresd (design 16.1, standard library only):
// TLS with the CA of the cluster and the name of the server, no redirects, a
// timeout, a limit on the answer, and only the operations of the closed table.
// It implements formation.Kingres.
type Client struct {
	// HTTP must not follow redirects; New sets that up.
	HTTP *http.Client
	// Port is the REST port, 8091.
	Port int
	// BaseURL maps a server id to the URL of its REST API; the default is
	// https://<id>:<port>. A test replaces it. The id is only ever one of the
	// derived names of the pods (Th11): there is no address in the resource.
	BaseURL func(id string) string

	expMu  sync.Mutex
	expiry map[string]time.Time
}

// New returns a client that verifies servers against caPEM.
func New(caPEM []byte, port int) (*Client, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("the CA certificate is not valid PEM")
	}
	return &Client{
		HTTP: &http.Client{
			Timeout:       30 * time.Second,
			Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		Port: port,
	}, nil
}

func (c *Client) base(id string) string {
	if c.BaseURL != nil {
		return c.BaseURL(id)
	}
	return "https://" + net.JoinHostPort(id, strconv.Itoa(c.Port))
}

// APIError is an answer with an error status. Its text never holds a request.
type APIError struct {
	Op     string
	Status int
	Code   string
	Detail string
	// Retry is the wait that a 429 asks for (the header Retry-After, in seconds); zero when
	// the answer names none.
	Retry time.Duration
}

// RetryAfter is the wait that the answer asks for (formation.RetryAfterer).
func (e *APIError) RetryAfter() time.Duration { return e.Retry }

// RateLimited says that the server limited the calls (429).
func (e *APIError) RateLimited() bool { return e.Status == http.StatusTooManyRequests }

// Unauthorized says that the server did not accept the credentials or the token (401), which
// is the only answer that lets the formation make the operator's account (formation.Rejected).
func (e *APIError) Unauthorized() bool { return e.Status == http.StatusUnauthorized }

func (e *APIError) Error() string {
	return fmt.Sprintf("%s: %d %s %s", e.Op, e.Status, e.Code, e.Detail)
}

// Is makes a 409 match formation.ErrConflict.
func (e *APIError) Is(target error) bool {
	return target == formation.ErrConflict && e.Status == http.StatusConflict
}

type reqOpts struct {
	bearer    string
	token     string // X-Setup-Token
	pinHeader string
}

// do makes one call of an allowed operation. body and out are JSON.
func (c *Client) do(ctx context.Context, op, method, id, path string, o reqOpts, body, out any) (http.Header, error) {
	if !IsAllowed(op) {
		return nil, fmt.Errorf("%s: %w", op, ErrNotAllowed)
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	u, err := url.Parse(c.base(id))
	if err != nil {
		return nil, err
	}
	p, q, _ := strings.Cut(path, "?")
	u.Path, u.RawQuery = "/api/v1"+p, q
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if o.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+o.bearer)
	}
	if o.token != "" {
		req.Header.Set("X-Setup-Token", o.token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		// The error of net/http holds the URL, which has no secret: the token is in a header.
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponse+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	if len(raw) > MaxResponse {
		return nil, fmt.Errorf("%s: the answer is larger than %d bytes", op, MaxResponse)
	}
	if resp.StatusCode >= 300 {
		ae := &APIError{Op: op, Status: resp.StatusCode}
		if resp.StatusCode == http.StatusTooManyRequests {
			if n, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && n > 0 {
				ae.Retry = time.Duration(n) * time.Second
			}
		}
		var p struct {
			Code   string `json:"code"`
			Title  string `json:"title"`
			Detail string `json:"detail"`
			Errors []struct {
				Field   string `json:"field"`
				Message string `json:"message"`
			} `json:"errors"`
		}
		if json.Unmarshal(raw, &p) == nil {
			ae.Code, ae.Detail = p.Code, p.Detail
			if ae.Detail == "" {
				ae.Detail = p.Title
			}
		}
		ae.Detail = clean(ae.Detail, 300)
		// A refused field is named, so that a log says which value to change (for example
		// /networkRules/0/address: has host bits set): at most three entries and 300 bytes.
		var fields []string
		for i, fe := range p.Errors {
			if i == 3 {
				break
			}
			fields = append(fields, clean(fe.Field+": "+fe.Message, 200))
		}
		if len(fields) > 0 {
			ae.Detail += " [" + clean(strings.Join(fields, "; "), 300) + "]"
		}
		return nil, ae
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return nil, fmt.Errorf("%s: the answer is not valid: %w", op, err)
		}
	}
	return resp.Header, nil
}

// NodeState reads GET /setup/state; with the setup token the answer carries
// internalFingerprint.
func (c *Client) NodeState(ctx context.Context, id, setupToken string) (formation.NodeState, error) {
	var o struct {
		State       string  `json:"state"`
		ClusterID   *string `json:"clusterId"`
		ServerID    *string `json:"serverId"`
		Fingerprint *string `json:"internalFingerprint"`
		SetupTask   *struct {
			State string `json:"state"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		} `json:"setupTask"`
	}
	if _, err := c.do(ctx, "getNodeState", http.MethodGet, id, "/setup/state", reqOpts{token: setupToken}, nil, &o); err != nil {
		return formation.NodeState{}, err
	}
	ns := formation.NodeState{State: o.State}
	if o.ClusterID != nil {
		ns.ClusterID = *o.ClusterID
	}
	if o.ServerID != nil {
		ns.ServerID = *o.ServerID
	}
	if o.Fingerprint != nil {
		ns.InternalFingerprint = *o.Fingerprint
	}
	if o.SetupTask != nil {
		ns.SetupTask = &formation.SetupTask{State: o.SetupTask.State}
		if o.SetupTask.Error != nil {
			ns.SetupTask.Error = o.SetupTask.Error.Message
		}
	}
	return ns, nil
}

// InitCluster calls POST /setup/init-cluster with the setup token.
func (c *Client) InitCluster(ctx context.Context, id, setupToken string, r formation.InitRequest) error {
	body := map[string]any{
		"clusterName":         r.ClusterName,
		"admin":               map[string]string{"username": r.AdminUser, "password": r.AdminPassword},
		"dataPaths":           map[string]string{"dataDirectory": r.DataDir},
		"memoryQuota":         map[string]int{"totalMegabytes": r.MemoryMB},
		"features":            map[string]bool{"sharding": r.Sharding, "ledger": r.Ledger},
		"defaultReplicaCount": r.Replicas,
	}
	if r.Durability != "" {
		body["defaultDurability"] = r.Durability
	}
	if len(r.NetworkRules) > 0 {
		rules := make([]map[string]any, 0, len(r.NetworkRules))
		for _, n := range r.NetworkRules {
			rule := map[string]any{"type": "hostssl", "databases": []string{"all"}, "users": []string{"all"}, "address": n.Source, "method": "scram-sha-256"}
			if n.Description != "" {
				rule["comment"] = n.Description
			}
			rules = append(rules, rule)
		}
		body["networkRules"] = rules
	}
	_, err := c.do(ctx, "initCluster", http.MethodPost, id, "/setup/init-cluster", reqOpts{token: setupToken}, body, nil)
	return err
}

// Login signs in and returns a bearer token (issueToken). The token is kept by
// the caller in memory only.
func (c *Client) Login(ctx context.Context, id, user, password string) (string, error) {
	var s struct {
		Token     *string `json:"token"`
		ExpiresAt *string `json:"expiresAt"`
	}
	_, err := c.do(ctx, "login", http.MethodPost, id, "/auth/login", reqOpts{},
		map[string]any{"username": user, "password": password, "issueToken": true}, &s)
	if err != nil {
		return "", err
	}
	if s.Token == nil || *s.Token == "" {
		return "", errors.New("login: the answer has no token")
	}
	if s.ExpiresAt != nil {
		if t, err := time.Parse(time.RFC3339, *s.ExpiresAt); err == nil {
			c.remember(*s.Token, t)
		}
	}
	return *s.Token, nil
}

// remember keeps the expiry of a token that Login returned (at most a few hundred are kept).
func (c *Client) remember(tok string, exp time.Time) {
	c.expMu.Lock()
	defer c.expMu.Unlock()
	if c.expiry == nil || len(c.expiry) > 512 {
		c.expiry = map[string]time.Time{}
	}
	c.expiry[tok] = exp
}

// TokenExpiry is the time at which a token that Login returned stops being valid, when the
// server said it.
func (c *Client) TokenExpiry(tok string) (time.Time, bool) {
	c.expMu.Lock()
	defer c.expMu.Unlock()
	t, ok := c.expiry[tok]
	return t, ok
}

// CreateRole makes a role that can log in, with its cluster roles when given.
func (c *Client) CreateRole(ctx context.Context, id, bearer, name, password string, clusterRoles []string) error {
	body := map[string]any{"name": name, "password": password, "canLogin": true}
	if len(clusterRoles) > 0 {
		// In the same call: kingresd refuses to grant a cluster role to a role it made a moment
		// before (PostgreSQL 16 and later make the creator a member of the new role, and the
		// grant would be a circle; found on a cluster, 2026-12-01).
		body["clusterRoles"] = clusterRoles
	}
	_, err := c.do(ctx, "createRole", http.MethodPost, id, "/roles", reqOpts{bearer: bearer}, body, nil)
	return err
}

// SetClusterRoles sets the cluster roles of a role.
func (c *Client) SetClusterRoles(ctx context.Context, id, bearer, name string, roles []string) error {
	_, err := c.do(ctx, "setRoleClusterRoles", http.MethodPut, id, "/roles/"+url.PathEscape(name)+"/cluster-roles",
		reqOpts{bearer: bearer}, map[string]any{"clusterRoles": roles}, nil)
	return err
}

// ListServers returns the ids of the servers of the catalog.
func (c *Client) ListServers(ctx context.Context, id, bearer string) ([]string, error) {
	var l struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if _, err := c.do(ctx, "listServers", http.MethodGet, id, "/servers", reqOpts{bearer: bearer}, nil, &l); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(l.Items))
	for _, s := range l.Items {
		ids = append(ids, s.ID)
	}
	return ids, nil
}

// AddServer adds a server with its setup token and the pin of its bootstrap
// certificate. A pin is always sent (no allowUnpinned); an empty pin is refused
// here as well as by the caller. It returns the id of the task.
func (c *Client) AddServer(ctx context.Context, id, bearer, address, setupToken, pin string) (int64, error) {
	if formation.NormalizePin(pin) == "" {
		return 0, errors.New("addServer: a pin of 64 hexadecimal characters is required")
	}
	var t struct {
		ID int64 `json:"id"`
	}
	_, err := c.do(ctx, "addServer", http.MethodPost, id, "/servers", reqOpts{bearer: bearer},
		map[string]any{"address": address, "setupToken": setupToken, "expectedFingerprint": pin}, &t)
	return t.ID, err
}

// Task reads a task: its state and, when it failed, the message.
func (c *Client) Task(ctx context.Context, id, bearer string, taskID int64) (string, string, error) {
	var t struct {
		State string `json:"state"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if _, err := c.do(ctx, "getTask", http.MethodGet, id, "/tasks/"+strconv.FormatInt(taskID, 10), reqOpts{bearer: bearer}, nil, &t); err != nil {
		return "", "", err
	}
	msg := ""
	if t.Error != nil {
		msg = t.Error.Message
	}
	return t.State, msg, nil
}

// SetAutoFailover sets the one setting of updateClusterSettings that the
// formation applies, and nothing else is ever sent in this body.
func (c *Client) SetAutoFailover(ctx context.Context, id, bearer string, enabled bool) error {
	_, err := c.do(ctx, "updateClusterSettings", http.MethodPatch, id, "/settings/cluster", reqOpts{bearer: bearer},
		map[string]any{"autoFailover": map[string]any{"enabled": enabled}}, nil)
	return err
}

// SetCaEscrow switches the CA key escrow on or off (never rotates it).
func (c *Client) SetCaEscrow(ctx context.Context, id, bearer string, enabled bool) error {
	_, err := c.do(ctx, "setCaEscrow", http.MethodPut, id, "/certificate-authority/escrow", reqOpts{bearer: bearer},
		map[string]any{"enabled": enabled}, nil)
	return err
}

var _ formation.Kingres = (*Client)(nil)

// ---------------------------------------------------------------------------
// formation.Observer: what the controller reads, and the drain.

// Servers lists the catalog with the status and the version of each server.
func (c *Client) Servers(ctx context.Context, id, bearer string) ([]formation.ServerInfo, error) {
	var l struct {
		Items []struct {
			ID            string  `json:"id"`
			Address       string  `json:"address"`
			Status        string  `json:"status"`
			Version       *string `json:"version"`
			ManagerLeader bool    `json:"isManagerLeader"`
		} `json:"items"`
	}
	if _, err := c.do(ctx, "listServers", http.MethodGet, id, "/servers", reqOpts{bearer: bearer}, nil, &l); err != nil {
		return nil, err
	}
	out := make([]formation.ServerInfo, 0, len(l.Items))
	for _, s := range l.Items {
		si := formation.ServerInfo{ID: s.ID, Address: s.Address, Status: s.Status, ManagerLeader: s.ManagerLeader}
		if s.Version != nil {
			si.Version = *s.Version
		}
		out = append(out, si)
	}
	return out, nil
}

// OpenAlerts counts the open alerts by severity. At most 5000 are read (10 pages of 500), so in an
// alert storm the counts are a lower bound: they are never zero when an alert is open, and
// health depends only on critical > 0, so the verdict is right; the number is not exact.
func (c *Client) OpenAlerts(ctx context.Context, id, bearer string) (critical, warning int, err error) {
	cursor := ""
	for page := 0; page < 10; page++ {
		q := "/alerts?state=open&limit=500"
		if cursor != "" {
			q += "&cursor=" + url.QueryEscape(cursor)
		}
		var p struct {
			Items []struct {
				Severity string `json:"severity"`
			} `json:"items"`
			Next *string `json:"nextCursor"`
		}
		if _, err := c.do(ctx, "listAlerts", http.MethodGet, id, q, reqOpts{bearer: bearer}, nil, &p); err != nil {
			return 0, 0, err
		}
		for _, a := range p.Items {
			switch a.Severity {
			case "critical":
				critical++
			case "warning":
				warning++
			}
		}
		if p.Next == nil || *p.Next == "" {
			break
		}
		cursor = *p.Next
	}
	return critical, warning, nil
}

// Activity reads the state of the failover and of the rebalance.
func (c *Client) Activity(ctx context.Context, id, bearer string) (formation.Activity, error) {
	var f, r struct {
		State string `json:"state"`
	}
	if _, err := c.do(ctx, "getFailoverStatus", http.MethodGet, id, "/failover", reqOpts{bearer: bearer}, nil, &f); err != nil {
		return formation.Activity{}, err
	}
	if _, err := c.do(ctx, "getRebalanceStatus", http.MethodGet, id, "/rebalance", reqOpts{bearer: bearer}, nil, &r); err != nil {
		return formation.Activity{}, err
	}
	return formation.Activity{Failover: f.State, Rebalance: r.State}, nil
}

// AutoFailover reads whether automatic failover is on.
func (c *Client) AutoFailover(ctx context.Context, id, bearer string) (bool, error) {
	var s struct {
		AutoFailover struct {
			Enabled bool `json:"enabled"`
		} `json:"autoFailover"`
	}
	if _, err := c.do(ctx, "getClusterSettings", http.MethodGet, id, "/settings/cluster", reqOpts{bearer: bearer}, nil, &s); err != nil {
		return false, err
	}
	return s.AutoFailover.Enabled, nil
}

// CaEscrow reads the state of the CA key escrow.
func (c *Client) CaEscrow(ctx context.Context, id, bearer string) (formation.EscrowInfo, error) {
	var e struct {
		Enabled  bool `json:"enabled"`
		Complete bool `json:"complete"`
	}
	if _, err := c.do(ctx, "getCaEscrow", http.MethodGet, id, "/certificate-authority/escrow", reqOpts{bearer: bearer}, nil, &e); err != nil {
		return formation.EscrowInfo{}, err
	}
	return formation.EscrowInfo{Enabled: e.Enabled, Complete: e.Complete}, nil
}

// PreviewDrain asks what a drain of a server would do and what stands in the way.
func (c *Client) PreviewDrain(ctx context.Context, id, bearer, server string) (formation.DrainPreview, error) {
	var p struct {
		CanDrain bool `json:"canDrain"`
		Blockers []struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
		} `json:"blockers"`
		LocalData []json.RawMessage `json:"localData"`
	}
	if _, err := c.do(ctx, "previewServerDrain", http.MethodGet, id, "/servers/"+url.PathEscape(server)+"/drain-preview", reqOpts{bearer: bearer}, nil, &p); err != nil {
		var ae *APIError
		if errors.As(err, &ae) && ae.Status == http.StatusConflict {
			// The refusals of a drain that are decided before a task exists are 409s with a code.
			return formation.DrainPreview{Blockers: []string{ae.Code + ": " + ae.Detail}}, nil
		}
		return formation.DrainPreview{}, err
	}
	out := formation.DrainPreview{CanDrain: p.CanDrain, LocalData: len(p.LocalData) > 0}
	for _, b := range p.Blockers {
		out.Blockers = append(out.Blockers, b.Code+": "+b.Detail)
	}
	return out, nil
}

// Drain starts the drain of a server with removeWhenDone and nothing else: the
// acknowledgement of local data and of fewer replicas are the person's (K8).
func (c *Client) Drain(ctx context.Context, id, bearer, server string) (int64, error) {
	var t struct {
		ID int64 `json:"id"`
	}
	_, err := c.do(ctx, "drainServer", http.MethodPost, id, "/servers/"+url.PathEscape(server)+"/drain", reqOpts{bearer: bearer},
		map[string]any{"removeWhenDone": true}, &t)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusConflict && ae.Code == "nothing_to_rebalance" {
		return 0, fmt.Errorf("%w (%s)", formation.ErrNothingToDrain, ae.Detail)
	}
	return t.ID, err
}

var _ formation.Remote = (*Client)(nil)

// RemoveServer removes a server that holds no data (a drain ended); it moves no data.
func (c *Client) RemoveServer(ctx context.Context, id, bearer, server string) (int64, error) {
	var t struct {
		ID int64 `json:"id"`
	}
	_, err := c.do(ctx, "removeServer", http.MethodDelete, id, "/servers/"+url.PathEscape(server), reqOpts{bearer: bearer}, nil, &t)
	return t.ID, err
}

// SetPassword changes the password of a role (updateRole, only the password field).
func (c *Client) SetPassword(ctx context.Context, id, bearer, role, password string) error {
	_, err := c.do(ctx, "updateRole", http.MethodPatch, id, "/roles/"+url.PathEscape(role), reqOpts{bearer: bearer},
		map[string]any{"password": password}, nil)
	return err
}

// clean makes a text of the server fit a log line: control characters and line breaks become spaces, and at most max characters
// (runes, never half of a multi-byte character) are kept.
func clean(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > max {
		return string(r[:max])
	}
	return s
}
