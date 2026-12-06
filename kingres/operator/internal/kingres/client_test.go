// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package kingres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/KingresDB/Kingres/kingres/operator/internal/formation"
)

type seen struct {
	Method, Path, Bearer, Token string
	Body                        map[string]any
}

// server is a fake kingresd: it records every request and answers from a table.
type server struct {
	mu      sync.Mutex
	reqs    []seen
	answers map[string]answer // "METHOD /path" -> answer
}

type answer struct {
	status int
	body   string
	header map[string]string
}

func newServer(t *testing.T, answers map[string]answer) (*Client, *server) {
	t.Helper()
	s := &server{answers: answers}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
		s.mu.Lock()
		s.reqs = append(s.reqs, seen{r.Method, r.URL.Path, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), r.Header.Get("X-Setup-Token"), body})
		a, ok := s.answers[r.Method+" "+r.URL.Path]
		s.mu.Unlock()
		if !ok {
			w.WriteHeader(404)
			return
		}
		for k, v := range a.header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(a.status)
		io.WriteString(w, a.body)
	}))
	t.Cleanup(ts.Close)
	c := &Client{HTTP: ts.Client(), Port: 8091, BaseURL: func(string) string { return ts.URL }}
	c.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c, s
}

func TestEveryMethodUsesAnAllowedOperationAndTheRightRequest(t *testing.T) {
	c, s := newServer(t, map[string]answer{
		"GET /api/v1/setup/state":                      {200, `{"state":"uninitialized","clusterId":null,"serverId":null,"internalFingerprint":"AB:CD","setupTask":{"state":"failed","error":{"message":"disk"}}}`, nil},
		"POST /api/v1/setup/init-cluster":              {202, `{"id":1}`, nil},
		"POST /api/v1/auth/login":                      {200, `{"username":"u","token":"tok-1"}`, nil},
		"POST /api/v1/roles":                           {201, `{}`, nil},
		"PUT /api/v1/roles/k8s_operator/cluster-roles": {200, `{}`, nil},
		"GET /api/v1/servers":                          {200, `{"items":[{"id":"a"},{"id":"b"}]}`, nil},
		"POST /api/v1/servers":                         {202, `{"id":42}`, nil},
		"GET /api/v1/tasks/42":                         {200, `{"state":"failed","error":{"code":"step_failed","message":"no disk"}}`, nil},
		"PATCH /api/v1/settings/cluster":               {200, `{}`, nil},
		"PUT /api/v1/certificate-authority/escrow":     {200, `{}`, nil},
	})
	ctx := context.Background()
	st, err := c.NodeState(ctx, "x", "setup-tok")
	if err != nil || st.State != "uninitialized" || st.InternalFingerprint != "AB:CD" || st.SetupTask == nil || st.SetupTask.Error != "disk" {
		t.Fatalf("%+v %v", st, err)
	}
	if err := c.InitCluster(ctx, "x", "setup-tok", formation.InitRequest{ClusterName: "kdb", AdminUser: "root_admin", AdminPassword: "pw-long-enough", DataDir: "/var/lib/kingres", MemoryMB: 2048, Sharding: true, Ledger: true, Replicas: 1, Durability: "sync"}); err != nil {
		t.Fatal(err)
	}
	tok, err := c.Login(ctx, "x", "u", "p")
	if err != nil || tok != "tok-1" {
		t.Fatal(tok, err)
	}
	if err := c.CreateRole(ctx, "x", tok, "k8s_operator", "op-password", []string{"kingres_admin"}); err != nil {
		t.Fatal(err)
	}
	if err := c.SetClusterRoles(ctx, "x", tok, "k8s_operator", []string{"kingres_admin"}); err != nil {
		t.Fatal(err)
	}
	ids, err := c.ListServers(ctx, "x", tok)
	if err != nil || len(ids) != 2 || ids[1] != "b" {
		t.Fatal(ids, err)
	}
	pin := strings.Repeat("ab", 32)
	tid, err := c.AddServer(ctx, "x", tok, "kdb-1.kingres-hl.db.svc:8091", "tk", pin)
	if err != nil || tid != 42 {
		t.Fatal(tid, err)
	}
	state, msg, err := c.Task(ctx, "x", tok, 42)
	if err != nil || state != "failed" || msg != "no disk" {
		t.Fatal(state, msg, err)
	}
	if err := c.SetAutoFailover(ctx, "x", tok, true); err != nil {
		t.Fatal(err)
	}
	if err := c.SetCaEscrow(ctx, "x", tok, true); err != nil {
		t.Fatal(err)
	}

	// The setup token is sent only where it belongs and the bearer after sign-in.
	for _, r := range s.reqs {
		switch r.Path {
		case "/api/v1/setup/state", "/api/v1/setup/init-cluster":
			if r.Token != "setup-tok" || r.Bearer != "" {
				t.Errorf("%s: token %q bearer %q", r.Path, r.Token, r.Bearer)
			}
		case "/api/v1/auth/login":
			if r.Token != "" || r.Bearer != "" {
				t.Errorf("login carries credentials in headers")
			}
		default:
			if r.Bearer != "tok-1" || r.Token != "" {
				t.Errorf("%s: bearer %q token %q", r.Path, r.Bearer, r.Token)
			}
		}
	}
	// The body of addServer carries the pin and no allowUnpinned.
	for _, r := range s.reqs {
		if r.Path == "/api/v1/servers" && r.Method == "POST" {
			if r.Body["expectedFingerprint"] != pin || r.Body["allowUnpinned"] != nil {
				t.Errorf("addServer body: %v", r.Body)
			}
		}
	}
}

