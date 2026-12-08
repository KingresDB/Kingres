// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package otsrun is the tool behind the recorded runs of the OpenTimestamps
// target against the public calendars (phase 18, task 2) and behind the refresh
// of the table of real block headers of package ots. A run submits random test
// digests through the product's own target, upgrades them later, saves every
// proof and the evidence, and verifies them offline. Block headers are never
// taken from one source: a header is accepted only when at least two
// independent public sources return the same 80 bytes, and the header is
// itself checked (its hash is the block id, its work meets its own target and
// the work floor of its height). Sources are told apart by host: two
// spellings of one host are one source, a base must be https, and a redirect
// to another host is refused.
package otsrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor/ots"
)

// DefaultSources are public Esplora-compatible explorers run by different
// operators on different backends. The refresh needs MinAgree of them to give
// the same answer; it does not matter which.
var DefaultSources = []string{
	"https://blockstream.info/api",
	"https://mempool.space/api",
	"https://mempool.emzy.de/api",
}

// MinAgree is how many independent sources must return the same header.
const MinAgree = 2

// maxAnswer bounds every answer read from a source (a header answer is 160
// characters, a height answer 64, a tip answer a few digits).
const maxAnswer = 4096

// Header is a block header with the id the sources gave for it.
type Header struct {
	Height uint64
	ID     string // block id, lower case hex, as explorers print it
	Raw    []byte // 80 bytes
}

// HeaderID returns the block id of an 80-byte header: the double SHA-256,
// reversed, in lower case hex.
func HeaderID(raw []byte) string {
	h1 := sha256.Sum256(raw)
	h2 := sha256.Sum256(h1[:])
	var be [32]byte
	for i := range be {
		be[i] = h2[31-i]
	}
	return hex.EncodeToString(be[:])
}

// Source is one explorer.
type Source struct {
	Base string // for instance https://blockstream.info/api
	HC   *http.Client
	// Insecure admits an http base and tells sources apart by host and port
	// (tests against local fakes only).
	Insecure bool
}

// Identity is the normalized host of the source: two sources with the same
// identity are one source, however the base is spelled. The base must be an
// https URL (http only when Insecure).
func (s Source) Identity() (string, error) {
	u, err := url.Parse(s.Base)
	if err != nil || u.Hostname() == "" {
		return "", fmt.Errorf("source %q: not a URL with a host", s.Base)
	}
	if u.Scheme != "https" && !(s.Insecure && u.Scheme == "http") {
		return "", fmt.Errorf("source %q: the scheme must be https", s.Base)
	}
	id := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if s.Insecure {
		id += ":" + u.Port()
	}
	return id, nil
}

// IdentityOfBase is Identity for a recorded base (used by Verify, https only).
func IdentityOfBase(base string) (string, error) { return Source{Base: base}.Identity() }

// distinct checks that every source is acceptable and that no two share an
// identity; it returns the identities in order.
func distinct(sources []Source) ([]string, error) {
	seen := map[string]string{}
	ids := make([]string, len(sources))
	for i, s := range sources {
		id, err := s.Identity()
		if err != nil {
			return nil, err
		}
		if o, dup := seen[id]; dup {
			return nil, fmt.Errorf("sources %q and %q are the same host %q: they are one source, not two", o, s.Base, id)
		}
		seen[id], ids[i] = s.Base, id
	}
	return ids, nil
}

func (s Source) get(ctx context.Context, path string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.Base, "/")+path, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "kingres-ots-run")
	base := http.DefaultClient
	if s.HC != nil {
		base = s.HC
	}
	// a redirect may stay on the same host and scheme; never leave it (a
	// source that sends us elsewhere is not the source we counted)
	hc := *base
	first := req.URL
	hc.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) > 3 || !strings.EqualFold(r.URL.Host, first.Host) || r.URL.Scheme != first.Scheme {
			return fmt.Errorf("%s: redirected to %s, which is not the same host", s.Base, r.URL.Host)
		}
		return nil
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s%s: status %d", s.Base, path, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxAnswer {
		return "", fmt.Errorf("%s%s: answer too large", s.Base, path)
	}
	return strings.TrimSpace(string(b)), nil
}

// Tip returns the height of the best block the source knows.
func (s Source) Tip(ctx context.Context) (uint64, error) {
	t, err := s.get(ctx, "/blocks/tip/height")
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(t, 10, 32)
}

