// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
)

// ---- downloads ----

func exportFixture(t *testing.T) ([]byte, *fake, *transferFake, *env) {
	content := bytes.Repeat([]byte("0123456789"), 1000)
	f, tf := newTransferFake(t, content)
	return content, f, tf, newEnv(t, f)
}

func TestDownloadWithoutSHA256IsRefusedUnlessAllowed(t *testing.T) {
	content, f, tf, e := exportFixture(t)
	tf.noSHA = true
	out := filepath.Join(e.dir, "x.csv")
	code, _, errs := e.run("export", "download", "11", "--out", out)
	if code != ExitFailure || !strings.Contains(errs, "no SHA-256") || !strings.Contains(errs, "--allow-unverified") {
		t.Fatalf("exit %d %q", code, errs)
	}
	for _, r := range f.reqs {
		if strings.HasSuffix(r.Path, "/content") {
			t.Fatal("the content was requested for an export that cannot be verified")
		}
	}
	code, _, errs = e.run("export", "download", "11", "--out", out, "--allow-unverified")
	if code != 0 || !strings.Contains(errs, "NOT verified") || !strings.Contains(errs, "no SHA-256") {
		t.Fatalf("allowed: exit %d %q", code, errs)
	}
	if b, _ := os.ReadFile(out); !bytes.Equal(b, content) {
		t.Fatal("content differs")
	}
	// The table export with --out has the same rule.
	tf.noSHA = true
	code, _, errs = e.run("table", "export", "sales/public.orders", "--out", filepath.Join(e.dir, "y.csv"))
	if code != ExitFailure || !strings.Contains(errs, "--allow-unverified") {
		t.Fatalf("table export: %d %q", code, errs)
	}
}

func TestShortBodyLeavesOnlyAPartFileAndTheNextRunContinues(t *testing.T) {
	content, _, tf, e := exportFixture(t)
	out := filepath.Join(e.dir, "x.csv")
	tf.cutBy = 100
	code, _, errs := e.run("export", "download", "11", "--out", out)
	if code != ExitConnect || !strings.Contains(errs, "bytes") || !strings.Contains(errs, "again") {
		t.Fatalf("short body: exit %d %q", code, errs)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("a file that looks complete was left after a short body")
	}
	if st, err := os.Stat(out + ".part"); err != nil || st.Size() != int64(len(content)-100) {
		t.Fatalf("part file: %v", err)
	}
	tf.cutBy = 0
	if code, _, errs := e.run("export", "download", "11", "--out", out); code != 0 {
		t.Fatalf("continue: %d %s", code, errs)
	}
	if b, _ := os.ReadFile(out); !bytes.Equal(b, content) {
		t.Fatal("content differs after the continued download")
	}
}

func TestWrongContentRangeIsRefused(t *testing.T) {
	content, _, tf, e := exportFixture(t)
	out := filepath.Join(e.dir, "x.csv")
	os.WriteFile(out+".part", content[:3000], 0o600)
	for _, bad := range []string{"bytes 0-9999/10000", "bytes 3000-9999/99999", "garbage", "bytes 3000-9999/*"} {
		tf.rangeHdr = bad
		code, _, errs := e.run("export", "download", "11", "--out", out)
		if code != ExitFailure || !strings.Contains(errs, "does not continue") {
			t.Fatalf("%q: exit %d %q", bad, code, errs)
		}
		if _, err := os.Stat(out); err == nil {
			t.Fatalf("%q: a file was put in place", bad)
		}
		if st, _ := os.Stat(out + ".part"); st.Size() != 3000 {
			t.Fatalf("%q: the partial file was changed (%d bytes)", bad, st.Size())
		}
	}
}

