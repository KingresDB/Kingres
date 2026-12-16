// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archive

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

type rig struct {
	t       *testing.T
	dataDir string
	repoDir string
	h       *Helper
	stderr  bytes.Buffer
}

func newRig(t *testing.T, state string) *rig {
	t.Helper()
	r := &rig{t: t, dataDir: t.TempDir(), repoDir: t.TempDir()}
	r.h = &Helper{DataDir: r.dataDir, Stderr: &r.stderr}
	d, err := repo.NewDirStore(r.repoDir, repo.DirOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Adopt(context.Background(), d, "cluster-1", ""); err != nil {
		t.Fatal(err)
	}
	r.write(1, state, false, State{})
	return r
}

func (r *rig) write(id int, state string, restore bool, extra State) {
	r.t.Helper()
	st := State{Instance: id, State: state, Repository: RepoRef{Kind: "directory", Path: r.repoDir}, ClusterID: "cluster-1", Lineage: lin, Compression: Gzip, Abandoned: extra.Abandoned}
	if err := WriteState(StatePath(r.dataDir, restore, id), st); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) src(name string, fill byte) string {
	return writeSeg(r.t, r.t.TempDir(), name, segment(fill))
}

func (r *rig) archive() Archive {
	d, _ := repo.NewDirStore(r.repoDir, repo.DirOptions{})
	return Archive{Store: d, Lineage: lin, Compression: Gzip}
}

func TestHelperPushAndFetchEndToEnd(t *testing.T) {
	r := newRig(t, StateActive)
	ctx := context.Background()
	src := r.src(seg1, 9)
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", src}); code != 0 {
		t.Fatalf("push exit %d: %s", code, r.stderr.String())
	}
	// a restore reads the same repository through its own state file
	r.write(7, StateActive, true, State{})
	dest := filepath.Join(t.TempDir(), "RECOVERYXLOG")
	if code := r.h.Main(ctx, []string{"fetch", "--restore", "7", seg1, dest}); code != 0 {
		t.Fatalf("fetch exit %d: %s", code, r.stderr.String())
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, segment(9)) {
		t.Fatal("the fetched file differs")
	}
	if code := r.h.Main(ctx, []string{"fetch", "--restore", "7", "000000010000000000000002", dest}); code != 1 {
		t.Fatalf("a file that is not in the archive: exit %d", code)
	}
	// one log line per file, with a name and no path of the data
	log, _ := os.ReadFile(filepath.Join(r.dataDir, "backup", "log", "1.log"))
	if !strings.Contains(string(log), "push "+seg1) {
		t.Fatalf("log: %s", log)
	}
}

func TestHelperExitCodesOfAFailingRepository(t *testing.T) {
	r := newRig(t, StateActive)
	ctx := context.Background()
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", r.src(seg1, 1)}); code != 0 {
		t.Fatal(code)
	}
	r.write(7, StateActive, true, State{})
	dest := filepath.Join(t.TempDir(), "o")

	// the repository disappears (an unmounted share): a missing file proves nothing
	if err := os.Rename(r.repoDir, r.repoDir+".away"); err != nil {
		t.Fatal(err)
	}
	if code := r.h.Main(ctx, []string{"fetch", "--restore", "7", seg1, dest}); code <= 125 {
		t.Fatalf("a fetch from a repository that is gone: exit %d", code)
	}
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", r.src("000000010000000000000002", 1)}); code != 1 {
		t.Fatalf("a push to a repository that is gone: exit %d", code)
	}
	_ = os.Rename(r.repoDir+".away", r.repoDir)

	// a directory that is there but is not this cluster's repository (an empty mount point): "does not exist" would end the recovery early
	if err := os.Remove(filepath.Join(r.repoDir, repo.IdentityKey)); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(r.repoDir, repo.IdentityKey+repo.MetaSuffix))
	if code := r.h.Main(ctx, []string{"fetch", "--restore", "7", "000000010000000000000002", dest}); code <= 125 {
		t.Fatalf("a fetch of an absent file from a repository without an identity: exit %d", code)
	}
	// and one that belongs to another cluster
	d, _ := repo.NewDirStore(r.repoDir, repo.DirOptions{})
	_, _ = d.Put(ctx, repo.IdentityKey, strings.NewReader(`{"format":1,"clusterId":"other"}`), repo.PutOptions{})
	if code := r.h.Main(ctx, []string{"fetch", "--restore", "7", "000000010000000000000002", dest}); code <= 125 {
		t.Fatalf("another cluster's repository: exit %d", code)
	}
}

