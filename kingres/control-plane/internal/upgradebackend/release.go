// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradepeer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

// Release is a release as the store of the leader holds it: the signed sums, their note, the manifest, and what they say once checked.
type Release struct {
	Version string
	Major   int
	// Parts are the signed sums files of the release as the store holds them: the single kingres-SHA256SUMS up to 0.4.1, or the parts of 0.5.0 and later.
	Parts    []upgradestore.Signed
	Raw      []byte // the manifest as it was signed
	Entries  []upgradestore.Entry
	Manifest upgradestore.Manifest
	// Signers are the fingerprints of the trusted keys that signed the sums.
	Signers []string
}

func readSmall(st *upgradestore.Store, version string, major int, name string, max int64) ([]byte, error) {
	f, err := st.Open(version, major, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s is larger than %d bytes", name, max)
	}
	return b, nil
}

// LoadRelease reads the three signed files of a release from the store and checks them: the note verifies with a trusted key, the sums list the manifest, and the manifest is the
// listed file, reads, and is of this version. It checks no package file (CheckFiles does).
func LoadRelease(st *upgradestore.Store, keys []upgradestore.Key, version string, major int) (Release, error) {
	r := Release{Version: version, Major: major}
	parts, err := st.ReadSigned(version, major)
	if err != nil {
		return r, fmt.Errorf("the signed sums of %s are not in the store: %w", version, err)
	}
	set, err := upgradestore.VerifySet(parts, keys)
	if err != nil {
		return r, fmt.Errorf("the signed sums of %s do not verify (this server knows %d trusted release keys): %w", version, len(keys), err)
	}
	r.Parts, r.Signers, r.Entries = set.Parts, set.Signers, set.Entries
	if r.Raw, err = readSmall(st, version, major, upgradestore.ManifestName(version), upgradestore.MaxManifest); err != nil {
		return r, fmt.Errorf("the manifest of %s is not in the store: %w", version, err)
	}
	if r.Manifest, err = upgradestore.CheckManifest(r.Entries, version, r.Raw); err != nil {
		return r, err
	}
	return r, nil
}

// SignedFiles are the names of the signed sums files of the release and of their notes.
func (r Release) SignedFiles() []string {
	var out []string
	for _, p := range r.Parts {
		out = append(out, p.Name, upgradestore.NoteOf(p.Name))
	}
	return out
}

// CheckFiles verifies the named package files of the release in the store against the signed sums: each is listed, present, and has the listed hash.
func (r Release) CheckFiles(st *upgradestore.Store, names []string) error {
	for _, n := range names {
		e, ok := upgradestore.Find(r.Entries, n)
		if !ok {
			return fmt.Errorf("%s is not in the signed sums of %s", n, r.Version)
		}
		if err := st.Verify(r.Version, r.Major, n, e.Hash); err != nil {
			if errors.Is(err, upgradestore.ErrHash) {
				return fmt.Errorf("%s in the store is not the file that the signed sums list", n)
			}
			return fmt.Errorf("%s is not in the store: %w", n, err)
		}
	}
	return nil
}

// SetFor is the set of files that the helper of a server of the platform installs: the main package and the optional packages that are installed on the server (the helper
// refuses a set whose optional packages are not exactly the installed ones). An installed part that the release has no package for is an error that names it.
func SetFor(m upgradestore.Manifest, major int, platform string, parts []string) ([]string, error) {
	all, err := m.Files(major, platform)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, p := range parts {
		want[p] = true
	}
	out := []string{all[0]}
	have := map[string]bool{}
	for _, f := range all[1:] {
		if p := upgradepeer.PartOfFile(f); want[p] {
			out = append(out, f)
			have[p] = true
		}
	}
	var missing []string
	for _, p := range parts {
		if !have[p] {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("the release has no package for %s, which is installed: remove it by hand first, or stay on the old release", strings.Join(missing, ", "))
	}
	return out, nil
}

func hashOfStored(st *upgradestore.Store, version string, major int, name string) ([sha256.Size]byte, int64, error) {
	var sum [sha256.Size]byte
	f, err := st.Open(version, major, name)
	if err != nil {
		return sum, 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return sum, 0, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return sum, 0, err
	}
	copy(sum[:], h.Sum(nil))
	return sum, fi.Size(), nil
}

func sizeOfStored(st *upgradestore.Store, version string, major int, name string) (struct{}, int64, error) {
	f, err := st.Open(version, major, name)
	if err != nil {
		return struct{}{}, 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return struct{}{}, 0, err
	}
	return struct{}{}, fi.Size(), nil
}

// Distribute makes sure that the server has the named files of the release and the signed files that the helper reads with them: it asks which are in the store of the server
// and sends the others (a file that is there is not sent again: its transfer would be for nothing). A file in the store of the leader that is not the signed one is never sent.
func Distribute(ctx context.Context, st *upgradestore.Store, peers upgradepeer.Remote, rel Release, server string, names []string, replace bool) error {
	status, err := peers.Status(ctx, server, &upgradepeer.ReleaseRef{Version: rel.Version, Major: rel.Major}, "")
	if err != nil {
		return fmt.Errorf("server %s does not answer: %w", server, err)
	}
	have := map[string]bool{}
	for _, n := range status.Files {
		have[n] = true
	}
	signed := rel.SignedFiles()
	all := append(append([]string{}, names...), upgradestore.ManifestName(rel.Version))
	if err := rel.CheckFiles(st, all); err != nil {
		return err
	}
	all = append(all, signed...)
	for _, n := range all {
		if have[n] && !replace {
			continue
		}
		sum, size, err := hashOfStored(st, rel.Version, rel.Major, n)
		if err != nil {
			return fmt.Errorf("%s is not in the store: %w", n, err)
		}
		file, err := st.Open(rel.Version, rel.Major, n)
		if err != nil {
			return err
		}
		_, err = peers.Receive(ctx, server, internalapi.UpgradeFrame{Version: rel.Version, Major: rel.Major, Name: n, Size: size, SHA256: hex.EncodeToString(sum[:]), Replace: replace}, file)
		_ = file.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// DistributeAndVerify sends the server what it lacks and has its helper verify the set. A file that the helper finds damaged (E_HASH: a leftover of a failed copy, a disk fault)
// is sent again with the order to replace it, once, and the set is verified again; a second refusal is the answer.
func DistributeAndVerify(ctx context.Context, st *upgradestore.Store, peers upgradepeer.Remote, rel Release, server string, names []string) error {
	req := upgradepeer.SetRequest{ReleaseRef: upgradepeer.ReleaseRef{Version: rel.Version, Major: rel.Major}, Names: names, Check: true}
	if err := Distribute(ctx, st, peers, rel, server, names, false); err != nil {
		return err
	}
	_, err := peers.Verify(ctx, server, req)
	var he *helperclient.Error
	if !errors.As(err, &he) || he.Code != helperclient.CodeHash {
		return err
	}
	if err := Distribute(ctx, st, peers, rel, server, names, true); err != nil {
		return err
	}
	_, err = peers.Verify(ctx, server, req)
	return err
}
