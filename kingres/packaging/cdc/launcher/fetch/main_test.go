// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeTool stands in for kingres-cdc-driver: it records its arguments in a file.
func fakeTool(t *testing.T, dir string) (string, string) {
	t.Helper()
	log := filepath.Join(dir, "calls")
	p := filepath.Join(dir, "tool.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n[ -f \"$6\" ] || exit 7\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p, log
}

func serve(t *testing.T, body string, needAuth bool) (*httptest.Server, *http.Client) {
	t.Helper()
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if needAuth {
			if u, p, ok := r.BasicAuth(); !ok || u != "bob" || p != "pw" {
				w.WriteHeader(401)
				return
			}
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s, s.Client()
}

func sum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func TestRunAcceptsAMatchingDigestAndHandsTheFileToTheTool(t *testing.T) {
	dir := t.TempDir()
	tool, log := fakeTool(t, dir)
	s, c := serve(t, "PK\x03\x04jar", false)
	err := run([]Driver{{Kind: "oracle", URL: s.URL + "/x/ojdbc11.jar", SHA256: sum("PK\x03\x04jar")}}, c, tool, dir)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "add --kind oracle --sha256 "+sum("PK\x03\x04jar")) || !strings.Contains(string(b), "ojdbc11.jar") {
		t.Fatalf("the tool was called with %q", b)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, ".stage-*")); len(m) != 0 {
		t.Fatalf("a staging directory stayed: %v", m)
	}
}

func TestRunRefusesAWrongDigestAndNeverCallsTheTool(t *testing.T) {
	dir := t.TempDir()
	tool, log := fakeTool(t, dir)
	s, c := serve(t, "PK\x03\x04other", false)
	err := run([]Driver{{Kind: "db2", URL: s.URL + "/jcc.jar", SHA256: sum("PK\x03\x04jar")}}, c, tool, dir)
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("want a refusal, got %v", err)
	}
	if _, e := os.Stat(log); e == nil {
		t.Fatal("the tool was called for a file with the wrong digest")
	}
	if m, _ := filepath.Glob(filepath.Join(dir, ".stage-*")); len(m) != 0 {
		t.Fatalf("a staging directory stayed: %v", m)
	}
}

func TestRunUsesTheLoginOfAPrivateMirror(t *testing.T) {
	dir := t.TempDir()
	tool, _ := fakeTool(t, dir)
	auth := filepath.Join(dir, "auth")
	_ = os.MkdirAll(auth, 0o755)
	_ = os.WriteFile(filepath.Join(auth, "username"), []byte("bob\n"), 0o600)
	_ = os.WriteFile(filepath.Join(auth, "password"), []byte("pw\n"), 0o600)
	s, c := serve(t, "PK\x03\x04x", true)
	if err := run([]Driver{{Kind: "mysql", URL: s.URL + "/mysql-connector.jar", SHA256: sum("PK\x03\x04x"), AuthDir: auth}}, c, tool, dir); err != nil {
		t.Fatal(err)
	}
	if err := run([]Driver{{Kind: "mysql", URL: s.URL + "/mysql-connector.jar", SHA256: sum("PK\x03\x04x")}}, c, tool, dir); err == nil {
		t.Fatal("a download without the login succeeded against a server that needs it")
	}
}

func TestValidate(t *testing.T) {
	ok := Driver{Kind: "oracle", URL: "https://example.com/a/ojdbc11.jar", SHA256: strings.Repeat("a", 64)}
	if validate(ok) != nil {
		t.Fatal("a good entry was refused")
	}
	for name, d := range map[string]Driver{
		"http":   {Kind: "oracle", URL: "http://example.com/a.jar", SHA256: ok.SHA256},
		"login":  {Kind: "oracle", URL: "https://u:p@example.com/a.jar", SHA256: ok.SHA256},
		"kind":   {Kind: "mssql", URL: ok.URL, SHA256: ok.SHA256},
		"digest": {Kind: "oracle", URL: ok.URL, SHA256: "abc"},
		"nonhex": {Kind: "oracle", URL: ok.URL, SHA256: strings.Repeat("g", 64)},
	} {
		if validate(d) == nil {
			t.Errorf("%s: an entry that must be refused was accepted", name)
		}
	}
	for _, u := range []string{"https://e.com/", "https://e.com/a.zip", "https://e.com/.hidden.jar", "https://e.com/a%20b.jar"} {
		if _, err := fileName(Driver{Kind: "oracle", URL: u}); err == nil {
			t.Errorf("file name of %s accepted", u)
		}
	}
	if err := run([]Driver{ok, ok}, nil, "x", t.TempDir()); err == nil {
		t.Error("two entries of one kind and file name accepted")
	}
}

func TestRedirectToHTTPIsRefused(t *testing.T) {
	c := client()
	req, _ := http.NewRequest("GET", "http://example.com/x", nil)
	if err := c.CheckRedirect(req, nil); err == nil {
		t.Fatal("a redirect to http was followed")
	}
}