func TestFullSizeFileWithWrongContentIsNotPutInPlace(t *testing.T) {
	content, _, _, e := exportFixture(t)
	out := filepath.Join(e.dir, "x.csv")
	os.WriteFile(out+".part", bytes.Repeat([]byte("x"), len(content)), 0o600)
	code, _, errs := e.run("export", "download", "11", "--out", out)
	if code != ExitFailure || !strings.Contains(errs, "NOT put in place") {
		t.Fatalf("exit %d %q", code, errs)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("file in place")
	}
}

func TestPartLargerThanTheExportIsRefused(t *testing.T) {
	content, _, _, e := exportFixture(t)
	out := filepath.Join(e.dir, "x.csv")
	os.WriteFile(out+".part", bytes.Repeat([]byte("x"), len(content)+1), 0o600)
	if code, _, errs := e.run("export", "download", "11", "--out", out); code != ExitUsage || !strings.Contains(errs, "larger") {
		t.Fatalf("exit %d %q", code, errs)
	}
}

func TestPartThatIsASymlinkIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need a privilege on Windows")
	}
	_, _, _, e := exportFixture(t)
	out := filepath.Join(e.dir, "x.csv")
	target := filepath.Join(e.dir, "victim")
	os.WriteFile(target, []byte("keep"), 0o600)
	if err := os.Symlink(target, out+".part"); err != nil {
		t.Skip(err)
	}
	if code, _, errs := e.run("export", "download", "11", "--out", out); code != ExitUsage || !strings.Contains(errs, "not a regular file") {
		t.Fatalf("exit %d %q", code, errs)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Fatal("the target of the link was written")
	}
}

func TestFinalNameIsNeverReplaced(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "a.part"), filepath.Join(dir, "a")
	os.WriteFile(from, []byte("new"), 0o600)
	os.WriteFile(to, []byte("other"), 0o600)
	if err := moveNoReplace(from, to); err == nil {
		t.Fatal("an existing file was replaced")
	}
	if b, _ := os.ReadFile(to); string(b) != "other" {
		t.Fatal("the existing file changed")
	}
	os.Remove(to)
	if err := moveNoReplace(from, to); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(to); string(b) != "new" {
		t.Fatal("not moved")
	}
	if _, err := os.Stat(from); err == nil {
		t.Fatal("the part file is left")
	}
}

func TestStdoutDownloadChecksSizeAndHash(t *testing.T) {
	content, _, tf, e := exportFixture(t)
	code, out, _ := e.run("export", "download", "11", "--out", "-")
	if code != 0 || out != string(content) {
		t.Fatalf("whole: %d %d bytes", code, len(out))
	}
	tf.cutBy = 50
	code, out, errs := e.run("export", "download", "11", "--out", "-")
	if code != ExitConnect || !strings.Contains(errs, "partial") || len(out) != len(content)-50 {
		t.Fatalf("short: exit %d %q (%d bytes)", code, errs, len(out))
	}
	// Same size, other bytes: the hash says so.
	tf.cutBy = 0
	tf.sha = strings.Repeat("0", 64)
	code, _, errs = e.run("export", "download", "11", "--out", "-")
	if code != ExitFailure || !strings.Contains(errs, "SHA-256") {
		t.Fatalf("hash: exit %d %q", code, errs)
	}
}

func TestContentRangeParsing(t *testing.T) {
	for _, c := range []struct {
		in     string
		a, tot int64
		wantOK bool
	}{
		{"bytes 3000-9999/10000", 3000, 10000, true},
		{"bytes 0-0/1", 0, 1, true},
		{"bytes 5-4/10", 0, 0, false},
		{"bytes 0-10/10", 0, 0, false},
		{"bytes 0-1/*", 0, 0, false},
		{"items 0-1/2", 0, 0, false},
		{"", 0, 0, false},
	} {
		a, tot, ok := parseContentRange(c.in)
		if ok != c.wantOK || (ok && (a != c.a || tot != c.tot)) {
			t.Errorf("%q: %d %d %v", c.in, a, tot, ok)
		}
	}
}

// ---- uploads ----