func TestHelperMissingStateFileIsAnError(t *testing.T) {
	r := newRig(t, StateActive)
	ctx := context.Background()
	if err := os.Remove(StatePath(r.dataDir, false, 1)); err != nil {
		t.Fatal(err)
	}
	// a segment that PostgreSQL believes archived is gone for ever: no state file is never "nothing to do"
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", r.src(seg1, 1)}); code != 1 {
		t.Fatalf("push without a state file: exit %d", code)
	}
	if code := r.h.Main(ctx, []string{"fetch", "--restore", "9", seg1, filepath.Join(t.TempDir(), "o")}); code <= 125 {
		t.Fatalf("fetch without a state file: exit %d", code)
	}
	// a state that is not one of the three
	_ = os.MkdirAll(filepath.Dir(StatePath(r.dataDir, false, 2)), 0o700)
	_ = os.WriteFile(StatePath(r.dataDir, false, 2), []byte(`{"state":"maybe"}`), 0o600)
	if code := r.h.Main(ctx, []string{"push", "--instance", "2", r.src(seg1, 1)}); code != 1 {
		t.Fatalf("an unknown state: exit %d", code)
	}
}

func TestHelperRefusesBadNamesAndUsage(t *testing.T) {
	r := newRig(t, StateActive)
	ctx := context.Background()
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", "pg_wal/RECOVERYXLOG"}); code != 1 {
		t.Fatalf("a name that is no WAL file: exit %d", code)
	}
	for _, a := range [][]string{nil, {"push"}, {"push", "--instance", "1"}, {"fetch", "--restore", "1", "x"}, {"frobnicate"}, {"push", "--bogus"}} {
		if code := r.h.Main(ctx, a); code == 0 {
			t.Errorf("%v exited 0", a)
		}
	}
	if code := r.h.Main(ctx, []string{"fetch", "--restore", "1", "x"}); code <= 125 {
		t.Errorf("a fetch with a wrong usage must be fatal, not 'not available': %d", code)
	}
}

// Design 9.2, the state "hold": a restored instance drains what a restore fetched and holds everything of the new timeline.
func TestHoldDrainsRestoredSegments(t *testing.T) {
	r := newRig(t, StateActive)
	ctx := context.Background()
	old := r.src(seg1, 1)
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", old}); code != 0 {
		t.Fatal(code)
	}
	r.write(1, StateHold, false, State{})
	// the segment the restore fetched comes back with .ready: same content, drained
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", old}); code != 0 {
		t.Fatalf("a restored segment under hold: exit %d", code)
	}
	// a name of the new timeline is held, and its file is not even read (it does not exist: reading it would be an error of its own)
	missing := filepath.Join(t.TempDir(), "000000020000000000000001")
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", missing}); code != 1 {
		t.Fatalf("a new segment under hold: exit %d", code)
	}
	newer := r.src("000000020000000000000001", 2)
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", newer}); code != 1 {
		t.Fatalf("a new segment under hold: exit %d", code)
	}
	if ok, _ := r.archive().Has(ctx, "000000020000000000000001", ""); ok {
		t.Fatal("hold stored a segment of the new timeline")
	}
	// a name that is in the repository with other content is held too
	other := r.src(seg1, 3)
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", other}); code != 1 {
		t.Fatalf("other content under a known name under hold: exit %d", code)
	}
	// released: the new timeline is pushed
	r.write(1, StateActive, false, State{})
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", newer}); code != 0 {
		t.Fatalf("after the release: exit %d", code)
	}
	if ok, _ := r.archive().Has(ctx, "000000020000000000000001", ""); !ok {
		t.Fatal("the segment is not in the archive after the release")
	}
}

