// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package s3store is the S3 client of the backup feature (design 8.6): a repo.Store over an S3-compatible bucket, written on the project's SigV4 signer. It has what the
// repository layer needs and no more: a whole put and a put by parts (multipart, aborted when it fails), a read with a range, a paginated list, a delete, the digest of
// what was stored kept in the object's metadata and checked on every read, retries with back-off, and no discovery of credentials (static keys and an optional session
// token). It does not rely on the consistency or on the conditional writes of the store: a key that is to be written once is read first, and the identity file and the
// complete marker of the repository layer are what make a backup whole (design 8.1).
//
// No secret appears in an error, a log or a header that is not signed: the credentials are anchor.Secret values and the requests are signed with them and nothing else.
package s3store

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // the ETag of a plain S3 object is the MD5 of its bytes: it is compared with the store's answer, never used for security
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor/sigv4"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// DefaultPartSize is the size of a part of a multipart upload (design 8.6); a file that needs more than 10 000 parts at this size gets larger parts from the 2001st on.
const DefaultPartSize = 8 << 20

const (
	maxParts      = 10000
	maxPartSize   = 512 << 20
	metaDigestKey = "sha256"
)

// Config is where the bucket is and how to sign for it.
type Config struct {
	// Endpoint is the URL of the store, https unless it is a loopback address or AllowInsecure is set (design 8.6).
	Endpoint string
	Region   string
	Bucket   string
	// Prefix is put before every key (no leading slash).
	Prefix string
	// PathStyle puts the bucket in the path (http://host/bucket/key); false puts it in the host name (http://bucket.host/key).
	PathStyle   bool
	Credentials sigv4.Credentials
	// AllowInsecure lets a plain http endpoint that is not a loopback address be used (the administrator acknowledged it; it is in the audit log).
	AllowInsecure bool
	// Client is the HTTP client (a CA bundle of the administrator goes in its transport); nil makes one with a timeout.
	Client *http.Client
	// PartSize is the size of the first parts of a multipart upload (default DefaultPartSize); a store wants at least 5 MiB for a part that is not the last, and
	// AllowSmallParts lifts that limit (for a test against a store of our own).
	PartSize        int64
	AllowSmallParts bool
	// Parallelism is how many parts of a multipart upload are in flight at once (archive.pushParallelism); 0 and 1 send them one after the other. Memory held is that many
	// parts, and a part is PartSize.
	Parallelism int
	// Retries is how many times a request that can be repeated is repeated (default 4); Backoff is the wait before the nth repeat (default 200 ms doubling to 5 s).
	Retries int
	Backoff func(attempt int) time.Duration
	// Now stands for the clock (signing), for the tests.
	Now func() time.Time
}

// Store is a repository store over an S3-compatible bucket.
type Store struct {
	cfg    Config
	base   *url.URL
	signer sigv4.Signer
	client *http.Client
}

var _ repo.Store = (*Store)(nil)

