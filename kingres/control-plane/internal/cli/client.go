// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
)

// maxBody is the largest answer that is read into memory; streams (downloads)
// are never held.
const maxBody = 64 << 20

// Conn says how to reach a server and who the caller is.
type Conn struct {
	// URL is the address of the server: "https://host:8091". The path /api/v1
	// is added by the client.
	URL string
	// CAFile is a PEM file of certificates to trust in addition to the system roots.
	CAFile string
	// ServerName overrides the name the certificate is checked against.
	ServerName string
	// Token is the bearer token; empty means no credentials.
	Token string
	// Retries is how often a 503 or 429 answer that carries Retry-After is repeated.
	Retries int
	// Timeout limits one request that is not a stream; zero means 60 seconds.
	Timeout time.Duration
	// StallTimeout ends a transfer that moves no byte for this long (default 60 s).
	StallTimeout time.Duration
	// UserAgent is sent with every request.
	UserAgent string
	// Transport replaces the HTTP transport (tests).
	Transport http.RoundTripper
	// Sleep waits between retries; nil uses a timer that honours the context.
	Sleep func(ctx context.Context, d time.Duration) error
	// Log receives one line for each retry; nil writes nothing.
	Log func(format string, a ...any)
}

// Client calls the operations of the contract.
type Client struct {
	conn Conn
	http *http.Client
	ops  map[string]contract.Operation
}

// NewClient prepares a client; it makes no request.
func NewClient(c Conn) (*Client, error) {
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, usagef("the server address is not a URL like https://host:8091")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, usagef("the server address must be only scheme, host and port (no user name, path, query or fragment): https://host:8091")
	}
	if u.Scheme == "http" && !isLoopback(c.URL) {
		return nil, usagef("refusing http:// to %s: the password and the token would cross the network in clear text; use https:// (and --ca-file for a private CA)", u.Host)
	}
	c.URL = strings.TrimRight(u.String(), "/")
	rt := c.Transport
	if rt == nil {
		cfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: c.ServerName}
		if c.CAFile != "" {
			pem, err := os.ReadFile(c.CAFile)
			if err != nil {
				return nil, exitf(ExitFailure, "reading the CA file: %v", err)
			}
			pool, err := x509.SystemCertPool()
			if err != nil || pool == nil {
				pool = x509.NewCertPool()
			}
			if !pool.AppendCertsFromPEM(pem) {
				return nil, exitf(ExitFailure, "the CA file %s holds no PEM certificate", c.CAFile)
			}
			cfg.RootCAs = pool
		}
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = cfg
		// A proxy from the environment is used for https (it sees only the host, through CONNECT)
		// and never for plain http, which is only allowed to this machine.
		tr.Proxy = func(r *http.Request) (*url.URL, error) {
			if r.URL.Scheme != "https" {
				return nil, nil
			}
			return http.ProxyFromEnvironment(r)
		}
		rt = tr
	}
	ops := map[string]contract.Operation{}
	for _, o := range contract.Operations() {
		ops[o.ID] = o
	}
	return &Client{conn: c, http: &http.Client{Transport: rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, ops: ops}, nil
}

// Request is one call of an operation.
type Request struct {
	// Path holds the values of the path parameters (unescaped).
	Path map[string]string
	// Query holds the query parameters; every name must be declared by the contract.
	Query url.Values
	// Body is a JSON document; ignored when Stream is set.
	Body any
	// Stream is a raw body (an upload chunk) of ContentLength bytes.
	Stream        io.Reader
	ContentLength int64
	ContentType   string
	// Header holds further request headers (Upload-Offset, Range).
	Header map[string]string
	// NoAuth sends no credentials even when a token is set.
	NoAuth bool
}

// Response is the answer of a successful (2xx) call whose body was read.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// JSON decodes the body into v (numbers as json.Number).
func (r *Response) JSON(v any) error {
	d := json.NewDecoder(bytes.NewReader(r.Body))
	d.UseNumber()
	return d.Decode(v)
}

// Location is the Location header of a 202 answer.
func (r *Response) Location() string { return r.Header.Get("Location") }

// Operation returns the contract entry of an operation id.
func (c *Client) Operation(id string) (contract.Operation, error) {
	o, ok := c.ops[id]
	if !ok {
		return contract.Operation{}, fmt.Errorf("the contract has no operation %q", id)
	}
	return o, nil
}

