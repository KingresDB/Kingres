// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package githubrel

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

func testKey(b byte) (ed25519.PrivateKey, upgradestore.Key) {
	p := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{b}, ed25519.SeedSize))
	return p, upgradestore.Key{Public: p.Public().(ed25519.PublicKey)}
}

func keyID(k upgradestore.Key) uint32 {
	h := sha256.New()
	h.Write([]byte(upgradestore.KeyName))
	h.Write([]byte{0x0A, 0x01})
	h.Write(k.Public)
	return binary.BigEndian.Uint32(h.Sum(nil)[:4])
}

func sign(text []byte, p ed25519.PrivateKey) []byte {
	k := upgradestore.Key{Public: p.Public().(ed25519.PublicKey)}
	line := make([]byte, 4)
	binary.BigEndian.PutUint32(line, keyID(k))
	line = append(line, ed25519.Sign(p, text)...)
	return append(append(append([]byte{}, text...), '\n'), []byte("— "+upgradestore.KeyName+" "+base64.StdEncoding.EncodeToString(line)+"\n")...)
}

// fakeGitHub serves the API and the downloads of one release, and records every request.
type fakeGitHub struct {
	srv      *httptest.Server
	mu       sync.Mutex
	reqs     []*http.Request
	files    map[string][]byte
	releases []map[string]any
	etag     string
	status   int
	extra    func(w http.ResponseWriter, r *http.Request) bool
}

func newGitHub(t *testing.T) *fakeGitHub {
	g := &fakeGitHub{files: map[string][]byte{}, etag: `"v1"`}
	g.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.reqs = append(g.reqs, r.Clone(context.Background()))
		g.mu.Unlock()
		if g.extra != nil && g.extra(w, r) {
			return
		}
		switch {
		case r.URL.Path == "/repos/KingresDB/Kingres/releases":
			if g.status != 0 {
				w.WriteHeader(g.status)
				return
			}
			if r.Header.Get("If-None-Match") == g.etag {
				w.WriteHeader(304)
				return
			}
			w.Header().Set("ETag", g.etag)
			_ = json.NewEncoder(w).Encode(g.releases)
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			b, ok := g.files[strings.TrimPrefix(r.URL.Path, "/dl/")]
			if !ok {
				w.WriteHeader(404)
				return
			}
			_, _ = w.Write(b)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGitHub) client() *Client {
	return &Client{HTTP: g.srv.Client(), API: g.srv.URL, Hosts: []string{"127.0.0.1"}, IdleTimeout: 2 * time.Second}
}

func (g *fakeGitHub) asset(name string) map[string]any {
	return map[string]any{"name": name, "size": len(g.files[name]), "browser_download_url": g.srv.URL + "/dl/" + name}
}

func rel(tag string, draft, pre bool, assets ...map[string]any) map[string]any {
	return map[string]any{"tag_name": tag, "draft": draft, "prerelease": pre, "body": "notes of " + tag, "published_at": "2026-12-01T00:00:00Z", "assets": assets}
}

func TestListFiltersTheReleasesAndSendsNoCredentials(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "ghp_secret")
	t.Setenv("GH_TOKEN", "ghp_secret")
	g := newGitHub(t)
	g.files["a"] = []byte("x")
	g.releases = []map[string]any{
		rel("kingres-0.3.0-pg18", false, false, g.asset("a")),
		rel("kingres-0.3.0-pg19", false, false),
		rel("kingres-0.4.0-pg18", true, false),
		rel("kingres-0.5.0-pg18", false, true),
		rel("kingres-0.2.0-pg18", false, false),
		rel("kingres-0.1.0-pg18", false, false),
		rel("v0.9.0", false, false),
		rel("kingres-0.10.0-pg18", false, false),
		rel("kingres-0.6.0-pg18", false, false, g.asset("a"), g.asset("a")),
	}
	rels, etag, nm, err := g.client().List(context.Background(), 18, "0.2.0", "")
	if err != nil || nm || etag != `"v1"` {
		t.Fatalf("%v %v %q", err, nm, etag)
	}
	var tags []string
	for _, r := range rels {
		tags = append(tags, r.Tag)
	}
	if strings.Join(tags, ",") != "kingres-0.10.0-pg18,kingres-0.3.0-pg18" {
		t.Errorf("offered %v: a draft, a pre-release, another major, an older or equal version, a bad tag and a repeated asset name are not offered; 0.10.0 is newer than 0.3.0", tags)
	}
	if rels[1].Notes != "notes of kingres-0.3.0-pg18" || rels[1].Assets["a"].URL == "" || rels[1].PublishedAt.IsZero() {
		t.Errorf("%+v", rels[1])
	}
	if _, e2, nm, err := g.client().List(context.Background(), 18, "0.2.0", etag); err != nil || !nm || e2 != etag {
		t.Errorf("the ETag: %v %v", err, nm)
	}
	for _, r := range g.reqs {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || strings.Contains(r.UserAgent(), "ghp_") {
			t.Errorf("a credential was sent: %v", r.Header)
		}
	}
	g.status = 403
	if _, _, _, err := g.client().List(context.Background(), 18, "0.2.0", ""); err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Errorf("a refused list: %v", err)
	}
}

