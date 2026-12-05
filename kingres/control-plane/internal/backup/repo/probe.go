// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"strings"
	"time"
)

// Probe step names, in the order they are made (design 8.2).
const (
	StepReach      = "reach"
	StepWrite      = "write marker"
	StepRead       = "read marker"
	StepList       = "list marker"
	StepDelete     = "delete marker"
	StepGone       = "marker gone"
	StepIdentity   = "identity"
	StepThroughput = "throughput"
)

const markerBytes = 1 << 20

// ProbeStep is the record of one step: what, how long, and the first error.
type ProbeStep struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Millis int64  `json:"millis"`
	Error  string `json:"error,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// ProbeResult is what one server records of a probe of a repository.
type ProbeResult struct {
	Server string      `json:"server"`
	Steps  []ProbeStep `json:"steps"`
	// OK is true when every step succeeded.
	OK bool `json:"ok"`
	// WriteBytesPerSec and ReadBytesPerSec are the sustained throughput of the bounded transfer of the last step: the estimate the console shows for a duration.
	WriteBytesPerSec float64 `json:"writeBytesPerSec,omitempty"`
	ReadBytesPerSec  float64 `json:"readBytesPerSec,omitempty"`
	// Identity is the content of the identity file when the repository has one.
	Identity *Identity `json:"identity,omitempty"`
}

// FirstError returns the error text of the first failed step, "" when there is none.
func (r ProbeResult) FirstError() string {
	for _, s := range r.Steps {
		if !s.OK {
			return s.Name + ": " + s.Error
		}
	}
	return ""
}

// ProbeOptions are the inputs of Probe.
type ProbeOptions struct {
	// Server names the server that probes: it is part of the marker's key.
	Server string
	// ClusterID, when set, is compared with the identity file: a repository of another cluster fails the identity step; a repository with no identity file passes the
	// step with the detail "not adopted yet" (the probe never adopts, Adopt does).
	ClusterID string
	// ThroughputBytes is the size of the bounded transfer (default 64 MiB, at most 1 GiB, 0 skips it).
	ThroughputBytes int64
	// SkipThroughput leaves the last step out (a cheap daily probe, and the tests).
	SkipThroughput bool
}

// Probe proves that this process can use the repository, in the order of design 8.2: reach it, write a marker of 1 MiB, read it back and compare its digest, list the
// prefix and see it, delete it and see that it is gone, read the identity file, and measure the throughput with a bounded transfer. Each step is recorded with its time
// and its first error; the probe goes on past a failed step only when the next step does not depend on it. A marker that was written is deleted whatever happens.
func Probe(ctx context.Context, s Store, o ProbeOptions) ProbeResult {
	res := ProbeResult{Server: o.Server}
	step := func(name string, f func() (string, error)) bool {
		t0 := time.Now()
		detail, err := f()
		st := ProbeStep{Name: name, OK: err == nil, Millis: time.Since(t0).Milliseconds(), Detail: detail}
		if err != nil {
			st.Error = err.Error()
		}
		res.Steps = append(res.Steps, st)
		return err == nil
	}
	finish := func() ProbeResult {
		res.OK = true
		for _, st := range res.Steps {
			if !st.OK {
				res.OK = false
			}
		}
		return res
	}
	if !step(StepReach, func() (string, error) { _, err := s.Children(ctx, ""); return "", err }) {
		return finish()
	}
	key := ProbeKey(o.Server, RandomHex(8))
	payload := make([]byte, markerBytes)
	fillRandom(payload)
	sum := sha256.Sum256(payload)
	want := hex.EncodeToString(sum[:])
	written := false
	defer func() {
		if written {
			_ = s.Delete(context.WithoutCancel(ctx), key)
		}
	}()
	if !step(StepWrite, func() (string, error) {
		_, err := s.Put(ctx, key, bytes.NewReader(payload), PutOptions{IfAbsent: true, ExpectSHA256: want})
		written = err == nil || written
		return "", err
	}) {
		return finish()
	}
	step(StepRead, func() (string, error) {
		rc, _, err := s.Get(ctx, key)
		if err != nil {
			return "", err
		}
		defer rc.Close()
		h := sha256.New()
		if _, err := io.Copy(h, rc); err != nil {
			return "", err
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != want {
			return "", fmt.Errorf("%w: read back %s, wrote %s", ErrChecksum, got, want)
		}
		return "", nil
	})
	step(StepList, func() (string, error) {
		objs, err := s.List(ctx, ProbeDir+"/")
		if err != nil {
			return "", err
		}
		for _, ob := range objs {
			if ob.Key == key {
				return "", nil
			}
		}
		return "", errors.New("the listing does not show the marker that was written")
	})
	if step(StepDelete, func() (string, error) { return "", s.Delete(ctx, key) }) {
		written = false
		step(StepGone, func() (string, error) {
			if _, err := s.Stat(ctx, key); !errors.Is(err, ErrNotExist) {
				if err == nil {
					return "", errors.New("the marker is still there after its deletion")
				}
				return "", err
			}
			objs, err := s.List(ctx, ProbeDir+"/")
			if err != nil {
				return "", err
			}
			for _, ob := range objs {
				if ob.Key == key {
					return "", errors.New("the listing still shows the deleted marker")
				}
			}
			return "", nil
		})
	}
	step(StepIdentity, func() (string, error) {
		id, err := ReadIdentity(ctx, s)
		switch {
		case errors.Is(err, ErrNotExist):
			return "not adopted yet", nil
		case err != nil:
			return "", err
		}
		res.Identity = &id
		if o.ClusterID != "" && id.ClusterID != o.ClusterID {
			return "", fmt.Errorf("%w: the identity file names another cluster", ErrBelongsToAnotherCluster)
		}
		return "", nil
	})
	if !o.SkipThroughput {
		n := o.ThroughputBytes
		if n == 0 {
			n = 64 << 20
		}
		if n > 1<<30 {
			n = 1 << 30
		}
		step(StepThroughput, func() (string, error) { return throughput(ctx, s, o.Server, n, &res) })
	}
	return finish()
}

func throughput(ctx context.Context, s Store, server string, n int64, res *ProbeResult) (string, error) {
	key := ProbeKey(server, "tp-"+RandomHex(8))
	defer func() { _ = s.Delete(context.WithoutCancel(ctx), key) }()
	t0 := time.Now()
	if _, err := s.Put(ctx, key, io.LimitReader(&randReader{rand.NewChaCha8(seed())}, n), PutOptions{}); err != nil {
		return "", err
	}
	w := time.Since(t0)
	rc, _, err := s.Get(ctx, key)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	t1 := time.Now()
	got, err := io.Copy(io.Discard, rc)
	if err != nil {
		return "", err
	}
	if got != n {
		return "", fmt.Errorf("read back %d bytes of %d", got, n)
	}
	r := time.Since(t1)
	res.WriteBytesPerSec = float64(n) / maxSeconds(w)
	res.ReadBytesPerSec = float64(n) / maxSeconds(r)
	return fmt.Sprintf("%d bytes: write %.0f B/s, read %.0f B/s", n, res.WriteBytesPerSec, res.ReadBytesPerSec), nil
}

func maxSeconds(d time.Duration) float64 {
	if d < time.Microsecond {
		d = time.Microsecond
	}
	return d.Seconds()
}

func seed() [32]byte {
	var b [32]byte
	copy(b[:], []byte(RandomHex(16)))
	return b
}

type randReader struct{ c *rand.ChaCha8 }

func (r *randReader) Read(p []byte) (int, error) { return r.c.Read(p) }

func fillRandom(p []byte) { _, _ = (&randReader{rand.NewChaCha8(seed())}).Read(p) }

// SharedMarkerPrefix is where the servers leave markers for each other (design 8.3 items 4 and 5): server A writes, every other server reads, and the reverse.
const SharedMarkerPrefix = ProbeDir + "/shared-"

// OpenForWriter is implemented by a store that can say whether this process may open an object that another process created for writing: the check of the user id of
// the service on a share (design 8.3 item 5). A store that has no such notion does not implement it and the check is skipped.
type OpenForWriter interface {
	CheckOpenForWrite(ctx context.Context, key string) error
}

// CheckOpenForWrite implements OpenForWriter: it opens the file without changing it.
func (d *DirStore) CheckOpenForWrite(ctx context.Context, key string) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	return f.Close()
}

// WriteSharedMarker leaves the marker of server for the others to read. The content names the server and a nonce, and the key carries the server's name.
func WriteSharedMarker(ctx context.Context, s Store, server string) error {
	body := []byte("kingres shared marker of " + server + " " + RandomHex(8))
	_, err := s.Put(ctx, SharedMarkerPrefix+server, bytes.NewReader(body), PutOptions{})
	return err
}

// SharedFinding is the result of reading the marker of one other server.
type SharedFinding struct {
	Server string
	// Err is nil when the marker was read, its content named the server, and (where the store can say) this process may open it for writing.
	Err error
	// NotShared is true when the marker is not there at all: the other server writes to a place this server cannot see (a share that is mounted on some servers only, or
	// two different local directories with the same name), the code repository_not_shared.
	NotShared bool
	// OwnerMismatch is true when the marker is there and cannot be opened for writing: the user ids differ (the code repository_owner_mismatch).
	OwnerMismatch bool
}

// CheckSharedMarkers reads the marker of each of the other servers and says what it found. The leader asks every server to write its marker first, then every server to
// check the others, so that a share that is not the same everywhere is found at once (design 8.3 item 4).
func CheckSharedMarkers(ctx context.Context, s Store, others []string) []SharedFinding {
	out := make([]SharedFinding, 0, len(others))
	for _, srv := range others {
		f := SharedFinding{Server: srv}
		key := SharedMarkerPrefix + srv
		rc, _, err := s.Get(ctx, key)
		switch {
		case errors.Is(err, ErrNotExist):
			f.NotShared, f.Err = true, fmt.Errorf("the marker of server %s is not visible: the repository is not the same place on every server", srv)
		case err != nil:
			f.Err = err
		default:
			b, rerr := io.ReadAll(io.LimitReader(rc, 4096))
			_ = rc.Close()
			if rerr != nil {
				f.Err = rerr
			} else if !strings.Contains(string(b), "of "+srv+" ") {
				f.Err = fmt.Errorf("the marker of server %s has other content than it wrote", srv)
			} else if w, ok := s.(OpenForWriter); ok {
				if werr := w.CheckOpenForWrite(ctx, key); werr != nil {
					f.OwnerMismatch, f.Err = true, fmt.Errorf("this server cannot open the marker of server %s for writing: %w", srv, werr)
				}
			}
		}
		out = append(out, f)
	}
	return out
}
