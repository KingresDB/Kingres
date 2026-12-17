// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// `upgrade upload add` sends the sums and the note first, one upload for each file, in chunks, with the operations of the release files (not the data uploads).
func TestUpgradeUploadSendsTheSumsAndTheNoteFirst(t *testing.T) {
	var mu sync.Mutex
	var created []string
	got := map[string]int{}
	next := 0
	size := map[string]int64{}
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		mu.Lock()
		defer mu.Unlock()
		p := strings.TrimPrefix(r.URL.Path, "/api/v1")
		switch {
		case r.Method == "POST" && p == "/upgrade/uploads":
			m := jsonOf(t, body)
			if _, has := m["purpose"]; has {
				t.Errorf("an upgrade upload has no purpose: %v", m)
			}
			next++
			id := strconv.Itoa(next)
			created = append(created, m["fileName"].(string))
			size[id] = int64(m["sizeBytes"].(float64))
			writeJSONBody(w, 201, fmt.Sprintf(`{"uploadId":%q,"state":"receiving","fileName":%q,"sizeBytes":%d,"offset":0,"chunkBytesMax":131072,"chunkAlign":65536,"sha256":null}`, id, m["fileName"], size[id]))
		case r.Method == "PATCH" && strings.HasPrefix(p, "/upgrade/uploads/"):
			id := strings.TrimPrefix(p, "/upgrade/uploads/")
			off, _ := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
			got[id] += len(body)
			w.Header().Set("Upload-Offset", strconv.FormatInt(off+int64(len(body)), 10))
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected %s %s", r.Method, p)
			w.WriteHeader(500)
		}
	})
	e := newEnv(t, f)
	dir := t.TempDir()
	mk := func(name string, n int) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, make([]byte, n), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	pkg, note, sums := mk("kingres_0.3.0+pg18-1_amd64.deb", 200000), mk("kingres-SHA256SUMS.note", 300), mk("kingres-SHA256SUMS", 400)
	code, out, errs := e.run("upgrade", "upload", "add", pkg, note, sums)
	if code != ExitOK {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
	if strings.Join(created, ",") != "kingres-SHA256SUMS,kingres-SHA256SUMS.note,kingres_0.3.0+pg18-1_amd64.deb" {
		t.Errorf("order %v", created)
	}
	if got["3"] != 200000 || got["1"] != 400 || got["2"] != 300 {
		t.Errorf("bytes %v", got)
	}
	if lines := strings.Split(strings.TrimSpace(out), "\n"); len(lines) != 3 || !strings.HasPrefix(lines[0], "1\tkingres-SHA256SUMS") {
		t.Errorf("out %q", out)
	}
	if c, _, _ := e.run("upgrade", "upload", "add"); c != ExitUsage {
		t.Errorf("no file: %d", c)
	}
	if c, _, _ := e.run("upgrade", "upload", "add", "--resume-upload", "7", sums, note); c != ExitUsage {
		t.Errorf("resume with two files: %d", c)
	}
}

// L12 of the review: a statement that is longer than the limit is refused, not cut.
func TestAStatementFromStandardInputIsNotCutAt64KiB(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	e.stdin = strings.Repeat("x", 64<<10+1)
	code, _, errs := e.run("upgrade", "key", "retire", strings.Repeat("ab", 32), "--statement-file", "-")
	if code != ExitUsage || !strings.Contains(errs, "larger than 64 KiB") {
		t.Fatalf("%d %s", code, errs)
	}
	e.stdin = strings.Repeat("x", 64<<10)
	if code, _, errs := e.run("upgrade", "key", "retire", strings.Repeat("ab", 32), "--statement-file", "-"); code != ExitOK {
		t.Fatalf("a statement of exactly 64 KiB: %d %s", code, errs)
	}
}

// The checksums of a release of 0.5.0 are several signed parts: every sums file goes before every note, and they all go before the manifest and the packages.
func TestUpgradeUploadSendsTheSignedPartsFirst(t *testing.T) {
	var mu sync.Mutex
	var created []string
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		mu.Lock()
		defer mu.Unlock()
		p := strings.TrimPrefix(r.URL.Path, "/api/v1")
		switch {
		case r.Method == "POST" && p == "/upgrade/uploads":
			m := jsonOf(t, body)
			created = append(created, m["fileName"].(string))
			writeJSONBody(w, 201, fmt.Sprintf(`{"uploadId":%q,"state":"receiving","fileName":%q,"sizeBytes":10,"offset":0,"chunkBytesMax":131072,"chunkAlign":65536,"sha256":null}`, strconv.Itoa(len(created)), m["fileName"]))
		case r.Method == "PATCH":
			w.Header().Set("Upload-Offset", "10")
			w.WriteHeader(204)
		case r.Method == "GET" && strings.HasPrefix(p, "/upgrade/uploads/"):
			// a chunk that failed in transport on a loaded machine makes the command ask where the upload is: it starts again at 0
			id := strings.TrimPrefix(p, "/upgrade/uploads/")
			writeJSONBody(w, 200, fmt.Sprintf(`{"uploadId":%q,"state":"receiving","fileName":"f","sizeBytes":10,"offset":0,"chunkBytesMax":131072,"chunkAlign":65536,"sha256":null}`, id))
		default:
			w.WriteHeader(500)
		}
	})
	e := newEnv(t, f)
	dir := t.TempDir()
	var args []string
	for _, n := range []string{"kingres_0.5.0+pg18-1_amd64.deb", "kingres-upgrade-0.5.0.json", "kingres-SHA256SUMS-pg18-deb.note", "kingres-SHA256SUMS-manifest.note", "kingres-SHA256SUMS-pg18-deb", "kingres-SHA256SUMS-manifest"} {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, make([]byte, 10), 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, p)
	}
	if code, out, errs := e.run(append([]string{"upgrade", "upload", "add"}, args...)...); code != ExitOK {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
	want := "kingres-SHA256SUMS-pg18-deb,kingres-SHA256SUMS-manifest,kingres-SHA256SUMS-pg18-deb.note,kingres-SHA256SUMS-manifest.note,kingres_0.5.0+pg18-1_amd64.deb,kingres-upgrade-0.5.0.json"
	if strings.Join(created, ",") != want {
		t.Errorf("order %v", created)
	}
}