type release struct {
	g     *fakeGitHub
	rel   Release
	key   upgradestore.Key
	priv  ed25519.PrivateKey
	files map[string][]byte
}

// makeRelease puts the files of a release 0.3.0 for PostgreSQL 18 on the fake and returns it.
func makeRelease(t *testing.T, g *fakeGitHub, mod func(files map[string][]byte, man map[string]any)) *release {
	priv, key := testKey(1)
	deb, jit := "kingres_0.3.0+pg18-1_amd64.deb", "kingres-jit_0.3.0+pg18-1_amd64.deb"
	files := map[string][]byte{deb: []byte("main package"), jit: []byte("jit package")}
	man := map[string]any{
		"format": 1, "version": "0.3.0", "min_from": "0.2.0", "sysdb_version": 61, "internal_version": "1",
		"packages":         map[string]any{"pg18": map[string]any{"deb-amd64": map[string]any{"main": deb, "optional": []string{jit}}}},
		"extensions":       map[string]any{"kingres_shard": map[string]any{"default_version": "0.10", "updates_from": "0.1"}},
		"routing_settings": []string{}, "preload_changes": false,
		"conffile_changes": map[string]any{"removed": []string{}, "renamed": map[string]string{}, "new_mandatory": []string{}},
		"notes_url":        "https://example.org/n",
	}
	if mod != nil {
		mod(files, man)
	}
	mb, _ := json.MarshalIndent(man, "", "  ")
	files["kingres-upgrade-0.3.0.json"] = append(mb, '\n')
	var sums bytes.Buffer
	for _, n := range []string{"kingres-upgrade-0.3.0.json", jit, deb} {
		if b, ok := files[n]; ok {
			h := sha256.Sum256(b)
			fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(h[:]), n)
		}
	}
	files["kingres-SHA256SUMS"] = sums.Bytes()
	files["kingres-SHA256SUMS.note"] = sign(sums.Bytes(), priv)
	var assets []map[string]any
	for n, b := range files {
		g.files[n] = b
		assets = append(assets, g.asset(n))
	}
	r := &release{g: g, key: key, priv: priv, files: files}
	r.rel = Release{Tag: "kingres-0.3.0-pg18", Version: "0.3.0", Major: 18, Assets: map[string]Asset{}}
	for n := range files {
		r.rel.Assets[n] = Asset{Name: n, URL: g.srv.URL + "/dl/" + n, Size: int64(len(files[n]))}
	}
	return r
}