// build makes the HTTP request of an operation, checking the call against
// the contract (all path parameters, only declared query parameters).
func (c *Client) build(ctx context.Context, id string, r Request) (*http.Request, contract.Operation, error) {
	op, err := c.Operation(id)
	if err != nil {
		return nil, op, err
	}
	path := op.Path
	for _, p := range op.PathParams {
		v, ok := r.Path[p]
		if !ok || v == "" {
			return nil, op, usagef("%s needs the path parameter %s (api call: --path %s=VALUE)", id, p, p)
		}
		if v == "." || v == ".." || strings.ContainsFunc(v, unicode.IsControl) {
			return nil, op, usagef("%q is not a valid value for %s", v, p)
		}
		path = strings.ReplaceAll(path, "{"+p+"}", url.PathEscape(v))
	}
	for p := range r.Path {
		found := false
		for _, q := range op.PathParams {
			found = found || q == p
		}
		if !found {
			return nil, op, fmt.Errorf("%s: the contract has no path parameter %q", id, p)
		}
	}
	for k := range r.Query {
		if !op.HasQueryParam(k) {
			return nil, op, fmt.Errorf("%s: the contract has no query parameter %q", id, k)
		}
	}
	u := c.conn.URL + contract.BasePath + path
	if len(r.Query) > 0 {
		u += "?" + r.Query.Encode()
	}
	var body io.Reader
	ct := ""
	switch {
	case r.Stream != nil:
		body, ct = r.Stream, r.ContentType
	case r.Body != nil:
		raw, err := json.Marshal(r.Body)
		if err != nil {
			return nil, op, err
		}
		body, ct = bytes.NewReader(raw), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, op.Method, u, body)
	if err != nil {
		return nil, op, err
	}
	if r.Stream != nil {
		req.ContentLength = r.ContentLength
	}
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	req.Header.Set("Accept", "application/json, application/problem+json")
	if c.conn.UserAgent != "" {
		req.Header.Set("User-Agent", c.conn.UserAgent)
	}
	if c.conn.Token != "" && !r.NoAuth && op.Accepts(contract.SchemeBearer) {
		req.Header.Set("Authorization", "Bearer "+c.conn.Token)
	}
	for k, v := range r.Header {
		req.Header.Set(k, v)
	}
	return req, op, nil
}

// Call makes the call and reads the body of a 2xx answer. A problem answer is
// returned as *APIError, a transport failure as an error of ExitConnect.
func (c *Client) Call(ctx context.Context, id string, r Request) (*Response, error) {
	resp, err := c.Do(ctx, id, r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, exitf(ExitConnect, "reading the answer: %v", err)
	}
	if len(b) > maxBody {
		return nil, exitf(ExitFailure, "the answer is larger than %d MiB", maxBody>>20)
	}
	return &Response{Status: resp.StatusCode, Header: resp.Header, Body: b}, nil
}

// Do makes the call and returns the live answer of a 2xx status (the caller
// closes the body; downloads read it as a stream). A request with a Stream
// body is not repeated; other requests are repeated on 503 and 429 with a
// Retry-After header while retries are left.
func (c *Client) Do(ctx context.Context, id string, r Request) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		timeout := c.conn.Timeout
		if timeout == 0 {
			timeout = 60 * time.Second
		}
		var rctx context.Context
		var cancel context.CancelFunc
		op, _ := c.Operation(id)
		var guard *stallGuard
		rr := r
		if op.Streams == "" && r.Stream == nil {
			rctx, cancel = context.WithTimeout(ctx, timeout)
		} else {
			// A transfer has no limit of total time, but it must move: no byte in either direction
			// for the stall timeout ends it.
			var cc context.CancelFunc
			rctx, cc = context.WithCancel(ctx)
			cancel = cc
			stall := c.conn.StallTimeout
			if stall <= 0 {
				stall = DefaultStallTimeout
			}
			guard = newStallGuard(stall, cc)
			if r.Stream != nil {
				rr.Stream = &guardReader{r: r.Stream, g: guard, size: r.ContentLength}
			}
		}
		req, _, err := c.build(rctx, id, rr)
		if err != nil {
			cancel()
			guard.stop()
			return nil, err
		}
		resp, err := c.http.Do(req)
		if err != nil {
			cancel()
			guard.stop()
			if ctx.Err() != nil {
				return nil, exitf(ExitCanceled, "interrupted: %v", ctx.Err())
			}
			if guard.stalled() {
				return nil, exitf(ExitConnect, "%s: no data moved for %s (--stall-timeout)", id, guard.d)
			}
			return nil, connectError(c.conn.URL, timeout, err)
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if guard != nil && r.Stream != nil {
				guard.stop() // the request is sent; the answer of an upload is small
			}
			body := resp.Body
			if guard != nil && r.Stream == nil {
				guard.touch()
				body = &guardBody{ReadCloser: resp.Body, g: guard}
			}
			resp.Body = &cancelBody{ReadCloser: body, cancel: cancel}
			return resp, nil
		}
		guard.stop()
		ae := readProblem(resp)
		cancel()
		if (ae.Status == 503 || ae.Status == 429) && ae.RetryAfter > 0 && attempt < c.conn.Retries && r.Stream == nil {
			if c.conn.Log != nil {
				c.conn.Log("%s: %s; trying again in %s (%d of %d)", id, ae.Short(), ae.RetryAfter, attempt+1, c.conn.Retries)
			}
			if err := c.sleep(ctx, ae.RetryAfter); err != nil {
				return nil, exitf(ExitCanceled, "interrupted while waiting to retry")
			}
			continue
		}
		return nil, ae
	}
}