func TestUploadRefusesAnOffsetThatDoesNotAdvance(t *testing.T) {
	for _, mode := range []string{"same", "none"} {
		f, tf := newTransferFake(t, nil)
		tf.sameOffset, tf.noOffset = mode == "same", mode == "none"
		e := newEnv(t, f)
		path, _ := randomFile(t, e.dir, "x.csv", 3*65536)
		done := make(chan struct{})
		var code int
		var errs string
		go func() { code, _, errs = e.run("table", "import", "sales/public.orders", "--file", path); close(done) }()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: the upload loops", mode)
		}
		if code == 0 || !strings.Contains(errs, "--resume-upload") {
			t.Fatalf("%s: exit %d %q", mode, code, errs)
		}
		// 1 create + a bounded number of chunk attempts (each with its look at the offset).
		if f.count() > 20 {
			t.Fatalf("%s: %d requests", mode, f.count())
		}
	}
}

func TestUploadStopsWhenTheServerKeepsRefusingTheOffset(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch r.Method {
		case "POST":
			writeJSONBody(w, 201, `{"uploadId":"42","state":"receiving","sizeBytes":131072,"offset":0,"chunkBytesMax":65536,"chunkAlign":65536}`)
		case "GET":
			writeJSONBody(w, 200, `{"uploadId":"42","state":"receiving","sizeBytes":131072,"offset":0,"chunkBytesMax":65536,"chunkAlign":65536}`)
		default:
			w.Header().Set("Upload-Offset", "0")
			problem(w, 409, "upload_offset_mismatch", "offset")
		}
	})
	e := newEnv(t, f)
	path, _ := randomFile(t, e.dir, "x.csv", 131072)
	code, _, errs := e.run("table", "import", "sales/public.orders", "--file", path)
	if code != ExitConflict || !strings.Contains(errs, "upload_offset_mismatch") {
		t.Fatalf("exit %d %q", code, errs)
	}
	if f.count() > 12 {
		t.Fatalf("%d requests", f.count())
	}
}

// ---- stall timeout ----

func TestDownloadStallEndsTheCommand(t *testing.T) {
	release := make(chan struct{})
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/content"):
			w.Header().Set("Content-Type", "text/csv")
			w.WriteHeader(200)
			w.Write([]byte("some bytes"))
			w.(http.Flusher).Flush()
			select {
			case <-release:
			case <-r.Context().Done():
			}
		default:
			writeJSONBody(w, 200, `{"exportId":"11","sizeBytes":1000,"sha256":"`+strings.Repeat("a", 64)+`"}`)
		}
	})
	t.Cleanup(func() { close(release) }) // runs before the server is closed
	e := newEnv(t, f)
	start := time.Now()
	code, _, errs := e.runReal("export", "download", "11", "--out", filepath.Join(e.dir, "x.csv"), "--stall-timeout", "300ms")
	if code != ExitConnect || !strings.Contains(errs, "stall-timeout") {
		t.Fatalf("exit %d %q", code, errs)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("too slow to end")
	}
	// The bytes that came are in the partial file for the next run.
	if b, _ := os.ReadFile(filepath.Join(e.dir, "x.csv.part")); string(b) != "some bytes" {
		t.Fatalf("part %q", b)
	}
}