// Header returns the header at height from this source; the block id the
// source named is checked against the header it returned.
func (s Source) Header(ctx context.Context, height uint64) (Header, error) {
	id, err := s.get(ctx, "/block-height/"+strconv.FormatUint(height, 10))
	if err != nil {
		return Header{}, err
	}
	if len(id) != 64 || !isLowerHex(id) {
		return Header{}, fmt.Errorf("%s: block id at %d is not 64 lower case hex digits", s.Base, height)
	}
	hx, err := s.get(ctx, "/block/"+id+"/header")
	if err != nil {
		return Header{}, err
	}
	raw, err := hex.DecodeString(hx)
	if err != nil || len(raw) != 80 {
		return Header{}, fmt.Errorf("%s: header at %d is not 80 bytes of hex", s.Base, height)
	}
	if got := HeaderID(raw); got != id {
		return Header{}, fmt.Errorf("%s: the header at %d hashes to %s, not the id %s the source named", s.Base, height, got, id)
	}
	// the work: a header that does not meet its own target, or whose target
	// is far easier than the chain at that height, is refused here, so two
	// lying sources cannot put a cheap header into a table
	if _, err := ots.CheckHeaderAt(raw, height); err != nil {
		return Header{}, fmt.Errorf("%s: the header at %d: %w", s.Base, height, err)
	}
	return Header{Height: height, ID: id, Raw: raw}, nil
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Answer is what one source said about one height (kept in the record).
type Answer struct {
	Source string `json:"source"`
	ID     string `json:"id,omitempty"`
	Header string `json:"header,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Cross asks every source for the header at height and returns it only when at
// least MinAgree sources agree and no source that answered says anything else.
// A source that fails is recorded and ignored; a source that disagrees makes
// the whole height an error (the refresh stops: someone is wrong).
func Cross(ctx context.Context, sources []Source, height uint64) (Header, []Answer, error) {
	if _, err := distinct(sources); err != nil {
		return Header{}, nil, err
	}
	answers := make([]Answer, len(sources))
	hs := make([]Header, len(sources))
	oks := make([]bool, len(sources))
	var wg sync.WaitGroup
	for i, s := range sources {
		wg.Add(1)
		go func(i int, s Source) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			h, err := s.Header(cctx, height)
			answers[i] = Answer{Source: s.Base}
			if err != nil {
				answers[i].Error = err.Error()
				return
			}
			hs[i], oks[i] = h, true
			answers[i].ID, answers[i].Header = h.ID, hex.EncodeToString(h.Raw)
		}(i, s)
	}
	wg.Wait()
	var first *Header
	agree := 0
	for i := range hs {
		if !oks[i] {
			continue
		}
		if first == nil {
			first = &hs[i]
		} else if first.ID != hs[i].ID || !bytesEqual(first.Raw, hs[i].Raw) {
			return Header{}, answers, fmt.Errorf("sources disagree about height %d: %s says %s, %s says %s", height, answers[firstIdx(oks)].Source, first.ID, answers[i].Source, hs[i].ID)
		}
		agree++
	}
	if agree < MinAgree {
		return Header{}, answers, fmt.Errorf("height %d: %d source(s) answered, %d needed", height, agree, MinAgree)
	}
	return *first, answers, nil
}

func firstIdx(oks []bool) int {
	for i, ok := range oks {
		if ok {
			return i
		}
	}
	return 0
}

func bytesEqual(a, b []byte) bool { return string(a) == string(b) }

// CrossSource is a header source for the target (ots.HeaderSource): every
// height is cross-checked, and every answer is remembered for the record.
type CrossSource struct {
	Sources []Source
	mu      sync.Mutex
	got     map[uint64]Header
	log     map[uint64][]Answer
}

// NewCrossSource returns a CrossSource over the sources.
func NewCrossSource(s []Source) *CrossSource {
	return &CrossSource{Sources: s, got: map[uint64]Header{}, log: map[uint64][]Answer{}}
}

// Header implements ots.HeaderSource.
func (c *CrossSource) Header(ctx context.Context, height uint64) ([]byte, error) {
	c.mu.Lock()
	if h, ok := c.got[height]; ok {
		c.mu.Unlock()
		return h.Raw, nil
	}
	c.mu.Unlock()
	h, ans, err := Cross(ctx, c.Sources, height)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log[height] = ans
	if err != nil {
		return nil, err
	}
	c.got[height] = h
	return h.Raw, nil
}

// Headers returns what was cross-checked so far, by height.
func (c *CrossSource) Headers() []Header {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []Header
	for _, h := range c.got {
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Height < out[j].Height })
	return out
}

// Answers returns what every source said, by height.
func (c *CrossSource) Answers() map[uint64][]Answer {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[uint64][]Answer{}
	for k, v := range c.log {
		out[k] = v
	}
	return out
}

// ParseTable reads lines "<height> <block id> <80-byte header, hex>" (the
// format of testdata/headers.txt of package ots). Every line is checked: the
// header hashes to the id.
func ParseTable(text string) ([]Header, error) {
	var out []Header
	seen := map[uint64]bool{}
	for n, l := range strings.Split(strings.TrimSpace(text), "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		f := strings.Fields(l)
		if len(f) != 3 {
			return nil, fmt.Errorf("table line %d: want 3 fields", n+1)
		}
		h, err := strconv.ParseUint(f[0], 10, 32)
		if err != nil {
			return nil, fmt.Errorf("table line %d: height: %v", n+1, err)
		}
		raw, err := hex.DecodeString(f[2])
		if err != nil || len(raw) != 80 {
			return nil, fmt.Errorf("table line %d: header is not 80 bytes of hex", n+1)
		}
		if HeaderID(raw) != f[1] {
			return nil, fmt.Errorf("table line %d: the header at %d does not hash to its id", n+1, h)
		}
		if seen[h] {
			return nil, fmt.Errorf("table line %d: height %d twice", n+1, h)
		}
		seen[h] = true
		out = append(out, Header{Height: h, ID: f[1], Raw: raw})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Height < out[j].Height })
	return out, nil
}

// FormatTable writes the lines of hs, ascending, each ending in a newline.
func FormatTable(hs []Header) string {
	s := append([]Header(nil), hs...)
	sort.Slice(s, func(i, j int) bool { return s[i].Height < s[j].Height })
	var b strings.Builder
	for _, h := range s {
		fmt.Fprintf(&b, "%d %s %s\n", h.Height, h.ID, hex.EncodeToString(h.Raw))
	}
	return b.String()
}

// TableSource serves headers from a table: the offline source of a check.
type TableSource map[uint64][]byte

// NewTableSource indexes hs.
func NewTableSource(hs []Header) TableSource {
	t := TableSource{}
	for _, h := range hs {
		t[h.Height] = h.Raw
	}
	return t
}

// Header implements ots.HeaderSource.
func (t TableSource) Header(_ context.Context, height uint64) ([]byte, error) {
	if h, ok := t[height]; ok {
		return h, nil
	}
	return nil, errors.New("no header of that height in the table")
}