func TestAddServerWithoutAPinIsRefusedBeforeARequest(t *testing.T) {
	c, s := newServer(t, nil)
	for _, pin := range []string{"", "abc", strings.Repeat("g", 64)} {
		if _, err := c.AddServer(context.Background(), "x", "b", "a:8091", "t", pin); err == nil {
			t.Errorf("pin %q accepted", pin)
		}
	}
	if len(s.reqs) != 0 {
		t.Errorf("a request was made")
	}
}

// K1: an operation outside the table makes no request.
func TestOperationOutsideTheTableIsRefused(t *testing.T) {
	c, s := newServer(t, nil)
	for _, op := range []string{"failoverServer", "startRebalance", "restartThisServerInstance", "createDatabase", "rotateCaEscrow"} {
		_, err := c.do(context.Background(), op, "POST", "x", "/anything", reqOpts{}, nil, nil)
		if !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%s: %v", op, err)
		}
	}
	if len(s.reqs) != 0 {
		t.Errorf("%d requests were made", len(s.reqs))
	}
}

func TestErrorsAndLimits(t *testing.T) {
	huge := `{"x":"` + strings.Repeat("a", MaxResponse+10) + `"}`
	c, _ := newServer(t, map[string]answer{
		"POST /api/v1/roles":                       {409, `{"code":"exists","detail":"role exists"}`, nil},
		"GET /api/v1/servers":                      {200, huge, nil},
		"GET /api/v1/setup/state":                  {302, ``, map[string]string{"Location": "http://elsewhere/"}},
		"POST /api/v1/auth/login":                  {200, `{"username":"u"}`, nil},
		"PUT /api/v1/certificate-authority/escrow": {500, strings.Repeat("e", 2000), nil},
	})
	ctx := context.Background()
	err := c.CreateRole(ctx, "x", "b", "n", "pppppppp", nil)
	if !errors.Is(err, formation.ErrConflict) {
		t.Errorf("a 409 is not a conflict: %v", err)
	}
	if _, err := c.ListServers(ctx, "x", "b"); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Errorf("an oversized answer: %v", err)
	}
	if _, err := c.NodeState(ctx, "x", ""); err == nil {
		t.Errorf("a redirect was followed or accepted")
	}
	if _, err := c.Login(ctx, "x", "u", "p"); err == nil {
		t.Errorf("a login without a token was accepted")
	}
	err = c.SetCaEscrow(ctx, "x", "b", true)
	if err == nil || len(err.Error()) > 500 {
		t.Errorf("an error text of %d characters", len(fmt.Sprint(err)))
	}
}

func TestSecretsAreNotInErrors(t *testing.T) {
	c, _ := newServer(t, map[string]answer{"POST /api/v1/auth/login": {401, `{"code":"unauthenticated","detail":"bad credentials"}`, nil}})
	_, err := c.Login(context.Background(), "x", "k8s_operator", "very-secret-password")
	if err == nil || strings.Contains(err.Error(), "very-secret-password") {
		t.Errorf("%v", err)
	}
	_, err = c.AddServer(context.Background(), "x", "bearer-secret", "a:8091", "setup-secret", strings.Repeat("a", 64))
	if err != nil && (strings.Contains(err.Error(), "bearer-secret") || strings.Contains(err.Error(), "setup-secret")) {
		t.Errorf("%v", err)
	}
}

// ---------------------------------------------------------------------------
// The requests against the contract: every field that is sent is a field of the
// request schema of the operation, and every required field is sent.

type spec struct{ doc map[string]any }

func loadSpec(t *testing.T) spec {
	t.Helper()
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	if err := yaml.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	return spec{d}
}