func TestUploadStallEndsTheCommand(t *testing.T) {
	release := make(chan struct{})
	const size = 24 << 20
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {})
	t.Cleanup(func() { close(release) }) // runs before the server is closed
	f.h = func(w http.ResponseWriter, r *http.Request, body []byte) {
		if r.Method == "GET" {
			writeJSONBody(w, 200, `{"uploadId":"42","state":"receiving","sizeBytes":`+strconv.Itoa(size)+`,"offset":0,"chunkBytesMax":`+strconv.Itoa(size)+`,"chunkAlign":65536}`)
			return
		}
		if r.Method == "POST" {
			writeJSONBody(w, 201, `{"uploadId":"42","state":"receiving","sizeBytes":`+strconv.Itoa(size)+`,"offset":0,"chunkBytesMax":`+strconv.Itoa(size)+`,"chunkAlign":65536}`)
			return
		}
		select { // never reads the chunk
		case <-release:
		case <-r.Context().Done():
		}
	}
	// The fake reads the whole body before it calls the handler; use a raw handler instead.
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PATCH" {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.h(w, r, b)
	})
	e := newEnv(t, f)
	path, _ := randomFile(t, e.dir, "big.csv", size)
	start := time.Now()
	code, _, errs := e.runReal("table", "import", "sales/public.orders", "--file", path, "--stall-timeout", "500ms")
	if code == 0 || time.Since(start) > 30*time.Second {
		t.Fatalf("exit %d after %s: %q", code, time.Since(start), errs)
	}
	if !strings.Contains(errs, "stall-timeout") && !strings.Contains(errs, "resume-upload") {
		t.Fatalf("message %q", errs)
	}
}

// ---- the client ----

func TestServerAddressRules(t *testing.T) {
	for _, bad := range []string{
		"https://user:pw@db.example.com:8091",
		"https://db.example.com:8091/api",
		"https://db.example.com:8091?x=1",
		"https://db.example.com:8091#frag",
		"http://db.example.com:8091",
		"http://10.1.2.3:8091",
		"ftp://db",
		"db.example.com",
	} {
		if _, err := NewClient(Conn{URL: bad}); err == nil {
			t.Errorf("%q was accepted", bad)
		} else if strings.Contains(err.Error(), "pw@") {
			t.Errorf("the message shows the password: %v", err)
		}
	}
	for _, good := range []string{"https://db.example.com:8091", "https://db.example.com:8091/", "http://127.0.0.1:8091", "http://localhost:8091", "http://[::1]:8091"} {
		if _, err := NewClient(Conn{URL: good}); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
}

func TestNoCredentialsOverPlainHTTPToAnotherHost(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	e.vars["KINGRES_URL"] = "http://db.example.com:8091"
	e.vars["KINGRES_PASSWORD"] = "pw"
	for _, args := range [][]string{{"server", "list"}, {"login", "--user", "u", "--no-save"}} {
		code, _, errs := e.run(args...)
		if code != ExitUsage || !strings.Contains(errs, "refusing http://") {
			t.Fatalf("%v: exit %d %q", args, code, errs)
		}
	}
	if f.count() != 0 {
		t.Fatal("a request was made")
	}
}

func TestProxyIsNotUsedForPlainHTTP(t *testing.T) {
	cl, err := NewClient(Conn{URL: "http://127.0.0.1:8091"})
	if err != nil {
		t.Fatal(err)
	}
	tr := cl.http.Transport.(*http.Transport)
	t.Setenv("HTTP_PROXY", "http://proxy.invalid:3128")
	req, _ := http.NewRequest("GET", "http://127.0.0.1:8091/x", nil)
	if u, err := tr.Proxy(req); u != nil || err != nil {
		t.Fatalf("proxy for http: %v %v", u, err)
	}
}

func TestPathParametersThatChangeTheRouteAreRefused(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	for _, v := range []string{"..", ".", "a\nb", "a\x1bb"} {
		code, _, errs := e.run("api", "call", "getDatabase", "--path", "databaseName="+v)
		if code != ExitUsage || !strings.Contains(errs, "not a valid value") {
			t.Fatalf("%q: exit %d %q", v, code, errs)
		}
	}
	if code, _, _ := e.run("database", "show", ".."); code != ExitUsage {
		t.Fatalf("database show ..: %d", code)
	}
	if f.count() != 0 {
		t.Fatal("a request was made")
	}
	// A slash is escaped, so it stays inside one segment.
	e.run("api", "call", "getDatabase", "--path", "databaseName=a/b")
	if got := f.last().Path; got != "/api/v1/databases/a%2Fb" {
		t.Fatalf("path %s", got)
	}
}

func TestProfileCAAndNameBelongToTheirServer(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	delete(e.vars, "KINGRES_URL")
	cf := &ConfigFile{Current: "default", Profiles: map[string]Profile{"default": {URL: "https://a.example.com:8091", CAFile: "/ca-of-a.pem", ServerName: "a.internal", Token: "t"}}}
	if err := cf.Save(e.vars["KINGRES_CONFIG"]); err != nil {
		t.Fatal(err)
	}
	delete(e.vars, "KINGRES_TOKEN")
	app := &App{Getenv: func(k string) string { return e.vars[k] }}
	mk := func(url string) Conn {
		c := &Ctx{App: app, G: &Globals{URL: url}, Ctx: context.Background()}
		conn, err := c.connection(false)
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	if c := mk(""); c.CAFile != "/ca-of-a.pem" || c.ServerName != "a.internal" || c.Token != "t" {
		t.Fatalf("own server: %+v", c)
	}
	if c := mk("https://b.example.com:8091"); c.CAFile != "" || c.ServerName != "" || c.Token != "" {
		t.Fatalf("other server got the profile's trust or token: %+v", c)
	}
}

func TestRetryAfterCannotOverflow(t *testing.T) {
	now := time.Now()
	for _, v := range []string{"9223372036", "99999999999999", "300", "301"} {
		if d := parseRetryAfter(v, now); d != 5*time.Minute {
			t.Errorf("%s: %s", v, d)
		}
	}
}

func TestLimitsOfTheGlobalFlags(t *testing.T) {
	e := newEnv(t, newFake(t, nil))
	for _, args := range [][]string{
		{"task", "wait", "1", "--wait-timeout", "0"},
		{"task", "wait", "1", "--wait-timeout", "-5s"},
		{"server", "list", "--retry", "-1"},
		{"server", "list", "--stall-timeout", "-1s"},
	} {
		if code, _, errs := e.run(args...); code != ExitUsage {
			t.Errorf("%v: exit %d %q", args, code, errs)
		}
	}
}

func TestRedirectsAreNotFollowedAndTheTokenStaysHome(t *testing.T) {
	other := newFake(t, nil)
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
		w.Header().Set("Location", other.srv.URL+"/steal")
		w.WriteHeader(302)
	})
	e := newEnv(t, f)
	code, _, errs := e.run("server", "list")
	if code == 0 || !strings.Contains(errs, "302") {
		t.Fatalf("exit %d %q", code, errs)
	}
	if other.count() != 0 {
		t.Fatalf("the redirect was followed, with %q", other.reqs)
	}
}

