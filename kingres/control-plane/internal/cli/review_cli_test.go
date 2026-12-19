// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A relative --ca-file given to login is stored as an absolute path: a later command (or the MCP client's
// 'mcp serve') runs in another directory, where the relative name is another file or none.
func TestLoginStoresTheCAFileAsAnAbsolutePath(t *testing.T) {
	f := loginFake(t)
	e := newEnv(t, f)
	delete(e.vars, "KINGRES_TOKEN")
	e.vars["KINGRES_PASSWORD"] = "pw-1"
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
	if err := os.WriteFile(filepath.Join(dir, "ca.pem"), pemOfATestCertificate(), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := e.run("login", "--user", "root_admin", "--ca-file", "ca.pem"); code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
	cf, err := LoadConfig(e.vars["KINGRES_CONFIG"])
	if err != nil {
		t.Fatal(err)
	}
	got := cf.Profiles[cf.Current].CAFile
	if !filepath.IsAbs(got) || filepath.Base(got) != "ca.pem" {
		t.Fatalf("the stored CA file is %q, want the absolute path of ca.pem", got)
	}
}

func pemOfATestCertificate() []byte {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
}

// 'mcp config' names the profile in use, and the config file of KINGRES_CONFIG: the MCP client starts the server later,
// in another environment, and a 'kingres-cli login' of another cluster must not move the agent there.
func TestMCPConfigPinsTheProfileAndTheConfigFile(t *testing.T) {
	e := newEnv(t, newFake(t, nil))
	cf := &ConfigFile{Current: "work", Profiles: map[string]Profile{"work": {URL: "https://db1.example.com:8091", Username: "agent", Token: "t"}}}
	if err := cf.Save(e.vars["KINGRES_CONFIG"]); err != nil {
		t.Fatal(err)
	}
	code, out, errs := e.run("mcp", "config")
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Args []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(out), &cfg); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	args := cfg.MCPServers["kingres"].Args
	got := strings.Join(args, " ")
	want := "--config " + e.vars["KINGRES_CONFIG"] + " --profile work mcp serve"
	if !strings.HasPrefix(got, want) {
		t.Fatalf("args %q, want them to start with %q", got, want)
	}
	if strings.Contains(out, `"t"`) {
		t.Fatal("the entry holds the token")
	}
}