// DefaultStallTimeout is how long a transfer may move no byte before it is ended.
const DefaultStallTimeout = 60 * time.Second

// stallGuard ends a request whose bytes stop moving.
type stallGuard struct {
	t     *time.Timer
	d     time.Duration
	fired atomic.Bool
}

func newStallGuard(d time.Duration, cancel context.CancelFunc) *stallGuard {
	g := &stallGuard{d: d}
	g.t = time.AfterFunc(d, func() { g.fired.Store(true); cancel() })
	return g
}

func (g *stallGuard) touch() {
	if g != nil {
		g.t.Reset(g.d)
	}
}

func (g *stallGuard) stop() {
	if g != nil {
		g.t.Stop()
	}
}

func (g *stallGuard) stalled() bool { return g != nil && g.fired.Load() }

type guardReader struct {
	r    io.Reader
	g    *stallGuard
	size int64
	read int64
}

func (r *guardReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.read += int64(n)
	if r.size > 0 && r.read >= r.size {
		// Everything is sent: the server may work on the chunk (it hashes the file after the last one).
		r.g.t.Reset(answerTimeout)
	} else {
		r.g.touch()
	}
	return n, err
}

// answerTimeout is how long the server may take to answer after the last byte of a chunk.
const answerTimeout = 10 * time.Minute

type guardBody struct {
	io.ReadCloser
	g *stallGuard
}

func (b *guardBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.g.touch()
	}
	if err != nil {
		b.g.stop()
		if b.g.stalled() {
			return n, fmt.Errorf("no data for %s (--stall-timeout)", b.g.d)
		}
	}
	return n, err
}

