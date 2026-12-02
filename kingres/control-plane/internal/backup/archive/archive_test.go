// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archive

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

var lin = repo.Lineage{GroupID: 0, SystemIdentifier: "7000000000000000001"}

const seg1 = "000000010000000000000001"

func writeSeg(t *testing.T, dir, name string, content []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func segment(fill byte) []byte { return bytes.Repeat([]byte{fill}, 1<<20) }

func TestPushFetchRoundTrip(t *testing.T) {
	for _, comp := range []string{None, Gzip} {
		t.Run(comp, func(t *testing.T) {
			ctx := context.Background()
			st := repo.NewMemStore()
			a := Archive{Store: st, Lineage: lin, Compression: comp, Level: 3}
			dir := t.TempDir()
			src := writeSeg(t, dir, seg1, segment(7))
			res, err := a.Push(ctx, src, seg1)
			if err != nil || res.AlreadyThere {
				t.Fatalf("%+v %v", res, err)
			}
			wantKey := "archive/0-7000000000000000001/00000001/" + seg1
			if comp == Gzip {
				wantKey += ".gz"
			}
			oi, err := st.Stat(ctx, wantKey)
			if err != nil {
				t.Fatalf("the object is not at %s: %v", wantKey, err)
			}
			if comp == Gzip && oi.Size >= 1<<20 {
				t.Errorf("a megabyte of one byte is %d bytes after gzip", oi.Size)
			}
			dest := filepath.Join(dir, "RECOVERYXLOG")
			if err := a.Fetch(ctx, seg1, dest); err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(dest)
			if !bytes.Equal(got, segment(7)) {
				t.Fatal("the fetched segment differs")
			}
			// no temporary file is left beside the destination
			if es, _ := os.ReadDir(dir); len(es) != 2 {
				t.Fatalf("files in the directory: %v", es)
			}
		})
	}
}

// R4: the same content under a known name is a success (a repeated push after a lost answer, the double push of an always archive); other content is refused.
func TestPushIsIdempotentAndRefusesOtherContent(t *testing.T) {
	ctx := context.Background()
	st := repo.NewMemStore()
	a := Archive{Store: st, Lineage: lin, Compression: Gzip}
	dir := t.TempDir()
	src := writeSeg(t, dir, seg1, segment(1))
	if _, err := a.Push(ctx, src, seg1); err != nil {
		t.Fatal(err)
	}
	res, err := a.Push(ctx, src, seg1)
	if err != nil || !res.AlreadyThere {
		t.Fatalf("a second push of the same content: %+v %v", res, err)
	}
	// even when the compression setting changed in between
	b := Archive{Store: st, Lineage: lin, Compression: None}
	if res, err := b.Push(ctx, src, seg1); err != nil || !res.AlreadyThere {
		t.Fatalf("the same content under another compression: %+v %v", res, err)
	}
	other := writeSeg(t, t.TempDir(), seg1, segment(2))
	if _, err := a.Push(ctx, other, seg1); !errors.Is(err, repo.ErrConflict) {
		t.Fatalf("other content under a known name: %v", err)
	}
	// and the stored segment is still the first one
	dest := filepath.Join(dir, "out")
	if err := a.Fetch(ctx, seg1, dest); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, segment(1)) {
		t.Fatal("the refused push changed the archive")
	}
}

// R4 (TestPushConfirmsBeforeSuccess): a push is a success only after the repository confirmed; a lost answer is an error and the retry succeeds.
func TestPushConfirmsBeforeSuccess(t *testing.T) {
	ctx := context.Background()
	st := repo.NewMemStore()
	a := Archive{Store: st, Lineage: lin}
	src := writeSeg(t, t.TempDir(), seg1, segment(3))
	for _, op := range []string{"put", "stat"} {
		st.Fail = func(o, key string) error {
			if o == op {
				return errors.New("the repository refused")
			}
			return nil
		}
		if _, err := a.Push(ctx, src, seg1); err == nil {
			t.Fatalf("a push was a success while the repository refused (%s)", op)
		}
	}
	st.Fail = nil
	st.AfterPut = func(string) error { return errors.New("the answer was lost") }
	if _, err := a.Push(ctx, src, seg1); err == nil {
		t.Fatal("a push was a success although the answer was lost")
	}
	st.AfterPut = nil
	res, err := a.Push(ctx, src, seg1)
	if err != nil || !res.AlreadyThere {
		t.Fatalf("the retry after a lost answer: %+v %v", res, err)
	}
	// a source that cannot be read
	if _, err := a.Push(ctx, filepath.Join(t.TempDir(), "gone"), seg1); err == nil {
		t.Fatal("a missing source file")
	}
}

