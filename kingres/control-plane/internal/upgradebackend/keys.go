// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradepeer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

// Keys is the upgradesvc.KeyHelper: it gives a key, or the statement that retires one, to the helper of every server, and reads the key sets back.
type Keys struct {
	Members Members
	Peers   upgradepeer.Remote
}

var _ upgradesvc.KeyHelper = Keys{}

// each runs f on every server at once and returns the servers that accepted and the first refusal of the others.
func (k Keys) each(ctx context.Context, f func(server string) error) (accepted []string, first error, err error) {
	members, err := k.Members.Servers(ctx)
	if err != nil {
		return nil, nil, err
	}
	errs := make([]error, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = f(m.ID)
		}()
	}
	wg.Wait()
	for i, e := range errs {
		switch {
		case e == nil:
			accepted = append(accepted, members[i].ID)
		case first == nil:
			first = fmt.Errorf("server %s: %w", members[i].ID, e)
		}
	}
	return accepted, first, nil
}

// Add gives the key to every helper. The key is added when at least one server accepted it; a server that did not is named in the error only when none did (the others are
// the administrator's to see in the list of keys, where each server shows its own state).
func (k Keys) Add(ctx context.Context, keyString string, endorsement []byte) error {
	ok, first, err := k.each(ctx, func(s string) error {
		_, err := k.Peers.AddKey(ctx, s, keyString, endorsement)
		return err
	})
	if err != nil {
		return err
	}
	if len(ok) == 0 {
		if first == nil {
			first = errors.New("the cluster has no server")
		}
		return first
	}
	return nil
}

// Retire gives the statement to every helper; the same rule as Add.
func (k Keys) Retire(ctx context.Context, fingerprint string, statement []byte) error {
	ok, first, err := k.each(ctx, func(s string) error {
		_, err := k.Peers.RetireKey(ctx, s, fingerprint, statement)
		return err
	})
	if err != nil {
		return err
	}
	if len(ok) == 0 {
		if first == nil {
			first = errors.New("the cluster has no server")
		}
		return first
	}
	return nil
}

// States reads the key set of every helper: for every fingerprint that any server lists, the state on each server that answered (absent where it is not listed).
func (k Keys) States(ctx context.Context) (map[string][]upgradesvc.KeyServer, error) {
	members, err := k.Members.Servers(ctx)
	if err != nil {
		return nil, err
	}
	type read struct {
		id    string
		known map[string]string
		ok    bool
	}
	reads := make([]read, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		reads[i].id = m.ID
		wg.Add(1)
		go func() {
			defer wg.Done()
			sctx, cancel := context.WithTimeout(ctx, StatusTimeout)
			defer cancel()
			st, err := k.Peers.Status(sctx, m.ID, nil, "")
			// a server of an image has no helper and answers the keys of the files of its image (ADR 0080); one with no valid key file does not answer
			if err != nil || (!st.HelperPresent && !(st.FromImage && len(st.Keys) > 0)) {
				return
			}
			// A helper that refused the status (a package of KingresDB is half installed, as it is for some seconds while a run installs on that server) told nothing about its keys: it
			// did not answer. Read as "absent" it would take the trust from the key in the middle of a run.
			if st.HelperPresent && st.HelperVersion == "" && len(st.Keys) == 0 {
				return
			}
			reads[i].ok, reads[i].known = true, map[string]string{}
			for _, ki := range st.Keys {
				state := "trusted"
				if ki.Retired {
					state = "retired"
				}
				reads[i].known[ki.Fingerprint] = state
			}
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, r := range reads {
		for fp := range r.known {
			seen[fp] = true
		}
	}
	out := map[string][]upgradesvc.KeyServer{}
	var fps []string
	for fp := range seen {
		fps = append(fps, fp)
	}
	sort.Strings(fps)
	for _, fp := range fps {
		for _, r := range reads {
			if !r.ok {
				continue
			}
			state, listed := r.known[fp]
			if !listed {
				state = "absent"
			}
			out[fp] = append(out[fp], upgradesvc.KeyServer{ServerID: r.id, State: state})
		}
	}
	return out, nil
}

// Cleaner removes, on every server, the releases that the leader's janitor would remove from its own store: the stores of the servers hold the files that the leader sent and
// nothing else asks them to go. It names the releases that stay (every known release that keep says is used) and each server removes the rest.
type Cleaner struct {
	Members Members
	Peers   upgradepeer.Remote
	Repo    upgradesvc.Repo
}

// Clean asks every server; a server that does not answer is skipped and named in the error, and the others are still cleaned.
func (c Cleaner) Clean(ctx context.Context, keep func(version string, major int) bool) error {
	major, err := c.Members.Major(ctx)
	if err != nil {
		return err
	}
	recs, err := c.Repo.Releases(ctx)
	if err != nil {
		return err
	}
	var stay []upgradepeer.ReleaseRef
	for _, r := range recs {
		if keep(r.Version, major) {
			stay = append(stay, upgradepeer.ReleaseRef{Version: r.Version, Major: major})
		}
	}
	_, first, err := (Keys{Members: c.Members, Peers: c.Peers}).each(ctx, func(s string) error {
		_, err := c.Peers.Clean(ctx, s, stay)
		return err
	})
	if err != nil {
		return err
	}
	return first
}

// Shipped reads the key strings that the servers of an image report from their key files (ADR 0083): the key string of every fingerprint, for the keys that every server that answered reports with
// the same string. A key that one server reports differently, or reports as retired, is left out. Servers that run from packages report no string.
func (k Keys) Shipped(ctx context.Context) (map[string]string, error) {
	members, err := k.Members.Servers(ctx)
	if err != nil {
		return nil, err
	}
	reads := make([][]helperclient.KeyInfo, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sctx, cancel := context.WithTimeout(ctx, StatusTimeout)
			defer cancel()
			if st, err := k.Peers.Status(sctx, m.ID, nil, ""); err == nil && st.FromImage && !st.HelperPresent {
				reads[i] = st.Keys
			}
		}()
	}
	wg.Wait()
	out := map[string]string{}
	bad := map[string]bool{}
	for _, keys := range reads {
		for _, ki := range keys {
			if ki.Retired || ki.KeyString == "" || (out[ki.Fingerprint] != "" && out[ki.Fingerprint] != ki.KeyString) {
				bad[ki.Fingerprint] = true
				continue
			}
			out[ki.Fingerprint] = ki.KeyString
		}
	}
	for fp := range bad {
		delete(out, fp)
	}
	return out, nil
}