func TestPagingEndsOnARepeatedCursorAndOnNonObjects(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
		writeJSONBody(w, 200, `{"items":[{"id":1}],"nextCursor":"same"}`)
	})
	e := newEnv(t, f)
	code, _, errs := e.run("task", "list", "--all")
	if code != ExitFailure || !strings.Contains(errs, "do not end") || f.count() > 5 {
		t.Fatalf("repeat: exit %d %q requests %d", code, errs, f.count())
	}
	n := 0
	f2 := newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
		n++
		if n == 1 {
			writeJSONBody(w, 200, `{"items":[],"nextCursor":"c2"}`)
			return
		}
		writeJSONBody(w, 200, `[1,2]`)
	})
	e2 := newEnv(t, f2)
	if code, _, errs := e2.run("task", "list", "--all"); code != ExitFailure || !strings.Contains(errs, "not a JSON object") {
		t.Fatalf("array page: exit %d %q", code, errs)
	}
}

func TestControlCharactersFromTheServerAreNotPrinted(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
		if r.URL.Path == "/api/v1/tasks" {
			writeJSONBody(w, 200, `{"items":[{"id":1,"kind":"evil\u001b[2J\u001b]0;pwned\u0007","state":"done"}],"nextCursor":null}`)
			return
		}
		if r.URL.Path == "/api/v1/healthz" {
			w.Header().Set("Content-Type", "text/plain")
			w.Write([]byte("hello\x1b[31m red\x07"))
			return
		}
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(409)
		w.Write([]byte(`{"title":"t","status":409,"code":"conflict","detail":"bad\u001b[1;31m thing","errors":[{"field":"/a\u001b","message":"m\u0007"}]}`))
	})
	e := newEnv(t, f)
	_, out, _ := e.run("task", "list")
	if strings.ContainsAny(out, "\x1b\x07") || !strings.Contains(out, "evil") {
		t.Fatalf("table %q", out)
	}
	_, _, errs := e.run("server", "list")
	if strings.ContainsAny(errs, "\x1b\x07") || !strings.Contains(errs, "bad") {
		t.Fatalf("problem %q", errs)
	}
	_, out, _ = e.run("api", "call", "getHealth")
	if strings.ContainsAny(out, "\x1b\x07") || !strings.Contains(out, "hello") {
		t.Fatalf("raw %q", out)
	}
	if sanitize("a\tb\nc\x00\x7f\u009b") != "a\tb\nc" {
		t.Fatalf("sanitize %q", sanitize("a\tb\nc\x00\x7f\u009b"))
	}
}