func TestFetchStagesAVerifiedRelease(t *testing.T) {
	g := newGitHub(t)
	r := makeRelease(t, g, nil)
	st := &upgradestore.Store{Root: t.TempDir()}
	m, names, signers, err := g.client().Fetch(context.Background(), r.rel, []string{"deb-amd64"}, []upgradestore.Key{r.key}, st)
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != "0.3.0" || len(names) != 2 || len(signers) != 1 || signers[0] != r.key.Fingerprint() {
		t.Errorf("%+v %v", m, names)
	}
	got, _ := st.List("0.3.0", 18)
	if strings.Join(got, ",") != "kingres-SHA256SUMS,kingres-SHA256SUMS.note,kingres-jit_0.3.0+pg18-1_amd64.deb,kingres-upgrade-0.3.0.json,kingres_0.3.0+pg18-1_amd64.deb" {
		t.Errorf("staged %v", got)
	}
	for _, q := range g.reqs {
		if q.Header.Get("Authorization") != "" {
			t.Error("a credential was sent")
		}
	}
}

func TestFetchStagesNothingWhenSomethingDoesNotVerify(t *testing.T) {
	_, other := testKey(2)
	cases := map[string]struct {
		mod  func(files map[string][]byte, man map[string]any)
		keys func(r *release) []upgradestore.Key
		edit func(r *release)
		want string
	}{
		"a key that did not sign": {keys: func(*release) []upgradestore.Key { return []upgradestore.Key{other} }, want: "do not verify"},
		"no key":                  {keys: func(*release) []upgradestore.Key { return nil }, want: "do not verify"},
		// the same length, other bytes: only the signed hash can tell
		"a package with other bytes": {edit: func(r *release) {
			f := r.g.files["kingres_0.3.0+pg18-1_amd64.deb"]
			r.g.files["kingres_0.3.0+pg18-1_amd64.deb"] = bytes.Repeat([]byte("x"), len(f))
		}, want: "SHA-256"},
		// another length than GitHub announced: refused while it arrives
		"a package of another length": {edit: func(r *release) { r.g.files["kingres_0.3.0+pg18-1_amd64.deb"] = []byte("tampered") }, want: "were announced"},
		"a missing package":           {edit: func(r *release) { delete(r.rel.Assets, "kingres-jit_0.3.0+pg18-1_amd64.deb") }, want: "not a file of the release"},
		"no manifest":                 {edit: func(r *release) { delete(r.rel.Assets, "kingres-upgrade-0.3.0.json") }, want: "cannot be evaluated"},
		"a manifest with other bytes": {edit: func(r *release) {
			r.g.files["kingres-upgrade-0.3.0.json"] = append(r.g.files["kingres-upgrade-0.3.0.json"], ' ')
		}, want: "not the file"},
		"a manifest of another version": {mod: func(_ map[string][]byte, m map[string]any) { m["version"] = "0.3.1" }, want: "version"},
		"a manifest of format 2":        {mod: func(_ map[string][]byte, m map[string]any) { m["format"] = 2 }, want: "format"},
		"no package for the platform": {mod: func(_ map[string][]byte, m map[string]any) {
			m["packages"] = map[string]any{"pg18": map[string]any{"el9-amd64": map[string]any{"main": "kingres-pg18-0.3.0-1.el9.x86_64.rpm"}}}
		}, want: "no package"},
		"a package the sums do not list": {mod: func(f map[string][]byte, m map[string]any) {
			f["kingres-plperl_0.3.0+pg18-1_amd64.deb"] = []byte("x")
			p := m["packages"].(map[string]any)["pg18"].(map[string]any)["deb-amd64"].(map[string]any)
			p["optional"] = []string{"kingres-plperl_0.3.0+pg18-1_amd64.deb"}
		}, want: "signed sums"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			g := newGitHub(t)
			r := makeRelease(t, g, c.mod)
			if name == "a package the sums do not list" {
				// the package is on the fake but is not in the sums: take it out of the sums by rebuilding them without it
				delete(r.rel.Assets, "kingres-plperl_0.3.0+pg18-1_amd64.deb")
				r.rel.Assets["kingres-plperl_0.3.0+pg18-1_amd64.deb"] = Asset{Name: "kingres-plperl_0.3.0+pg18-1_amd64.deb", URL: g.srv.URL + "/dl/kingres-plperl_0.3.0+pg18-1_amd64.deb"}
			}
			if c.edit != nil {
				c.edit(r)
			}
			keys := []upgradestore.Key{r.key}
			if c.keys != nil {
				keys = c.keys(r)
			}
			st := &upgradestore.Store{Root: t.TempDir()}
			_, _, _, err := g.client().Fetch(context.Background(), r.rel, []string{"deb-amd64"}, keys, st)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want an error with %q, got %v", c.want, err)
			}
			if got, _ := st.List("0.3.0", 18); len(got) != 0 {
				t.Errorf("a release that did not verify was left in the store: %v", got)
			}
			if n, _ := st.Usage(); n != 0 {
				t.Errorf("%d bytes were left", n)
			}
		})
	}
}