// Design 9.2, the state "off": it drops a segment only after an abandon, and counts what it drops.
func TestOffDropsOnlyAbandonedSegmentsAndCountsThem(t *testing.T) {
	r := newRig(t, StateOff)
	ctx := context.Background()
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", r.src(seg1, 1)}); code != 1 {
		t.Fatalf("off without an abandon must keep the segment: exit %d", code)
	}
	r.write(1, StateOff, false, State{Abandoned: true})
	for i := 0; i < 70; i++ {
		name := "00000001" + "00000000" + strings.ToUpper(leftPad(strconv.FormatInt(int64(i+1), 16), 8))
		if code := r.h.Main(ctx, []string{"push", "--instance", "1", writeSeg(t, t.TempDir(), name, []byte("x"))}); code != 0 {
			t.Fatalf("an abandoned segment %s: exit %d", name, code)
		}
	}
	n, names := ReadDropped(r.dataDir, 1)
	if n != 70 || len(names) != 64 || names[63] != "000000010000000000000046" {
		t.Fatalf("dropped %d, last names %d", n, len(names))
	}
	// the state file is not written by the helper: an abandon that writes it meanwhile is never lost (M5 of the review)
	before, _ := os.ReadFile(StatePath(r.dataDir, false, 1))
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", writeSeg(t, t.TempDir(), "000000010000000000000047", []byte("x"))}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if after, _ := os.ReadFile(StatePath(r.dataDir, false, 1)); !bytes.Equal(before, after) {
		t.Fatal("the helper wrote the state file when it dropped a segment")
	}
	if ok, _ := r.archive().Has(ctx, "000000010000000000000001", ""); ok {
		t.Fatal("an abandoned segment was stored")
	}
}

// An instance that waits for its group (the first instance of a server that joins while backup is on) keeps every segment, drops none and writes nothing to the repository.
func TestAwaitGroupKeepsEverySegment(t *testing.T) {
	r := newRig(t, StateAwaitGroup)
	ctx := context.Background()
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", r.src(seg1, 1)}); code != 1 {
		t.Fatalf("a segment of an instance that awaits its group must stay: exit %d", code)
	}
	if ok, _ := r.archive().Has(ctx, seg1, ""); ok {
		t.Fatal("a segment was stored before the group was known")
	}
	if n, _ := ReadDropped(r.dataDir, 1); n != 0 {
		t.Fatalf("%d segments dropped", n)
	}
}

func leftPad(s string, n int) string {
	for len(s) < n {
		s = "0" + s
	}
	return s
}

func TestStateFileRoundTripAndMode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "backup", "instances", "3.json")
	if err := WriteState(p, State{Instance: 3, State: StateActive, Repository: RepoRef{Kind: "directory", Path: "/x"}, Lineage: lin}); err != nil {
		t.Fatal(err)
	}
	st, err := ReadState(p)
	if err != nil || st.Instance != 3 || st.Format != 1 || st.Lineage != lin {
		t.Fatalf("%+v %v", st, err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", fi.Mode())
		}
	}
	if _, _, err := (State{Repository: RepoRef{Kind: "s3"}}).Open(); err == nil {
		t.Fatal("an S3 repository was opened by a build that has none")
	}
}

// A helper used as a library (no Stderr set) logs to its file and never panics.
func TestHelperWithoutAStderrDoesNotPanic(t *testing.T) {
	r := newRig(t, StateActive)
	h := &Helper{DataDir: r.dataDir}
	if code := h.Push(context.Background(), 1, r.src(seg1, 4)); code != 0 {
		t.Fatalf("exit %d", code)
	}
}

// Writers of one state file at the same time never trip over a shared temporary file.
func TestStateFileWritersDoNotShareATemporaryFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows refuses a rename over a file that another goroutine has open; the product runs on Linux")
	}
	p := StatePath(t.TempDir(), false, 1)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 30; j++ {
				if err := WriteState(p, State{Instance: 1, State: StateActive, Repository: RepoRef{Kind: "directory", Path: "/x"}, Lineage: lin}); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if _, err := ReadState(p); err != nil {
		t.Fatal(err)
	}
	if es, _ := os.ReadDir(filepath.Dir(p)); len(es) != 1 {
		t.Fatalf("files left beside the state file: %v", es)
	}
}