func TestSetupOperationsGetTheirTokenFromAFileAndNoBearer(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	tok := filepath.Join(e.dir, "setup-token")
	os.WriteFile(tok, []byte("one-time\n"), 0o600)
	code, out, errs := e.run("api", "call", "checkSetupToken", "--secret-header", "X-Setup-Token="+tok, "--yes")
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	r := f.last()
	if r.Header.Get("X-Setup-Token") != "one-time" {
		t.Fatalf("setup token header %q", r.Header.Get("X-Setup-Token"))
	}
	if r.Header.Get("Authorization") != "" {
		t.Fatal("the bearer token was sent to a setup operation")
	}
	if strings.Contains(out+errs, "one-time") {
		t.Fatal("the secret is in the output")
	}
	// A plain header, and the headers that cannot be set.
	e.run("api", "call", "getServer", "--path", "serverId=s1", "--header", "X-Trace=abc")
	if f.last().Header.Get("X-Trace") != "abc" {
		t.Fatal("header not sent")
	}
	for _, h := range []string{"Authorization=x", "Host=x", "Content-Length=1", "Cookie=a=b"} {
		if code, _, _ := e.run("api", "call", "getServer", "--path", "serverId=s1", "--header", h); code != ExitUsage {
			t.Errorf("%s: exit %d", h, code)
		}
	}
}

func TestAtDashReadsTheStandardInputOfTheRun(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	e.stdin = `{"general":{"owner":"o"}}`
	if code, _, errs := e.run("database", "create", "x", "--data", "@-"); code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	if m := jsonOf(t, f.last().Body); m["name"] != "x" || m["general"].(map[string]any)["owner"] != "o" {
		t.Fatalf("body %v", m)
	}
}

// ---- interrupts at prompts ----

func TestInterruptAtThePasswordPrompt(t *testing.T) {
	f := loginFake(t)
	e := newEnv(t, f)
	delete(e.vars, "KINGRES_TOKEN")
	ctx, cancel := context.WithCancel(context.Background())
	var out, errb bytes.Buffer
	app := &App{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, Getenv: func(k string) string { return e.vars[k] },
		IsTerminal: func() bool { return true },
		ReadPassword: func(c context.Context, prompt string, w io.Writer) (string, error) {
			cancel() // Ctrl-C while the prompt waits
			<-c.Done()
			return "", c.Err()
		}}
	code := Main(ctx, app, []string{"login", "--user", "root_admin", "--no-save"})
	if code != ExitCanceled || f.count() != 0 {
		t.Fatalf("exit %d requests %d %q", code, f.count(), errb.String())
	}
}

