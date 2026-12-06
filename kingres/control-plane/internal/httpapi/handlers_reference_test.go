// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/apidoc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contracttest"
)

const (
	yamlPath = "/api/v1/openapi.yaml"
	jsonPath = "/api/v1/openapi.json"
)

func gunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Q61-1: the document needs a sign-in; every cluster role may read it.
func TestOpenAPIDocumentNeedsASignInAndAnyRoleMayRead(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	for _, p := range []string{yamlPath, jsonPath} {
		wantProblem(t, e.do(req{method: "GET", path: p}), 401, "unauthenticated")
		wantProblem(t, e.do(req{method: "GET", path: p, bearer: "not-a-token"}), 401, "unauthenticated")
		for _, role := range auth.ClusterRoles {
			if w := e.do(req{method: "GET", path: p, bearer: e.token(role)}); w.Code != http.StatusOK {
				t.Errorf("%s as %s: %d %s", p, role, w.Code, w.Body.String())
			}
		}
		// A session with no cluster role is not signed in for the API.
		cookie, _ := e.cookieSession(auth.RoleReadonly)
		if w := e.do(req{method: "GET", path: p, cookie: cookie}); w.Code != http.StatusOK {
			t.Errorf("%s with a cookie session: %d", p, w.Code)
		}
	}
}

// The served bytes are the contract file of this build, byte for byte, and the JSON is the same document.
func TestServedBytesAreTheEmbeddedBytes(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	tok := e.token(auth.RoleReadonly)

	want, err := apidoc.YAML()
	if err != nil {
		t.Fatal(err)
	}
	// The embedded copy is the contract file (the project gate fails, not skips, when the file is missing).
	file, err := os.ReadFile(contracttest.Path(t))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, apidoc.Normalize(file)) {
		t.Fatal("the embedded document differs from kingres/api/openapi.yaml; run: go generate ./internal/contract")
	}

	w := e.do(req{method: "GET", path: yamlPath, bearer: tok})
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), want) {
		t.Fatalf("plain yaml: %d, %d bytes, want %d equal bytes", w.Code, w.Body.Len(), len(want))
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/yaml" {
		t.Errorf("Content-Type %q", ct)
	}
	if w.Header().Get("Content-Encoding") != "" {
		t.Error("plain request got Content-Encoding")
	}
	wz := e.do(req{method: "GET", path: yamlPath, bearer: tok, header: map[string]string{"Accept-Encoding": "gzip"}})
	if wz.Code != 200 || wz.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip yaml: %d %q", wz.Code, wz.Header().Get("Content-Encoding"))
	}
	if !bytes.Equal(gunzip(t, wz.Body.Bytes()), want) {
		t.Error("gzip yaml differs from the embedded document")
	}
	// The embedded bytes are sent as they are, nothing is compressed per request.
	if g, _ := apidoc.Gzip(apidoc.KindYAML); !bytes.Equal(g, wz.Body.Bytes()) {
		t.Error("the gzip variant is not the embedded compressed copy")
	}

	wj := e.do(req{method: "GET", path: jsonPath, bearer: tok})
	if wj.Code != 200 || wj.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("json: %d %q", wj.Code, wj.Header().Get("Content-Type"))
	}
	jz := e.do(req{method: "GET", path: jsonPath, bearer: tok, header: map[string]string{"Accept-Encoding": "gzip, br"}})
	if jz.Header().Get("Content-Encoding") != "gzip" || !bytes.Equal(gunzip(t, jz.Body.Bytes()), wj.Body.Bytes()) {
		t.Error("gzip json differs from plain json")
	}
	var doc struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
		Paths map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(wj.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	rev, err := apidoc.Revision()
	if err != nil || doc.Info.Version != rev {
		t.Errorf("json revision %q, embedded %q (%v)", doc.Info.Version, rev, err)
	}
	if _, ok := doc.Paths["/openapi.yaml"]; !ok {
		t.Error("the document does not describe its own operation")
	}
}

