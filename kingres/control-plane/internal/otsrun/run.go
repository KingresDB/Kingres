// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package otsrun

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor/ots"
)

// DefaultCalendars are the public OpenTimestamps calendars of the recorded run
// (owner decision L1: only these, no RFC 3161 authority for now).
var DefaultCalendars = []string{
	"https://alice.btc.calendar.opentimestamps.org",
	"https://bob.btc.calendar.opentimestamps.org",
	"https://finney.calendar.eternitywall.com",
	"https://ots.btc.catallaxy.com",
}

// ManifestFormat is the version of run.json.
const ManifestFormat = 1

// Event is a line of the history of an entry (what was done and when).
type Event struct {
	At    string `json:"at"`
	What  string `json:"what"`
	State string `json:"state,omitempty"`
	Note  string `json:"note,omitempty"`
}

// Entry is one digest of the run.
type Entry struct {
	ID          string   `json:"id"`
	Digest      string   `json:"digest"` // SHA-256 of the checkpoint text, hex
	SubmittedAt string   `json:"submitted_at"`
	State       string   `json:"state"` // submitted, claimed or anchored
	Calendars   []string `json:"calendars"`
	Heights     []uint64 `json:"bitcoin_heights,omitempty"`
	Events      []Event  `json:"events"`
}

// Manifest is run.json.
type Manifest struct {
	Format    int      `json:"format"`
	Tool      string   `json:"tool"`
	CreatedAt string   `json:"created_at"`
	Calendars []string `json:"calendars"`
	Sources   []string `json:"header_sources"`
	Entries   []Entry  `json:"entries"`
}

type receiptFile struct {
	State    string          `json:"state"`
	Evidence json.RawMessage `json:"evidence"`
}

// Options of a run; the zero value is the real run.
type Options struct {
	Calendars []string
	Sources   []string
	HC        *http.Client
	Now       func() time.Time
	Rand      func([]byte) // nil means crypto/rand
	// AllowInsecure admits http calendars (tests only).
	AllowInsecure bool
}

func (o *Options) now() time.Time {
	if o.Now != nil {
		return o.Now().UTC()
	}
	return time.Now().UTC()
}

func (o *Options) sources() []Source {
	list := o.Sources
	if len(list) == 0 {
		list = DefaultSources
	}
	var out []Source
	for _, b := range list {
		out = append(out, Source{Base: b, HC: o.HC, Insecure: o.AllowInsecure})
	}
	return out
}

func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func readManifest(dir string) (Manifest, error) {
	var m Manifest
	b, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("run.json: %w", err)
	}
	if m.Format != ManifestFormat {
		return m, fmt.Errorf("run.json: format %d is not %d", m.Format, ManifestFormat)
	}
	return m, nil
}

func writeManifest(dir string, m Manifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(dir, "run.json"), append(b, '\n'))
}

// syntheticNote builds a signed note of the shape of a checkpoint of a log,
// for a random root, signed by a key made for this note only. It carries the
// whole path of the product (digest = SHA-256 of the three-line text) and
// nothing private.
func syntheticNote(id string, size uint64, rnd func([]byte)) (text, signed []byte, err error) {
	root := make([]byte, 32)
	rnd(root)
	seed := make([]byte, ed25519.SeedSize)
	rnd(seed)
	key := ed25519.NewKeyFromSeed(seed)
	origin := "kingres.invalid/ots-run/" + id
	t := fmt.Sprintf("%s\n%d\n%s\n", origin, size, base64.StdEncoding.EncodeToString(root))
	sig := ed25519.Sign(key, []byte(t))
	kh := sha256.Sum256(append([]byte(origin+"\n\x01"), key.Public().(ed25519.PublicKey)...))
	line := "— " + origin + " " + base64.StdEncoding.EncodeToString(append(kh[:4:4], sig...)) + "\n"
	return []byte(t), []byte(t + "\n" + line), nil
}

