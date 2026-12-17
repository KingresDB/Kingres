// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package upgradecompat holds one test: the console upgrade of a node of 0.4.1 must accept the release page of 0.5.0. The code of 0.4.1 reads ONE file, kingres-SHA256SUMS, with its
// note (at most 32 lines), from the page of its own major, and cannot read the parts of 0.5.0, so release.sh also writes a legacy file for each major. The test takes the real code
// of the tag kingres-0.4.1-pg18 (the Fetch of githubrel and the checks of upgradestore, from git), puts a stand-in page of 0.5.0 (the parts, the legacy file and the main
// packages, as upgradetest makes them) behind a fake GitHub, and runs the 0.4.1 Fetch against it in a temporary copy of the tag.
package upgradecompat

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradetest"
)

const tag = "kingres-0.4.1-pg18"

// the test that runs inside the copy of the tag: it uses the helpers of the 0.4.1 client_test.go (newGitHub, release, the fake server)
const driver = `// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package githubrel

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

func TestCompat050PageIsAcceptedBy041(t *testing.T) {
	dir := os.Getenv("COMPAT_DIR")
	key, err := upgradestore.ParseKeyString(os.Getenv("COMPAT_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	g := newGitHub(t)
	rel := Release{Tag: "kingres-0.5.0-pg18", Version: "0.5.0", Major: 18, Assets: map[string]Asset{}}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		g.files[e.Name()] = b
		rel.Assets[e.Name()] = Asset{Name: e.Name(), URL: g.srv.URL + "/dl/" + e.Name(), Size: int64(len(b))}
	}
	st := &upgradestore.Store{Root: t.TempDir()}
	m, names, signers, err := g.client().Fetch(context.Background(), rel, strings.Split(os.Getenv("COMPAT_PLATFORMS"), ","), []upgradestore.Key{key}, st)
	if err != nil {
		t.Fatalf("the code of 0.4.1 does not accept the page: %v", err)
	}
	if m.Version != "0.5.0" || len(signers) != 1 || len(names) == 0 {
		t.Errorf("%+v %v %v", m, names, signers)
	}
	got, _ := st.List("0.5.0", 18)
	t.Logf("0.4.1 staged %v", got)
	if len(got) == 0 {
		t.Error("nothing staged")
	}
}
`

func TestTheCodeOf041AcceptsThePageOf050(t *testing.T) {
	// KINGRES_COMPAT_041_TREE names an extracted copy of the tag (a folder with kingres/control-plane), for a machine whose git cannot read this checkout (a worktree made on
	// Windows and read from WSL); the test writes its driver into that folder, so give it a copy that is yours.
	tree := os.Getenv("KINGRES_COMPAT_041_TREE")
	if tree == "" {
		tree = extractTag(t)
	}
	// the stand-in page: PostgreSQL 18, Ubuntu and RHEL 9 platforms, main packages only (the manifest of 0.5.0), the parts and the legacy file
	r, err := upgradetest.NewRelease(upgradetest.Spec{Version: "0.5.0", MinFrom: "0.4.0", Platforms: []string{"deb-amd64", "el9-amd64"}, Parts: true, LegacyToo: true})
	if err != nil {
		t.Fatal(err)
	}
	assets := t.TempDir()
	if err := r.WriteDir(assets); err != nil {
		t.Fatal(err)
	}
	legacy, _ := os.ReadFile(filepath.Join(assets, "kingres-SHA256SUMS"))
	if n := strings.Count(string(legacy), "\n"); n != 3 || strings.Contains(string(legacy), "plpython") {
		t.Fatalf("the legacy file of the stand-in has %d lines: %s", n, legacy)
	}
	cp := filepath.Join(tree, "kingres", "control-plane")
	if err := os.WriteFile(filepath.Join(cp, "internal", "githubrel", "compat_test.go"), []byte(driver), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "test", "-count=1", "-v", "-run", "TestCompat050PageIsAcceptedBy041", "./internal/githubrel")
	cmd.Dir = cp
	cmd.Env = append(os.Environ(), "COMPAT_DIR="+assets, "COMPAT_KEY="+r.Key, "COMPAT_PLATFORMS=deb-amd64,el9-amd64", "GOFLAGS=-mod=readonly")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the 0.4.1 code failed on the page of 0.5.0:\n%s", out)
	}
	if !strings.Contains(string(out), "--- PASS: TestCompat050PageIsAcceptedBy041") {
		t.Fatalf("the test of the tag did not run:\n%s", out)
	}
	t.Logf("%s", out)
}

// extractTag copies the files of the tag that the test needs out of git into a temporary folder.
//
// The archive is written to a file by git and read by archive/tar, with no external tar and no pipe: a tar that stops early (the
// GNU tar of Git for Windows cannot open a folder given as C:\...) left git blocked on a full pipe whose reading end this process
// still held, and the test hung until the timeout of go test instead of failing.
func extractTag(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on the PATH")
	}
	top, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Skip("not in a git checkout that this git can read (set KINGRES_COMPAT_041_TREE)")
	}
	repo := strings.TrimSpace(string(top))
	if err := exec.Command("git", "-C", repo, "rev-parse", "--verify", "--quiet", tag+"^{commit}").Run(); err != nil {
		t.Skipf("the tag %s is not in this checkout", tag)
	}
	archive := filepath.Join(t.TempDir(), "tag.tar")
	out, err := exec.Command("git", "-C", repo, "archive", "--format=tar", "-o", archive, tag, "kingres/control-plane/go.mod", "kingres/control-plane/go.sum",
		"kingres/control-plane/internal/githubrel", "kingres/control-plane/internal/upgradestore").CombinedOutput()
	if err != nil {
		t.Fatalf("git archive: %v\n%s", err, out)
	}
	tree := t.TempDir()
	if err := untar(archive, tree); err != nil {
		t.Fatal(err)
	}
	return tree
}

// untar unpacks the regular files and folders of a tar file below dir; a name that would leave dir is refused.
func untar(archive, dir string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading %s: %w", archive, err)
		}
		name := filepath.FromSlash(h.Name)
		if !filepath.IsLocal(name) {
			return fmt.Errorf("the archive names %q, outside the folder", h.Name)
		}
		p := filepath.Join(dir, name)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			w, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644) //nolint:gosec // a copy of source files for the test
			if err != nil {
				return err
			}
			_, cerr := io.Copy(w, tr) //nolint:gosec // the archive is made by git from this repository
			if err := errors.Join(cerr, w.Close()); err != nil {
				return err
			}
		}
	}
}