// New checks the configuration and returns the store.
func New(c Config) (*Store, error) {
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.Path != "" && u.Path != "/" || u.RawQuery != "" {
		return nil, errors.New("s3: the endpoint must be a URL of the form https://host[:port]")
	}
	if err := CheckEndpointHost(u.Hostname()); err != nil {
		return nil, err
	}
	if u.Scheme == "http" && !c.AllowInsecure && !isLoopback(u.Hostname()) {
		return nil, errors.New("s3: the endpoint is plain http and not a loopback address: use https, or acknowledge the insecure transport")
	}
	if c.Bucket == "" || strings.ContainsAny(c.Bucket, "/ \t\r\n") {
		return nil, errors.New("s3: the bucket name is not valid")
	}
	if c.Region == "" {
		return nil, errors.New("s3: the region is needed to sign")
	}
	if c.Credentials.AccessKeyID == "" || c.Credentials.SecretAccessKey == "" {
		return nil, errors.New("s3: the credentials are not set")
	}
	c.Prefix = strings.Trim(c.Prefix, "/")
	if c.PartSize <= 0 {
		c.PartSize = DefaultPartSize
	}
	if c.PartSize < 5<<20 && !c.AllowSmallParts {
		return nil, errors.New("s3: a part is at least 5 MiB")
	}
	if c.Retries == 0 {
		c.Retries = 4
	}
	if c.Backoff == nil {
		c.Backoff = func(n int) time.Duration {
			d := 200 * time.Millisecond << n
			if d > 5*time.Second {
				d = 5 * time.Second
			}
			return d
		}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	cl := c.Client
	if cl == nil {
		cl = &http.Client{Timeout: 120 * time.Second, Transport: NewTransport(nil)}
	}
	return &Store{cfg: c, base: u, client: cl, signer: sigv4.Signer{Credentials: c.Credentials, Region: c.Region, Service: "s3"}}, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Kind implements repo.Store.
func (s *Store) Kind() string { return "s3" }

// objectKey is the key in the bucket of a key of the repository.
func (s *Store) objectKey(key string) string {
	if s.cfg.Prefix == "" {
		return key
	}
	return s.cfg.Prefix + "/" + key
}

func (s *Store) rel(full string) string {
	if s.cfg.Prefix == "" {
		return full
	}
	return strings.TrimPrefix(full, s.cfg.Prefix+"/")
}

// req describes one request.
type req struct {
	method string
	key    string // a key of the repository; "" for the bucket
	query  url.Values
	header http.Header
	body   []byte
}

// Error is an answer of the store that is not a success. It never holds a credential: the text is the store's own message.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("s3: the store answered %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("s3: the store answered %d", e.Status)
}

func (s *Store) newRequest(ctx context.Context, r req) (*http.Request, string, error) {
	host := s.base.Host
	path := "/"
	k := ""
	if r.key != "" {
		k = s.objectKey(r.key)
	}
	if s.cfg.PathStyle {
		path = "/" + s.cfg.Bucket
		if k != "" {
			path += "/" + k
		}
	} else {
		host = s.cfg.Bucket + "." + s.base.Host
		if k != "" {
			path = "/" + k
		}
	}
	u := url.URL{Scheme: s.base.Scheme, Host: host, Path: path, RawPath: sigv4.Escape(path, true), RawQuery: encodeQuery(r.query)}
	var body io.Reader
	if len(r.body) > 0 {
		body = bytes.NewReader(r.body)
	}
	hr, err := http.NewRequestWithContext(ctx, r.method, u.String(), body)
	if err != nil {
		return nil, "", err
	}
	for k, v := range r.header {
		hr.Header[k] = v
	}
	if len(r.body) > 0 {
		hr.ContentLength = int64(len(r.body))
	}
	hash := sigv4.EmptyPayloadHash
	if len(r.body) > 0 {
		hash = sigv4.HashPayload(r.body)
	}
	return hr, hash, nil
}

func encodeQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		for _, v := range q[k] {
			if v == "" && (k == "uploads" || k == "delete") {
				parts = append(parts, sigv4.Escape(k, false)+"=")
				continue
			}
			parts = append(parts, sigv4.Escape(k, false)+"="+sigv4.Escape(v, false))
		}
	}
	return strings.Join(parts, "&")
}

func retryable(status int) bool {
	return status == 500 || status == 502 || status == 503 || status == 504 || status == 429 || status == 408
}

