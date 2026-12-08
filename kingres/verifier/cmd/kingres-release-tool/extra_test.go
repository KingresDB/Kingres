// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/release"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/upgrade"
)

// newKey makes a key file in dir and returns its path, its key string and its fingerprint.
func newKey(t *testing.T, dir, name string) (path, vkey, fp string) {
	t.Helper()
	path = filepath.Join(dir, name)
	code, out, errs := do(t, "keygen", "--out", path)
	if code != 0 {
		t.Fatalf("%d %s", code, errs)
	}
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(l, "key string:  "); ok {
			vkey = v
		}
		if v, ok := strings.CutPrefix(l, "fingerprint: "); ok {
			fp = v
		}
	}
	return path, vkey, fp
}

func keyOfString(t *testing.T, s string) signednote.Key {
	t.Helper()
	k, err := release.ParseKey(s)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// writeShipped puts the files that a package ships for the given keys into dir.
func writeShipped(t *testing.T, dir string, vkeys ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, v := range vkeys {
		name, content := upgrade.ShippedKeyFile(keyOfString(t, v))
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// A rotation signs the sums with the old and the new key: either key verifies the note, and release verify (one key) believes it.
func TestSignWithSeveralKeys(t *testing.T) {
	dir := t.TempDir()
	k1, v1, _ := newKey(t, dir, "k1")
	k2, v2, _ := newKey(t, dir, "k2")
	a := filepath.Join(dir, "kingres-verify-linux-amd64")
	if err := os.WriteFile(a, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	sums, note := filepath.Join(dir, "SHA256SUMS"), filepath.Join(dir, "SHA256SUMS.note")
	if c, _, e := do(t, "sums", "--out", sums, a); c != 0 {
		t.Fatal(e)
	}
	if c, _, e := do(t, "sign", "--key-file", k1, "--key-file", k2, "--sums", sums, "--out", note); c != 0 {
		t.Fatal(e)
	}
	text, _ := os.ReadFile(sums)
	nb, _ := os.ReadFile(note)
	for _, v := range []string{v1, v2} {
		if err := release.VerifyNote(text, nb, keyOfString(t, v)); err != nil {
			t.Errorf("%v", err)
		}
	}
	if c, _, _ := do(t, "sign", "--key-file", k1, "--key-file", k1, "--sums", sums, "--out", filepath.Join(dir, "n2")); c == 0 {
		t.Error("the same key twice was accepted")
	}
	if c, _, _ := do(t, "sign", "--sums", sums, "--out", filepath.Join(dir, "n3")); c == 0 {
		t.Error("no key was accepted")
	}
}

// The statements that the tool makes are the statements that the helper's key store accepts: an endorsement by a trusted key adds the key, a retirement by another trusted
// key retires it. Each is refused for the wrong key.
func TestEndorsementAndRetirementAreAcceptedByTheHelperCode(t *testing.T) {
	dir := t.TempDir()
	signer, vSigner, fpSigner := newKey(t, dir, "signer")
	second, vSecond, fpSecond := newKey(t, dir, "second")
	_, vNext, fpNext := newKey(t, dir, "next")
	ship := filepath.Join(dir, "shipped")
	writeShipped(t, ship, vSigner, vSecond)
	endorsement := filepath.Join(dir, "next.endorsement")
	if c, _, e := do(t, "endorse", "--key-file", signer, "--key-string", vNext, "--out", endorsement); c != 0 {
		t.Fatal(e)
	}
	if c, _, _ := do(t, "endorse", "--key-file", signer, "--key-string", vNext, "--out", endorsement); c == 0 {
		t.Error("a statement was overwritten")
	}
	if c, _, _ := do(t, "endorse", "--key-file", signer, "--key-string", vSigner, "--out", filepath.Join(dir, "self")); c == 0 {
		t.Error("a key endorsed itself")
	}
	if c, _, _ := do(t, "endorse", "--key-file", signer, "--key-string", vNext, "--days", "401", "--out", filepath.Join(dir, "long")); c == 0 {
		t.Error("a statement of 401 days was made")
	}
	if c, _, _ := do(t, "endorse", "--key-file", signer, "--key-string", vNext, "--created", "yesterday", "--out", filepath.Join(dir, "bad")); c == 0 {
		t.Error("a bad date was accepted")
	}
	store := func() *upgrade.KeyStore {
		return &upgrade.KeyStore{ShippedDir: ship, AddedDir: t.TempDir(), SeenDir: t.TempDir(), CheckOwner: func(fs.FileInfo) error { return nil }, Now: time.Now}
	}
	note, _ := os.ReadFile(endorsement)
	s := store()
	info, err := s.AddEndorsed(vNext, note)
	if err != nil {
		t.Fatalf("the helper code refused the endorsement: %v", err)
	}
	if info.Fingerprint != fpNext {
		t.Errorf("fingerprint %s", info.Fingerprint)
	}
	// An endorsement of another key does not add this one.
	if _, err := store().AddEndorsed(vSecond+"", note); err == nil {
		t.Error("an endorsement of the key next added the key second")
	}
	// The retirement.
	retirement := filepath.Join(dir, "next.retired")
	if c, _, e := do(t, "retire", "--key-file", second, "--fingerprint", fpSigner, "--out", retirement); c != 0 {
		t.Fatal(e)
	}
	if c, _, _ := do(t, "retire", "--key-file", second, "--fingerprint", fpSecond, "--out", filepath.Join(dir, "r2")); c == 0 {
		t.Error("a key retired itself")
	}
	if c, _, _ := do(t, "retire", "--key-file", second, "--fingerprint", "ABC", "--out", filepath.Join(dir, "r3")); c == 0 {
		t.Error("a bad fingerprint was accepted")
	}
	rnote, _ := os.ReadFile(retirement)
	if err := store().RetireSigned(fpSigner, rnote); err != nil {
		t.Fatalf("the helper code refused the retirement: %v", err)
	}
	if err := store().RetireSigned(fpSecond, rnote); err == nil {
		t.Error("a retirement of the key signer retired the key second")
	}
}

func TestKeysCheck(t *testing.T) {
	dir := t.TempDir()
	k1, v1, fp1 := newKey(t, dir, "k1")
	k2, v2, _ := newKey(t, dir, "k2")
	ship := filepath.Join(dir, "release-keys")
	writeShipped(t, ship, v1)
	c, out, e := do(t, "keys-check", "--dir", ship, "--key-file", k1)
	if c != 0 || !strings.Contains(out, fp1+"  shipped") {
		t.Fatalf("%d %s %s", c, out, e)
	}
	if c, _, e := do(t, "keys-check", "--dir", ship, "--key-file", k1, "--key-file", k2); c == 0 || !strings.Contains(e, "not in") {
		t.Errorf("a signing key that no package ships: %d %s", c, e)
	}
	writeShipped(t, ship, v2)
	if c, _, e := do(t, "keys-check", "--dir", ship, "--key-file", k1, "--key-file", k2); c != 0 {
		t.Errorf("a rotation: %s", e)
	}
	// A retirement that the release ships: the retired key may not sign.
	name, content, err := upgrade.ShippedRetiredFile(fp1, "release 0.3.0 retires the old key", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ship, name), content, 0o644); err != nil {
		t.Fatal(err)
	}
	if c, _, e := do(t, "keys-check", "--dir", ship, "--key-file", k1); c == 0 || !strings.Contains(e, "retired") {
		t.Errorf("a retired signing key: %d %s", c, e)
	}
	if c, out, e := do(t, "keys-check", "--dir", ship, "--key-file", k2); c != 0 || !strings.Contains(out, fp1+"  retired") {
		t.Errorf("%d %s %s", c, out, e)
	}
	// A stray file, a file whose name is not the fingerprint, and a directory with no live key.
	if err := os.WriteFile(filepath.Join(ship, "README.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c, _, e := do(t, "keys-check", "--dir", ship); c == 0 || !strings.Contains(e, "README.txt") {
		t.Errorf("a stray file: %d %s", c, e)
	}
	_ = os.Remove(filepath.Join(ship, "README.txt"))
	bad := filepath.Join(dir, "bad")
	writeShipped(t, bad, v1)
	_ = os.Rename(filepath.Join(bad, fp1+".key"), filepath.Join(bad, strings.Repeat("0", 64)+".key"))
	if c, _, _ := do(t, "keys-check", "--dir", bad); c == 0 {
		t.Error("a key file under another name")
	}
	only := filepath.Join(dir, "only-retired")
	if err := os.MkdirAll(only, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(only, name), content, 0o644)
	if c, _, e := do(t, "keys-check", "--dir", only); c == 0 {
		t.Errorf("a directory with no live key: %s", e)
	}
	if c, _, _ := do(t, "keys-check", "--dir", filepath.Join(dir, "missing")); c == 0 {
		t.Error("a missing directory")
	}
}

const mIn = `{
  "min_from": "0.2.0",
  "packages": {"pg18": {"deb-amd64": {"system": ["libssl3"]}}},
  "extensions": {"kingres_shard": {"default_version": "0.12", "updates_from": "0.9"}},
  "routing_settings": ["kingres.shard_routing"],
  "conffile_changes": {"removed": [], "renamed": {}, "new_mandatory": []},
  "notes_url": "https://github.com/KingresDB/Kingres/releases/tag/kingres-0.3.0-pg18"
}`

var pkgNames = []string{
	"kingres_0.3.0+pg18-1_amd64.deb", "kingres-plpython_0.3.0+pg18-1_amd64.deb", "kingres_0.3.0+pg19-1_amd64.deb",
	"kingres-pg18-0.3.0-1.el9.x86_64.rpm", "kingres-pg19-0.3.0-1.el9.x86_64.rpm",
}

func writePkgs(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	for _, n := range pkgNames {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, []byte("package "+n), 0o644); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// The manifest is made from the files and the hand written part, is listed in the signed sums, and verifies against them.
// A signed list of image digests is not the sums of a release: manifest-verify refuses it even when it also lists the manifest and the packages, which would otherwise pass.
func TestManifestVerifyRefusesAListOfImageDigests(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.json")
	if err := os.WriteFile(in, []byte(mIn), 0o644); err != nil {
		t.Fatal(err)
	}
	pkgs := writePkgs(t, dir)
	out := filepath.Join(dir, upgrade.ManifestName("0.3.0"))
	args := append([]string{"manifest", "--in", in, "--out", out, "--version", "0.3.0", "--sysdb-version", "61", "--internal-version", "1", "--preload-changes", "false"}, pkgs...)
	if c, _, e := do(t, args...); c != 0 {
		t.Fatal(e)
	}
	sums := filepath.Join(dir, "SHA256SUMS")
	if c, _, e := do(t, append([]string{"sums", "--out", sums}, append(append([]string{}, pkgs...), out)...)...); c != 0 {
		t.Fatal(e)
	}
	if c, o, e := do(t, "manifest-verify", "--manifest", out, "--sums", sums); c != 0 || !strings.Contains(o, "manifest OK") {
		t.Fatalf("normal sums: %d %s %s", c, o, e)
	}
	normal, _ := os.ReadFile(sums)
	mk := sha256.Sum256([]byte(release.ImageDigestsMarkerText))
	list := filepath.Join(dir, "kingres-image-digests")
	if err := os.WriteFile(list, append([]byte(hex.EncodeToString(mk[:])+"  "+release.ImageDigestsMarker+"\n"), normal...), 0o644); err != nil {
		t.Fatal(err)
	}
	if c, _, e := do(t, "manifest-verify", "--manifest", out, "--sums", list); c == 0 || !strings.Contains(e, "registry digests") {
		t.Errorf("a digest list was taken for the sums: %d %s", c, e)
	}
}

func TestManifestBuildAndVerify(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.json")
	if err := os.WriteFile(in, []byte(mIn), 0o644); err != nil {
		t.Fatal(err)
	}
	pkgs := writePkgs(t, dir)
	out := filepath.Join(dir, upgrade.ManifestName("0.3.0"))
	args := append([]string{"manifest", "--in", in, "--out", out, "--version", "0.3.0", "--sysdb-version", "61", "--internal-version", "1", "--preload-changes", "false"}, pkgs...)
	if c, _, e := do(t, args...); c != 0 {
		t.Fatal(e)
	}
	raw, _ := os.ReadFile(out)
	m, err := upgrade.ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	deb := m.Packages["pg18"]["deb-amd64"]
	if deb.Main != "kingres_0.3.0+pg18-1_amd64.deb" || len(deb.Optional) != 1 || deb.System[0] != "libssl3" || m.Packages["pg19"]["el9-amd64"].Main == "" || m.SysdbVersion != 61 {
		t.Errorf("%+v", m)
	}
	// Again with the same input: the same bytes.
	out2 := filepath.Join(dir, "second", upgrade.ManifestName("0.3.0"))
	_ = os.MkdirAll(filepath.Dir(out2), 0o755)
	args[4] = out2
	if c, _, e := do(t, args...); c != 0 {
		t.Fatal(e)
	}
	raw2, _ := os.ReadFile(out2)
	if string(raw) != string(raw2) {
		t.Error("the manifest is not reproducible")
	}
	if c, _, _ := do(t, args...); c == 0 {
		t.Error("a manifest was overwritten")
	}

	// The sums list the manifest and the packages.
	files := append(append([]string{}, pkgs...), out)
	sums := filepath.Join(dir, "SHA256SUMS")
	if c, _, e := do(t, append([]string{"sums", "--out", sums}, files...)...); c != 0 {
		t.Fatal(e)
	}
	if c, o, e := do(t, "manifest-verify", "--manifest", out, "--sums", sums); c != 0 || !strings.Contains(o, "manifest OK") {
		t.Fatalf("%d %s %s", c, o, e)
	}
	// A manifest that is not the listed one, a sums file without it, a name that is not the version's.
	other := filepath.Join(dir, "other", upgrade.ManifestName("0.3.0"))
	_ = os.MkdirAll(filepath.Dir(other), 0o755)
	_ = os.WriteFile(other, append(raw, ' '), 0o644)
	if c, _, _ := do(t, "manifest-verify", "--manifest", other, "--sums", sums); c == 0 {
		t.Error("a manifest that the sums do not list by this content")
	}
	renamed := filepath.Join(dir, "kingres-upgrade-0.3.1.json")
	_ = os.WriteFile(renamed, raw, 0o644)
	if c, _, e := do(t, "manifest-verify", "--manifest", renamed, "--sums", sums); c == 0 || !strings.Contains(e, "named") {
		t.Errorf("a manifest under the name of another version: %d %s", c, e)
	}
	noManifest := filepath.Join(dir, "SUMS2")
	if c, _, e := do(t, append([]string{"sums", "--out", noManifest}, pkgs...)...); c != 0 {
		t.Fatal(e)
	}
	if c, _, _ := do(t, "manifest-verify", "--manifest", out, "--sums", noManifest); c == 0 {
		t.Error("sums without the manifest")
	}
}

func TestManifestRefusesWhatItCannotFill(t *testing.T) {
	dir := t.TempDir()
	pkgs := writePkgs(t, dir)
	base := []string{"--version", "0.3.0", "--sysdb-version", "61", "--internal-version", "1", "--preload-changes", "true"}
	try := func(name, in string, extra ...string) {
		t.Helper()
		f := filepath.Join(dir, name+".json")
		if err := os.WriteFile(f, []byte(in), 0o644); err != nil {
			t.Fatal(err)
		}
		args := append([]string{"manifest", "--in", f, "--out", filepath.Join(dir, name+".out")}, base...)
		args = append(args, extra...)
		if c, _, _ := do(t, args...); c == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
	try("says-version", strings.Replace(mIn, `"min_from"`, `"version": "0.3.0", "min_from"`, 1), pkgs...)
	try("says-files", strings.Replace(mIn, `"system": ["libssl3"]`, `"main": "kingres_0.3.0+pg18-1_amd64.deb"`, 1), pkgs...)
	try("unknown-member", strings.Replace(mIn, `"min_from"`, `"surprise": 1, "min_from"`, 1), pkgs...)
	try("system-without-files", strings.Replace(mIn, `"pg18": {"deb-amd64"`, `"pg19": {"fc45"`, 1), pkgs...)
	try("not-a-package", mIn, filepath.Join(dir, "notes.txt"))
	try("two-mains", mIn, append(append([]string{}, pkgs...), filepath.Join(dir, "kingres_0.3.0+pg18-2_amd64.deb"))...)
	try("no-files", mIn)
	try("old-version-file", mIn, filepath.Join(dir, "kingres_0.2.0+pg18-1_amd64.deb"))
	if c, _, _ := do(t, "manifest", "--in", filepath.Join(dir, "x"), "--out", filepath.Join(dir, "y"), "--version", "0.3.0", "--internal-version", "1", "--preload-changes", "maybe", pkgs[0]); c == 0 {
		t.Error("a preload flag that is not a boolean")
	}
}

func goFile(t *testing.T, dir, name, list string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	src := "package instance\n\n// the fixed head\nconst PreloadLibraries = \"" + list + "\"\n\nconst other = \"x\"\n"
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPreloadCheckAgainstThePreviousRelease(t *testing.T) {
	dir := t.TempDir()
	pkgs := writePkgs(t, dir)
	in := filepath.Join(dir, "in.json")
	_ = os.WriteFile(in, []byte(mIn), 0o644)
	mk := func(flag string) string {
		out := filepath.Join(dir, "m-"+flag+".json")
		if c, _, e := do(t, append([]string{"manifest", "--in", in, "--out", out, "--version", "0.3.0", "--sysdb-version", "61", "--internal-version", "1", "--preload-changes", flag}, pkgs...)...); c != 0 {
			t.Fatal(e)
		}
		return out
	}
	no, yes := mk("false"), mk("true")
	same := "kingres_shard,kingres_ledger,kingres_columnar,pg_stat_statements"
	for _, c := range []struct {
		name, old, cur, manifest string
		ok                       bool
		says                     string
	}{
		{"unchanged, manifest says no", same, same, no, true, "none"},
		{"unchanged, manifest says yes", same, same, yes, false, ""},
		{"added, manifest says yes", same, same + ",pg_cron", yes, true, "add"},
		{"added, manifest says no", same, same + ",pg_cron", no, false, ""},
		{"removed, manifest says yes", same + ",pg_cron", same, yes, true, "remove"},
		{"removed, manifest says no", same + ",pg_cron", same, no, false, ""},
		{"reordered, manifest says no", "a,b", "b,a", no, false, ""},
		{"reordered, manifest says yes", "a,b", "b,a", yes, true, "reordered"},
		{"both, manifest says yes", "a,b", "a,c", yes, true, "mixed"},
		{"both, manifest says no", "a,b", "a,c", no, false, ""},
	} {
		c0, o, e := do(t, "preload-check", "--manifest", c.manifest, "--old", goFile(t, dir, "old.go", c.old), "--new", goFile(t, dir, "new.go", c.cur))
		if (c0 == 0) != c.ok || (c.ok && !strings.Contains(o, "preload list: "+c.says)) {
			t.Errorf("%s: exit %d out %q err %q", c.name, c0, o, e)
		}
	}
	if c, _, e := do(t, "preload-check", "--manifest", no, "--old", filepath.Join(dir, "none.go"), "--new", goFile(t, dir, "n.go", same)); c == 0 {
		t.Errorf("a missing file: %s", e)
	}
	noConst := filepath.Join(dir, "empty.go")
	_ = os.WriteFile(noConst, []byte("package x\n"), 0o644)
	if c, _, e := do(t, "preload-check", "--manifest", no, "--old", noConst, "--new", noConst); c == 0 || !strings.Contains(e, "PreloadLibraries") {
		t.Errorf("a file without the constant: %d %s", c, e)
	}
}

// The real source file of the instance manager has the constant in the form the tool reads, and the tool reads the list the code has.
func TestThePreloadConstantOfTheTreeIsReadable(t *testing.T) {
	p := filepath.Join("..", "..", "..", "control-plane", "internal", "instance", "render.go")
	if _, err := os.Stat(p); err != nil {
		t.Skip("the control plane is not in this checkout")
	}
	list, err := preloadList(p)
	if err != nil || len(list) < 3 || list[0] != "kingres_shard" {
		t.Fatalf("%v %v", list, err)
	}
}

func TestFingerprintMatchesWhatThePublicationShows(t *testing.T) {
	dir := t.TempDir()
	kf, vkey, fp := newKey(t, dir, "k")
	priv, err := readKey(kf)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(keyOfString(t, vkey).Public)
	if fpOf(priv) != fp || hex.EncodeToString(sum[:]) != fp {
		t.Errorf("%s %s", fpOf(priv), fp)
	}
}

// A wrong default_version in the hand written part would be signed with the release: the tool compares it with the control files of the tree.
func TestManifestComparesTheDefaultVersionsWithTheControlFiles(t *testing.T) {
	dir := t.TempDir()
	pkgs := writePkgs(t, dir)
	contrib := filepath.Join(dir, "contrib")
	ctl := func(name, version string) {
		d := filepath.Join(contrib, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, name+".control"), []byte("comment = 'x'\ndefault_version = '"+version+"'\nrelocatable = false\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	in := filepath.Join(dir, "in.json")
	if err := os.WriteFile(in, []byte(mIn), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(out string) int {
		c, _, e := do(t, append([]string{"manifest", "--in", in, "--out", filepath.Join(dir, out), "--version", "0.3.0", "--sysdb-version", "61", "--internal-version", "1",
			"--preload-changes", "false", "--contrib", contrib}, pkgs...)...)
		if c != 0 {
			t.Log(e)
		}
		return c
	}
	if run("a.json") == 0 {
		t.Error("a kingres extension without a control file was accepted")
	}
	ctl("kingres_shard", "0.9")
	if run("b.json") == 0 {
		t.Error("a default_version that is not the one of the control file was accepted")
	}
	ctl("kingres_shard", "0.12")
	if c := run("c.json"); c != 0 {
		t.Errorf("the right version was refused: %d", c)
	}
}

// The values in the tree: upgrade-manifest.in.json and the control files of contrib agree.
func TestTheInputOfTheManifestMatchesTheTree(t *testing.T) {
	in := filepath.Join("..", "..", "..", "packaging", "release", "upgrade-manifest.in.json")
	contrib := filepath.Join("..", "..", "..", "..", "contrib")
	if _, err := os.Stat(contrib); err != nil {
		t.Skip("contrib is not in this checkout")
	}
	b, err := os.ReadFile(in)
	if err != nil {
		t.Fatal(err)
	}
	var m upgrade.Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if err := checkControlFiles(contrib, m.Extensions); err != nil {
		t.Error(err)
	}
}

// The packages of the Debian targets (ADR 0076) go under the platforms deb12-amd64 and deb13-amd64 next to deb-amd64 (Ubuntu), the hand written system packages of
// each platform are filled in, and the manifest that results is read back and found by the platform key of the node.
func TestManifestListsTheDebianTargets(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.json")
	hand := strings.Replace(mIn, `"packages": {"pg18": {"deb-amd64": {"system": ["libssl3"]}}}`,
		`"packages": {"pg18": {"deb-amd64": {"system": ["libssl3t64"]}, "deb12-amd64": {"system": ["libssl3"]}, "deb13-amd64": {"system": ["libssl3t64"]}}}`, 1)
	if err := os.WriteFile(in, []byte(hand), 0o644); err != nil {
		t.Fatal(err)
	}
	pkgs := writePkgs(t, dir)
	for _, n := range []string{"kingres_0.3.0+pg18-1+deb12_amd64.deb", "kingres_0.3.0+pg18-1+deb13_amd64.deb", "kingres_0.3.0+pg19-1+deb12_amd64.deb"} {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, []byte("package "+n), 0o644); err != nil {
			t.Fatal(err)
		}
		pkgs = append(pkgs, p)
	}
	out := filepath.Join(dir, upgrade.ManifestName("0.3.0"))
	args := append([]string{"manifest", "--in", in, "--out", out, "--version", "0.3.0", "--sysdb-version", "61", "--internal-version", "1", "--preload-changes", "false"}, pkgs...)
	if c, _, e := do(t, args...); c != 0 {
		t.Fatal(e)
	}
	raw, _ := os.ReadFile(out)
	m, err := upgrade.ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"pg18/deb-amd64":   "kingres_0.3.0+pg18-1_amd64.deb",
		"pg18/deb12-amd64": "kingres_0.3.0+pg18-1+deb12_amd64.deb",
		"pg18/deb13-amd64": "kingres_0.3.0+pg18-1+deb13_amd64.deb",
		"pg19/deb12-amd64": "kingres_0.3.0+pg19-1+deb12_amd64.deb",
	}
	for k, name := range want {
		major, plat, _ := strings.Cut(k, "/")
		if got := m.Packages[major][plat].Main; got != name {
			t.Errorf("%s: %q, want %q", k, got, name)
		}
	}
	if s := m.Packages["pg18"]["deb12-amd64"].System; len(s) != 1 || s[0] != "libssl3" {
		t.Errorf("system packages of deb12: %v", s)
	}
	if s := m.Packages["pg18"]["deb13-amd64"].System; len(s) != 1 || s[0] != "libssl3t64" {
		t.Errorf("system packages of deb13: %v", s)
	}
	// a platform with no file for the major is simply not there: pg19 has no deb13 package here
	if _, ok := m.Packages["pg19"]["deb13-amd64"]; ok {
		t.Error("a platform without a file was made up")
	}
}
