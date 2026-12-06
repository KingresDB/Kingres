// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package otsrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor/ots"
)

// realTable is the table of the repository: real headers of the main chain.
func realTable(t testing.TB) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "anchor", "ots", "testdata", "headers.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// fakeExplorer serves an Esplora API over a table; skew changes one header.
type fakeExplorer struct {
	srv   *httptest.Server
	byH   map[uint64]Header
	byID  map[string]Header
	tip   uint64
	lie   map[uint64][]byte // height -> header to serve instead
	down  bool
	gets  int
	label string
}

func newExplorer(t *testing.T, table string, tip uint64) *fakeExplorer {
	t.Helper()
	hs, err := ParseTable(table)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeExplorer{byH: map[uint64]Header{}, byID: map[string]Header{}, tip: tip, lie: map[uint64][]byte{}}
	for _, h := range hs {
		f.byH[h.Height], f.byID[h.ID] = h, h
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.gets++
		if f.down {
			http.Error(w, "down", 503)
			return
		}
		switch {
		case r.URL.Path == "/api/blocks/tip/height":
			fmt.Fprint(w, f.tip)
		case strings.HasPrefix(r.URL.Path, "/api/block-height/"):
			n, _ := strconv.ParseUint(strings.TrimPrefix(r.URL.Path, "/api/block-height/"), 10, 64)
			h, ok := f.byH[n]
			if !ok {
				http.NotFound(w, r)
				return
			}
			if raw, ok := f.lie[n]; ok {
				// a lying source names the id of its own header
				fmt.Fprint(w, HeaderID(raw))
				return
			}
			fmt.Fprint(w, h.ID)
		case strings.HasPrefix(r.URL.Path, "/api/block/") && strings.HasSuffix(r.URL.Path, "/header"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/block/"), "/header")
			for n, raw := range f.lie {
				if HeaderID(raw) == id {
					_ = n
					fmt.Fprint(w, hex.EncodeToString(raw))
					return
				}
			}
			h, ok := f.byID[id]
			if !ok {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, hex.EncodeToString(h.Raw))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeExplorer) source() Source { return Source{Base: f.srv.URL + "/api", Insecure: true} }

func TestParseTableChecksEveryRow(t *testing.T) {
	good := realTable(t)
	hs, err := ParseTable(good)
	if err != nil || len(hs) < 7 {
		t.Fatalf("%d rows, %v", len(hs), err)
	}
	if FormatTable(hs) != strings.TrimSpace(good)+"\n" {
		t.Fatal("the table does not round trip")
	}
	lines := strings.Split(strings.TrimSpace(good), "\n")
	f := strings.Fields(lines[1])
	// a header that does not hash to its id
	bad := strings.Replace(lines[1], f[2][:8], "ff"+f[2][2:8], 1)
	if _, err := ParseTable(bad); err == nil {
		t.Fatal("a changed header was accepted")
	}
	// a repeat
	if _, err := ParseTable(lines[1] + "\n" + lines[1]); err == nil {
		t.Fatal("a repeated height was accepted")
	}
	if _, err := ParseTable("1 2"); err == nil {
		t.Fatal("a short line was accepted")
	}
}

func TestCrossNeedsTwoAgreeingSources(t *testing.T) {
	tab := realTable(t)
	a, b, c := newExplorer(t, tab, 912239), newExplorer(t, tab, 912239), newExplorer(t, tab, 912239)
	ctx := context.Background()
	h, ans, err := Cross(ctx, []Source{a.source(), b.source(), c.source()}, 912095)
	if err != nil || h.Height != 912095 || len(ans) != 3 {
		t.Fatalf("%+v %v", h, err)
	}
	// one source down: the other two still agree
	c.down = true
	if _, ans, err = Cross(ctx, []Source{a.source(), b.source(), c.source()}, 912095); err != nil || ans[2].Error == "" {
		t.Fatalf("%v %+v", err, ans)
	}
	// two down: one source alone is never enough
	b.down = true
	if _, _, err = Cross(ctx, []Source{a.source(), b.source(), c.source()}, 912095); err == nil {
		t.Fatal("one source was trusted alone")
	}
	// one source tells another header (a real header of another height, with its own id): refused
	b.down, c.down = false, false
	other := a.byH[978834].Raw
	c.lie[912095] = other
	if _, _, err = Cross(ctx, []Source{a.source(), b.source(), c.source()}, 912095); err == nil || !strings.Contains(err.Error(), "disagree") {
		t.Fatalf("a source that disagrees did not stop the cross-check: %v", err)
	}
	// a source whose header does not hash to the id it named is not an answer at all
	c.lie = map[uint64][]byte{}
	bad := append([]byte(nil), a.byH[912095].Raw...)
	bad[0] ^= 1
	d := newExplorer(t, tab, 912239)
	d.byID[a.byH[912095].ID] = Header{Height: 912095, ID: a.byH[912095].ID, Raw: bad}
	if _, err := d.source().Header(ctx, 912095); err == nil || !strings.Contains(err.Error(), "hashes to") {
		t.Fatalf("the id of the header was not checked: %v", err)
	}
}

func TestRefreshAddsOneRowAndRefusesAContradiction(t *testing.T) {
	tab := realTable(t)
	// the best height is 912095+144: the new row is the row at 912095, already there
	a, b := newExplorer(t, tab, 912095+DefaultDepth), newExplorer(t, tab, 912095+DefaultDepth)
	srcs := []Source{a.source(), b.source()}
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	out, hs, rec, err := Refresh(context.Background(), tab, srcs, DefaultDepth, nil, now)
	if err != nil || out != strings.TrimSpace(tab)+"\n" || len(rec.Added) != 0 || len(hs) < 7 {
		t.Fatalf("%v added %v", err, rec.Added)
	}
	if len(rec.Heights) != len(hs) || rec.Tips[a.source().Base] != 912095+DefaultDepth {
		t.Fatalf("the record is incomplete: %+v", rec)
	}
	// an extra height that the table lacks is added, cross-checked
	trim := strings.Join(strings.Split(strings.TrimSpace(tab), "\n")[:5], "\n")
	out, _, rec, err = Refresh(context.Background(), trim, srcs, DefaultDepth, []uint64{466906}, now)
	if err != nil || len(rec.Added) != 1 || rec.Added[0] != 466906 && rec.Added[0] != 912095 {
		t.Fatalf("%v %v", err, rec.Added)
	}
	if !strings.Contains(out, "\n912095 ") && !strings.HasPrefix(out, "912095 ") {
		t.Fatal("the new row is missing")
	}
	// a row of the table that the sources contradict stops the refresh
	b.lie[129405] = a.byH[358391].Raw
	a2 := newExplorer(t, tab, 912095+DefaultDepth)
	if _, _, _, err = Refresh(context.Background(), tab, []Source{a2.source(), b.source()}, DefaultDepth, nil, now); err == nil {
		t.Fatal("a contradicted row was accepted")
	}
	// one source is not enough
	if _, _, _, err = Refresh(context.Background(), tab, srcs[:1], DefaultDepth, nil, now); err == nil {
		t.Fatal("a refresh from one source was accepted")
	}
	// a best height that two sources do not tell
	a.down, b.down = true, true
	if _, _, _, err = Refresh(context.Background(), tab, srcs, DefaultDepth, nil, now); err == nil {
		t.Fatal("no tip was accepted")
	}
}

func TestUpdateCheckpointsRewritesTheTable(t *testing.T) {
	src := "package x\n\nvar checkpoints = []checkpoint{\n\t{0, 1, 0x1d00ffff},\n}\n\nconst a = 1\n"
	hs, err := ParseTable(realTable(t))
	if err != nil {
		t.Fatal(err)
	}
	out, err := UpdateCheckpoints(src, hs)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "{0, 1231006505, 0x1d00ffff},") || !strings.Contains(out, "\t{912095, 1756386670, 0x17022b91},\n") || !strings.HasSuffix(out, "\n}\n\nconst a = 1\n") {
		t.Fatalf("%s", out)
	}
	if _, err := UpdateCheckpoints("package x\n", hs); err == nil {
		t.Fatal("a source without the table was accepted")
	}
}

// fakeCalendar answers a submit with a pending fragment and an upgrade with 404.
func fakeCalendar(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/digest" {
			var b [64]byte
			n, _ := r.Body.Read(b[:])
			digest := b[:n]
			root := ots.NewNode(digest)
			c, err := root.Child(ots.Op{Tag: ots.TagAppend, Arg: []byte("nonce")})
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			c2, _ := c.Child(ots.Op{Tag: ots.TagSHA256})
			att, _ := ots.NewPending("https://" + r.Host)
			c2.AddAttestation(att)
			raw, err := root.Serialize()
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			w.Write(raw)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestSubmitUpgradeAndVerifyOfAPendingRun(t *testing.T) {
	cal1, cal2 := fakeCalendar(t), fakeCalendar(t)
	dir := t.TempDir()
	run := filepath.Join(dir, "run")
	tab := realTable(t)
	ex1, ex2 := newExplorer(t, tab, 912239), newExplorer(t, tab, 912239)
	o := Options{Calendars: []string{cal1.URL, cal2.URL}, Sources: []string{ex1.srv.URL + "/api", ex2.srv.URL + "/api"}, AllowInsecure: true,
		Now: func() time.Time { return time.Date(2026, 12, 6, 6, 0, 0, 0, time.UTC) }}
	// the pending URI of the fake is https://host, which is not the calendar: use http calendars instead
	m, err := Submit(context.Background(), run, 2, o)
	if err != nil || len(m.Entries) != 2 {
		t.Fatalf("%v %+v", err, m)
	}
	for _, e := range m.Entries {
		if e.State != "submitted" || len(e.Calendars) != 2 || e.SubmittedAt != "2026-12-06T06:00:00Z" || len(e.Digest) != 64 {
			t.Fatalf("%+v", e)
		}
		// the digest is the SHA-256 of the text of the saved note
		note, err := os.ReadFile(filepath.Join(run, "notes", e.ID+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		text := string(note)[:strings.Index(string(note), "\n\n")+1]
		sum := sha256.Sum256([]byte(text))
		if hex.EncodeToString(sum[:]) != e.Digest {
			t.Fatalf("the digest of %s is not the digest of its note", e.ID)
		}
	}
	// a run is never started twice in one directory
	if _, err := Submit(context.Background(), run, 1, o); err == nil {
		t.Fatal("a second run was started in the same directory")
	}
	// a pending run: verify says pending, and it is not an error
	rs, err := Verify(run, nil)
	if err != nil || len(rs) != 2 {
		t.Fatal(err)
	}
	for _, r := range rs {
		if r.Status != "pending" {
			t.Fatalf("%+v", r)
		}
	}
	// the proof of another note does not verify
	other, err := os.ReadFile(filepath.Join(run, "proofs", "e02.ots"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run, "proofs", "e01.ots"), other, 0o644); err != nil {
		t.Fatal(err)
	}
	rs, _ = Verify(run, nil)
	if rs[0].Status != "failed" || !strings.Contains(strings.Join(rs[0].Lines, " "), "digest") {
		t.Fatalf("%+v", rs[0])
	}
}

func TestSubmitRefusesBadCounts(t *testing.T) {
	for _, n := range []int{0, 17, -1} {
		if _, err := Submit(context.Background(), t.TempDir(), n, Options{}); err == nil {
			t.Fatalf("count %d accepted", n)
		}
	}
}

func TestSourcesAreDistinctHostsOverHTTPSWithoutForeignRedirects(t *testing.T) {
	ctx := context.Background()
	tab := realTable(t)
	a := newExplorer(t, tab, 912239)
	// the same server twice (two spellings of one host) is one source, not two
	same := a.source()
	again := Source{Base: same.Base + "/", Insecure: true}
	if _, _, err := Cross(ctx, []Source{same, again}, 912095); err == nil || !strings.Contains(err.Error(), "one source") {
		t.Fatalf("one host twice was accepted: %v", err)
	}
	for _, base := range []string{"https://BlockStream.info/api", "https://blockstream.info./api/"} {
		if _, _, err := Cross(ctx, []Source{{Base: "https://blockstream.info/api"}, {Base: base}}, 912095); err == nil || !strings.Contains(err.Error(), "one source") {
			t.Fatalf("%s: %v", base, err)
		}
	}
	// plain http is refused unless the test switch is on
	if _, _, err := Cross(ctx, []Source{{Base: a.srv.URL + "/api"}, {Base: "https://mempool.space/api"}}, 912095); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("http was accepted: %v", err)
	}
	// a redirect to another host is not followed
	target := newExplorer(t, tab, 912239)
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.srv.URL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(redir.Close)
	if _, err := (Source{Base: redir.URL + "/api", Insecure: true}).Header(ctx, 912095); err == nil || !strings.Contains(err.Error(), "same host") {
		t.Fatalf("a redirect to another host was followed: %v", err)
	}
	// Refresh refuses the same configuration
	if _, _, _, err := Refresh(ctx, tab, []Source{same, again}, DefaultDepth, nil, time.Now()); err == nil {
		t.Fatal("refresh accepted one host twice")
	}
}

func TestTwoLyingSourcesCannotPutAnEasyHeaderIntoTheTable(t *testing.T) {
	ctx := context.Background()
	tab := realTable(t)
	a, b := newExplorer(t, tab, 912239), newExplorer(t, tab, 912239)
	hs, _ := ParseTable(tab)
	raw := append([]byte(nil), hs[len(hs)-1].Raw...)
	raw[72], raw[73], raw[74], raw[75] = 0xff, 0xff, 0x00, 0x1d // difficulty 1
	for _, e := range []*fakeExplorer{a, b} {
		e.lie[912095] = raw
	}
	if _, _, err := Cross(ctx, []Source{a.source(), b.source()}, 912095); err == nil {
		t.Fatal("two sources agreeing on a header without the work were believed")
	}
}