// do sends a request, signed anew for every try, and repeats it when the store or the network failed and the request can be repeated. It returns the response with the body
// open on success (the caller closes it).
func (s *Store) do(ctx context.Context, r req) (*http.Response, error) {
	var last error
	for attempt := 0; ; attempt++ {
		hr, hash, err := s.newRequest(ctx, r)
		if err != nil {
			return nil, err
		}
		if err := s.signer.Sign(hr, hash, s.cfg.Now()); err != nil {
			return nil, err
		}
		resp, err := s.client.Do(hr)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			last = fmt.Errorf("s3: %s of %q failed: %w", r.method, r.key, redact(err))
			if os_timeout(err) {
				last = fmt.Errorf("%w: %v", repo.ErrTimeout, last)
			}
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			return resp, nil
		default:
			e := readError(resp)
			if resp.StatusCode == http.StatusNotFound && (e.Code == "NoSuchKey" || e.Code == "" || e.Code == "NotFound") && r.key != "" && r.method != "DELETE" {
				return nil, fmt.Errorf("%w: %s", repo.ErrNotExist, r.key)
			}
			if !retryable(resp.StatusCode) && e.Code != "SlowDown" && e.Code != "RequestTimeout" && e.Code != "InternalError" {
				return nil, e
			}
			last = e
		}
		if attempt >= s.cfg.Retries {
			return nil, last
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(s.cfg.Backoff(attempt)):
		}
	}
}

// redact leaves out of an error of the network the URL that net/http puts in it (it holds the bucket and the key, which are no secret, but also a query that could).
func redact(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func os_timeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func readError(resp *http.Response) *Error {
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	e := &Error{Status: resp.StatusCode}
	var x struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	}
	if xml.Unmarshal(b, &x) == nil {
		e.Code, e.Message = x.Code, x.Message
	}
	return e
}

func infoOf(key string, h http.Header) repo.ObjectInfo {
	info := repo.ObjectInfo{Key: key, Size: -1}
	if n, err := strconv.ParseInt(h.Get("Content-Length"), 10, 64); err == nil {
		info.Size = n
	}
	if t, err := http.ParseTime(h.Get("Last-Modified")); err == nil {
		info.Modified = t
	}
	for k, v := range h {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-amz-meta-") && len(v) > 0 {
			if info.Meta == nil {
				info.Meta = map[string]string{}
			}
			info.Meta[strings.TrimPrefix(lk, "x-amz-meta-")] = v[0]
		}
	}
	if d, ok := info.Meta[metaDigestKey]; ok {
		info.SHA256 = d
		delete(info.Meta, metaDigestKey)
	}
	return info
}

func metaHeaders(meta map[string]string, sha string) (http.Header, error) {
	h := http.Header{}
	for k, v := range meta {
		lk := strings.ToLower(k)
		if lk == "" || strings.ContainsAny(lk, " :\r\n_") || lk == metaDigestKey || strings.ContainsAny(v, "\r\n") {
			return nil, fmt.Errorf("s3: %q is not a name or a value that can be stored as metadata", k)
		}
		h.Set("X-Amz-Meta-"+lk, v)
	}
	if sha != "" {
		h.Set("X-Amz-Meta-"+metaDigestKey, sha)
	}
	return h, nil
}

// Put implements repo.Store. A body that fits in one part is sent whole, with the digest in its metadata; a larger body goes by parts, and the digest that was computed on
// the way is checked at the end (a mismatch deletes the object).
func (s *Store) Put(ctx context.Context, key string, r io.Reader, o repo.PutOptions) (repo.ObjectInfo, error) {
	if err := repo.ValidKey(key); err != nil {
		return repo.ObjectInfo{}, err
	}
	if o.Size > maxCopySize {
		// known up front: refused before a byte is read or sent (an object by parts is given its digest by a copy, which a store makes only up to 5 GiB)
		return repo.ObjectInfo{}, fmt.Errorf("s3: %s is %d bytes: more than the 5 GiB that a store copies in one request, which is how the digest of an object written by parts is recorded", key, o.Size)
	}
	if o.IfAbsent {
		if _, err := s.Stat(ctx, key); err == nil {
			return repo.ObjectInfo{}, fmt.Errorf("%w: %s", repo.ErrExist, key)
		} else if !errors.Is(err, repo.ErrNotExist) {
			return repo.ObjectInfo{}, err
		}
	}
	first, err := io.ReadAll(io.LimitReader(r, s.cfg.PartSize))
	if err != nil {
		return repo.ObjectInfo{}, err
	}
	if int64(len(first)) < s.cfg.PartSize {
		return s.putWhole(ctx, key, first, o)
	}
	// exactly one part so far: is there more?
	var one [1]byte
	m, rerr := r.Read(one[:])
	if m == 0 && errors.Is(rerr, io.EOF) {
		return s.putWhole(ctx, key, first, o)
	}
	if m == 0 && rerr != nil {
		return repo.ObjectInfo{}, rerr
	}
	return s.putParts(ctx, key, first, io.MultiReader(bytes.NewReader(one[:m]), r), o)
}