// Submit starts a run in dir (which must not hold one): count random digests
// are submitted through the product's OpenTimestamps target to the calendars.
func Submit(ctx context.Context, dir string, count int, o Options) (Manifest, error) {
	if count < 1 || count > 16 {
		return Manifest{}, errors.New("count must be 1 to 16")
	}
	if _, err := os.Stat(filepath.Join(dir, "run.json")); err == nil {
		return Manifest{}, errors.New("the directory already holds a run")
	}
	cals := o.Calendars
	if len(cals) == 0 {
		cals = DefaultCalendars
	}
	rnd := o.Rand
	if rnd == nil {
		rnd = func(b []byte) { _, _ = rand.Read(b) }
	}
	tg, err := ots.New(ots.Config{Calendars: cals, AllowInsecure: o.AllowInsecure}, ots.Options{Client: o.HC, UserAgent: "kingres-ots-run", Clock: o.now})
	if err != nil {
		return Manifest{}, err
	}
	m := Manifest{Format: ManifestFormat, Tool: "kingres-ots-run", CreatedAt: anchor.FormatTime(o.now()), Calendars: tg.Config().Calendars}
	for _, s := range o.sources() {
		m.Sources = append(m.Sources, s.Base)
	}
	runID := make([]byte, 4)
	rnd(runID)
	for i := 1; i <= count; i++ {
		id := fmt.Sprintf("e%02d", i)
		text, signed, err := syntheticNote(hex.EncodeToString(runID)+"-"+id, uint64(i), rnd)
		if err != nil {
			return m, err
		}
		start := o.now()
		p, err := anchor.NewPayload("ab"+hex.EncodeToString(runID), signed, start)
		if err != nil {
			return m, err
		}
		if err := writeFile(filepath.Join(dir, "notes", id+".txt"), signed); err != nil {
			return m, err
		}
		_ = text
		rc, serr := tg.Submit(ctx, p)
		e := Entry{ID: id, Digest: p.DigestHex(), State: "failed"}
		ev := Event{At: anchor.FormatTime(o.now()), What: "submit"}
		if serr != nil {
			if raw, ok := ots.PriorEvidenceRaw(serr); ok {
				rc = anchor.Receipt{State: anchor.ReceiptSubmitted, Evidence: raw}
				ev.Note = "partial: " + serr.Error()
				serr = nil
			}
		}
		if serr != nil {
			ev.Note = serr.Error()
			e.Events = append(e.Events, ev)
			m.Entries = append(m.Entries, e)
			continue
		}
		oe, err := anchor.ParseOTSEvidence(rc.Evidence)
		if err != nil {
			return m, err
		}
		e.SubmittedAt, e.State, ev.State = oe.SubmittedAt, rc.State, rc.State
		for _, c := range oe.Calendars {
			e.Calendars = append(e.Calendars, c.URI)
		}
		e.Events = append(e.Events, ev)
		if err := saveReceipt(dir, &e, rc); err != nil {
			return m, err
		}
		m.Entries = append(m.Entries, e)
	}
	return m, writeManifest(dir, m)
}

