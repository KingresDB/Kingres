// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

// Package githubrel is the client of the GitHub releases of KingresDB for the upgrade of a cluster (phase 19, design section 4). It reads public releases and downloads
// public files, and nothing else: it sends no credentials (there is no token anywhere in the program, its files or its log), it speaks HTTPS only, it follows at most five
// redirects, every host it talks to is on a short list, and the address it connects to is checked at connect time (loopback, private, link-local and unique-local addresses
// are refused, so a name that resolves to the inside of a network is not followed there).
//
// What GitHub says is not believed: the version of a release is the version of its tag only until the signed manifest is read, and a file is staged only after the signed
// sums verify with a key that the cluster trusts (internal/upgradestore) and its hash matches its line of the sums.
package githubrel

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

// The repository is a constant: nothing a user types or a release says changes where files come from.
const (
	Repo    = "KingresDB/Kingres"
	APIBase = "https://api.github.com"
)

// Limits (design section 4).
const (
	MaxRedirects  = 5
	MaxListBytes  = 8 << 20
	MaxSmallFile  = 64 << 10
	MaxReleaseTot = 4 << 30
)

var tagRE = regexp.MustCompile(`^kingres-([0-9]+\.[0-9]+\.[0-9]+)-pg(18|19)$`)

// Release is a release that the cluster may be upgraded to.
type Release struct {
	Tag         string
	Version     string // from the tag; the signed manifest decides
	Major       int
	PublishedAt time.Time
	Notes       string
	Assets      map[string]Asset
}

// Asset is a file of a release.
type Asset struct {
	Name string
	URL  string
	Size int64
}

// Client reads releases and downloads their files.
type Client struct {
	// HTTP is the client; nil makes the production client (New).
	HTTP *http.Client
	// API is the base address of the API; empty is APIBase.
	API string
	// Hosts is the list of hosts that may be talked to. The default is the hosts of GitHub.
	Hosts []string
	// AllowHTTP and AllowPrivate are for the tests of this package: a test server is on a loopback address, over TLS or not.
	AllowHTTP, AllowPrivate bool
	// IdleTimeout is the longest silence of a download (default 60 s); Timeout the longest time of one request (default 30 minutes).
	IdleTimeout, Timeout time.Duration
	// UserAgent is sent; it names the product and nothing about the cluster.
	UserAgent string
}

// DefaultHosts are the hosts of GitHub that a release and its files come from.
var DefaultHosts = []string{"api.github.com", "github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com"}

// New makes the client of production: the address of every connection is checked at connect time unless a proxy is configured (then the proxy connects, and the proxy is
// set in kingresd.env, which only root writes).
func New() *Client {
	proxy := http.ProxyFromEnvironment
	usesProxy := false
	for _, k := range []string{"HTTPS_PROXY", "https_proxy"} {
		if v := lookup(k); v != "" {
			usesProxy = true
		}
	}
	d := &net.Dialer{Timeout: 15 * time.Second}
	if !usesProxy {
		d.Control = func(_, address string, _ syscall.RawConn) error { return CheckAddress(address) }
	}
	return &Client{HTTP: &http.Client{Transport: &http.Transport{Proxy: proxy, DialContext: d.DialContext, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 30 * time.Second,
		MaxIdleConns: 2, IdleConnTimeout: 30 * time.Second}}}
}

// lookup reads an environment variable; it is a variable so that tests of New need no environment.
var lookup = func(k string) string { return os.Getenv(k) }

// CheckAddress refuses a connection to a loopback, private, link-local, unique-local, multicast or unspecified address. It is called with "ip:port" by the dialer after the
// name was resolved, so it holds for the address that is really used (a check before the resolution can be raced by DNS rebinding).
func CheckAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("%q is not an address", host)
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() {
		return fmt.Errorf("the address %s is not a public address", ip)
	}
	return nil
}

func (c *Client) api() string {
	if c.API != "" {
		return strings.TrimRight(c.API, "/")
	}
	return APIBase
}

func (c *Client) hosts() []string {
	if c.Hosts != nil {
		return c.Hosts
	}
	return DefaultHosts
}

func (c *Client) hostOK(u *url.URL) error {
	if u.Scheme != "https" && !(c.AllowHTTP && u.Scheme == "http") {
		return fmt.Errorf("%s is not an https address", u.Redacted())
	}
	if u.User != nil {
		return errors.New("an address with credentials is refused")
	}
	h := u.Hostname()
	for _, ok := range c.hosts() {
		if h == ok {
			return nil
		}
	}
	return fmt.Errorf("the host %s is not one of the hosts of GitHub that a release may come from", h)
}

func (c *Client) client() *http.Client {
	base := c.HTTP
	if base == nil {
		base = New().HTTP
	}
	cl := *base
	cl.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > MaxRedirects {
			return fmt.Errorf("more than %d redirects", MaxRedirects)
		}
		return c.hostOK(req.URL)
	}
	return &cl
}