func (s *Store) putWhole(ctx context.Context, key string, body []byte, o repo.PutOptions) (repo.ObjectInfo, error) {
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	if o.ExpectSHA256 != "" && !strings.EqualFold(o.ExpectSHA256, digest) {
		return repo.ObjectInfo{}, fmt.Errorf("%w: %s", repo.ErrChecksum, key)
	}
	h, err := metaHeaders(o.Meta, digest)
	if err != nil {
		return repo.ObjectInfo{}, err
	}
	if o.IfAbsent {
		// the store refuses the write itself when the object is there (412); a store that does not know the header ignores it and the check before the write is what is left
		h.Set("If-None-Match", "*")
	}
	resp, err := s.do(ctx, req{method: http.MethodPut, key: key, header: h, body: body})
	if err != nil {
		var se *Error
		if o.IfAbsent && errors.As(err, &se) && se.Status == http.StatusPreconditionFailed {
			return repo.ObjectInfo{}, fmt.Errorf("%w: %s", repo.ErrExist, key)
		}
		return repo.ObjectInfo{}, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	// the store's answer is compared with what was sent: the ETag of a plain object is the MD5 of its bytes (a store that encrypts at rest or composes the tag otherwise
	// answers a tag that is not 32 hexadecimal digits, and then only the digest of the metadata guards the object)
	if et := strings.Trim(resp.Header.Get("ETag"), `"`); len(et) == 32 && isHex(et) {
		m := md5.Sum(body) //nolint:gosec // see the import
		if !strings.EqualFold(et, hex.EncodeToString(m[:])) {
			_ = s.Delete(ctx, key)
			return repo.ObjectInfo{}, fmt.Errorf("%w: the store stored other bytes than were sent for %s", repo.ErrChecksum, key)
		}
	}
	return repo.ObjectInfo{Key: key, Size: int64(len(body)), Modified: s.cfg.Now(), SHA256: digest, Meta: o.Meta}, nil
}

func isHex(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

type initiateResult struct {
	UploadID string `xml:"UploadId"`
}

type completePart struct {
	XMLName    xml.Name `xml:"Part"`
	PartNumber int      `xml:"PartNumber"`
	ETag       string   `xml:"ETag"`
}

type completeBody struct {
	XMLName xml.Name `xml:"CompleteMultipartUpload"`
	Parts   []completePart
}

func partSizeOf(base int64, number int) int64 {
	step := int64(1 + (number-1)/2000)
	sz := base * step
	if sz > maxPartSize {
		sz = maxPartSize
	}
	return sz
}

func (s *Store) putParts(ctx context.Context, key string, first []byte, rest io.Reader, o repo.PutOptions) (info repo.ObjectInfo, err error) {
	h, err := metaHeaders(o.Meta, "")
	if err != nil {
		return repo.ObjectInfo{}, err
	}
	resp, err := s.do(ctx, req{method: http.MethodPost, key: key, query: url.Values{"uploads": {""}}, header: h})
	if err != nil {
		return repo.ObjectInfo{}, err
	}
	var ini initiateResult
	derr := xml.NewDecoder(resp.Body).Decode(&ini)
	resp.Body.Close()
	if derr != nil || ini.UploadID == "" {
		return repo.ObjectInfo{}, errors.New("s3: the store did not answer an upload id")
	}
	// an upload that does not complete is aborted, so that a failed backup leaves no cost behind (design 8.6)
	defer func() {
		if err != nil {
			actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			_ = s.abort(actx, key, ini.UploadID)
		}
	}()
	total := sha256.New()
	var size int64
	up := s.newPartUploader(ctx, key, ini.UploadID)
	defer func() {
		// no part is left running when the upload ends in any way
		if werr := up.wait(); err == nil && werr != nil {
			err = werr
		}
	}()
	buf := first
	for number := 1; ; number++ {
		if number > maxParts {
			return repo.ObjectInfo{}, errors.New("s3: the object needs more than 10000 parts")
		}
		total.Write(buf)
		size += int64(len(buf))
		if perr := up.submit(number, buf); perr != nil {
			return repo.ObjectInfo{}, perr
		}
		next := make([]byte, partSizeOf(s.cfg.PartSize, number+1))
		n, rerr := io.ReadFull(rest, next)
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil && !errors.Is(rerr, io.ErrUnexpectedEOF) {
			return repo.ObjectInfo{}, rerr
		}
		buf = next[:n]
		if errors.Is(rerr, io.ErrUnexpectedEOF) {
			// the last, short part
			number++
			total.Write(buf)
			size += int64(len(buf))
			if perr := up.submit(number, buf); perr != nil {
				return repo.ObjectInfo{}, perr
			}
			break
		}
	}
	parts, werr := up.finish()
	if werr != nil {
		return repo.ObjectInfo{}, werr
	}
	digest := hex.EncodeToString(total.Sum(nil))
	if o.ExpectSHA256 != "" && !strings.EqualFold(o.ExpectSHA256, digest) {
		return repo.ObjectInfo{}, fmt.Errorf("%w: %s", repo.ErrChecksum, key)
	}
	if size > maxCopySize {
		return repo.ObjectInfo{}, fmt.Errorf("s3: %s is %d bytes: more than the 5 GiB that a store copies in one request, which is how the digest of an object written by parts is recorded", key, size)
	}
	body, _ := xml.Marshal(completeBody{Parts: parts})
	cresp, err := s.do(ctx, req{method: http.MethodPost, key: key, query: url.Values{"uploadId": {ini.UploadID}}, body: body})
	if err != nil {
		return repo.ObjectInfo{}, err
	}
	cb, _ := io.ReadAll(io.LimitReader(cresp.Body, 1<<20))
	cresp.Body.Close()
	// S3 may answer 200 with an error document
	if bytes.Contains(cb, []byte("<Error>")) {
		return repo.ObjectInfo{}, errors.New("s3: the store did not complete the upload")
	}
	// The digest can only be known now, and a store takes the metadata of an object when the upload begins: the object is copied onto itself with the metadata replaced, which
	// every store that speaks S3 does on its own side (nothing is sent again). Without this the object would have no digest to verify it with.
	if cerr := s.recordDigest(ctx, key, o.Meta, digest); cerr != nil {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = s.Delete(dctx, key)
		return repo.ObjectInfo{}, cerr
	}
	return repo.ObjectInfo{Key: key, Size: size, Modified: s.cfg.Now(), SHA256: digest, Meta: o.Meta}, nil
}

// maxCopySize is the largest object that a store copies in one request (5 GiB).
const maxCopySize = 5 << 30

// recordDigest puts the digest into the metadata of an object that was written by parts: a copy of the object onto itself with the metadata replaced (design 8.6).
func (s *Store) recordDigest(ctx context.Context, key string, meta map[string]string, digest string) error {
	h, err := metaHeaders(meta, digest)
	if err != nil {
		return err
	}
	h.Set("X-Amz-Copy-Source", sigv4.Escape("/"+s.cfg.Bucket+"/"+s.objectKey(key), true))
	h.Set("X-Amz-Metadata-Directive", "REPLACE")
	resp, err := s.do(ctx, req{method: http.MethodPut, key: key, header: h})
	if err != nil {
		return fmt.Errorf("s3: recording the digest of %s: %w", key, err)
	}
	cb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	// S3 may answer 200 with an error document
	if bytes.Contains(cb, []byte("<Error>")) {
		return fmt.Errorf("s3: the store did not record the digest of %s", key)
	}
	return nil
}

// partUploader sends the parts of one multipart upload, up to Config.Parallelism of them at a time. The first error stops the submission of more parts and is the error of
// the upload.
type partUploader struct {
	s             *Store
	ctx           context.Context
	cancel        context.CancelFunc
	key, uploadID string
	sem           chan struct{}
	wg            sync.WaitGroup
	mu            sync.Mutex
	parts         []completePart
	firstErr      error
}

func (s *Store) newPartUploader(ctx context.Context, key, uploadID string) *partUploader {
	n := s.cfg.Parallelism
	if n < 1 {
		n = 1
	}
	c, cancel := context.WithCancel(ctx)
	return &partUploader{s: s, ctx: c, cancel: cancel, key: key, uploadID: uploadID, sem: make(chan struct{}, n)}
}

func (u *partUploader) failed() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.firstErr
}

func (u *partUploader) record(number int, et string, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if err != nil {
		if u.firstErr == nil {
			u.firstErr = err
			u.cancel()
		}
		return
	}
	u.parts = append(u.parts, completePart{PartNumber: number, ETag: et})
}

// submit sends a part: at once when only one is allowed in flight, otherwise in the background once a place is free. It returns the error of an earlier part.
func (u *partUploader) submit(number int, body []byte) error {
	if err := u.failed(); err != nil {
		return err
	}
	if cap(u.sem) == 1 {
		et, err := u.s.uploadPart(u.ctx, u.key, u.uploadID, number, body)
		u.record(number, et, err)
		return err
	}
	select {
	case u.sem <- struct{}{}:
	case <-u.ctx.Done():
		if err := u.failed(); err != nil {
			return err
		}
		return u.ctx.Err()
	}
	u.wg.Add(1)
	go func() {
		defer u.wg.Done()
		defer func() { <-u.sem }()
		et, err := u.s.uploadPart(u.ctx, u.key, u.uploadID, number, body)
		u.record(number, et, err)
	}()
	return nil
}

// wait waits for the parts in flight and returns the first error; it is safe to call more than once.
func (u *partUploader) wait() error {
	u.wg.Wait()
	u.cancel()
	return u.failed()
}

// finish waits for every part and returns them in the order of their numbers.
func (u *partUploader) finish() ([]completePart, error) {
	if err := u.wait(); err != nil {
		return nil, err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	sort.Slice(u.parts, func(i, k int) bool { return u.parts[i].PartNumber < u.parts[k].PartNumber })
	return u.parts, nil
}

func (s *Store) uploadPart(ctx context.Context, key, uploadID string, number int, body []byte) (string, error) {
	resp, err := s.do(ctx, req{method: http.MethodPut, key: key, query: url.Values{"partNumber": {strconv.Itoa(number)}, "uploadId": {uploadID}}, body: body})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	et := resp.Header.Get("ETag")
	if et == "" {
		return "", errors.New("s3: the store gave no tag for a part")
	}
	if t := strings.Trim(et, `"`); len(t) == 32 && isHex(t) {
		m := md5.Sum(body) //nolint:gosec // see the import
		if !strings.EqualFold(t, hex.EncodeToString(m[:])) {
			return "", fmt.Errorf("%w: part %d of %s was stored with other bytes", repo.ErrChecksum, number, key)
		}
	}
	return et, nil
}

func (s *Store) abort(ctx context.Context, key, uploadID string) error {
	resp, err := s.do(ctx, req{method: http.MethodDelete, key: key, query: url.Values{"uploadId": {uploadID}}})
	if err != nil {
		var e *Error
		if errors.As(err, &e) && e.Status == http.StatusNotFound {
			return nil
		}
		return err
	}
	resp.Body.Close()
	return nil
}

type listUploads struct {
	Uploads []struct {
		Key       string    `xml:"Key"`
		UploadID  string    `xml:"UploadId"`
		Initiated time.Time `xml:"Initiated"`
	} `xml:"Upload"`
	IsTruncated        bool   `xml:"IsTruncated"`
	NextKeyMarker      string `xml:"NextKeyMarker"`
	NextUploadIDMarker string `xml:"NextUploadIdMarker"`
}

// AbortIncomplete aborts the multipart uploads of the repository that began before olderThan and were never completed or aborted (a task that was killed in the middle): the
// sweep that the design asks for, so that nothing that failed goes on costing. It returns how many it aborted.
func (s *Store) AbortIncomplete(ctx context.Context, olderThan time.Time) (int, error) {
	n := 0
	q := url.Values{"uploads": {""}}
	if s.cfg.Prefix != "" {
		q.Set("prefix", s.cfg.Prefix+"/")
	}
	for {
		resp, err := s.do(ctx, req{method: http.MethodGet, query: q})
		if err != nil {
			return n, err
		}
		var l listUploads
		derr := xml.NewDecoder(resp.Body).Decode(&l)
		resp.Body.Close()
		if derr != nil {
			return n, fmt.Errorf("s3: the list of uploads cannot be read: %w", derr)
		}
		for _, u := range l.Uploads {
			if u.Initiated.Before(olderThan) {
				if err := s.abort(ctx, s.rel(u.Key), u.UploadID); err != nil {
					return n, err
				}
				n++
			}
		}
		if !l.IsTruncated {
			return n, nil
		}
		q.Set("key-marker", l.NextKeyMarker)
		q.Set("upload-id-marker", l.NextUploadIDMarker)
	}
}

// Get implements repo.Store. The digest that Put kept in the metadata is checked while the body is read: a body that is not what was stored fails at its end with
// ErrChecksum.
func (s *Store) Get(ctx context.Context, key string) (io.ReadCloser, repo.ObjectInfo, error) {
	return s.get(ctx, key, "")
}

// GetRange reads n bytes from offset off (the ranged read of a restore that needs a part of a file). The digest is not checked on a part.
func (s *Store) GetRange(ctx context.Context, key string, off, n int64) (io.ReadCloser, repo.ObjectInfo, error) {
	if off < 0 || n <= 0 {
		return nil, repo.ObjectInfo{}, errors.New("s3: a range needs a positive length")
	}
	return s.get(ctx, key, fmt.Sprintf("bytes=%d-%d", off, off+n-1))
}

func (s *Store) get(ctx context.Context, key, rng string) (io.ReadCloser, repo.ObjectInfo, error) {
	if err := repo.ValidKey(key); err != nil {
		return nil, repo.ObjectInfo{}, err
	}
	h := http.Header{}
	if rng != "" {
		h.Set("Range", rng)
	}
	resp, err := s.do(ctx, req{method: http.MethodGet, key: key, header: h})
	if err != nil {
		return nil, repo.ObjectInfo{}, err
	}
	info := infoOf(key, resp.Header)
	if rng != "" || info.SHA256 == "" {
		return resp.Body, info, nil
	}
	return &verifying{rc: resp.Body, want: info.SHA256, h: sha256.New(), key: key}, info, nil
}

type verifying struct {
	rc   io.ReadCloser
	want string
	h    interface {
		io.Writer
		Sum([]byte) []byte
	}
	key  string
	done bool
}

func (v *verifying) Read(p []byte) (int, error) {
	n, err := v.rc.Read(p)
	v.h.Write(p[:n])
	if errors.Is(err, io.EOF) && !v.done {
		v.done = true
		if !strings.EqualFold(hex.EncodeToString(v.h.Sum(nil)), v.want) {
			return n, fmt.Errorf("%w: %s", repo.ErrChecksum, v.key)
		}
	}
	return n, err
}

func (v *verifying) Close() error { return v.rc.Close() }

// Stat implements repo.Store.
func (s *Store) Stat(ctx context.Context, key string) (repo.ObjectInfo, error) {
	if err := repo.ValidKey(key); err != nil {
		return repo.ObjectInfo{}, err
	}
	resp, err := s.do(ctx, req{method: http.MethodHead, key: key})
	if err != nil {
		return repo.ObjectInfo{}, err
	}
	resp.Body.Close()
	return infoOf(key, resp.Header), nil
}

type listResult struct {
	Contents []struct {
		Key          string    `xml:"Key"`
		Size         int64     `xml:"Size"`
		LastModified time.Time `xml:"LastModified"`
	} `xml:"Contents"`
	CommonPrefixes []struct {
		Prefix string `xml:"Prefix"`
	} `xml:"CommonPrefixes"`
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
}

func (s *Store) listAll(ctx context.Context, prefix, delimiter string) ([]listResult, error) {
	full := s.objectKey(prefix)
	if prefix != "" && !strings.HasSuffix(full, "/") {
		full += "/"
	}
	if prefix == "" && s.cfg.Prefix != "" {
		full = s.cfg.Prefix + "/"
	}
	q := url.Values{"list-type": {"2"}, "prefix": {full}}
	if delimiter != "" {
		q.Set("delimiter", delimiter)
	}
	var out []listResult
	for {
		resp, err := s.do(ctx, req{method: http.MethodGet, query: q})
		if err != nil {
			return nil, err
		}
		var l listResult
		derr := xml.NewDecoder(resp.Body).Decode(&l)
		resp.Body.Close()
		if derr != nil {
			return nil, fmt.Errorf("s3: the list cannot be read: %w", derr)
		}
		out = append(out, l)
		if !l.IsTruncated || l.NextContinuationToken == "" {
			return out, nil
		}
		q.Set("continuation-token", l.NextContinuationToken)
	}
}

// List implements repo.Store.
func (s *Store) List(ctx context.Context, prefix string) ([]repo.ObjectInfo, error) {
	if err := repo.ValidPrefix(prefix); err != nil {
		return nil, err
	}
	pages, err := s.listAll(ctx, prefix, "")
	if err != nil {
		return nil, err
	}
	var out []repo.ObjectInfo
	for _, p := range pages {
		for _, c := range p.Contents {
			out = append(out, repo.ObjectInfo{Key: s.rel(c.Key), Size: c.Size, Modified: c.LastModified})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// Children implements repo.Store.
func (s *Store) Children(ctx context.Context, prefix string) ([]string, error) {
	if err := repo.ValidPrefix(prefix); err != nil {
		return nil, err
	}
	pages, err := s.listAll(ctx, prefix, "/")
	if err != nil {
		return nil, err
	}
	base := s.objectKey(prefix)
	if prefix != "" && !strings.HasSuffix(base, "/") {
		base += "/"
	}
	if prefix == "" && s.cfg.Prefix != "" {
		base = s.cfg.Prefix + "/"
	}
	var out []string
	for _, p := range pages {
		for _, c := range p.Contents {
			out = append(out, strings.TrimPrefix(c.Key, base))
		}
		for _, c := range p.CommonPrefixes {
			out = append(out, strings.TrimPrefix(c.Prefix, base))
		}
	}
	sort.Strings(out)
	return out, nil
}

// Delete implements repo.Store.
func (s *Store) Delete(ctx context.Context, key string) error {
	if err := repo.ValidKey(key); err != nil {
		return err
	}
	resp, err := s.do(ctx, req{method: http.MethodDelete, key: key})
	if err != nil {
		var e *Error
		if errors.As(err, &e) && e.Status == http.StatusNotFound {
			return nil
		}
		return err
	}
	resp.Body.Close()
	return nil
}
