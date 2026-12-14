// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package githubrel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

// splitSums replaces the single signed sums of a release by the parts of 0.5.0 (the packages in kingres-SHA256SUMS-pg18-deb, the manifest in kingres-SHA256SUMS-manifest),
// signed with the key of the release; keepLegacy keeps the single file as well, as the page of a release of 0.5.0 does.
func splitSums(t *testing.T, g *fakeGitHub, r *release, keepLegacy bool, mod func(parts map[string]string)) {
	t.Helper()
	line := func(n string) string {
		h := sha256.Sum256(r.files[n])
		return fmt.Sprintf("%s  %s\n", hex.EncodeToString(h[:]), n)
	}
	parts := map[string]string{
		"kingres-SHA256SUMS-pg18-deb": line("kingres-jit_0.3.0+pg18-1_amd64.deb") + line("kingres_0.3.0+pg18-1_amd64.deb"),
		"kingres-SHA256SUMS-manifest": line("kingres-upgrade-0.3.0.json"),
	}
	if mod != nil {
		mod(parts)
	}
	if !keepLegacy {
		for _, n := range []string{"kingres-SHA256SUMS", "kingres-SHA256SUMS.note"} {
			delete(r.files, n)
			delete(r.rel.Assets, n)
		}
	}
	for n, text := range parts {
		for name, b := range map[string][]byte{n: []byte(text), n + ".note": sign([]byte(text), r.priv)} {
			r.files[name] = b
			g.files[name] = b
			r.rel.Assets[name] = Asset{Name: name, URL: g.srv.URL + "/dl/" + name, Size: int64(len(b))}
		}
	}
}

func TestFetchReadsTheSignedPartsOfARelease(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		g := newGitHub(t)
		r := makeRelease(t, g, nil)
		splitSums(t, g, r, legacy, nil)
		st := &upgradestore.Store{Root: t.TempDir()}
		m, names, signers, err := g.client().Fetch(context.Background(), r.rel, []string{"deb-amd64"}, []upgradestore.Key{r.key}, st)
		if err != nil {
			t.Fatalf("legacy too %v: %v", legacy, err)
		}
		if m.Version != "0.3.0" || len(names) != 2 || len(signers) != 1 || signers[0] != r.key.Fingerprint() {
			t.Errorf("%+v %v %v", m, names, signers)
		}
		got, _ := st.List("0.3.0", 18)
		// the parts and their notes are staged, the legacy single file is not (a page that has the parts is read through them)
		want := "kingres-SHA256SUMS-manifest,kingres-SHA256SUMS-manifest.note,kingres-SHA256SUMS-pg18-deb,kingres-SHA256SUMS-pg18-deb.note,kingres-jit_0.3.0+pg18-1_amd64.deb,kingres-upgrade-0.3.0.json,kingres_0.3.0+pg18-1_amd64.deb"
		if strings.Join(got, ",") != want {
			t.Errorf("legacy too %v: staged %v", legacy, got)
		}
		signed, err := st.ReadSigned("0.3.0", 18)
		if err != nil || len(signed) != 2 {
			t.Errorf("the store reads %d parts: %v", len(signed), err)
		}
	}
}

func TestFetchRefusesPartsThatDoNotFitOrDoNotVerify(t *testing.T) {
	cases := map[string]struct {
		mod  func(t *testing.T, g *fakeGitHub, r *release)
		want string
	}{
		"a file in two parts": {func(t *testing.T, g *fakeGitHub, r *release) {
			splitSums(t, g, r, false, func(p map[string]string) {
				p["kingres-SHA256SUMS-manifest"] += strings.SplitN(p["kingres-SHA256SUMS-pg18-deb"], "\n", 2)[0] + "\n"
			})
		}, "exactly one part"},
		"a note of another key": {func(t *testing.T, g *fakeGitHub, r *release) {
			splitSums(t, g, r, false, nil)
			other, _ := testKey(9)
			n := "kingres-SHA256SUMS-pg18-deb.note"
			b := sign(r.files["kingres-SHA256SUMS-pg18-deb"], other)
			r.files[n], g.files[n] = b, b
		}, "does not verify"},
		"a note over other text": {func(t *testing.T, g *fakeGitHub, r *release) {
			splitSums(t, g, r, false, nil)
			n := "kingres-SHA256SUMS-manifest.note"
			b := sign(r.files["kingres-SHA256SUMS-pg18-deb"], r.priv)
			r.files[n], g.files[n] = b, b
		}, "does not verify"},
		"a part without its note": {func(t *testing.T, g *fakeGitHub, r *release) {
			splitSums(t, g, r, false, nil)
			delete(r.rel.Assets, "kingres-SHA256SUMS-manifest.note")
		}, "no note"},
		"a manifest that no part lists": {func(t *testing.T, g *fakeGitHub, r *release) {
			splitSums(t, g, r, false, func(p map[string]string) { delete(p, "kingres-SHA256SUMS-manifest") })
		}, "do not list the manifest"},
	}
	for name, c := range cases {
		g := newGitHub(t)
		r := makeRelease(t, g, nil)
		c.mod(t, g, r)
		st := &upgradestore.Store{Root: t.TempDir()}
		_, _, _, err := g.client().Fetch(context.Background(), r.rel, []string{"deb-amd64"}, []upgradestore.Key{r.key}, st)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
		if got, _ := st.List("0.3.0", 18); len(got) != 0 {
			t.Errorf("%s: staged %v", name, got)
		}
	}
}
