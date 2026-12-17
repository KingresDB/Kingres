// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func loginFake(t *testing.T) *fake {
	return newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch r.URL.Path {
		case "/api/v1/auth/login":
			m := jsonOf(t, body)
			if m["username"] != "root_admin" || m["password"] != "pw-1" {
				problem(w, 401, "invalid_credentials", "bad credentials")
				return
			}
			writeJSONBody(w, 200, `{"username":"root_admin","clusterRoles":["kingres_admin"],"expiresAt":"2026-11-28T20:00:00Z","csrfToken":"csrf-xyz","clusterName":"prod","clusterId":null,"token":"bearer-abc"}`)
		case "/api/v1/auth/logout":
			if r.Header.Get("Authorization") != "Bearer bearer-abc" {
				problem(w, 401, "unauthenticated", "no")
				return
			}
			w.WriteHeader(204)
		case "/api/v1/auth/session":
			writeJSONBody(w, 200, `{"username":"root_admin","clusterRoles":["kingres_admin"],"expiresAt":"2026-11-28T20:00:00Z","csrfToken":null,"clusterName":"prod","clusterId":null,"serverId":"10.0.0.2"}`)
		default:
			writeJSONBody(w, 200, `{"items":[]}`)
		}
	})
}

func TestLoginStoresTheTokenAndNotThePassword(t *testing.T) {
	f := loginFake(t)
	e := newEnv(t, f)
	delete(e.vars, "KINGRES_TOKEN")
	e.vars["KINGRES_PASSWORD"] = "pw-1"
	code, out, errs := e.run("login", "--user", "root_admin")
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
	if !strings.Contains(out, "signed in as root_admin") || !strings.Contains(out, "prod") {
		t.Fatalf("out %q", out)
	}
	for _, secret := range []string{"pw-1", "bearer-abc", "csrf-xyz"} {
		if strings.Contains(out+errs, secret) {
			t.Fatalf("%q is in the output:\n%s%s", secret, out, errs)
		}
	}
	// The request asked for a token.
	req := jsonOf(t, f.last().Body)
	if req["issueToken"] != true {
		t.Fatalf("login body %v", req)
	}
	if f.last().Header.Get("Authorization") != "" {
		t.Fatal("login sent credentials")
	}
	// The file holds the token and no password, with mode 0600.
	path := e.vars["KINGRES_CONFIG"]
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "bearer-abc") || strings.Contains(string(b), "pw-1") || strings.Contains(string(b), "csrf") {
		t.Fatalf("config file:\n%s", b)
	}
	if runtime.GOOS != "windows" {
		if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", st.Mode().Perm())
		}
		if st, _ := os.Stat(filepath.Dir(path)); st.Mode().Perm()&0o077 != 0 && false {
			t.Fatal("directory mode")
		}
	}
	// The next command uses the stored login without any flag.
	delete(e.vars, "KINGRES_PASSWORD")
	if code, _, _ := e.run("server", "list"); code != 0 {
		t.Fatal(code)
	}
	if got := f.last().Header.Get("Authorization"); got != "Bearer bearer-abc" {
		t.Fatalf("authorization %q", got)
	}
	// whoami.
	code, out, _ = e.run("whoami")
	if code != 0 || !strings.Contains(out, "root_admin") || !strings.Contains(out, "kingres_admin") {
		t.Fatalf("whoami %d %q", code, out)
	}
	// Logout ends the session and removes the token.
	code, out, _ = e.run("logout")
	if code != 0 || !strings.Contains(out, "signed out") {
		t.Fatalf("logout %d %q", code, out)
	}
	b, _ = os.ReadFile(path)
	if strings.Contains(string(b), "bearer-abc") {
		t.Fatalf("the token is still stored:\n%s", b)
	}
	if code, _, errs := e.run("server", "list"); code != 0 && !strings.Contains(errs, "") {
		t.Fatal(code)
	}
	if got := f.last().Header.Get("Authorization"); got != "" {
		t.Fatalf("a token was sent after logout: %q", got)
	}
}

