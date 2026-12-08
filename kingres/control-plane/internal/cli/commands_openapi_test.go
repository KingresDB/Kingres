// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
)

func openapiServer(t *testing.T, revision string) *fake {
	t.Helper()
	return newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		switch r.URL.Path {
		case "/api/v1/openapi.yaml":
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = w.Write([]byte("openapi: 3.1.0\ninfo:\n  title: T\n  version: " + revision + "\npaths: {}\n"))
		case "/api/v1/openapi.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"openapi":"3.1.0","info":{"title":"T","version":"` + revision + `"},"paths":{}}`))
		default:
			problem(w, 404, "not_found", "no")
		}
	})
}

func TestOpenAPICommandWritesTheBytesItReceived(t *testing.T) {
	f := openapiServer(t, contract.Revision)
	e := newEnv(t, f)
	code, out, errs := e.run("openapi")
	if code != 0 || !strings.HasPrefix(out, "openapi: 3.1.0\ninfo:") || !strings.Contains(out, "version: "+contract.Revision+"\n") {
		t.Fatalf("yaml: %d %q %q", code, out, errs)
	}
	if got := f.last(); got.Method != "GET" || got.Path != "/api/v1/openapi.yaml" || got.Header.Get("Authorization") != "Bearer tok-123" {
		t.Errorf("request %+v", got)
	}
	code, out, _ = e.run("openapi", "--format", "json")
	if code != 0 || !strings.HasPrefix(out, `{"openapi":"3.1.0"`) || f.last().Path != "/api/v1/openapi.json" {
		t.Fatalf("json: %d %q %q", code, out, f.last().Path)
	}
	file := filepath.Join(e.dir, "doc.yaml")
	if err := os.WriteFile(file, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ = e.run("openapi", "--out", file)
	b, _ := os.ReadFile(file)
	if code != 0 || out != "" || !strings.HasPrefix(string(b), "openapi: 3.1.0") {
		t.Fatalf("--out: %d %q %q", code, out, b)
	}
	if left, _ := filepath.Glob(file + ".*.part"); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
	if code, _, _ := e.run("openapi", "--format", "xml"); code != ExitUsage {
		t.Errorf("--format xml: exit %d", code)
	}
	if code, _, _ := e.run("openapi", "extra"); code != ExitUsage {
		t.Errorf("an argument: exit %d", code)
	}
}

func TestOpenAPICheckComparesTheRevisions(t *testing.T) {
	for _, format := range []string{"yaml", "json"} {
		same := newEnv(t, openapiServer(t, contract.Revision))
		code, out, errs := same.run("openapi", "--check", "--format", format)
		if code != 0 || !strings.Contains(out, contract.Revision) || strings.Contains(out, "openapi: 3.1.0") {
			t.Errorf("%s equal: %d %q %q", format, code, out, errs)
		}
		diff := newEnv(t, openapiServer(t, "9.9.9"))
		code, out, errs = diff.run("openapi", "--check", "--format", format)
		if code != ExitFailure || out != "" || !strings.Contains(errs, "9.9.9") || !strings.Contains(errs, contract.Revision) {
			t.Errorf("%s different: %d %q %q", format, code, out, errs)
		}
	}
	// The bytes are still written with --out even when the revisions differ, and the exit code says so.
	e := newEnv(t, openapiServer(t, "9.9.9"))
	file := filepath.Join(e.dir, "d.json")
	if code, _, _ := e.run("openapi", "--check", "--format", "json", "--out", file); code != ExitFailure {
		t.Errorf("exit %d", code)
	}
	if _, err := os.Stat(file); err != nil {
		t.Errorf("the document was not written: %v", err)
	}
}

func TestOpenAPIAnswersMapToExitCodes(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) { problem(w, 401, "unauthenticated", "sign in") })
	e := newEnv(t, f)
	if code, _, errs := e.run("openapi"); code != ExitAuth {
		t.Errorf("exit %d %q", code, errs)
	}
	g := newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) { writeJSONBody(w, 200, `{"nothing":1}`) })
	if code, _, _ := newEnv(t, g).run("openapi", "--check"); code != ExitFailure {
		t.Errorf("a non-document: exit %d", code)
	}
}
