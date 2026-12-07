// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package s3store

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// inFlight counts the parts of an upload that the transport has in hand at the same time.
type inFlight struct {
	cur, max int32
}

func (c *inFlight) wrap(rt http.RoundTripper) http.RoundTripper {
	if rt == nil {
		rt = http.DefaultTransport
	}
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("partNumber") == "" {
			return rt.RoundTrip(r)
		}
		n := atomic.AddInt32(&c.cur, 1)
		for {
			m := atomic.LoadInt32(&c.max)
			if n <= m || atomic.CompareAndSwapInt32(&c.max, m, n) {
				break
			}
		}
		time.Sleep(60 * time.Millisecond) // long enough for the others to arrive
		defer atomic.AddInt32(&c.cur, -1)
		return rt.RoundTrip(r)
	})
}

func TestPartsGoInParallelWhenTheSettingSaysSo(t *testing.T) {
	for _, tc := range []struct {
		parallelism int
		wantMax     func(int32) bool
	}{
		{0, func(m int32) bool { return m == 1 }},
		{1, func(m int32) bool { return m == 1 }},
		{3, func(m int32) bool { return m > 1 && m <= 3 }},
	} {
		f := newFakeS3(t)
		s := newStore(t, f, func(c *Config) { c.Parallelism = tc.parallelism })
		cnt := &inFlight{}
		s.client.Transport = cnt.wrap(s.client.Transport)
		body := randomBytes(64<<10*8 + 1000) // eight full parts and a short one
		info, err := s.Put(context.Background(), "big", bytes.NewReader(body), repo.PutOptions{ExpectSHA256: sum(body)})
		if err != nil {
			t.Fatalf("parallelism %d: %v", tc.parallelism, err)
		}
		if info.Size != int64(len(body)) {
			t.Fatalf("parallelism %d: %+v", tc.parallelism, info)
		}
		if !tc.wantMax(cnt.max) {
			t.Errorf("parallelism %d: %d parts were in flight at the most", tc.parallelism, cnt.max)
		}
		rc, _, err := s.Get(context.Background(), "big")
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(rc)
		rc.Close()
		if !bytes.Equal(got, body) {
			t.Fatalf("parallelism %d: the object that was stored is not the object that was put (parts joined in the wrong order?)", tc.parallelism)
		}
		if len(f.uploads) != 0 {
			t.Fatalf("parallelism %d: an upload is still open", tc.parallelism)
		}
	}
}

func TestAFailingPartStopsTheOthersAndAbortsTheUpload(t *testing.T) {
	f := newFakeS3(t)
	s := newStore(t, f, func(c *Config) { c.Retries = 1; c.Parallelism = 4 })
	failing := &failAfter{n: 2}
	s.client.Transport = failing.wrap(s.client.Transport)
	if _, err := s.Put(context.Background(), "big", bytes.NewReader(randomBytes(64<<10*10)), repo.PutOptions{}); err == nil {
		t.Fatal("a put with a failing part succeeded")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.uploads) != 0 || len(f.objects) != 0 {
		t.Fatalf("a failed parallel upload left %d open uploads and %d objects", len(f.uploads), len(f.objects))
	}
	if f.requests["DELETE uploadId"] != 1 {
		t.Fatalf("the upload was not aborted: %v", f.requests)
	}
}