func TestInterruptAtAQuestion(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe() // a terminal that nobody types on
	defer pw.Close()
	var out, errb bytes.Buffer
	app := &App{Stdin: pr, Stdout: &out, Stderr: &errb, Getenv: func(k string) string { return e.vars[k] }, IsTerminal: func() bool { return true }}
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	done := make(chan int, 1)
	go func() { done <- Main(ctx, app, []string{"database", "drop", "sales"}) }()
	select {
	case code := <-done:
		if code != ExitCanceled || f.count() != 0 {
			t.Fatalf("exit %d requests %d", code, f.count())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the question did not end on the interrupt")
	}
}

// ---- Command.Ops is observed ----

// observedOps maps what a fake saw to the operations of the contract.
func observedOps(f *fake) map[string]bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := map[string]bool{}
	for _, r := range f.reqs {
		path := strings.SplitN(r.Path, "?", 2)[0]
		for _, o := range contract.Operations() {
			if o.Method == r.Method && templateRegexp(o).MatchString(path) {
				// Several operations can share a shape (a name against a fixed segment): the fixed one wins.
				seen[o.ID] = true
			}
		}
	}
	return seen
}

// TestCommandsCallTheOperationsTheyClaim runs the commands that are code, with
// the scenarios in which they use all their operations, and checks that every
// operation in Command.Ops was really requested.
func TestCommandsCallTheOperationsTheyClaim(t *testing.T) {
	cmds := map[string]*Command{}
	for _, c := range Commands() {
		cmds[c.Name] = c
	}
	check := func(t *testing.T, name string, f *fake) {
		t.Helper()
		seen := observedOps(f)
		for _, op := range cmds[name].Ops {
			if !seen[op] {
				t.Errorf("%s claims %s but never requested it", name, op)
			}
		}
	}
	t.Run("login and logout", func(t *testing.T) {
		f := loginFake(t)
		e := newEnv(t, f)
		delete(e.vars, "KINGRES_TOKEN")
		e.vars["KINGRES_PASSWORD"] = "pw-1"
		e.run("login", "--user", "root_admin")
		check(t, "login", f)
		e.run("logout")
		check(t, "logout", f)
	})
	t.Run("task wait", func(t *testing.T) {
		f := taskFake(t, "done")
		newEnv(t, f).run("task", "wait", "7")
		check(t, "task wait", f)
	})
	t.Run("transfers", func(t *testing.T) {
		content := bytes.Repeat([]byte("ab"), 40000)
		f, tf := newTransferFake(t, content)
		tf.dropAt = 131072 // makes the upload ask for the offset (getDataUpload)
		e := newEnv(t, f)
		csv, _ := randomFile(t, e.dir, "a.csv", 5*65536)
		e.run("table", "import", "sales/public.orders", "--file", csv)
		check(t, "table import", f)
		e.run("table", "export", "sales/public.orders", "--out", filepath.Join(e.dir, "o.csv"))
		check(t, "table export", f)
		e.run("export", "download", "11", "--out", filepath.Join(e.dir, "d.csv"))
		check(t, "export download", f)
		e.run("database", "export", "sales", "--out", filepath.Join(e.dir, "d.kdb"))
		check(t, "database export", f)
		tf.dropped = false
		tf.uploaded.Reset()
		e.run("database", "import", "--file", csv)
		check(t, "database import", f)
		tf.dropped = false
		tf.uploaded.Reset()
		e.run("database", "validate-archive", "--file", csv)
		check(t, "database validate-archive", f)
	})
	t.Run("upgrade upload", func(t *testing.T) {
		f := newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
			switch r.Method {
			case "POST":
				writeJSONBody(w, 201, `{"uploadId":"5","state":"receiving","fileName":"x","sizeBytes":10,"offset":0,"chunkBytesMax":131072,"chunkAlign":65536,"sha256":null}`)
			case "GET":
				writeJSONBody(w, 200, `{"uploadId":"5","state":"receiving","fileName":"x","sizeBytes":10,"offset":4,"chunkBytesMax":131072,"chunkAlign":65536,"sha256":null}`)
			default:
				off, _ := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
				w.Header().Set("Upload-Offset", strconv.FormatInt(off+int64(len(b)), 10))
				w.WriteHeader(204)
			}
		})
		e := newEnv(t, f)
		p := filepath.Join(e.dir, "kingres-SHA256SUMS")
		if err := os.WriteFile(p, []byte("0123456789"), 0o600); err != nil {
			t.Fatal(err)
		}
		e.run("upgrade", "upload", "add", p)
		e.run("upgrade", "upload", "add", "--resume-upload", "5", p)
		check(t, "upgrade upload add", f)
	})
	t.Run("config, proof, query", func(t *testing.T) {
		f := newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
			writeJSONBody(w, 200, `{"columns":[],"rows":[],"rowCount":0,"commandTag":"SELECT","durationMs":1,"truncated":false}`)
		})
		e := newEnv(t, f)
		e.run("config", "preview", "--set", "cluster:work_mem=1MB")
		check(t, "config preview", f)
		e.run("config", "apply", "--set", "cluster:work_mem=1MB")
		check(t, "config apply", f)
		e.run("config", "ready", "--change", "7")
		check(t, "config ready", f)
		e.run("ledger", "proof", "d", "--schema", "s", "--table", "t", "--key", "id=1")
		check(t, "ledger proof", f)
		e.run("query", "--database", "d", "select 1")
		check(t, "query", f)
	})
	t.Run("trusted owners", func(t *testing.T) {
		f := newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
			writeJSONBody(w, 200, `{"analytics":{"allowNonSuperuserOwners":false,"trustedOwners":[],"trustedOwnersInfo":[]}}`)
		})
		e := newEnv(t, f)
		e.run("settings", "trusted-owners", "list")
		check(t, "settings trusted-owners list", f)
		e.run("settings", "trusted-owners", "add", "wallet_migrator", "--confirm", "wallet_migrator")
		check(t, "settings trusted-owners add", f)
		e.run("settings", "trusted-owners", "remove", "wallet_migrator", "--yes")
		check(t, "settings trusted-owners remove", f)
	})
	// Every command that is a Spec calls its own operation (TestEverySpecCallsItsOperation); the
	// ones above are the commands that are code. A code command added without a scenario here
	// must be added to this list.
	covered := map[string]bool{"login": true, "logout": true, "task wait": true, "table import": true, "table export": true, "export download": true,
		"database export": true, "database import": true, "database validate-archive": true, "config preview": true, "config apply": true, "config ready": true,
		"ledger proof": true, "query": true, "api call": true, "api list": true, "version": true, "upgrade upload add": true,
		"settings trusted-owners list": true, "settings trusted-owners add": true, "settings trusted-owners remove": true, "openapi": true,
		// the local exits of the archive call no operation: they run the server binary on this host (backup archive abandon, backup summaries off, backup restore rollback-local and resume-local)
		"backup archive abandon": true, "backup summaries off": true, "backup restore rollback-local": true, "backup restore resume-local": true,
		// the pair of keys of a public-key repository is made on this machine and calls no operation
		"backup key generate": true,
		// stop-all lists the mirrors and stops each active one with stopCdcMirror
		"cdc mirror stop-all": true,
		// the MCP server calls any operation the agent asks for, through the same client (commands_mcp_test.go); operations and config call none
		"mcp serve": true, "mcp operations": true, "mcp config": true}
	specNames := map[string]bool{}
	for _, s := range specs {
		specNames[s.Name] = true
	}
	for name := range cmds {
		if !covered[name] && !specNames[name] {
			t.Errorf("command %q is neither a spec nor in the scenarios of this test", name)
		}
	}
}