func TestRedirectsAndHosts(t *testing.T) {
	g := newGitHub(t)
	n := 0
	g.extra = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/loop":
			n++
			http.Redirect(w, r, "/loop", http.StatusFound)
			return true
		case "/five":
			n++
			if n <= 5 {
				http.Redirect(w, r, "/five", http.StatusFound)
				return true
			}
			_, _ = w.Write([]byte("ok"))
			return true
		case "/out":
			http.Redirect(w, r, "https://evil.example.org/x", http.StatusFound)
			return true
		case "/plain":
			http.Redirect(w, r, "http://127.0.0.1/x", http.StatusFound)
			return true
		}
		return false
	}
	c := g.client()
	get := func(path string) error {
		var b strings.Builder
		_, err := c.Download(context.Background(), Asset{Name: "x", URL: g.srv.URL + path}, &b, 100)
		return err
	}
	if err := get("/loop"); err == nil || !strings.Contains(err.Error(), "redirects") {
		t.Errorf("a loop: %v", err)
	}
	n = 0
	if err := get("/five"); err != nil {
		t.Errorf("five redirects are followed: %v", err)
	}
	if err := get("/out"); err == nil || !strings.Contains(err.Error(), "not one of the hosts") {
		t.Errorf("another host: %v", err)
	}
	if err := get("/plain"); err == nil || !strings.Contains(err.Error(), "https") {
		t.Errorf("a plain http redirect: %v", err)
	}
	// the first address is checked too: another host, plain http, credentials in the address
	for _, u := range []string{"https://evil.example.org/x", "http://127.0.0.1/x", "https://user:pw@127.0.0.1/x", "ftp://127.0.0.1/x"} {
		var b strings.Builder
		if _, err := c.Download(context.Background(), Asset{Name: "x", URL: u}, &b, 100); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
}

func TestDownloadLimitsAndTimeouts(t *testing.T) {
	g := newGitHub(t)
	g.extra = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/big":
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write(bytes.Repeat([]byte("x"), 1000))
			return true
		case "/chunked":
			f := w.(http.Flusher)
			for i := 0; i < 20; i++ {
				_, _ = w.Write(bytes.Repeat([]byte("x"), 10))
				f.Flush()
			}
			return true
		case "/cut":
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("short"))
			return true
		case "/stall":
			f := w.(http.Flusher)
			_, _ = w.Write([]byte("x"))
			f.Flush()
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
			return true
		}
		return false
	}
	c := g.client()
	c.IdleTimeout = 300 * time.Millisecond
	get := func(path string, max int64) error {
		var b strings.Builder
		_, err := c.Download(context.Background(), Asset{Name: "x", URL: g.srv.URL + path}, &b, max)
		return err
	}
	if err := get("/big", 999); err == nil {
		t.Error("an announced length above the limit")
	}
	if err := get("/chunked", 100); err == nil {
		t.Error("a body above the limit without a length")
	}
	if err := get("/cut", 1000); err == nil {
		t.Error("a body shorter than announced")
	}
	start := time.Now()
	if err := get("/stall", 1000); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("a stalled download: %v after %v", err, time.Since(start))
	}
	if err := get("/nothing", 10); err == nil {
		t.Error("a 404")
	}
}

