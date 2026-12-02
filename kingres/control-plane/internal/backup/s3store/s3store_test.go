// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package s3store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

func anchorSecret(s string) anchor.Secret { return anchor.Secret(s) }

func newStore(t *testing.T, f *fakeS3, mod func(c *Config)) *Store {
	t.Helper()
	c := f.config()
	if mod != nil {
		mod(&c)
	}
	s, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.New(rand.NewSource(7)).Read(b)
	return b
}

func TestAWholeObjectIsPutReadAndDescribedWithItsDigest(t *testing.T) {
	f := newFakeS3(t)
	s := newStore(t, f, nil)
	ctx := context.Background()
	body := randomBytes(10_000)
	info, err := s.Put(ctx, "a/b/obj", bytes.NewReader(body), repo.PutOptions{Meta: map[string]string{"compression": "gzip"}, ExpectSHA256: sum(body)})
	if err != nil {
		t.Fatal(err)
	}
	if info.Size != 10_000 || info.SHA256 != sum(body) {
		t.Fatalf("%+v", info)
	}
	st, err := s.Stat(ctx, "a/b/obj")
	if err != nil || st.Size != 10_000 || st.SHA256 != sum(body) || st.Meta["compression"] != "gzip" || st.Modified.IsZero() {
		t.Fatalf("%+v %v", st, err)
	}
	rc, gi, err := s.Get(ctx, "a/b/obj")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || !bytes.Equal(got, body) || gi.Size != 10_000 {
		t.Fatalf("%v %d", err, len(got))
	}
	if f.authFailures != 0 {
		t.Fatalf("%d requests were not signed as the store checks them", f.authFailures)
	}
	if strings.Contains(f.lastAuth, f.secret) {
		t.Fatal("the secret travels in a header")
	}

	// a key that is to be written once is written once
	if _, err := s.Put(ctx, "a/b/obj", strings.NewReader("other"), repo.PutOptions{IfAbsent: true}); !errors.Is(err, repo.ErrExist) {
		t.Fatalf("IfAbsent: %v", err)
	}
	// a digest that is not the digest of the bytes stores nothing
	if _, err := s.Put(ctx, "c", strings.NewReader("xyz"), repo.PutOptions{ExpectSHA256: sum([]byte("not xyz"))}); !errors.Is(err, repo.ErrChecksum) {
		t.Fatalf("a wrong digest: %v", err)
	}
	if _, err := s.Stat(ctx, "c"); !errors.Is(err, repo.ErrNotExist) {
		t.Fatalf("an object that failed its digest is in the store: %v", err)
	}
	if _, _, err := s.Get(ctx, "nothing"); !errors.Is(err, repo.ErrNotExist) {
		t.Fatalf("a missing object: %v", err)
	}
	if err := s.Delete(ctx, "nothing"); err != nil {
		t.Fatalf("deleting what is not there: %v", err)
	}
	if err := s.Delete(ctx, "a/b/obj"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Stat(ctx, "a/b/obj"); !errors.Is(err, repo.ErrNotExist) {
		t.Fatalf("after the delete: %v", err)
	}
}

func TestALargeObjectGoesByPartsAndItsDigestIsChecked(t *testing.T) {
	f := newFakeS3(t)
	s := newStore(t, f, nil) // parts of 64 KiB
	ctx := context.Background()
	body := randomBytes(300_000)
	info, err := s.Put(ctx, "big", bytes.NewReader(body), repo.PutOptions{ExpectSHA256: sum(body), Meta: map[string]string{"kind": "full"}})
	if err != nil {
		t.Fatal(err)
	}
	if info.Size != 300_000 {
		t.Fatalf("%+v", info)
	}
	if f.count("POST uploads") != 1 || f.count("PUT uploadId") != 5 || f.count("POST uploadId") != 1 {
		t.Fatalf("not a multipart upload of five parts: %v", f.requests)
	}
	if len(f.uploads) != 0 {
		t.Fatal("an upload that was completed is still open")
	}
	rc, _, err := s.Get(ctx, "big")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, body) {
		t.Fatal("the object that was stored is not the object that was put")
	}
	st, _ := s.Stat(ctx, "big")
	if st.Meta["kind"] != "full" || st.Size != 300_000 {
		t.Fatalf("%+v", st)
	}
	// exactly one part, and exactly a multiple of the part size, are both whole and multipart objects of the right size
	for _, n := range []int{64 << 10, 128 << 10} {
		b := randomBytes(n)
		if _, err := s.Put(ctx, "exact", bytes.NewReader(b), repo.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		rc, _, _ := s.Get(ctx, "exact")
		got, _ := io.ReadAll(rc)
		rc.Close()
		if !bytes.Equal(got, b) {
			t.Fatalf("an object of %d bytes came back as %d", n, len(got))
		}
	}
	// a digest that does not hold deletes the object that was completed
	if _, err := s.Put(ctx, "bad", bytes.NewReader(body), repo.PutOptions{ExpectSHA256: sum([]byte("x"))}); !errors.Is(err, repo.ErrChecksum) {
		t.Fatalf("%v", err)
	}
	if _, err := s.Stat(ctx, "bad"); !errors.Is(err, repo.ErrNotExist) || len(f.uploads) != 0 {
		t.Fatalf("what failed its digest is in the store or an upload is open: %v %d", err, len(f.uploads))
	}
}

func TestAPartThatFailsAbortsTheUpload(t *testing.T) {
	f := newFakeS3(t)
	s := newStore(t, f, func(c *Config) { c.Retries = 1 })
	ctx := context.Background()
	// the store refuses parts from the third on (a full bucket, a revoked key)
	f.mu.Lock()
	f.fail503 = 0
	f.mu.Unlock()
	failing := &failAfter{n: 2}
	s.client.Transport = failing.wrap(s.client.Transport)
	_, err := s.Put(ctx, "big", bytes.NewReader(randomBytes(400_000)), repo.PutOptions{})
	if err == nil {
		t.Fatal("a put with a failing part succeeded")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.uploads) != 0 || len(f.objects) != 0 {
		t.Fatalf("a failed upload left %d open uploads and %d objects: it goes on costing", len(f.uploads), len(f.objects))
	}
	if f.requests["DELETE uploadId"] != 1 {
		t.Fatalf("the upload was not aborted: %v", f.requests)
	}
}

func TestARequestThatCanBeRepeatedIsRepeatedWithBackOff(t *testing.T) {
	f := newFakeS3(t)
	s := newStore(t, f, func(c *Config) { c.Retries = 3 })
	ctx := context.Background()
	f.mu.Lock()
	f.fail503 = 2
	f.mu.Unlock()
	if _, err := s.Put(ctx, "k", strings.NewReader("v"), repo.PutOptions{}); err != nil {
		t.Fatalf("two refusals are not the end: %v", err)
	}
	if f.count("PUT") != 3 { // the two refusals and the put that was accepted
		t.Fatalf("%v", f.requests)
	}
	f.mu.Lock()
	f.fail503 = 10
	f.mu.Unlock()
	_, err := s.Put(ctx, "k2", strings.NewReader("v"), repo.PutOptions{})
	var e *Error
	if !errors.As(err, &e) || e.Status != 503 || e.Code != "SlowDown" {
		t.Fatalf("after the retries: %v", err)
	}
	// a refusal that is not a failure of the store is not repeated
	f.mu.Lock()
	f.fail503 = 0
	f.mu.Unlock()
	bad := newStore(t, f, func(c *Config) { c.Credentials.SecretAccessKey = anchorSecret("not the secret") })
	before := f.authFailures
	_, err = bad.Put(ctx, "k3", strings.NewReader("v"), repo.PutOptions{})
	if !errors.As(err, &e) || e.Status != 403 || f.authFailures != before+1 {
		t.Fatalf("a wrong key: %v (%d refusals)", err, f.authFailures-before)
	}
	for _, secret := range []string{f.secret, "not the secret"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatal("a secret is in the error")
		}
	}
}

