// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradetest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

// A synthetic release is a release as the control plane checks it: the note verifies with its own key and with no other, the manifest is the listed file and reads, and every
// package is listed.
func TestASyntheticReleaseIsOneThatTheControlPlaneAccepts(t *testing.T) {
	r, err := NewRelease(Spec{Optional: []string{"jit", "plpython"}, Platforms: []string{"deb-amd64", "el9-amd64"}})
	if err != nil {
		t.Fatal(err)
	}
	key, err := r.Trusted()
	if err != nil {
		t.Fatal(err)
	}
	if key.Fingerprint() != r.Fingerprint {
		t.Errorf("fingerprint %s, key %s", r.Fingerprint, key.Fingerprint())
	}
	signers, err := upgradestore.VerifyNote(r.Files[SumsName], r.Files[NoteName], []upgradestore.Key{key})
	if err != nil || len(signers) != 1 || signers[0] != r.Fingerprint {
		t.Fatalf("%v %v", signers, err)
	}
	entries, err := upgradestore.ParseSums(r.Files[SumsName])
	if err != nil {
		t.Fatal(err)
	}
	m, err := upgradestore.CheckManifest(entries, "0.3.0", r.Files[upgradestore.ManifestName("0.3.0")])
	if err != nil {
		t.Fatal(err)
	}
	for plat, want := range r.Set {
		got, err := m.Files(18, plat)
		if err != nil || strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: %v %v, want %v", plat, got, err, want)
		}
		for _, n := range got {
			if _, ok := upgradestore.Find(entries, n); !ok {
				t.Errorf("%s is not in the sums", n)
			}
		}
	}
	if m.SysdbVersion != 61 || m.InternalVersion != "1" || len(m.RoutingSettings) != 5 || m.Extensions["kingres_shard"].DefaultVersion != "0.11" {
		t.Errorf("%+v", m)
	}
}

// The key is made for the run: two releases never share one, so a cluster that trusts one release does not trust another, and the project key is not involved.
func TestEveryReleaseHasItsOwnKey(t *testing.T) {
	a, _ := NewRelease(Spec{})
	b, _ := NewRelease(Spec{})
	if a.Key == b.Key || a.Fingerprint == b.Fingerprint {
		t.Fatal("two releases share a key")
	}
	other, _ := b.Trusted()
	if _, err := upgradestore.VerifyNote(a.Files[SumsName], a.Files[NoteName], []upgradestore.Key{other}); err == nil {
		t.Error("the note of one release verified with the key of another")
	}
	if strings.Contains(a.Key, "81ac03cf") {
		t.Error("the project key")
	}
}

// What a release can change, the spec changes, and the checks of the control plane see it.
func TestTheSpecChangesWhatTheReleaseChanges(t *testing.T) {
	r, err := NewRelease(Spec{Version: "0.4.0", Major: 19, InternalVersion: "2", PreloadChanges: true, SysdbVersion: 70, RemovedConfKeys: []string{"oldKey"}, NewMandatoryKeys: []string{"newKey"},
		RoutingSettings: []string{"kingres_shard.enable_routing"}, Extensions: map[string]string{"kingres_shard": "0.12", "kingres_ledger": "0.9"}})
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := upgradestore.ParseSums(r.Files[SumsName])
	m, err := upgradestore.CheckManifest(entries, "0.4.0", r.Files[upgradestore.ManifestName("0.4.0")])
	if err != nil {
		t.Fatal(err)
	}
	if m.InternalVersion != "2" || !m.PreloadChanges || m.SysdbVersion != 70 || len(m.ConffileChanges.Removed) != 1 || len(m.ConffileChanges.NewMandatory) != 1 ||
		len(m.RoutingSettings) != 1 || len(m.Extensions) != 2 {
		t.Errorf("%+v", m)
	}
	if _, err := m.Files(19, "deb-amd64"); err != nil {
		t.Error(err)
	}
	if got := PackageName("el9-amd64", "jit", "0.3.0", 18); got != "kingres-pg18-jit-0.3.0-1.el9.x86_64.rpm" {
		t.Errorf("%s", got)
	}
	if got := PackageName("deb-amd64", "", "0.3.0", 18); got != "kingres_0.3.0+pg18-1_amd64.deb" {
		t.Errorf("%s", got)
	}
}