func (b *guardBody) Close() error { b.g.stop(); return b.ReadCloser.Close() }

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error { err := b.ReadCloser.Close(); b.cancel(); return err }

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.conn.Sleep != nil {
		return c.conn.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// connectError is the failure of a request that got no answer. It names the
// server, so that an operator with several profiles knows which one did not
// answer, and says which flag lengthens the wait when the time ran out (the
// text of a net/http error is only "Get: context deadline exceeded").
func connectError(server string, timeout time.Duration, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return exitf(ExitConnect, "no answer from %s within %s (--request-timeout)", server, timeout)
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return exitf(ExitConnect, "cannot reach %s: %v", server, err)
}

// APIError is a problem answer (RFC 9457) of the server.
type APIError struct {
	Status     int
	Code       string
	Title      string
	Detail     string
	RequestID  string
	RetryAfter time.Duration
	// Fields are the field-level problems of validation_failed.
	Fields []FieldIssue
	// Extra holds the remaining members of the problem (blockers, plan, serverIds ...).
	Extra map[string]json.RawMessage
	// Raw is the body as received (at most 64 KiB).
	Raw []byte
}

// FieldIssue is one entry of Problem.errors.
type FieldIssue struct {
	Field   string `json:"field"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *APIError) Error() string {
	var sb strings.Builder
	sb.WriteString(e.Short())
	if e.Detail != "" && e.Detail != e.Title {
		sb.WriteString(": " + e.Detail)
	}
	for _, f := range e.Fields {
		fmt.Fprintf(&sb, "\n  %s: %s", sanitize(f.Field), sanitize(firstNonEmpty(f.Message, f.Code)))
	}
	sb.WriteString(e.extraLines())
	if h := remedyOf(e.Code); h != "" {
		sb.WriteString("\n  remedy: " + h)
	}
	if e.RetryAfter > 0 {
		fmt.Fprintf(&sb, "\n  retry after %s (--retry N repeats the call by itself)", e.RetryAfter)
	}
	if e.RequestID != "" {
		fmt.Fprintf(&sb, "\n  request id %s", e.RequestID)
	}
	return sb.String()
}

// remedies are the one-line hints for refusals whose cause is on the client
// side or in a setting, so that the operator does not have to look the code up.
var remedies = map[string]string{
	"unauthenticated":        "sign in with 'kingres-cli login --url https://HOST:8091' (a stored session is sent only to the server that issued it), or give --token-file / KINGRES_TOKEN",
	"insecure_transport":     "this operation needs HTTPS: use --url https://HOST:8091 (with --ca-file for a private CA); a plain http:// address is for the local console only",
	"data_transfer_disabled": "an administrator turns it on with the cluster setting dataTransfer.enabled",
	"live_transfer_disabled": "an administrator turns it on with 'kingres-cli live-transfer enable'",
}

func remedyOf(code string) string { return remedies[code] }

// Short is "HTTP 409 operation_in_progress (title)".
func (e *APIError) Short() string {
	s := "HTTP " + strconv.Itoa(e.Status)
	if e.Code != "" {
		s += " " + e.Code
	}
	if e.Title != "" {
		s += " (" + e.Title + ")"
	}
	return s
}

// ExitCode maps the status to the exit code.
func (e *APIError) ExitCode() int {
	switch {
	case e.Status == 401:
		return ExitAuth
	case e.Status == 403:
		return ExitForbidden
	case e.Status == 404 || e.Status == 410:
		return ExitNotFound
	case e.Status == 409:
		return ExitConflict
	case e.Status == 400 || e.Status == 413 || e.Status == 416 || e.Status == 422:
		return ExitRejected
	case e.Status == 429 || e.Status >= 500:
		return ExitUnavailable
	}
	return ExitFailure
}

func readProblem(resp *http.Response) *APIError {
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	ae := &APIError{Status: resp.StatusCode, Raw: raw, RequestID: resp.Header.Get("X-Request-Id")}
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		ae.RetryAfter = parseRetryAfter(ra, time.Now())
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) == nil {
		str := func(k string) string {
			var s string
			_ = json.Unmarshal(m[k], &s)
			return sanitize(s)
		}
		ae.Code, ae.Title, ae.Detail = str("code"), str("title"), str("detail")
		if id := str("requestId"); id != "" {
			ae.RequestID = id
		}
		_ = json.Unmarshal(m["errors"], &ae.Fields)
		ae.Extra = map[string]json.RawMessage{}
		for k, v := range m {
			switch k {
			case "type", "title", "status", "detail", "instance", "code", "requestId", "errors":
			default:
				ae.Extra[k] = v
			}
		}
	} else if len(raw) > 0 {
		ae.Detail = sanitize(strings.TrimSpace(string(raw)))
		if len(ae.Detail) > 300 {
			ae.Detail = cutRunes(ae.Detail, 300) + "..."
		}
	}
	if ae.Title == "" {
		ae.Title = http.StatusText(resp.StatusCode)
	}
	return ae
}

// parseRetryAfter reads delta-seconds or an HTTP date; the wait is at most
// five minutes so that a wrong header cannot park the command.
func parseRetryAfter(v string, now time.Time) time.Duration {
	var d time.Duration
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
		if n > 300 {
			n = 300
		}
		d = time.Duration(n) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = t.Sub(now)
	}
	if d < 0 {
		d = 0
	}
	if d > 5*time.Minute {
		d = 5 * time.Minute
	}
	return d
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// sortedKeys returns the keys of a map in order.
func sortedKeys[V any](m map[string]V) []string {
	k := make([]string, 0, len(m))
	for s := range m {
		k = append(k, s)
	}
	sort.Strings(k)
	return k
}

// cutRunes cuts s to at most n bytes at a rune boundary, so a multi-byte character is never split.
func cutRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