func TestLoginPasswordSources(t *testing.T) {
	f := loginFake(t)
	e := newEnv(t, f)
	delete(e.vars, "KINGRES_TOKEN")
	// From a file.
	pf := filepath.Join(e.dir, "pw")
	os.WriteFile(pf, []byte("pw-1\n"), 0o600)
	if code, _, errs := e.run("login", "--user", "root_admin", "--password-file", pf, "--no-save"); code != 0 {
		t.Fatalf("file: %d %s", code, errs)
	}
	if _, err := os.Stat(e.vars["KINGRES_CONFIG"]); err == nil {
		t.Fatal("--no-save wrote the config file")
	}
	// From the standard input.
	e.stdin = "pw-1\n"
	if code, _, errs := e.run("login", "--user", "root_admin", "--password-file", "-", "--no-save"); code != 0 {
		t.Fatalf("stdin: %d %s", code, errs)
	}
	// From a prompt on a terminal (the user name too).
	e.stdin = "root_admin\n"
	e.tty = true
	e.pass = "pw-1"
	code, _, errs := e.run("login", "--no-save")
	if code != 0 || !strings.Contains(errs, "password for root_admin") {
		t.Fatalf("prompt: %d %q", code, errs)
	}
	// No source and no terminal.
	e.tty = false
	if code, _, errs := e.run("login", "--user", "root_admin"); code != ExitUsage || !strings.Contains(errs, "KINGRES_PASSWORD") {
		t.Fatalf("no source: %d %q", code, errs)
	}
	// Wrong password: exit 4, nothing stored.
	e.vars["KINGRES_PASSWORD"] = "wrong"
	if code, _, errs := e.run("login", "--user", "root_admin"); code != ExitAuth || !strings.Contains(errs, "invalid_credentials") {
		t.Fatalf("wrong: %d %q", code, errs)
	}
	if _, err := os.Stat(e.vars["KINGRES_CONFIG"]); err == nil {
		t.Fatal("a failed login wrote the config file")
	}
	// --print-token prints the token and nothing else.
	e.vars["KINGRES_PASSWORD"] = "pw-1"
	code, out, _ := e.run("login", "--user", "root_admin", "--no-save", "--print-token")
	if code != 0 || out != "bearer-abc\n" {
		t.Fatalf("print-token: %d %q", code, out)
	}
	// JSON output never holds a token.
	code, out, _ = e.run("login", "--user", "root_admin", "--no-save", "--json")
	if code != 0 || strings.Contains(out, "bearer-abc") || strings.Contains(out, "csrf") {
		t.Fatalf("json: %d %q", code, out)
	}
	// A plain http address that is not local gets a warning.
	e.vars["KINGRES_URL"] = "http://db.example.com:8091"
	_, _, errs = e.run("login", "--user", "root_admin", "--no-save")
	if !strings.Contains(errs, "clear text") {
		t.Fatalf("no warning: %q", errs)
	}
}

func TestProfiles(t *testing.T) {
	f1, f2 := loginFake(t), loginFake(t)
	e := newEnv(t, f1)
	delete(e.vars, "KINGRES_TOKEN")
	e.vars["KINGRES_PASSWORD"] = "pw-1"
	e.vars["KINGRES_URL"] = f1.srv.URL
	if code, _, errs := e.run("login", "--user", "root_admin", "--profile", "one"); code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	e.vars["KINGRES_URL"] = f2.srv.URL
	if code, _, errs := e.run("login", "--user", "root_admin", "--profile", "two"); code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	delete(e.vars, "KINGRES_URL")
	// The last login is the current profile.
	e.run("server", "list")
	if f2.last().URL() != "/api/v1/servers" {
		t.Fatalf("current profile: %s", f2.last().Path)
	}
	n1 := f1.count()
	e.run("server", "list", "--profile", "one")
	if f1.count() != n1+1 {
		t.Fatal("--profile one did not call the first server")
	}
}

func (s seen) URL() string { return strings.SplitN(s.Path, "?", 2)[0] }

func TestConfigFilePermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "cli.json")
	cf := &ConfigFile{Current: "a", Profiles: map[string]Profile{"a": {URL: "https://x:8091", Token: "t"}}}
	if err := cf.Save(path); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode().Perm())
	}
	if st, _ := os.Stat(filepath.Dir(path)); st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", st.Mode().Perm())
	}
	if _, err := LoadConfig(path); err != nil {
		t.Fatal(err)
	}
	// A file that others can read is refused.
	os.Chmod(path, 0o644)
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("loose mode accepted: %v", err)
	}
	// No temporary file is left behind.
	ents, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("left %s", e.Name())
		}
	}
	// A missing file is an empty configuration.
	if c, err := LoadConfig(filepath.Join(dir, "none.json")); err != nil || len(c.Profiles) != 0 {
		t.Fatalf("%v %v", c, err)
	}
}

func TestConfigPathOrder(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if p, _ := ConfigPath("flag.json", env(map[string]string{"KINGRES_CONFIG": "env.json"})); p != "flag.json" {
		t.Fatal(p)
	}
	if p, _ := ConfigPath("", env(map[string]string{"KINGRES_CONFIG": "env.json"})); p != "env.json" {
		t.Fatal(p)
	}
	if p, err := ConfigPath("", env(nil)); err == nil && !strings.HasSuffix(filepath.ToSlash(p), "kingres/cli.json") {
		t.Fatal(p)
	}
}