// The free space that the helper and the server see can be set and cleared by a test.
func TestTheFreeSpaceFilesAreSetAndCleared(t *testing.T) {
	h := &Helper{FreeFile: t.TempDir() + "/free"}
	if err := h.SetFree(0); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(h.FreeFile); strings.TrimSpace(string(b)) != "0" {
		t.Errorf("%q", b)
	}
	if err := h.ClearFree(); err != nil || h.ClearFree() != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := SetServerFree(dir, 99); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dir + "/upgrade/free-bytes"); strings.TrimSpace(string(b)) != "99" {
		t.Errorf("%q", b)
	}
	if err := ClearServerFree(dir); err != nil || ClearServerFree(dir) != nil {
		t.Fatal(err)
	}
}

func TestAReleaseGoesIntoAStoreAndADirectory(t *testing.T) {
	r, _ := NewRelease(Spec{})
	st := &upgradestore.Store{Root: t.TempDir() + "/store"}
	if err := r.PutInStore(st); err != nil {
		t.Fatal(err)
	}
	if names, _ := st.List("0.3.0", 18); len(names) != len(r.Files) {
		t.Errorf("%v", names)
	}
	dir := t.TempDir()
	if err := r.WriteDir(dir); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != len(r.Files) {
		t.Errorf("%d files", len(ents))
	}
}