func (c *Client) ua() string {
	if c.UserAgent != "" {
		return c.UserAgent
	}
	return "kingresd-upgrade"
}

// get makes one request with the rules of the package. It never sets an Authorization header and removes one that a redirect might carry.
func (c *Client) get(ctx context.Context, raw string, header map[string]string) (*http.Response, context.CancelFunc, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, nil, err
	}
	if err := c.hostOK(u); err != nil {
		return nil, nil, err
	}
	timeout := c.Timeout
	if timeout == 0 {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	req.Header.Set("User-Agent", c.ua())
	for k, v := range header {
		req.Header.Set(k, v)
	}
	req.Header.Del("Authorization")
	resp, err := c.client().Do(req)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	return resp, cancel, nil
}

// idleReader fails a read that is silent for longer than the idle timeout.
type idleReader struct {
	r     io.Reader
	idle  time.Duration
	timer *time.Timer
}

func (i *idleReader) Read(p []byte) (int, error) {
	i.timer.Reset(i.idle)
	return i.r.Read(p)
}

// Download streams an asset to w and returns the number of bytes. A body above max is refused, by its announced length and while it is read.
func (c *Client) Download(ctx context.Context, a Asset, w io.Writer, max int64) (int64, error) {
	resp, cancel, err := c.get(ctx, a.URL, map[string]string{"Accept": "application/octet-stream"})
	if err != nil {
		return 0, err
	}
	defer cancel()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("GitHub answered %d for %s", resp.StatusCode, a.Name)
	}
	if resp.ContentLength > max {
		return 0, fmt.Errorf("%s is %d bytes, more than the limit of %d", a.Name, resp.ContentLength, max)
	}
	idle := c.IdleTimeout
	if idle == 0 {
		idle = 60 * time.Second
	}
	t := time.AfterFunc(idle, cancel)
	defer t.Stop()
	n, err := io.Copy(w, &idleReader{r: io.LimitReader(resp.Body, max+1), idle: idle, timer: t})
	if err != nil {
		return n, err
	}
	if n > max {
		return n, fmt.Errorf("%s is larger than the limit of %d", a.Name, max)
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return n, fmt.Errorf("%s ended after %d of %d bytes", a.Name, n, resp.ContentLength)
	}
	return n, nil
}

