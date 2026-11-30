// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Tick is one pass of the job that the manager leader runs every minute or so (the caller owns the timer and the leadership): the scheduled check for a newer release, the
// fetch of what it found when the setting asks for it, and the janitor of the store and of the uploads. It returns what it did, for the log. Nothing here installs anything.
//
// The check runs only when it is enabled and the interval has passed since the last one; a failure of GitHub is not an error of the job (it is the answer of the check, and the
// next pass asks again after the interval, not at once). The fetch runs for the newest known release that is not stored, and only when fetchEnabled is on and no fetch and
// no run is unfinished. The janitor keeps every release while the cluster is mixed, and the releases that an unfinished fetch or run names.
func (s *Service) Tick(ctx context.Context) ([]string, error) {
	var did []string
	set, checked, _, err := s.Repo.Settings(ctx)
	if err != nil {
		return nil, err
	}
	if set.CheckEnabled && (checked == nil || s.now().Sub(*checked) >= time.Duration(set.CheckIntervalSeconds)*time.Second) {
		if _, err := s.Check(ctx); err != nil {
			did = append(did, "check failed: "+cut(err.Error(), 120))
			// the time of the attempt counts: the next try is after the interval
			_ = s.Repo.MarkChecked(ctx, s.now(), "")
		} else {
			did = append(did, "checked")
		}
	}
	if set.FetchEnabled {
		if v, ok, err := s.nextToFetch(ctx); err != nil {
			return did, err
		} else if ok {
			if _, err := s.Fetch(ctx, v, "system"); err != nil {
				did = append(did, "fetch of "+v+" not started: "+cut(err.Error(), 120))
			} else {
				did = append(did, "fetching "+v)
			}
		}
	}
	keep, err := s.keeper(ctx)
	if err != nil {
		return did, err
	}
	if removed, err := s.Store.Janitor(keep); err != nil {
		return did, err
	} else if len(removed) > 0 {
		did = append(did, fmt.Sprintf("removed %d release directories", len(removed)))
	}
	if s.Clean != nil {
		if err := s.Clean(ctx, keep); err != nil {
			did = append(did, "the stores of the other servers were not all cleaned: "+cut(err.Error(), 120))
		}
	}
	if n := s.Uploads.Janitor(); n > 0 {
		did = append(did, fmt.Sprintf("removed %d uploads that received nothing", n))
	}
	return did, nil
}

// nextToFetch is the newest release that is known and not stored, when no fetch and no run is unfinished.
func (s *Service) nextToFetch(ctx context.Context) (string, bool, error) {
	for _, kind := range []string{clusterupgrade.KindFetch, clusterupgrade.Kind} {
		if t, err := s.Tasks.Unfinished(ctx, kind); err != nil {
			return "", false, err
		} else if t != nil {
			return "", false, nil
		}
	}
	servers, err := s.Topo.Servers(ctx)
	if err != nil {
		return "", false, err
	}
	oldest := ""
	for _, x := range servers {
		if oldest == "" || versionLess(x.Version, oldest) {
			oldest = x.Version
		}
	}
	recs, err := s.Repo.Releases(ctx)
	if err != nil {
		return "", false, err
	}
	for _, r := range recs { // newest first
		if oldest != "" && versionLess(oldest, r.Version) && !r.Stored {
			return r.Version, true, nil
		}
		if r.Stored {
			return "", false, nil // the newest is there already
		}
	}
	return "", false, nil
}

// keeper says which releases the janitor must not remove: all of them while the cluster is mixed, and the version that an unfinished fetch or run names.
func (s *Service) keeper(ctx context.Context) (func(version string, major int) bool, error) {
	st, _, err := s.Repo.State(ctx)
	if err != nil {
		return nil, err
	}
	if st == "mixed" {
		return func(string, int) bool { return true }, nil
	}
	used := map[string]bool{}
	for _, kind := range []string{clusterupgrade.KindFetch, clusterupgrade.Kind} {
		t, err := s.Tasks.Unfinished(ctx, kind)
		if err != nil {
			return nil, err
		}
		if t != nil {
			used[versionOfTask(*t)] = true
		}
	}
	return func(version string, _ int) bool { return used[version] }, nil
}

func versionOfTask(t task.Task) string {
	var in struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(t.Input, &in)
	return in.Version
}
