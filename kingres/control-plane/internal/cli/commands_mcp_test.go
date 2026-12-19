// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mcpLines is a client that sends its requests and closes its side.
func mcpLines(msgs ...map[string]any) string {
	var sb strings.Builder
	for _, m := range msgs {
		m["jsonrpc"] = "2.0"
		b, _ := json.Marshal(m)
		sb.Write(b)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func mcpTool(id int, name string, args map[string]any) map[string]any {
	return map[string]any{"id": id, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}}
}

// answers reads the answers of the MCP server by id.
func mcpAnswers(t *testing.T, out string) map[int]map[string]any {
	t.Helper()
	res := map[int]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var m struct {
			ID     int            `json:"id"`
			Result map[string]any `json:"result"`
			Error  map[string]any `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("the standard output holds a line that is not JSON-RPC: %q", line)
		}
		if m.Error != nil {
			res[m.ID] = map[string]any{"error": m.Error}
		} else {
			res[m.ID] = m.Result
		}
	}
	return res
}

func toolText(r map[string]any) (string, bool) {
	c, _ := r["content"].([]any)
	if len(c) == 0 {
		return "", false
	}
	first, _ := c[0].(map[string]any)
	s, _ := first["text"].(string)
	isErr, _ := r["isError"].(bool)
	return s, isErr
}

func TestMCPServeWorksAsTheProfilesSignIn(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		switch r.URL.Path {
		case "/api/v1/auth/session":
			writeJSONBody(w, 200, `{"username":"alice","clusterRoles":["kingres_readonly"],"expiresAt":"2030-01-01T00:00:00Z","clusterId":"c","clusterName":"prod","csrfToken":null}`)
		case "/api/v1/servers":
			writeJSONBody(w, 200, `{"items":[{"id":"10.0.0.1"}]}`)
		default:
			writeJSONBody(w, 404, `{"type":"about:blank","title":"Not found","status":404,"code":"not_found"}`)
		}
	})
	e := newEnv(t, f)
	e.stdin = mcpLines(
		map[string]any{"id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t"}}},
		map[string]any{"method": "notifications/initialized"},
		mcpTool(2, "kingres_session", map[string]any{}),
		mcpTool(3, "kingres_call_operation", map[string]any{"operationId": "listServers"}),
		mcpTool(4, "kingres_call_operation", map[string]any{"operationId": "dropDatabase", "pathParams": map[string]any{"databaseName": "shop"}}),
		mcpTool(5, "kingres_call_operation", map[string]any{"operationId": "getServer", "pathParams": map[string]any{"serverId": "nope"}}),
	)
	logFile := filepath.Join(e.dir, "mcp.log")
	code, out, errOut := e.run("mcp", "serve", "--access", "admin", "--log", logFile)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	a := mcpAnswers(t, out)
	if a[1]["protocolVersion"] != "2025-06-18" {
		t.Fatalf("initialize: %v", a[1])
	}
	if text, isErr := toolText(a[2]); isErr || !strings.Contains(text, `"actingAs": "alice"`) {
		t.Fatalf("session: %s", text)
	}
	if text, isErr := toolText(a[3]); isErr || !strings.Contains(text, "10.0.0.1") {
		t.Fatalf("listServers: %s", text)
	}
	// The role is readonly: the drop is refused here, before the server is asked.
	if text, isErr := toolText(a[4]); !isErr || !strings.Contains(text, "kingres_admin") {
		t.Fatalf("dropDatabase: %s", text)
	}
	if text, isErr := toolText(a[5]); !isErr || !strings.Contains(text, "HTTP 404") {
		t.Fatalf("getServer: %s", text)
	}
	for _, rq := range f.reqs {
		if rq.Method == "DELETE" {
			t.Fatal("no drop may reach the server")
		}
		if rq.Header.Get("Authorization") != "Bearer tok-123" {
			t.Fatalf("%s %s went without the token of the profile", rq.Method, rq.Path)
		}
		if !strings.HasPrefix(rq.Header.Get("User-Agent"), "kingres-cli/") {
			t.Fatalf("user agent %q", rq.Header.Get("User-Agent"))
		}
	}
	log, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), `"operationId":"listServers"`) || strings.Contains(string(log), "shop") {
		t.Fatalf("the log names the operations and holds no argument: %s", log)
	}
}

func TestMCPServeNeedsASignIn(t *testing.T) {
	e := newEnv(t, newFake(t, nil))
	delete(e.vars, "KINGRES_TOKEN")
	code, _, errOut := e.run("mcp", "serve")
	if code != ExitAuth || !strings.Contains(errOut, "kingres-cli login") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

func TestMCPServeRefusesABadPolicy(t *testing.T) {
	e := newEnv(t, newFake(t, nil))
	for _, args := range [][]string{
		{"mcp", "serve", "--access", "root"},
		{"mcp", "serve", "--confirm", "sometimes"},
		{"mcp", "serve", "--deny", "[x"},
		{"mcp", "serve", "--secret-dir", filepath.Join(e.dir, "missing")},
		{"mcp", "serve", "--calls-per-minute", "0"},
	} {
		if code, _, _ := e.run(args...); code != ExitUsage {
			t.Errorf("%v: exit %d, want %d", args, code, ExitUsage)
		}
	}
}

func TestMCPOperationsAndConfig(t *testing.T) {
	e := newEnv(t, newFake(t, nil))
	code, out, _ := e.run("--json", "mcp", "operations", "--access", "read")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r["method"] != "GET" {
			t.Fatalf("--access read offers %v", r)
		}
	}
	_, out, _ = e.run("--json", "mcp", "operations", "--access", "admin", "--deny", "drop*", "--all")
	if !strings.Contains(out, `"operation":"dropDatabase","path":"/api/v1/databases/{databaseName}","role":"kingres_admin","summary"`) && !strings.Contains(out, "denied by the operator") {
		t.Fatalf("--deny: %s", out)
	}
	code, out, _ = e.run("--profile", "prod", "mcp", "config", "--access", "operate", "--deny", "dropDatabase")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(out), &cfg); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got := strings.Join(cfg.MCPServers["kingres"].Args, " ")
	if want := "--config " + e.vars["KINGRES_CONFIG"] + " --profile prod mcp serve --access operate --confirm destructive --deny dropDatabase"; got != want {
		t.Fatalf("args: %s", got)
	}
	if strings.Contains(out, "tok-123") {
		t.Fatal("the config must not hold a token")
	}
}