func TestABodyThatIsNotWhatWasStoredFailsAtItsEnd(t *testing.T) {
	f := newFakeS3(t)
	s := newStore(t, f, nil)
	ctx := context.Background()
	f.mu.Lock()
	f.flip = true
	f.mu.Unlock()
	// the store stores other bytes than it was sent: the ETag of the answer does not agree
	if _, err := s.Put(ctx, "flipped", strings.NewReader("some content"), repo.PutOptions{}); !errors.Is(err, repo.ErrChecksum) {
		t.Fatalf("a store that changed the bytes was believed: %v", err)
	}
	if _, err := s.Stat(ctx, "flipped"); !errors.Is(err, repo.ErrNotExist) {
		t.Fatal("the object that the store changed was left")
	}
	// bytes that changed at rest are found at the end of the read
	if _, err := s.Put(ctx, "rot", strings.NewReader("some content"), repo.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.objects["rot"].data[0] ^= 1
	f.mu.Unlock()
	rc, _, err := s.Get(ctx, "rot")
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(rc)
	rc.Close()
	if !errors.Is(err, repo.ErrChecksum) {
		t.Fatalf("bytes that rotted were read without a word: %v", err)
	}
}

func TestARangeReadsOnlyThatRange(t *testing.T) {
	f := newFakeS3(t)
	s := newStore(t, f, nil)
	ctx := context.Background()
	body := randomBytes(5000)
	if _, err := s.Put(ctx, "r", bytes.NewReader(body), repo.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	rc, _, err := s.GetRange(ctx, "r", 1000, 500)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, body[1000:1500]) {
		t.Fatalf("%d bytes, not the range", len(got))
	}
	if _, _, err := s.GetRange(ctx, "r", 0, 0); err == nil {
		t.Fatal("an empty range was accepted")
	}
}

func TestListAndChildrenFollowThePagesAndStayInsideThePrefix(t *testing.T) {
	f := newFakeS3(t)
	s := newStore(t, f, func(c *Config) { c.Prefix = "cluster1/" })
	ctx := context.Background()
	keys := []string{"archive/g0/a1", "archive/g0/a2", "archive/g0/a3", "archive/g1/b1", "backups/g0/x/manifest", "backups/g0/y/manifest", "identity"}
	for _, k := range keys {
		if _, err := s.Put(ctx, k, strings.NewReader("v"), repo.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	// an object of another repository in the same bucket is not seen
	other := newStore(t, f, func(c *Config) { c.Prefix = "cluster2" })
	if _, err := other.Put(ctx, "archive/g0/zz", strings.NewReader("v"), repo.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	all, err := s.List(ctx, "")
	if err != nil || len(all) != len(keys) {
		t.Fatalf("%d of %d keys: %v", len(all), len(keys), err)
	}
	for i := 1; i < len(all); i++ {
		if all[i-1].Key >= all[i].Key {
			t.Fatalf("not sorted: %v", all)
		}
	}
	g0, err := s.List(ctx, "archive/g0")
	if err != nil || len(g0) != 3 || g0[0].Key != "archive/g0/a1" {
		t.Fatalf("%v %v", g0, err)
	}
	top, err := s.Children(ctx, "")
	if err != nil || strings.Join(top, ",") != "archive/,backups/,identity" {
		t.Fatalf("%v %v", top, err)
	}
	kids, err := s.Children(ctx, "backups/g0")
	if err != nil || strings.Join(kids, ",") != "x/,y/" {
		t.Fatalf("%v %v", kids, err)
	}
	if f.count("GET list-type") < 4 {
		t.Fatalf("the list was not paged: %v", f.requests)
	}
}

func TestAnUploadThatWasNeverEndedIsAbortedBySweep(t *testing.T) {
	f := newFakeS3(t)
	s := newStore(t, f, func(c *Config) { c.Prefix = "p" })
	ctx := context.Background()
	f.mu.Lock()
	f.uploads["old"] = &fUpload{key: "p/backups/x/file", parts: map[int][]byte{}, initiated: time.Now().Add(-48 * time.Hour)}
	f.uploads["new"] = &fUpload{key: "p/backups/x/file2", parts: map[int][]byte{}, initiated: time.Now()}
	f.mu.Unlock()
	n, err := s.AbortIncomplete(ctx, time.Now().Add(-24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.uploads["old"]; ok || f.uploads["new"] == nil {
		t.Fatalf("%v", f.uploads)
	}
}

func TestTheEndpointAndTheCredentialsAreChecked(t *testing.T) {
	f := newFakeS3(t)
	base := f.config()
	mod := func(m func(c *Config)) error {
		c := base
		m(&c)
		_, err := New(c)
		return err
	}
	for name, m := range map[string]func(c *Config){
		"plain http to a host that is not loopback": func(c *Config) { c.Endpoint = "http://s3.example.com" },
		"a path in the endpoint":                    func(c *Config) { c.Endpoint = "https://s3.example.com/bucket" },
		"no scheme":                                 func(c *Config) { c.Endpoint = "s3.example.com" },
		"no bucket":                                 func(c *Config) { c.Bucket = "" },
		"a slash in the bucket":                     func(c *Config) { c.Bucket = "a/b" },
		"no region":                                 func(c *Config) { c.Region = "" },
		"no keys":                                   func(c *Config) { c.Credentials.AccessKeyID = "" },
		"a part below the minimum":                  func(c *Config) { c.AllowSmallParts = false },
	} {
		if err := mod(m); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := mod(func(c *Config) { c.Endpoint, c.AllowInsecure = "http://s3.example.com", true }); err != nil {
		t.Errorf("the acknowledged insecure transport: %v", err)
	}
	if err := mod(func(c *Config) { c.Endpoint = "https://s3.example.com" }); err != nil {
		t.Errorf("https: %v", err)
	}
	// the addressing: the bucket in the path, or in the host
	s := newStore(t, f, nil)
	hr, _, err := s.newRequest(context.Background(), req{method: "GET", key: "a b/c"})
	if err != nil || !strings.HasSuffix(hr.URL.Path, "/bk/a b/c") || !strings.Contains(hr.URL.EscapedPath(), "a%20b") {
		t.Fatalf("path style: %v %v", hr.URL, err)
	}
	v := newStore(t, f, func(c *Config) { c.PathStyle = false })
	hr, _, err = v.newRequest(context.Background(), req{method: "GET", key: "k"})
	if err != nil || !strings.HasPrefix(hr.URL.Host, "bk.") || hr.URL.Path != "/k" {
		t.Fatalf("host style: %v %v", hr.URL, err)
	}
}

// H3 of the review: an object that went by parts has its digest too (a store takes the metadata when the upload begins, when the digest is not known yet), so that a
// verification can prove it and a read checks it.
func TestAnObjectWrittenByPartsHasItsDigestOnStatAndOnGet(t *testing.T) {
	f := newFakeS3(t)
	s := newStore(t, f, nil) // parts of 64 KiB
	ctx := context.Background()
	body := randomBytes(300_000)
	if _, err := s.Put(ctx, "big", bytes.NewReader(body), repo.PutOptions{Meta: map[string]string{"kind": "full"}}); err != nil {
		t.Fatal(err)
	}
	if f.count("POST uploadId") != 1 {
		t.Fatalf("not an upload by parts: %v", f.requests)
	}
	st, err := s.Stat(ctx, "big")
	if err != nil || st.SHA256 != sum(body) || st.Meta["kind"] != "full" || st.Size != int64(len(body)) {
		t.Fatalf("%+v %v", st, err)
	}
	rc, info, err := s.Get(ctx, "big")
	if err != nil || info.SHA256 != sum(body) {
		t.Fatalf("%+v %v", info, err)
	}
	if _, ok := rc.(interface{ Close() error }); !ok {
		t.Fatal("no closer")
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("a read of the object: %v", err)
	}
	// bytes that the store changed are caught at the end of the read
	f.flip = true
	if _, err := s.Put(ctx, "flipped", bytes.NewReader(body), repo.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	rc, _, err = s.Get(ctx, "flipped")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(rc); !errors.Is(err, repo.ErrChecksum) {
		t.Fatalf("the read of changed bytes: %v", err)
	}
	rc.Close()
}

// L5 of the review: an IfAbsent write is refused by the store itself (If-None-Match: *), so a pusher that passed the check in front of it while another one wrote cannot overwrite.
func TestAnIfAbsentWriteIsRefusedByTheStoreWhenTheObjectAppearedAfterTheCheck(t *testing.T) {
	f := newFakeS3(t)
	s := newStore(t, f, nil)
	ctx := context.Background()
	if _, err := s.Put(ctx, "once", strings.NewReader("first"), repo.PutOptions{IfAbsent: true}); err != nil {
		t.Fatal(err)
	}
	// the write that the check let through: the check is skipped by writing the object straight into the store between the check and the write
	f.store("once2", []byte("other"), nil)
	if _, err := s.putWhole(ctx, "once2", []byte("mine"), repo.PutOptions{IfAbsent: true}); !errors.Is(err, repo.ErrExist) {
		t.Fatalf("the second writer: %v", err)
	}
	if got := f.objects["once2"].data; string(got) != "other" {
		t.Fatalf("the first writer was overwritten: %q", got)
	}
}

// N3 of the re-review: an object that is known to be over 5 GiB is refused before anything is read or sent.
func TestAnObjectOverFiveGiBIsRefusedBeforeTheUpload(t *testing.T) {
	f := newFakeS3(t)
	s := newStore(t, f, nil)
	_, err := s.Put(context.Background(), "huge", strings.NewReader("never read"), repo.PutOptions{Size: 6 << 30})
	if err == nil || !strings.Contains(err.Error(), "5 GiB") || len(f.requests) != 0 {
		t.Fatalf("%v, requests %v", err, f.requests)
	}
}