func saveReceipt(dir string, e *Entry, rc anchor.Receipt) error {
	b, err := json.MarshalIndent(receiptFile{State: rc.State, Evidence: rc.Evidence}, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFile(filepath.Join(dir, "receipts", e.ID+".json"), append(b, '\n')); err != nil {
		return err
	}
	oe, err := anchor.ParseOTSEvidence(rc.Evidence)
	if err != nil {
		return err
	}
	proof, err := ots.Export(oe)
	if err != nil {
		return err
	}
	e.Heights = nil
	if f, err := ots.ParseFile(proof); err == nil {
		seen := map[uint64]bool{}
		for _, l := range f.Root.Leaves() {
			if l.Att.Kind == ots.AttBitcoin && !seen[l.Att.Height] {
				seen[l.Att.Height] = true
				e.Heights = append(e.Heights, l.Att.Height)
			}
		}
	}
	return writeFile(filepath.Join(dir, "proofs", e.ID+".ots"), proof)
}

func loadReceipt(dir, id string) (anchor.Receipt, error) {
	b, err := os.ReadFile(filepath.Join(dir, "receipts", id+".json"))
	if err != nil {
		return anchor.Receipt{}, err
	}
	var f receiptFile
	if err := json.Unmarshal(b, &f); err != nil {
		return anchor.Receipt{}, err
	}
	// the file is indented for the reader; the target wants the canonical (compact) bytes
	var buf bytes.Buffer
	if err := json.Compact(&buf, f.Evidence); err != nil {
		return anchor.Receipt{}, err
	}
	return anchor.Receipt{State: f.State, Evidence: buf.Bytes()}, nil
}

// Upgrade asks the calendars again for every entry that is not anchored. The
// block headers of the attestations are cross-checked against the sources
// before an entry is called anchored by the target; every header used is added
// to headers.txt of the run with what each source said (header-sources.json).
func Upgrade(ctx context.Context, dir string, o Options) (Manifest, error) {
	m, err := readManifest(dir)
	if err != nil {
		return m, err
	}
	cs := NewCrossSource(o.sources())
	tg, err := ots.New(ots.Config{Calendars: m.Calendars, AllowInsecure: o.AllowInsecure}, ots.Options{Client: o.HC, UserAgent: "kingres-ots-run", Clock: o.now, Headers: cs})
	if err != nil {
		return m, err
	}
	for i := range m.Entries {
		e := &m.Entries[i]
		if e.State == anchor.ReceiptAnchored || e.State == "failed" {
			continue
		}
		rc, err := loadReceipt(dir, e.ID)
		if err != nil {
			return m, err
		}
		nr, uerr := tg.Upgrade(ctx, rc)
		ev := Event{At: anchor.FormatTime(o.now()), What: "upgrade", State: nr.State}
		if uerr != nil {
			ev.Note = uerr.Error()
		}
		if nr.Evidence != nil {
			rc = nr
		}
		e.State = rc.State
		e.Events = append(e.Events, ev)
		if err := saveReceipt(dir, e, rc); err != nil {
			return m, err
		}
	}
	if hs := cs.Headers(); len(hs) > 0 {
		table := map[uint64]Header{}
		if b, err := os.ReadFile(filepath.Join(dir, "headers.txt")); err == nil {
			old, err := ParseTable(string(b))
			if err != nil {
				return m, err
			}
			for _, h := range old {
				table[h.Height] = h
			}
		}
		for _, h := range hs {
			table[h.Height] = h
		}
		var all []Header
		for _, h := range table {
			all = append(all, h)
		}
		if err := writeFile(filepath.Join(dir, "headers.txt"), []byte(FormatTable(all))); err != nil {
			return m, err
		}
	}
	if len(cs.Answers()) > 0 {
		if err := appendAnswers(dir, cs.Answers(), o.now()); err != nil {
			return m, err
		}
	}
	return m, writeManifest(dir, m)
}

type answersFile struct {
	Heights map[string][]Answer `json:"heights"`
	At      map[string]string   `json:"asked_at"`
}

func appendAnswers(dir string, a map[uint64][]Answer, now time.Time) error {
	var f answersFile
	if b, err := os.ReadFile(filepath.Join(dir, "header-sources.json")); err == nil {
		_ = json.Unmarshal(b, &f)
	}
	if f.Heights == nil {
		f.Heights, f.At = map[string][]Answer{}, map[string]string{}
	}
	for h, ans := range a {
		k := fmt.Sprint(h)
		f.Heights[k] = ans
		f.At[k] = anchor.FormatTime(now)
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(dir, "header-sources.json"), append(b, '\n'))
}

// Result of the offline check of one entry.
type Result struct {
	ID      string
	Status  string // "verified", "pending" or "failed"
	Lines   []string
	Heights []uint64
}

// runHeaders reads headers.txt of the run and keeps only the rows that
// header-sources.json backs: at least MinAgree answers from sources of
// distinct hosts, all with the same id and the same raw header, no answer that
// says something else, and a header that passes the work rule of its height.
// bad names, for every other row, why it is not used.
func runHeaders(dir string) (rows []Header, bad map[uint64]string, err error) {
	bad = map[uint64]string{}
	b, err := os.ReadFile(filepath.Join(dir, "headers.txt"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, bad, nil
	}
	if err != nil {
		return nil, nil, err
	}
	hs, err := ParseTable(string(b))
	if err != nil {
		return nil, nil, fmt.Errorf("headers.txt: %w", err)
	}
	var f answersFile
	if sb, err := os.ReadFile(filepath.Join(dir, "header-sources.json")); err == nil {
		if err := json.Unmarshal(sb, &f); err != nil {
			return nil, nil, fmt.Errorf("header-sources.json: %w", err)
		}
	}
	for _, h := range hs {
		hosts := map[string]bool{}
		why := ""
		for _, a := range f.Heights[fmt.Sprint(h.Height)] {
			if a.Error != "" || a.ID == "" {
				continue
			}
			if a.ID != h.ID || a.Header != hex.EncodeToString(h.Raw) {
				why = fmt.Sprintf("source %s says another header", a.Source)
				break
			}
			id, ierr := IdentityOfBase(a.Source)
			if ierr != nil {
				why = ierr.Error()
				break
			}
			hosts[id] = true
		}
		if why == "" && len(hosts) < MinAgree {
			why = fmt.Sprintf("only %d source host(s) in header-sources.json agree, %d needed", len(hosts), MinAgree)
		}
		if why == "" {
			if _, werr := ots.CheckHeaderAt(h.Raw, h.Height); werr != nil {
				why = werr.Error()
			}
		}
		if why != "" {
			bad[h.Height] = why
			continue
		}
		rows = append(rows, h)
	}
	return rows, bad, nil
}

// Verify checks every proof of the run offline: nothing is fetched. The digest
// of each proof must be the digest of the saved note, every operation is
// recomputed, and every Bitcoin attestation is checked against the header of
// its height: from table (the table of the repository, given by the caller) or
// from headers.txt of the run, which counts only where header-sources.json
// backs it (see runHeaders). Every header also passes the work rule of its
// height (ots.CheckHeaderAt), not only the difficulty-1 limit.
//
// An entry is "verified" only when it has at least one Bitcoin attestation and
// every Bitcoin attestation it holds matched a header; "failed" when one did
// not match, was backed by no source, or the entry never reached a calendar;
// "pending" when nothing is proved yet or a header is missing. A pending
// calendar attestation next to a verified Bitcoin one does not change that.
func Verify(dir string, table []Header) ([]Result, error) {
	m, err := readManifest(dir)
	if err != nil {
		return nil, err
	}
	own, bad, err := runHeaders(dir)
	if err != nil {
		return nil, err
	}
	for _, h := range table {
		for _, o := range own {
			if o.Height == h.Height && (o.ID != h.ID || !bytesEqual(o.Raw, h.Raw)) {
				bad[h.Height] = "headers.txt of the run contradicts the table"
			}
		}
	}
	src := NewTableSource(table)
	for _, h := range own {
		if _, contradicted := bad[h.Height]; !contradicted {
			src[h.Height] = h.Raw
		}
	}
	var out []Result
	for _, e := range m.Entries {
		r := Result{ID: e.ID}
		fail := func(f string, a ...any) {
			r.Status = "failed"
			r.Lines = append(r.Lines, fmt.Sprintf(f, a...))
		}
		if e.State == "failed" {
			fail("the submission failed: no calendar accepted this digest, there is no proof")
			for _, ev := range e.Events {
				if ev.Note != "" {
					r.Lines = append(r.Lines, "submit: "+ev.Note)
				}
			}
			out = append(out, r)
			continue
		}
		note, err := os.ReadFile(filepath.Join(dir, "notes", e.ID+".txt"))
		if err != nil {
			fail("note: %v", err)
			out = append(out, r)
			continue
		}
		text := string(note)
		if i := strings.Index(text, "\n\n"); i >= 0 {
			text = text[:i+1]
		}
		sum := sha256.Sum256([]byte(text))
		pb, err := os.ReadFile(filepath.Join(dir, "proofs", e.ID+".ots"))
		if err != nil {
			fail("proof: %v", err)
			out = append(out, r)
			continue
		}
		f, err := ots.ParseFile(pb)
		if err != nil {
			fail("proof: %v", err)
			out = append(out, r)
			continue
		}
		if f.HashOp != ots.TagSHA256 || hex.EncodeToString(f.Root.Msg) != hex.EncodeToString(sum[:]) || e.Digest != hex.EncodeToString(sum[:]) {
			fail("the digest of the proof is not the SHA-256 of the saved note")
			out = append(out, r)
			continue
		}
		matched, pending, missing := 0, 0, 0
		for _, l := range f.Root.Leaves() {
			switch l.Att.Kind {
			case ots.AttPending:
				pending++
			case ots.AttBitcoin:
				if why, isBad := bad[l.Att.Height]; isBad {
					fail("height %d: the header of headers.txt is not accepted: %s", l.Att.Height, why)
					continue
				}
				hd, err := src.Header(context.Background(), l.Att.Height)
				if err != nil {
					missing++
					r.Lines = append(r.Lines, fmt.Sprintf("height %d: no header in the table", l.Att.Height))
					continue
				}
				if _, err := ots.CheckHeaderAt(hd, l.Att.Height); err != nil {
					fail("height %d: the header does not pass the work rule: %v", l.Att.Height, err)
					continue
				}
				res, err := ots.CheckAgainstHeader(f.Root, l.Att.Height, hd)
				if err != nil || res.Matches == 0 {
					fail("height %d: the proof does not match the header: %v", l.Att.Height, err)
					continue
				}
				matched++
				r.Heights = append(r.Heights, l.Att.Height)
				r.Lines = append(r.Lines, fmt.Sprintf("height %d: merkle root matches the header (block id %s), block time %s", l.Att.Height, HeaderID(hd), res.Time.Format(time.RFC3339)))
			}
		}
		switch {
		case r.Status == "failed":
		case matched > 0 && missing == 0:
			r.Status = "verified"
		case missing > 0 && matched > 0:
			r.Status = "pending"
			r.Lines = append(r.Lines, fmt.Sprintf("%d Bitcoin attestation(s) have no header: not verified", missing))
		case pending > 0 && missing == 0:
			r.Status = "pending"
			r.Lines = append(r.Lines, fmt.Sprintf("%d pending attestation(s), no Bitcoin attestation yet", pending))
		default:
			fail("no Bitcoin attestation was checked")
		}
		out = append(out, r)
	}
	return out, nil
}
