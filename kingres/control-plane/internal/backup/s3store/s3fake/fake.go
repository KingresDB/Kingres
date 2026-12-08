// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package s3fake is an S3-compatible server for tests: the tests of the repositories that live in a bucket run against it, with no container and no network.
package s3fake

import (
	"crypto/md5" //nolint:gosec // the ETag of a plain object is its MD5
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor/sigv4"
)

// Fake is an S3-compatible server of the test: path-style buckets, SigV4 verified on every request (the signature and the payload hash), put, multipart, ranged get, head,
// delete, list with a delimiter and with pages. It stores nothing outside memory and has a few switches that make it misbehave the way a real store does.
type Fake struct {
	t      *testing.T
	srv    *httptest.Server
	Bucket string
	Access string
	Secret string
	Region string

	mu      sync.Mutex
	objects map[string]*fObject
	uploads map[string]*fUpload
	nextID  int
	// pageSize is how many keys one page of a list holds.
	pageSize int
	// fail503 makes the next n requests that are not a list answer 503; failCode makes the next one answer that status and code.
	fail503 int
	// flip changes the first byte of the next object that is stored (a store that stores other bytes than it was given).
	flip bool
	// requests counts what was asked, by "METHOD query-name".
	requests map[string]int
	// seen records the signed headers of the last request, for the checks that no secret travels.
	lastAuth string
	// authFailures counts requests whose signature did not verify.
	authFailures int
}

type fObject struct {
	data     []byte
	meta     map[string]string
	modified time.Time
}

type fUpload struct {
	key       string
	meta      map[string]string
	parts     map[int][]byte
	initiated time.Time
}