// The test binary of the helper, on a real socket with the real descriptor wire (Linux): the helper reports its state, verifies a set of files that the release signed, refuses a
// file that is not what the sums say, installs under a request key, and the stand-in shows the calls that it received and the packages that it holds; a rule makes an install
// fail and nothing changes. The binary is built from the verifier module of this tree.
func TestTheHelperAsATestBinaryOverTheRealWire(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the wire of the helper is the descriptor passing of Linux")
	}
	dir := t.TempDir()
	bin := helperBinary(t, dir)
	r, _ := NewRelease(Spec{})
	h, err := StartHelper(bin, dir+"/run", HelperOptions{Release: r, Installed: []Installed{{Name: "kingres", Version: "0.2.0+pg18-1"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop()
	main := r.Set["deb-amd64"][0]
	manifest := "kingres-upgrade-0.3.0.json"
	open := func(names ...string) []*os.File {
		var out []*os.File
		for _, n := range names {
			f, err := os.CreateTemp(dir, "f")
			if err != nil {
				t.Fatal(err)
			}
			_, _ = f.Write(r.Files[n])
			_, _ = f.Seek(0, 0)
			out = append(out, f)
		}
		return out
	}
	ctx := t.Context()
	st, err := h.Client.Status(ctx, "")
	if err != nil || !st.OK || !strings.Contains(st.Installed, "kingres 0.2.0") {
		t.Fatalf("status: %+v %v", st, err)
	}
	// the trusted key signed the sums: the set verifies and nothing is installed
	v, err := h.Client.Verify(ctx, []string{main, manifest}, open(main, manifest), r.Files[SumsName], r.Files[NoteName])
	if err != nil || len(v.SignedBy) != 1 || v.SignedBy[0] != r.Fingerprint {
		t.Fatalf("verify: %+v %v", v, err)
	}
	if got, _ := h.Installed(); len(got) != 1 || got[0].Version != "0.2.0+pg18-1" {
		t.Errorf("a verify changed the system: %v", got)
	}
	// a file that is not the signed one
	bad := open(main, manifest)
	_, _ = bad[0].WriteAt([]byte("tampered"), 0)
	var he *helperclient.Error
	if _, err := h.Client.Verify(ctx, []string{main, manifest}, bad, r.Files[SumsName], r.Files[NoteName]); !errors.As(err, &he) || he.Code != "E_HASH" {
		t.Errorf("a tampered file: %v", err)
	}
	// a rule makes the install fail: nothing changes
	if err := h.SetRules(Rule{Match: "--install", Mode: "fail", Times: 1, Output: "dpkg: error: out of space"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Client.Install(ctx, "upgrade-1-s0-test", []string{main}, open(main), r.Files[SumsName], r.Files[NoteName]); err == nil {
		t.Fatal("the install did not fail on demand")
	}
	if got, _ := h.Installed(); got[0].Version != "0.2.0+pg18-1" {
		t.Errorf("a failed install changed the system: %v", got)
	}
	// the same set under a new key installs, and the status of the key says done
	if _, err := h.Client.Install(ctx, "upgrade-1-s0-retry", []string{main}, open(main), r.Files[SumsName], r.Files[NoteName]); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.Installed(); got[0].Version != "0.3.0+pg18-1" {
		t.Errorf("%v", got)
	}
	if s, err := h.Client.Status(ctx, "upgrade-1-s0-retry"); err != nil || s.State != "done" {
		t.Errorf("%+v %v", s, err)
	}
	calls, _ := h.Calls()
	var installs, dry int
	for _, c := range calls {
		if len(c) > 1 && c[1] == "--install" {
			if contains(c, "--dry-run") {
				dry++
			} else {
				installs++
			}
		}
	}
	// the rule matched the dry run of the first install, which the helper makes before the real one: that install never began; the retry made both
	if installs != 1 || dry != 2 {
		t.Errorf("the stand-in saw %d installs and %d dry runs: %v", installs, dry, calls)
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// The statements of the project are made by the real release tool: a second key endorsed by the key of a release is accepted by the helper (key-add), a key that nobody
// endorsed or that the signer did not endorse is not.
func TestAnEndorsementMadeByTheReleaseToolIsAcceptedByTheHelper(t *testing.T) {
	tool := os.Getenv("KINGRES_RELEASE_TOOL")
	if tool == "" {
		vd, err := VerifierDir()
		if err != nil {
			t.Fatal(err)
		}
		tool = filepath.Join(t.TempDir(), "kingres-release-tool")
		if runtime.GOOS == "windows" {
			tool += ".exe"
		}
		cmd := exec.Command("go", "build", "-o", tool, "./cmd/kingres-release-tool")
		cmd.Dir = vd
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("the release tool cannot be built here: %v: %s", err, b)
		}
	}
	r, err := NewRelease(Spec{})
	if err != nil {
		t.Fatal(err)
	}
	next, _, _, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	note, err := StatementWithTool(tool, "endorse", r.Private, next, 30)
	if err != nil {
		t.Fatal(err)
	}
	if len(note) == 0 {
		t.Fatalf("the statement is empty")
	}
	if runtime.GOOS != "linux" {
		t.Skip("the wire of the helper is the descriptor passing of Linux")
	}
	stub := helperBinary(t, t.TempDir())
	sock, err := os.MkdirTemp("", "e") // a short path: the name of a socket is limited
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sock)
	h, err := StartHelper(stub, filepath.Join(sock, "h"), HelperOptions{Release: r, Installed: []Installed{{Name: "kingres", Version: "0.2.0+pg18-1"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop()
	if err := keyAdd(h, next, note); err != nil {
		t.Errorf("an endorsed key was refused: %v", err)
	}
	other, _, _, _ := NewKey()
	if err := keyAdd(h, other, note); err == nil {
		t.Errorf("a statement about another key was accepted")
	}
	if _, err := StatementWithTool(tool, "wipe", r.Private, next, 30); err == nil {
		t.Errorf("a statement that the tool does not make")
	}
}

func keyAdd(h *Helper, key string, note []byte) error {
	resp, err := h.Client.Do(context.Background(), helperclient.Request{Op: helperclient.OpKeyAdd, Key: key, Endorsement: note}, nil)
	if err != nil {
		return err
	}
	if resp.Code != helperclient.CodeOK {
		return fmt.Errorf("the helper answered %s", resp.Code)
	}
	return nil
}

// helperBinary is the test binary of the helper: the one that the rig of the cluster tests built (KINGRES_UPGRADE_STUB), or one that is built here when the go tool is there.
func helperBinary(t *testing.T, dir string) string {
	t.Helper()
	if p := os.Getenv("KINGRES_UPGRADE_STUB"); p != "" {
		return p
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("neither KINGRES_UPGRADE_STUB nor the go tool is available")
	}
	bin, err := BuildHelper(dir)
	if err != nil {
		t.Fatal(err)
	}
	return bin
}

// The package names of the Debian targets (ADR 0076) carry the suffix of the target; the Ubuntu name has none.
func TestPackageNameOfTheDebianTargets(t *testing.T) {
	for plat, want := range map[string]string{
		"deb-amd64":   "kingres_0.4.0+pg18-1_amd64.deb",
		"deb12-amd64": "kingres_0.4.0+pg18-1+deb12_amd64.deb",
		"deb13-amd64": "kingres_0.4.0+pg18-1+deb13_amd64.deb",
	} {
		if got := PackageName(plat, "", "0.4.0", 18); got != want {
			t.Errorf("%s: %s, want %s", plat, got, want)
		}
	}
	if got := PackageName("deb12-amd64", "jit", "0.4.0", 19); got != "kingres-jit_0.4.0+pg19-1+deb12_amd64.deb" {
		t.Errorf("%s", got)
	}
}