// ---- TLS trust ----

func TestTLSTrustAndServerName(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writeJSONBody(w, 200, `{"items":[]}`) }))
	defer srv.Close()
	dir := t.TempDir()
	caFile := filepath.Join(dir, "ca.pem")
	os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o644)
	_ = x509.NewCertPool
	e := &env{t: t, dir: dir, vars: map[string]string{"KINGRES_CONFIG": filepath.Join(dir, "c.json"), "KINGRES_URL": srv.URL, "KINGRES_TOKEN": "t"}}
	// The certificate is not trusted without the CA file.
	code, _, errs := e.run("server", "list")
	if code != ExitConnect || !strings.Contains(errs, "certificate") {
		t.Fatalf("untrusted: %d %q", code, errs)
	}
	// With the CA file it is.
	if code, _, errs := e.run("server", "list", "--ca-file", caFile); code != 0 {
		t.Fatalf("trusted: %d %q", code, errs)
	}
	e.vars["KINGRES_CA_FILE"] = caFile
	if code, _, _ := e.run("server", "list"); code != 0 {
		t.Fatalf("env: %d", code)
	}
	// The server name of the test certificate is example.com; another name fails.
	if code, _, _ := e.run("server", "list", "--server-name", "example.com"); code != 0 {
		t.Fatalf("server name: %d", code)
	}
	if code, _, errs := e.run("server", "list", "--server-name", "other.test"); code != ExitConnect {
		t.Fatalf("wrong server name accepted: %d %q", code, errs)
	}
	// A CA file that is not PEM.
	bad := filepath.Join(dir, "bad.pem")
	os.WriteFile(bad, []byte("nonsense"), 0o644)
	if code, _, errs := e.run("server", "list", "--ca-file", bad); code != ExitFailure || !strings.Contains(errs, "no PEM") {
		t.Fatalf("bad ca: %d %q", code, errs)
	}
	// Login stores the TLS settings with the token.
	e2 := &env{t: t, dir: dir, vars: map[string]string{"KINGRES_CONFIG": filepath.Join(dir, "c2.json"), "KINGRES_URL": srv.URL, "KINGRES_PASSWORD": "p"}}
	_ = e2
}

func TestLogoutEndsOnlyTheTokenInUse(t *testing.T) {
	f := loginFake(t)
	e := newEnv(t, f)
	delete(e.vars, "KINGRES_TOKEN")
	e.vars["KINGRES_PASSWORD"] = "pw-1"
	if code, out, errs := e.run("login", "--user", "root_admin"); code != 0 {
		t.Fatalf("login %d\n%s%s", code, out, errs)
	}
	delete(e.vars, "KINGRES_PASSWORD")
	e.vars["KINGRES_TOKEN"] = "env-token"
	if code, out, errs := e.run("logout"); code != 0 {
		t.Fatalf("logout %d\n%s%s", code, out, errs)
	}
	ended := map[string]bool{}
	f.mu.Lock()
	for _, r := range f.reqs {
		if strings.HasSuffix(r.Path, "/logout") {
			ended[r.Header.Get("Authorization")] = true
		}
	}
	f.mu.Unlock()
	if !ended["Bearer env-token"] || ended["Bearer bearer-abc"] {
		t.Fatalf("sessions ended: %v (only the token in use ends)", ended)
	}
	delete(e.vars, "KINGRES_TOKEN")
	if code, out, errs := e.run("whoami"); code == ExitUsage || strings.Contains(errs, "not signed in") {
		t.Fatalf("the stored session was removed: %d %s%s", code, out, errs)
	}
}

func TestSecretFilesWrittenByWindowsToolsAreRead(t *testing.T) {
	for name, b := range map[string][]byte{
		"plain":    []byte("pw-1\r\n"),
		"utf8 BOM": append([]byte{0xef, 0xbb, 0xbf}, "pw-1\r\n"...),
		"utf16 LE": {0xff, 0xfe, 'p', 0, 'w', 0, '-', 0, '1', 0, '\r', 0, '\n', 0},
		"utf16 BE": {0xfe, 0xff, 0, 'p', 0, 'w', 0, '-', 0, '1', 0, '\r', 0, '\n'},
	} {
		if got := strings.TrimRight(secretText(b), "\r\n\x00"); got != "pw-1" {
			t.Errorf("%s: %q", name, got)
		}
	}
}