func New(t *testing.T) *Fake {
	f := &Fake{t: t, Bucket: "test-bucket", Access: "AKIAFAKEACCESS", Secret: "fake-secret-" + strconv.FormatInt(time.Now().UnixNano(), 36), Region: "eu-test-1",
		objects: map[string]*fObject{}, uploads: map[string]*fUpload{}, pageSize: 2, requests: map[string]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// URL is the endpoint of the fake (path style).
func (f *Fake) URL() string { return f.srv.URL }

// Has says whether an object is stored under the key.
func (f *Fake) Has(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.objects[key]
	return ok
}

// Keys lists the keys of the stored objects.
func (f *Fake) Keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.objects {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Bytes returns a copy of what is stored under the key (nil when there is none).
func (f *Fake) Bytes(key string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if o := f.objects[key]; o != nil {
		return append([]byte(nil), o.data...)
	}
	return nil
}

// AuthFailures is how many requests carried a signature that did not verify.
func (f *Fake) AuthFailures() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.authFailures
}

// Count is how many requests of the kind were asked ("PUT", "GET list-type", "POST uploads", ...).
func (f *Fake) Count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[name]
}

func (f *Fake) verify(r *http.Request, body []byte) bool {
	auth := r.Header.Get("Authorization")
	f.lastAuth = auth
	if !strings.HasPrefix(auth, sigv4.Algorithm+" ") {
		return false
	}
	var cred, signed, sig string
	for _, part := range strings.Split(strings.TrimPrefix(auth, sigv4.Algorithm+" "), ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "Credential":
			cred = v
		case "SignedHeaders":
			signed = v
		case "Signature":
			sig = v
		}
	}
	if !strings.HasPrefix(cred, f.Access+"/") {
		return false
	}
	payload := r.Header.Get("X-Amz-Content-Sha256")
	if payload != "UNSIGNED-PAYLOAD" {
		sum := sha256.Sum256(body)
		if payload != hex.EncodeToString(sum[:]) {
			return false
		}
	}
	t, err := time.Parse(sigv4.AmzDateLayout, r.Header.Get("X-Amz-Date"))
	if err != nil {
		return false
	}
	in := sigv4.Input{Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery, PayloadHash: payload}
	for _, name := range strings.Split(signed, ";") {
		v := r.Header.Get(name)
		if name == "host" {
			v = r.Host
		}
		in.Headers = append(in.Headers, sigv4.Header{Name: name, Value: v})
	}
	creq, sh := sigv4.Canonical(in, false)
	if sh != signed {
		return false
	}
	scope := sigv4.Scope(t, f.Region, "s3")
	want := sigv4.Signature(sigv4.SigningKey(f.Secret, t, f.Region, "s3"), sigv4.StringToSign(t, scope, creq))
	return want == sig
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.verify(r, body) {
		f.authFailures++
		xmlErr(w, 403, "SignatureDoesNotMatch", "the signature does not match")
		return
	}
	q := r.URL.Query()
	name := r.Method
	for _, k := range []string{"uploads", "uploadId", "list-type"} {
		if _, ok := q[k]; ok {
			name += " " + k
		}
	}
	f.requests[name]++
	if f.fail503 > 0 && q.Get("list-type") == "" {
		f.fail503--
		xmlErr(w, 503, "SlowDown", "reduce your request rate")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/")
	bucket, key, _ := strings.Cut(path, "/")
	if bucket != f.Bucket {
		xmlErr(w, 404, "NoSuchBucket", "no such bucket")
		return
	}
	switch {
	case key == "" && r.Method == "GET" && q.Get("list-type") == "2":
		f.list(w, q)
	case key == "" && r.Method == "GET" && q.Has("uploads"):
		f.listUploads(w, q)
	case r.Method == "POST" && q.Has("uploads"):
		f.nextID++
		id := "up" + strconv.Itoa(f.nextID)
		f.uploads[id] = &fUpload{key: key, meta: metaOf(r.Header), parts: map[int][]byte{}, initiated: time.Now()}
		fmt.Fprintf(w, `<InitiateMultipartUploadResult><Bucket>%s</Bucket><Key>%s</Key><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, f.Bucket, key, id)
	case r.Method == "PUT" && q.Has("uploadId"):
		u := f.uploads[q.Get("uploadId")]
		if u == nil || u.key != key {
			xmlErr(w, 404, "NoSuchUpload", "no such upload")
			return
		}
		n, _ := strconv.Atoi(q.Get("partNumber"))
		u.parts[n] = body
		sum := md5.Sum(body) //nolint:gosec // see the import
		w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
	case r.Method == "POST" && q.Has("uploadId"):
		u := f.uploads[q.Get("uploadId")]
		if u == nil || u.key != key {
			xmlErr(w, 404, "NoSuchUpload", "no such upload")
			return
		}
		var c struct {
			Parts []struct {
				PartNumber int    `xml:"PartNumber"`
				ETag       string `xml:"ETag"`
			} `xml:"Part"`
		}
		if err := xml.Unmarshal(body, &c); err != nil || len(c.Parts) == 0 {
			xmlErr(w, 400, "MalformedXML", "bad document")
			return
		}
		var all []byte
		last := 0
		for _, p := range c.Parts {
			if p.PartNumber <= last {
				xmlErr(w, 400, "InvalidPartOrder", "the parts are not in order")
				return
			}
			last = p.PartNumber
			data, ok := u.parts[p.PartNumber]
			if !ok {
				xmlErr(w, 400, "InvalidPart", "a part is missing")
				return
			}
			all = append(all, data...)
		}
		f.store(key, all, u.meta)
		delete(f.uploads, q.Get("uploadId"))
		fmt.Fprintf(w, `<CompleteMultipartUploadResult><Key>%s</Key></CompleteMultipartUploadResult>`, key)
	case r.Method == "DELETE" && q.Has("uploadId"):
		delete(f.uploads, q.Get("uploadId"))
		w.WriteHeader(204)
	case r.Method == "PUT" && r.Header.Get("X-Amz-Copy-Source") != "":
		// CopyObject: onto itself with the metadata replaced is how the digest of an object written by parts is recorded
		src, _ := url.PathUnescape(strings.TrimPrefix(r.Header.Get("X-Amz-Copy-Source"), "/"))
		sb, sk, _ := strings.Cut(src, "/")
		so := f.objects[sk]
		if sb != f.Bucket || so == nil {
			xmlErr(w, 404, "NoSuchKey", "the source does not exist")
			return
		}
		meta := so.meta
		if r.Header.Get("X-Amz-Metadata-Directive") == "REPLACE" {
			meta = metaOf(r.Header)
		}
		f.store(key, so.data, meta)
		fmt.Fprint(w, `<CopyObjectResult><ETag>"x"</ETag></CopyObjectResult>`)
	case r.Method == "PUT" && r.Header.Get("If-None-Match") == "*" && f.objects[key] != nil:
		xmlErr(w, 412, "PreconditionFailed", "the object exists")
	case r.Method == "PUT":
		f.store(key, body, metaOf(r.Header))
		sum := md5.Sum(f.objects[key].data) //nolint:gosec // see the import
		w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
	case r.Method == "GET" || r.Method == "HEAD":
		o := f.objects[key]
		if o == nil {
			xmlErr(w, 404, "NoSuchKey", "the key does not exist")
			return
		}
		for k, v := range o.meta {
			w.Header().Set("X-Amz-Meta-"+k, v)
		}
		w.Header().Set("Last-Modified", o.modified.UTC().Format(http.TimeFormat))
		data := o.data
		status := 200
		if rg := r.Header.Get("Range"); rg != "" {
			var a, b int
			if _, err := fmt.Sscanf(rg, "bytes=%d-%d", &a, &b); err != nil || a >= len(data) {
				xmlErr(w, 416, "InvalidRange", "bad range")
				return
			}
			if b >= len(data) {
				b = len(data) - 1
			}
			data, status = data[a:b+1], 206
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(status)
		if r.Method == "GET" {
			_, _ = w.Write(data)
		}
	case r.Method == "DELETE":
		delete(f.objects, key)
		w.WriteHeader(204)
	default:
		xmlErr(w, 405, "MethodNotAllowed", "no")
	}
}

func (f *Fake) store(key string, data []byte, meta map[string]string) {
	d := append([]byte(nil), data...)
	if f.flip && len(d) > 0 {
		d[0] ^= 0xff
		f.flip = false
	}
	f.objects[key] = &fObject{data: d, meta: meta, modified: time.Now()}
}

func metaOf(h http.Header) map[string]string {
	m := map[string]string{}
	for k, v := range h {
		if lk := strings.ToLower(k); strings.HasPrefix(lk, "x-amz-meta-") {
			m[strings.TrimPrefix(lk, "x-amz-meta-")] = v[0]
		}
	}
	return m
}

func xmlErr(w http.ResponseWriter, status int, code, msg string) {
	w.WriteHeader(status)
	fmt.Fprintf(w, `<Error><Code>%s</Code><Message>%s</Message></Error>`, code, msg)
}

func (f *Fake) list(w http.ResponseWriter, q url.Values) {
	prefix, delim, token := q.Get("prefix"), q.Get("delimiter"), q.Get("continuation-token")
	var keys []string
	for k := range f.objects {
		if strings.HasPrefix(k, prefix) && k > token {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	type entry struct {
		key    string
		prefix bool
	}
	var entries []entry
	seen := map[string]bool{}
	for _, k := range keys {
		if delim != "" {
			rest := strings.TrimPrefix(k, prefix)
			if i := strings.Index(rest, delim); i >= 0 {
				p := prefix + rest[:i+1]
				if !seen[p] {
					seen[p] = true
					entries = append(entries, entry{key: p, prefix: true})
				}
				continue
			}
		}
		entries = append(entries, entry{key: k})
	}
	truncated := false
	next := ""
	if len(entries) > f.pageSize {
		entries, truncated = entries[:f.pageSize], true
		next = entries[len(entries)-1].key
		if entries[len(entries)-1].prefix {
			// the token of a prefix is the last key under it, so that the next page does not repeat it
			next = entries[len(entries)-1].key + ""
		}
	}
	var b strings.Builder
	b.WriteString(`<ListBucketResult>`)
	for _, e := range entries {
		if e.prefix {
			fmt.Fprintf(&b, `<CommonPrefixes><Prefix>%s</Prefix></CommonPrefixes>`, e.key)
		} else {
			o := f.objects[e.key]
			fmt.Fprintf(&b, `<Contents><Key>%s</Key><Size>%d</Size><LastModified>%s</LastModified></Contents>`, e.key, len(o.data), o.modified.UTC().Format(time.RFC3339))
		}
	}
	fmt.Fprintf(&b, `<IsTruncated>%v</IsTruncated>`, truncated)
	if truncated {
		fmt.Fprintf(&b, `<NextContinuationToken>%s</NextContinuationToken>`, next)
	}
	b.WriteString(`</ListBucketResult>`)
	_, _ = io.WriteString(w, b.String())
}

func (f *Fake) listUploads(w http.ResponseWriter, q url.Values) {
	var b strings.Builder
	b.WriteString(`<ListMultipartUploadsResult><IsTruncated>false</IsTruncated>`)
	ids := make([]string, 0, len(f.uploads))
	for id := range f.uploads {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		u := f.uploads[id]
		fmt.Fprintf(&b, `<Upload><Key>%s</Key><UploadId>%s</UploadId><Initiated>%s</Initiated></Upload>`, u.key, id, u.initiated.UTC().Format(time.RFC3339))
	}
	b.WriteString(`</ListMultipartUploadsResult>`)
	_, _ = io.WriteString(w, b.String())
}

func (f *Fake) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[name]
}

// NewTLS is New served over https with a certificate of its own: the keys of a repository are kept in the shared credential store only for an https endpoint, so a test
// of a bucket with keys uses this one and gives CAPEM() as the CA bundle of the repository.
func NewTLS(t *testing.T) *Fake {
	f := &Fake{t: t, Bucket: "test-bucket", Access: "AKIAFAKEACCESS", Secret: "fake-secret-" + strconv.FormatInt(time.Now().UnixNano(), 36), Region: "eu-test-1",
		objects: map[string]*fObject{}, uploads: map[string]*fUpload{}, pageSize: 2, requests: map[string]int{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// CAPEM is the certificate of a fake made by NewTLS, as a CA bundle in PEM.
func (f *Fake) CAPEM() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.srv.Certificate().Raw}))
}