func TestOpenAPIDocumentCaching(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	tok := e.token(auth.RoleStats)
	for _, p := range []string{yamlPath, jsonPath} {
		first := e.do(req{method: "GET", path: p, bearer: tok})
		etag := first.Header().Get("ETag")
		if !strings.HasPrefix(etag, `"sha256-`) || strings.HasSuffix(etag, "-gzip\"") {
			t.Fatalf("%s ETag %q", p, etag)
		}
		if cc := first.Header().Get("Cache-Control"); cc != "private, no-cache" {
			t.Errorf("%s Cache-Control %q (the default no-store must not replace it)", p, cc)
		}
		if v := first.Header().Get("Vary"); v != "Accept-Encoding" {
			t.Errorf("%s Vary %q", p, v)
		}
		if first.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: nosniff missing", p)
		}
		nm := e.do(req{method: "GET", path: p, bearer: tok, header: map[string]string{"If-None-Match": etag}})
		if nm.Code != http.StatusNotModified || nm.Body.Len() != 0 {
			t.Errorf("%s If-None-Match: %d with %d bytes", p, nm.Code, nm.Body.Len())
		}
		other := e.do(req{method: "GET", path: p, bearer: tok, header: map[string]string{"If-None-Match": `"sha256-00"`}})
		if other.Code != 200 {
			t.Errorf("%s with another ETag: %d", p, other.Code)
		}
		// The gzip variant is another representation with its own validator.
		gzr := e.do(req{method: "GET", path: p, bearer: tok, header: map[string]string{"Accept-Encoding": "gzip"}})
		zetag := gzr.Header().Get("ETag")
		if zetag == etag || !strings.HasSuffix(zetag, `-gzip"`) {
			t.Errorf("%s gzip ETag %q, plain %q", p, zetag, etag)
		}
		if nm := e.do(req{method: "GET", path: p, bearer: tok, header: map[string]string{"Accept-Encoding": "gzip", "If-None-Match": zetag}}); nm.Code != http.StatusNotModified {
			t.Errorf("%s gzip If-None-Match: %d", p, nm.Code)
		}
		if wrong := e.do(req{method: "GET", path: p, bearer: tok, header: map[string]string{"If-None-Match": zetag}}); wrong.Code != 200 {
			t.Errorf("%s plain request with the gzip ETag: %d", p, wrong.Code)
		}
		// A byte range is served (206) over the same ETag.
		rg := e.do(req{method: "GET", path: p, bearer: tok, header: map[string]string{"Range": "bytes=0-9"}})
		if rg.Code != http.StatusPartialContent || rg.Body.Len() != 10 || !bytes.Equal(rg.Body.Bytes(), first.Body.Bytes()[:10]) {
			t.Errorf("%s range: %d, %d bytes", p, rg.Code, rg.Body.Len())
		}
	}
}

func TestOpenAPIDocumentRefusals(t *testing.T) {
	// An uninitialized server answers 503 like every operation outside Health and Setup.
	un := newEnv(t)
	wantProblem(t, un.do(req{method: "GET", path: yamlPath, bearer: un.token(auth.RoleAdmin)}), 503, "node_uninitialized")

	e := newEnv(t)
	e.initialize()
	tok := e.token(auth.RoleAdmin)
	for _, m := range []string{"POST", "PUT", "DELETE", "HEAD"} {
		if w := e.do(req{method: m, path: yamlPath, bearer: tok}); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d, want 405", m, w.Code)
		}
	}
	// Only the base path serves it.
	for _, p := range []string{"/openapi.json", "/openapi.yaml", "/docs/openapi.json"} {
		if w := e.do(req{method: "GET", path: p, bearer: tok}); strings.Contains(w.Header().Get("Content-Type"), "yaml") || bytes.HasPrefix(w.Body.Bytes(), []byte(`{"openapi"`)) {
			t.Errorf("%s served the document", p)
		}
	}
}

func TestAcceptsGzipTokens(t *testing.T) {
	for in, want := range map[string]bool{
		"": false, "gzip": true, "GZIP": true, "deflate, gzip;q=0.5": true, "gzip;q=0": false, "*": true,
		"identity": false, "br, deflate": false, "*;q=0": false, "gzip;q=0, *": false,
	} {
		if got := apidoc.IsGzip(in); got != want {
			t.Errorf("IsGzip(%q) = %v, want %v", in, got, want)
		}
	}
}

// OPTIONS is a method the contract does not list: the router answers 405 with Allow, with or without a session, and never the document.
func TestOptionsOnTheDocumentLeaksNothing(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	for _, p := range []string{yamlPath, jsonPath} {
		for _, bearer := range []string{"", e.token(auth.RoleAdmin)} {
			w := e.do(req{method: "OPTIONS", path: p, bearer: bearer})
			if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET" {
				t.Errorf("OPTIONS %s (bearer %v): %d Allow %q", p, bearer != "", w.Code, w.Header().Get("Allow"))
			}
			if bytes.Contains(w.Body.Bytes(), []byte("openapi: 3.1.0")) || bytes.HasPrefix(w.Body.Bytes(), []byte(`{"openapi"`)) {
				t.Errorf("OPTIONS %s returned the document", p)
			}
		}
	}
}