type apiRelease struct {
	TagName     string     `json:"tag_name"`
	Draft       bool       `json:"draft"`
	Prerelease  bool       `json:"prerelease"`
	Body        string     `json:"body"`
	PublishedAt *time.Time `json:"published_at"`
	Assets      []struct {
		Name               string `json:"name"`
		Size               int64  `json:"size"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

// List asks for the releases of the project and returns those the cluster may be upgraded to: published (not a draft, not a pre-release), a tag of the form
// kingres-<version>-pg<major> with the cluster's major, and a version newer than oldest (the oldest server). etag is the one of the last answer; when GitHub says nothing
// changed notModified is true. A release whose assets repeat a name is refused.
func (c *Client) List(ctx context.Context, major int, oldest, etag string) (rels []Release, newETag string, notModified bool, err error) {
	hdr := map[string]string{"Accept": "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28"}
	if etag != "" {
		hdr["If-None-Match"] = etag
	}
	resp, cancel, err := c.get(ctx, c.api()+"/repos/"+Repo+"/releases?per_page=100", hdr)
	if err != nil {
		return nil, "", false, err
	}
	defer cancel()
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotModified:
		return nil, etag, true, nil
	case http.StatusOK:
	case http.StatusForbidden, http.StatusTooManyRequests:
		return nil, "", false, fmt.Errorf("GitHub refused the request (%d): the rate limit of requests without credentials may be reached; try later or upload the files", resp.StatusCode)
	default:
		return nil, "", false, fmt.Errorf("GitHub answered %d", resp.StatusCode)
	}
	var raw []apiRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, MaxListBytes)).Decode(&raw); err != nil {
		return nil, "", false, fmt.Errorf("the list of releases does not read: %w", err)
	}
	for _, r := range raw {
		m := tagRE.FindStringSubmatch(r.TagName)
		if r.Draft || r.Prerelease || m == nil {
			continue
		}
		mj, _ := strconv.Atoi(m[2])
		if mj != major || !newer(m[1], oldest) {
			continue
		}
		rel := Release{Tag: r.TagName, Version: m[1], Major: mj, Notes: r.Body, Assets: map[string]Asset{}}
		if r.PublishedAt != nil {
			rel.PublishedAt = *r.PublishedAt
		}
		dup := false
		for _, a := range r.Assets {
			if _, seen := rel.Assets[a.Name]; seen || !upgradestore.ValidName(a.Name) {
				dup = true
				break
			}
			rel.Assets[a.Name] = Asset{Name: a.Name, URL: a.BrowserDownloadURL, Size: a.Size}
		}
		if dup {
			continue
		}
		rels = append(rels, rel)
	}
	sort.Slice(rels, func(i, j int) bool { return newer(rels[i].Version, rels[j].Version) })
	return rels, resp.Header.Get("ETag"), false, nil
}

// newer reports whether version a is higher than b (three numbers each; a b that does not read is lower than everything).
func newer(a, b string) bool {
	pa, pb := nums(a), nums(b)
	if pa == nil {
		return false
	}
	if pb == nil {
		return true
	}
	for i := range pa {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return false
}

func nums(v string) []int {
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return nil
	}
	out := make([]int, 3)
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil
		}
		out[i] = n
	}
	return out
}

// Fetch brings the files of a release into the store: the sums and their note first, verified with the trusted keys; then the manifest, checked against the sums; then the
// set of every platform that the manifest names, each file hashed while it is written and compared with its line of the sums before it is kept. Nothing is staged unless the
// signature, the manifest and every hash hold: on any failure the release is removed from the store again. The version that is kept is the version of the manifest, which
// must be the version of the tag.
func (c *Client) Fetch(ctx context.Context, rel Release, platforms []string, keys []upgradestore.Key, st *upgradestore.Store) (upgradestore.Manifest, []string, error) {
	var m upgradestore.Manifest
	fail := func(err error) (upgradestore.Manifest, []string, error) {
		_ = st.Delete(rel.Version, rel.Major)
		return upgradestore.Manifest{}, nil, err
	}
	small := func(name string) ([]byte, error) {
		a, ok := rel.Assets[name]
		if !ok {
			return nil, fmt.Errorf("the release %s has no file %s", rel.Tag, name)
		}
		var b strings.Builder
		if _, err := c.Download(ctx, a, &b, MaxSmallFile); err != nil {
			return nil, err
		}
		return []byte(b.String()), nil
	}
	sums, err := small("kingres-SHA256SUMS")
	if err != nil {
		return fail(err)
	}
	note, err := small("kingres-SHA256SUMS.note")
	if err != nil {
		return fail(err)
	}
	signers, err := upgradestore.VerifyNote(sums, note, keys)
	if err != nil {
		return fail(fmt.Errorf("the signed sums of %s do not verify: %w", rel.Tag, err))
	}
	entries, err := upgradestore.ParseSums(sums)
	if err != nil {
		return fail(err)
	}
	mname := upgradestore.ManifestName(rel.Version)
	var mb strings.Builder
	ma, ok := rel.Assets[mname]
	if !ok {
		return fail(fmt.Errorf("the release %s has no %s: it cannot be evaluated", rel.Tag, mname))
	}
	if _, err := c.Download(ctx, ma, &mb, upgradestore.MaxManifest); err != nil {
		return fail(err)
	}
	m, err = upgradestore.CheckManifest(entries, rel.Version, []byte(mb.String()))
	if err != nil {
		return fail(err)
	}
	var names []string
	seen := map[string]bool{}
	for _, p := range platforms {
		files, err := m.Files(rel.Major, p)
		if err != nil {
			return fail(err)
		}
		for _, f := range files {
			if !seen[f] {
				seen[f] = true
				names = append(names, f)
			}
		}
	}
	var total int64
	for _, n := range names {
		a, ok := rel.Assets[n]
		e, listed := upgradestore.Find(entries, n)
		if !ok || !listed {
			return fail(fmt.Errorf("%s is not a file of the release %s or is not in its signed sums", n, rel.Tag))
		}
		if total += a.Size; total > MaxReleaseTot {
			return fail(fmt.Errorf("the files of %s are larger than %d bytes together", rel.Tag, int64(MaxReleaseTot)))
		}
		if err := c.stage(ctx, st, rel, a, e.Hash); err != nil {
			return fail(err)
		}
	}
	for name, data := range map[string][]byte{"kingres-SHA256SUMS": sums, "kingres-SHA256SUMS.note": note, mname: []byte(mb.String())} {
		if _, err := st.Put(rel.Version, rel.Major, name, strings.NewReader(string(data)), int64(len(data))); err != nil {
			return fail(err)
		}
	}
	_ = signers
	return m, names, nil
}

// stage downloads one file into the store and keeps it only if its SHA-256 is the signed one.
func (c *Client) stage(ctx context.Context, st *upgradestore.Store, rel Release, a Asset, want [sha256.Size]byte) error {
	pr, pw := io.Pipe()
	errc := make(chan error, 1)
	go func() {
		_, err := c.Download(ctx, a, pw, upgradestore.MaxFile)
		pw.CloseWithError(err)
		errc <- err
	}()
	_, perr := st.PutChecked(rel.Version, rel.Major, a.Name, pr, -1, want)
	pr.CloseWithError(perr)
	derr := <-errc
	if perr != nil {
		return perr
	}
	return derr
}