func (s spec) get(path ...string) any {
	var v any = s.doc
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

func (s spec) resolve(v any) map[string]any {
	m, _ := v.(map[string]any)
	for m != nil {
		ref, ok := m["$ref"].(string)
		if !ok {
			return m
		}
		m, _ = s.get(append([]string{}, strings.Split(strings.TrimPrefix(ref, "#/"), "/")...)...).(map[string]any)
	}
	return nil
}

func (s spec) requestSchema(method, path string) map[string]any {
	op, _ := s.get("paths", path, strings.ToLower(method)).(map[string]any)
	if op == nil {
		return nil
	}
	return s.resolve(s.get("paths", path, strings.ToLower(method), "requestBody", "content", "application/json", "schema"))
}

func (s spec) check(t *testing.T, where string, schema map[string]any, v any) {
	t.Helper()
	obj, ok := v.(map[string]any)
	if !ok || schema == nil {
		return
	}
	props, _ := schema["properties"].(map[string]any)
	for k, val := range obj {
		p, known := props[k]
		if !known {
			t.Errorf("%s: the client sends %q, which the schema does not define", where, k)
			continue
		}
		s.check(t, where+"."+k, s.resolve(p), val)
	}
	if req, ok := schema["required"].([]any); ok {
		for _, r := range req {
			if _, sent := obj[r.(string)]; !sent {
				t.Errorf("%s: the client does not send the required %q", where, r)
			}
		}
	}
}

func TestRequestsMatchTheContract(t *testing.T) {
	sp := loadSpec(t)
	c, s := newServer(t, map[string]answer{
		"POST /api/v1/setup/init-cluster":              {202, `{"id":1}`, nil},
		"POST /api/v1/auth/login":                      {200, `{"token":"t"}`, nil},
		"POST /api/v1/roles":                           {201, `{}`, nil},
		"PUT /api/v1/roles/k8s_operator/cluster-roles": {200, `{}`, nil},
		"POST /api/v1/servers":                         {202, `{"id":1}`, nil},
		"PATCH /api/v1/settings/cluster":               {200, `{}`, nil},
		"PUT /api/v1/certificate-authority/escrow":     {200, `{}`, nil},
	})
	ctx := context.Background()
	_ = c.InitCluster(ctx, "x", "t", formation.InitRequest{ClusterName: "kdb", AdminUser: "root_admin", AdminPassword: "pw-long-enough", DataDir: "/var/lib/kingres", MemoryMB: 2048, Sharding: true, Ledger: true, Replicas: 1, Durability: "sync", NetworkRules: []formation.NetworkRule{{Source: "10.244.0.0/16", Description: "pods"}, {Source: "fd00:10::/48"}}})
	_, _ = c.Login(ctx, "x", "u", "p")
	_ = c.CreateRole(ctx, "x", "b", "k8s_operator", "op-password", []string{"kingres_admin"})
	_ = c.SetClusterRoles(ctx, "x", "b", "k8s_operator", []string{"kingres_admin"})
	_, _ = c.AddServer(ctx, "x", "b", "kdb-1.kingres-hl.db.svc:8091", "t", strings.Repeat("a", 64))
	_ = c.SetAutoFailover(ctx, "x", "b", true)
	_ = c.SetCaEscrow(ctx, "x", "b", true)
	checked, sawRules := 0, false
	for _, r := range s.reqs {
		if r.Body == nil {
			continue
		}
		cpath := strings.TrimPrefix(r.Path, "/api/v1")
		if strings.HasPrefix(cpath, "/roles/") {
			cpath = "/roles/{roleName}/cluster-roles"
		}
		schema := sp.requestSchema(r.Method, cpath)
		if schema == nil {
			t.Errorf("%s %s: no request schema in the contract", r.Method, cpath)
			continue
		}
		sp.check(t, r.Method+" "+cpath, schema, r.Body)
		if r.Body["networkRules"] != nil {
			sawRules = true
		}
		checked++
	}
	if !sawRules {
		t.Errorf("the networkRules of initCluster were not in a checked request")
	}
	if checked != 7 {
		t.Errorf("checked %d requests, want 7", checked)
	}
}

// The fields the client reads from answers exist in the contract.
func TestAnswersFieldsExistInTheContract(t *testing.T) {
	sp := loadSpec(t)
	has := func(schemaName string, fields ...string) {
		sch := sp.resolve(sp.get("components", "schemas", schemaName))
		props, _ := sch["properties"].(map[string]any)
		for _, f := range fields {
			if _, ok := props[f]; !ok {
				t.Errorf("%s has no field %q that the client reads", schemaName, f)
			}
		}
	}
	has("NodeStateInfo", "state", "clusterId", "serverId", "setupTask")
	has("SetupTaskSummary", "state", "error")
	has("Session", "token")
	has("Server", "id")
	has("ServerList", "items")
	has("Task", "id", "state", "error")
	has("TaskError", "message")
}

// kingresd answers drainServer with 409 nothing_to_rebalance for a cluster without distributed
// tables: the client says so with a sentinel, and any other 409 stays an ordinary conflict.
func TestDrainWithNothingToMoveIsASentinel(t *testing.T) {
	c, _ := newServer(t, map[string]answer{
		"POST /api/v1/servers/s1/drain": {409, `{"code":"nothing_to_rebalance","detail":"There is no database with distributed tables to rebalance."}`, nil},
		"POST /api/v1/servers/s2/drain": {409, `{"code":"last_server","detail":"the only server"}`, nil},
	})
	ctx := context.Background()
	if _, err := c.Drain(ctx, "x", "b", "s1"); !errors.Is(err, formation.ErrNothingToDrain) {
		t.Errorf("nothing_to_rebalance: %v", err)
	}
	if _, err := c.Drain(ctx, "x", "b", "s2"); err == nil || errors.Is(err, formation.ErrNothingToDrain) || !errors.Is(err, formation.ErrConflict) {
		t.Errorf("last_server: %v", err)
	}
}

// A 429 carries the wait that the server names, and the error says it is a limit.
func TestA429CarriesTheRetryAfter(t *testing.T) {
	c, _ := newServer(t, map[string]answer{
		"POST /api/v1/auth/login": {429, `{"code":"rate_limited","detail":"Too many requests"}`, map[string]string{"Retry-After": "37"}},
	})
	_, err := c.Login(context.Background(), "x", "u", "p")
	var ae *APIError
	if !errors.As(err, &ae) || !ae.RateLimited() || ae.RetryAfter() != 37*time.Second || ae.Unauthorized() {
		t.Fatalf("%#v %v", ae, err)
	}
	c2, _ := newServer(t, map[string]answer{"POST /api/v1/auth/login": {401, `{"code":"unauthenticated"}`, nil}})
	_, err = c2.Login(context.Background(), "x", "u", "p")
	if !errors.As(err, &ae) || !ae.Unauthorized() || ae.RateLimited() || ae.RetryAfter() != 0 {
		t.Fatalf("%#v %v", ae, err)
	}
}

// The expiry that the server gives with a token is remembered for that token.
func TestTheExpiryOfATokenIsRemembered(t *testing.T) {
	c, _ := newServer(t, map[string]answer{
		"POST /api/v1/auth/login": {200, `{"username":"u","token":"tok-9","expiresAt":"2026-12-02T10:00:00Z"}`, nil},
	})
	tok, err := c.Login(context.Background(), "x", "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	exp, ok := c.TokenExpiry(tok)
	if !ok || !exp.Equal(time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("%v %v", exp, ok)
	}
}

// A refusal of fields names the fields in the error (the log of the formation Job says which value to change).
func TestARefusedFieldIsNamedInTheError(t *testing.T) {
	c, _ := newServer(t, map[string]answer{
		"POST /api/v1/auth/login": {400, `{"code":"validation_failed","detail":"The request is not valid.","errors":[{"field":"/networkRules/0/address","message":"has host bits set: write the network (10.1.0.0/16)","code":"pattern"}]}`, nil},
	})
	_, err := c.Login(context.Background(), "x", "u", "p")
	var ae *APIError
	if !errors.As(err, &ae) {
		t.Fatalf("%v", err)
	}
	want := "/networkRules/0/address: has host bits set: write the network (10.1.0.0/16)"
	if !strings.Contains(ae.Error(), want) || !strings.Contains(ae.Error(), "validation_failed") {
		t.Fatalf("the error does not name the field: %q", ae.Error())
	}
}

func TestServerTextIsCleanedAndCutByCharacter(t *testing.T) {
	long := strings.Repeat("\u00e9", 400)
	if got := clean(long, 300); len([]rune(got)) != 300 || !strings.HasPrefix(got, "\u00e9") {
		t.Errorf("cut mid-character or wrong length: %d runes", len([]rune(got)))
	}
	if got := clean("a\nb\x1b[31mc\r\td", 50); strings.ContainsAny(got, "\n\r\t\x1b") {
		t.Errorf("control characters stay: %q", got)
	}
	c, _ := newServer(t, map[string]answer{
		"POST /api/v1/auth/login": {400, `{"code":"validation_failed","detail":"x\ny","errors":[{"field":"/a","message":"line1\nline2"}]}`, nil},
	})
	_, err := c.Login(context.Background(), "x", "u", "p")
	if err == nil || strings.ContainsAny(err.Error(), "\n\r") {
		t.Errorf("a line break reaches the log: %q", err)
	}
}
