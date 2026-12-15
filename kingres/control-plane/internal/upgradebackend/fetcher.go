// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/githubrel"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradepeer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

// GitHub is the client of the releases (githubrel.Client).
type GitHub interface {
	List(ctx context.Context, major int, oldest, etag string) ([]githubrel.Release, string, bool, error)
	Fetch(ctx context.Context, rel githubrel.Release, platforms []string, keys []upgradestore.Key, st *upgradestore.Store) (upgradestore.Manifest, []string, []string, error)
}

// Fetcher is the clusterupgrade.Fetcher: it brings the files of a release into the store of the leader, verified, and sends each server the files of its set.
type Fetcher struct {
	Repo   upgradesvc.Repo
	Store  *upgradestore.Store
	GitHub GitHub
	// Keys are the trusted release keys (the repository's, in state trusted).
	Keys  func(ctx context.Context) ([]upgradestore.Key, error)
	Peers upgradepeer.Remote
}

var _ clusterupgrade.Fetcher = (*Fetcher)(nil)

func (f *Fetcher) keys(ctx context.Context) ([]upgradestore.Key, error) {
	k, err := f.Keys(ctx)
	if err != nil {
		return nil, err
	}
	if len(k) == 0 {
		return nil, errors.New("no release key is trusted: the cluster has no key in state trusted (see the release keys of the Upgrade page; a key becomes trusted when every server lists it)")
	}
	return k, nil
}

func platformsOf(servers []clusterupgrade.Server) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range servers {
		if s.Platform == "" {
			continue // an image server has none: its release is the signed files only
		}
		if !seen[s.Platform] {
			seen[s.Platform] = true
			out = append(out, s.Platform)
		}
	}
	sort.Strings(out)
	return out
}

// Fetch brings the release into the store. A release that came from GitHub is downloaded (the client leaves a file that is stored and verified alone and removes only what it
// wrote when it fails); a release that was uploaded is already there, and is checked as a whole: the signed sums verify, the manifest is the listed one, and the files of every
// platform of the cluster are the listed ones. Either way the record of the release says stored and verified, with the keys that signed it, when this returns.
func (f *Fetcher) Fetch(ctx context.Context, in clusterupgrade.FetchInput) error {
	keys, err := f.keys(ctx)
	if err != nil {
		return err
	}
	defer f.Store.Hold(in.Version, in.Major)()
	rec := upgradesvc.ReleaseRec{Version: in.Version, Source: "github"}
	if recs, err := f.Repo.Releases(ctx); err == nil {
		for _, r := range recs {
			if r.Version == in.Version {
				rec = r
			}
		}
	}
	platforms := platformsOf(in.Servers)
	var signers []string
	if rec.Source == "upload" {
		rel, err := LoadRelease(f.Store, keys, in.Version, in.Major)
		if err != nil {
			return err
		}
		for _, p := range platforms {
			files, err := rel.Manifest.Files(in.Major, p)
			if err != nil {
				return err
			}
			if err := rel.CheckFiles(f.Store, files); err != nil {
				return err
			}
		}
		signers = rel.Signers
	} else {
		if f.GitHub == nil {
			return errors.New("this server cannot reach GitHub: upload the files of the release instead")
		}
		rels, _, _, err := f.GitHub.List(ctx, in.Major, "", "")
		if err != nil {
			return fmt.Errorf("GitHub cannot be reached: %w", err)
		}
		var found *githubrel.Release
		for i := range rels {
			if rels[i].Version == in.Version {
				found = &rels[i]
			}
		}
		if found == nil {
			return fmt.Errorf("GitHub does not list a release %s for PostgreSQL %d", in.Version, in.Major)
		}
		if _, _, signers, err = f.GitHub.Fetch(ctx, *found, platforms, keys, f.Store); err != nil {
			return err
		}
	}
	rec.Stored, rec.Verified = true, true
	if len(signers) > 0 {
		rec.SignedBy = signers[0]
	}
	return f.Repo.PutRelease(ctx, rec)
}

// VerifyOn sends the server the files of its set and the signed files, and has its helper verify them (nothing is installed). The set is the main package and the optional
// packages that the server has installed.
func (f *Fetcher) VerifyOn(ctx context.Context, in clusterupgrade.FetchInput, s clusterupgrade.Server) error {
	keys, err := f.keys(ctx)
	if err != nil {
		return err
	}
	defer f.Store.Hold(in.Version, in.Major)()
	rel, err := LoadRelease(f.Store, keys, in.Version, in.Major)
	if err != nil {
		return err
	}
	st, err := f.Peers.Status(ctx, s.ID, nil, "")
	if err != nil {
		return fmt.Errorf("server %s does not answer: %w", s.ID, err)
	}
	if st.Platform != "" && st.Platform != s.Platform {
		return fmt.Errorf("server %s is of platform %s, not %s", s.ID, st.Platform, s.Platform)
	}
	_, parts, _ := upgradepeer.Inventory(st.Installed)
	names, err := SetFor(rel.Manifest, in.Major, s.Platform, parts)
	if err != nil {
		return err
	}
	return DistributeAndVerify(ctx, f.Store, f.Peers, rel, s.ID, names)
}