func TestOnlyWALNamesReachAKey(t *testing.T) {
	ctx := context.Background()
	st := repo.NewMemStore()
	a := Archive{Store: st, Lineage: lin}
	src := writeSeg(t, t.TempDir(), "x", []byte("x"))
	for _, name := range []string{"../etc/passwd", "a/b", "RECOVERYXLOG", "000000010000000000000001.ready", "", "0000000100000000000000G1", seg1 + "/", "pg_wal/" + seg1} {
		if _, err := a.Push(ctx, src, name); !errors.Is(err, repo.ErrBadWALName) {
			t.Errorf("push of %q: %v", name, err)
		}
		if err := a.Fetch(ctx, name, filepath.Join(t.TempDir(), "o")); !errors.Is(err, repo.ErrBadWALName) {
			t.Errorf("fetch of %q: %v", name, err)
		}
	}
	if objs, _ := st.List(ctx, ""); len(objs) != 0 {
		t.Fatalf("a refused name wrote %v", objs)
	}
	// the forms PostgreSQL archives besides segments are stored like segments
	for _, name := range []string{"000000010000000000000001.partial", "00000002.history", "000000010000000000000001.00000028.backup"} {
		if _, err := a.Push(ctx, src, name); err != nil {
			t.Errorf("push of %q: %v", name, err)
		}
	}
	if _, err := (Archive{Store: st, Lineage: lin, Compression: "zstd"}).Push(ctx, src, seg1); !errors.Is(err, ErrCompressionUnsupported) {
		t.Errorf("a compression that this build has no codec for: %v", err)
	}
}