func TestCheckAddress(t *testing.T) {
	for _, a := range []string{"127.0.0.1:443", "[::1]:443", "10.1.2.3:443", "192.168.0.1:80", "172.16.5.5:443", "169.254.1.1:443", "[fe80::1]:443", "[fc00::1]:443", "0.0.0.0:443", "224.0.0.1:443", "[ff02::1]:443", "example.org:443", "nonsense"} {
		if err := CheckAddress(a); err == nil {
			t.Errorf("%s accepted", a)
		}
	}
	for _, a := range []string{"140.82.112.5:443", "[2606:50c0:8000::154]:443", "8.8.8.8:443"} {
		if err := CheckAddress(a); err != nil {
			t.Errorf("%s refused: %v", a, err)
		}
	}
}

func TestTheProductionClientChecksTheAddressUnlessAProxyIsSet(t *testing.T) {
	// a loopback server is refused at connect time by the production client
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("hi")) }))
	defer srv.Close()
	c := New()
	c.AllowHTTP = true
	c.Hosts = []string{"127.0.0.1"}
	var b strings.Builder
	if _, err := c.Download(context.Background(), Asset{Name: "x", URL: srv.URL + "/x"}, &b, 10); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Errorf("a loopback address: %v", err)
	}
}

// H1 of the review: a fetch never removes what it did not write. A second fetch of a staged release leaves every file as it was, a fetch that fails on top of a release
// that is in the store (a wrong key, a damaged file) leaves that release whole, and a fetch that fails half way removes only the files it created.
func TestAFetchNeverRemovesWhatItDidNotWrite(t *testing.T) {
	g := newGitHub(t)
	r := makeRelease(t, g, nil)
	st := &upgradestore.Store{Root: t.TempDir()}
	c := g.client()
	if _, _, _, err := c.Fetch(context.Background(), r.rel, []string{"deb-amd64"}, []upgradestore.Key{r.key}, st); err != nil {
		t.Fatal(err)
	}
	before, _ := st.List("0.3.0", 18)
	if len(before) != 5 {
		t.Fatalf("%v", before)
	}
	// a second fetch (a retry, a resume): the same files, none rewritten, no package downloaded again
	g.mu.Lock()
	g.reqs = nil
	g.mu.Unlock()
	if _, _, _, err := c.Fetch(context.Background(), r.rel, []string{"deb-amd64"}, []upgradestore.Key{r.key}, st); err != nil {
		t.Fatalf("the second fetch: %v", err)
	}
	after, _ := st.List("0.3.0", 18)
	if strings.Join(before, ",") != strings.Join(after, ",") {
		t.Errorf("before %v after %v", before, after)
	}
	for _, q := range g.reqs {
		if strings.Contains(q.URL.Path, ".deb") {
			t.Errorf("a package was downloaded again: %s", q.URL.Path)
		}
	}
	// a fetch that fails on the signature leaves the staged release whole
	_, other := testKey(2)
	if _, _, _, err := c.Fetch(context.Background(), r.rel, []string{"deb-amd64"}, []upgradestore.Key{other}, st); err == nil {
		t.Fatal("a wrong key was accepted")
	}
	if got, _ := st.List("0.3.0", 18); strings.Join(got, ",") != strings.Join(before, ",") {
		t.Errorf("a failed fetch changed the store: %v", got)
	}
	// a file in the store that is not the signed one is an error and is left as it is
	dir, _ := st.Dir("0.3.0", 18)
	bad := dir + "/kingres_0.3.0+pg18-1_amd64.deb"
	if err := os.WriteFile(bad, []byte("not the release"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := c.Fetch(context.Background(), r.rel, []string{"deb-amd64"}, []upgradestore.Key{r.key}, st); err == nil || !strings.Contains(err.Error(), "left as it is") {
		t.Errorf("a different file in the store: %v", err)
	}
	if b, _ := os.ReadFile(bad); string(b) != "not the release" {
		t.Error("the file that was there was replaced")
	}
	if got, _ := st.List("0.3.0", 18); len(got) != 5 {
		t.Errorf("%v", got)
	}
	// half way: the first package is new, the second is damaged on the server; the new one is taken back, the old files stay
	g2 := newGitHub(t)
	r2 := makeRelease(t, g2, nil)
	st2 := &upgradestore.Store{Root: t.TempDir()}
	if _, err := st2.Put("0.3.0", 18, "kingres-jit_0.3.0+pg18-1_amd64.deb", strings.NewReader("jit package"), -1); err != nil {
		t.Fatal(err)
	}
	g2.files["kingres-jit_0.3.0+pg18-1_amd64.deb"] = []byte("damaged")
	// the main package is created, then the jit package is already there with the right bytes: no failure; damage the main one instead
	g2.files["kingres_0.3.0+pg18-1_amd64.deb"] = []byte("damaged main")
	if _, _, _, err := g2.client().Fetch(context.Background(), r2.rel, []string{"deb-amd64"}, []upgradestore.Key{r2.key}, st2); err == nil {
		t.Fatal("a damaged package was accepted")
	}
	if got, _ := st2.List("0.3.0", 18); strings.Join(got, ",") != "kingres-jit_0.3.0+pg18-1_amd64.deb" {
		t.Errorf("only what the call created is removed: %v", got)
	}
}

func TestCheckAddressRefusesTheSpecialRanges(t *testing.T) {
	for _, a := range []string{"100.64.0.1:443", "100.127.255.254:443", "0.1.2.3:443", "192.0.0.8:443", "192.0.2.1:443", "198.18.0.1:443", "198.19.255.255:443", "198.51.100.7:443", "203.0.113.9:443", "240.0.0.1:443",
		"255.255.255.255:443", "[64:ff9b::a00:1]:443", "[2002:a00:1::1]:443", "[2001:0:4136:e378:8000:63bf:3fff:fdd2]:443", "[2001:db8::1]:443", "[::ffff:10.0.0.1]:443", "[::ffff:127.0.0.1]:443"} {
		if err := CheckAddress(a); err == nil {
			t.Errorf("%s accepted", a)
		}
	}
	for _, a := range []string{"140.82.112.5:443", "185.199.108.133:443", "[2606:50c0:8000::154]:443", "100.63.255.255:443", "198.20.0.1:443"} {
		if err := CheckAddress(a); err != nil {
			t.Errorf("%s refused: %v", a, err)
		}
	}
}

func TestTheNotesAreClippedOnACharacterBoundary(t *testing.T) {
	g := newGitHub(t)
	g.releases = []map[string]any{rel("kingres-0.3.0-pg18", false, false)}
	g.releases[0]["body"] = strings.Repeat("\u00e9", 40000) // 80000 bytes
	rels, _, _, err := g.client().List(context.Background(), 18, "0.2.0", "")
	if err != nil || len(rels) != 1 || len(rels[0].Notes) > 65536 || len(rels[0].Notes)%2 != 0 {
		t.Fatalf("%v %d", err, len(rels[0].Notes))
	}
}

func TestTheRateLimitHeadersSayWhenToTryAgain(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	h := func(kv ...string) http.Header {
		out := http.Header{}
		for i := 0; i < len(kv); i += 2 {
			out.Set(kv[i], kv[i+1])
		}
		return out
	}
	if u, ok := rateLimitUntil(h("Retry-After", "90"), now); !ok || !u.Equal(now.Add(90*time.Second)) {
		t.Errorf("retry-after: %v %v", u, ok)
	}
	if u, ok := rateLimitUntil(h("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", "1796119200"), now); !ok || u.Unix() != 1796119200 {
		t.Errorf("reset: %v %v", u, ok)
	}
	if _, ok := rateLimitUntil(h("X-RateLimit-Remaining", "5", "X-RateLimit-Reset", "1796119200"), now); ok {
		t.Error("a forbidden answer with requests left is not a rate limit")
	}
	if u, _ := rateLimitUntil(h("Retry-After", "9999999"), now); !u.Equal(now.Add(24 * time.Hour)) {
		t.Errorf("not capped at a day: %v", u)
	}
	if _, ok := rateLimitUntil(h(), now); ok {
		t.Error("no header, no limit")
	}
}