// R4/P14 (TestFetchExitCodes): 1 only for an authoritative "does not exist"; every other failure exits above 125.
func TestFetchExitCodes(t *testing.T) {
	ctx := context.Background()
	dest := filepath.Join(t.TempDir(), "o")
	mk := func() (*repo.MemStore, Archive) {
		st := repo.NewMemStore()
		a := Archive{Store: st, Lineage: lin, Compression: Gzip}
		src := writeSeg(t, t.TempDir(), seg1, segment(5))
		if _, err := a.Push(ctx, src, seg1); err != nil {
			t.Fatal(err)
		}
		return st, a
	}
	key := "archive/0-7000000000000000001/00000001/" + seg1 + ".gz"

	t.Run("fetched", func(t *testing.T) {
		_, a := mk()
		if code := FetchExit(a.Fetch(ctx, seg1, dest)); code != 0 {
			t.Fatalf("exit %d", code)
		}
	})
	t.Run("does not exist", func(t *testing.T) {
		_, a := mk()
		if code := FetchExit(a.Fetch(ctx, "000000010000000000000002", dest)); code != ExitNotThere {
			t.Fatalf("exit %d", code)
		}
	})
	faults := map[string]func(st *repo.MemStore){
		"a dropped connection on stat": func(st *repo.MemStore) {
			st.Fail = func(op, _ string) error {
				if op == "stat" {
					return errors.New("connection reset by peer")
				}
				return nil
			}
		},
		"an error 500 on get": func(st *repo.MemStore) {
			st.Fail = func(op, _ string) error {
				if op == "get" {
					return errors.New("500 internal error")
				}
				return nil
			}
		},
		"a refused key": func(st *repo.MemStore) {
			st.Fail = func(string, string) error { return errors.New("403 forbidden") }
		},
		"a timeout": func(st *repo.MemStore) {
			st.Fail = func(string, string) error { return repo.ErrTimeout }
		},
		"a damaged object": func(st *repo.MemStore) { st.Corrupt(key) },
		"the repository directory is gone": func(st *repo.MemStore) {
			st.Fail = func(string, string) error { return repo.ErrRepositoryGone }
		},
	}
	for name, inject := range faults {
		t.Run(name, func(t *testing.T) {
			st, a := mk()
			inject(st)
			err := a.Fetch(ctx, seg1, dest)
			if err == nil {
				t.Fatal("the fetch succeeded")
			}
			if code := FetchExit(err); code <= 125 {
				t.Fatalf("exit %d for %v: PostgreSQL would read it as the end of the archive", code, err)
			}
		})
	}
	t.Run("a short read", func(t *testing.T) {
		st, a := mk()
		// the object keeps its recorded digest and length, but the bytes stop early
		o, _ := st.Stat(ctx, key)
		_, _ = st.Put(ctx, key, strings.NewReader("short"), repo.PutOptions{Meta: o.Meta})
		err := a.Fetch(ctx, seg1, dest)
		if err == nil || FetchExit(err) <= 125 {
			t.Fatalf("%v", err)
		}
	})
	t.Run("an object without a recorded digest", func(t *testing.T) {
		st, a := mk()
		_, _ = st.Put(ctx, key, strings.NewReader("x"), repo.PutOptions{})
		if err := a.Fetch(ctx, seg1, dest); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("%v", err)
		}
	})
	t.Run("a compressed object that unpacks into more than was recorded", func(t *testing.T) {
		st, a := mk()
		o, _ := st.Stat(ctx, key)
		var z bytes.Buffer
		zw := gzip.NewWriter(&z)
		_, _ = zw.Write(make([]byte, 8<<20))
		_ = zw.Close()
		meta := map[string]string{}
		for k, v := range o.Meta {
			meta[k] = v
		}
		meta[metaCompress], meta[metaPlainLen] = Gzip, "100"
		_, _ = st.Put(ctx, key, bytes.NewReader(z.Bytes()), repo.PutOptions{Meta: meta})
		err := a.Fetch(ctx, seg1, dest)
		if !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), "more than") {
			t.Fatalf("%v", err)
		}
		// and the unpacking stops at the recorded size: an object that never ends is not read to its end
		o2, _ := st.Stat(ctx, key)
		a.Store = endlessStore{Store: st, key: key, meta: meta, size: o2.Size}
		done := make(chan error, 1)
		go func() { done <- a.Fetch(ctx, seg1, dest) }()
		select {
		case err := <-done:
			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("%v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the unpacking of an endless object was not stopped")
		}
	})
	t.Run("no half file is left", func(t *testing.T) {
		st, a := mk()
		st.Corrupt(key)
		d := t.TempDir()
		_ = a.Fetch(ctx, seg1, filepath.Join(d, "o"))
		if es, _ := os.ReadDir(d); len(es) != 0 {
			t.Fatalf("a failed fetch left %v", es)
		}
	})
}

// endlessStore answers the key with a gzip stream that never ends (zeros).
type endlessStore struct {
	repo.Store
	key  string
	meta map[string]string
	size int64
}

func (e endlessStore) Get(ctx context.Context, key string) (io.ReadCloser, repo.ObjectInfo, error) {
	if key != e.key {
		return e.Store.Get(ctx, key)
	}
	pr, pw := io.Pipe()
	go func() {
		zw := gzip.NewWriter(pw)
		buf := make([]byte, 1<<20)
		for {
			if _, err := zw.Write(buf); err != nil {
				return
			}
		}
	}()
	return pr, repo.ObjectInfo{Key: key, Size: e.size, Meta: e.meta}, nil
}

// L4 of the review: the bytes that are sent are the bytes that were digested; a file that changed in between is not kept under the digest of the other bytes.
func TestPushRefusesAFileThatChangedAfterItWasDigested(t *testing.T) {
	ctx := context.Background()
	st := repo.NewMemStore()
	a := Archive{Store: st, Lineage: lin, Compression: Gzip}
	src := writeSeg(t, t.TempDir(), seg1, segment(1))
	betweenDigestAndUpload = func() { _ = os.WriteFile(src, segment(2), 0o600) }
	defer func() { betweenDigestAndUpload = func() {} }()
	if _, err := a.Push(ctx, src, seg1); !errors.Is(err, repo.ErrChecksum) {
		t.Fatalf("%v", err)
	}
	if objs, _ := st.List(ctx, repo.ArchivePrefix(lin)); len(objs) != 0 {
		t.Fatalf("an object that does not match its digest was kept: %v", objs)
	}
}
