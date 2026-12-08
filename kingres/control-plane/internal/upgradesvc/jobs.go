// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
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
	if err := s.reconcileStored(ctx); err != nil {
		return did, err
	}
	s.reconcileKeys(ctx)
	if set.CheckEnabled && !s.heldOff() && (checked == nil || s.now().Sub(*checked) >= time.Duration(set.CheckIntervalSeconds)*time.Second) {
		if _, err := s.Check(ctx); err != nil {
			did = append(did, "check failed: "+cut(err.Error(), 120))
			// the time of the attempt counts: the next try is after the interval
			_ = s.Repo.MarkChecked(ctx, s.now(), "")
		} else {
			did = append(did, "checked")
		}
	}
	if set.FetchEnabled && !s.heldOff() {
		if v, ok, err := s.nextToFetch(ctx); err != nil {
			return did, err
		} else if ok && s.fetchDue(v) {
			if _, err := s.Fetch(ctx, v, "system"); err != nil {
				did = append(did, "fetch of "+v+" not started: "+cut(err.Error(), 120))
			} else {
				did = append(did, "fetching "+v)
			}
		}
	}
	if err := s.reconcileStored(ctx); err != nil {
		return did, err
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
	for _, kind := range []string{clusterupgrade.KindFetch, clusterupgrade.Kind, clusterupgrade.KindImage} {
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
			s.fetchStored(r.Version)
			return "", false, nil // the newest is there already
		}
	}
	return "", false, nil
}

// storeMinAge is how long a release stays in the store after its last file was written, whatever else says.
const storeMinAge = 24 * time.Hour

// keeper says which releases the janitor must not remove: all of them while the cluster is mixed, and the version that an unfinished fetch or run names.
func (s *Service) keeper(ctx context.Context) (func(version string, major int) bool, error) {
	st, _, err := s.Repo.State(ctx)
	if err != nil {
		return nil, err
	}
	if st == "mixed" {
		return func(string, int) bool { return true }, nil
	}
	servers, err := s.Topo.Servers(ctx)
	if err != nil {
		return nil, err
	}
	oldest := ""
	for _, x := range servers {
		if oldest == "" || versionLess(x.Version, oldest) {
			oldest = x.Version
		}
	}
	used := map[string]bool{}
	for _, kind := range []string{clusterupgrade.KindFetch, clusterupgrade.Kind, clusterupgrade.KindImage} {
		t, err := s.Tasks.Unfinished(ctx, kind)
		if err != nil {
			return nil, err
		}
		if t != nil {
			used[versionOfTask(*t)] = true
		}
	}
	// A release that is newer than the oldest server is a release that the cluster can still be upgraded to: it stays until it is installed (then it is not newer any more) or
	// superseded. One that was written in the last day stays too (the half of an upload, or a fetch that has just ended). A server that cannot be read keeps everything.
	return func(version string, major int) bool {
		if used[version] || oldest == "" || versionLess(oldest, version) {
			return true
		}
		age, ok := s.Store.Age(version, major)
		return ok && age < storeMinAge
	}, nil
}

func versionOfTask(t task.Task) string {
	var in struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(t.Input, &in)
	return in.Version
}

// reconcileStored makes the record say what is on disk: a release that is marked stored and has no file in the store (the janitor of an older version, a disk that was
// replaced, a directory that was removed by hand) is marked not stored and not verified, so that the scheduled fetch brings it back and the page does not offer it.
func (s *Service) reconcileStored(ctx context.Context) error {
	major, err := s.Topo.Major(ctx)
	if err != nil {
		return err
	}
	recs, err := s.Repo.Releases(ctx)
	if err != nil {
		return err
	}
	for _, r := range recs {
		if !r.Stored {
			continue
		}
		if names, err := s.Store.List(r.Version, major); err == nil && len(names) == 0 {
			r.Stored, r.Verified = false, false
			if err := s.Repo.PutRelease(ctx, r); err != nil {
				return err
			}
		}
	}
	return nil
}

// The back-off of the scheduled jobs. GitHub allows 60 requests an hour without credentials, and a fetch that fails for a reason that stays (a release without a manifest, a server of
// a platform that no release is built for) would fail the same way every minute and make a task row each time. A refusal for the rate limit holds the jobs off until the time that
// GitHub names; a scheduled fetch of a version that is still not stored after an attempt waits twice as long as before, from ten minutes to six hours, and starts again from ten
// minutes when the release is stored.
type backoff struct {
	mu    sync.Mutex
	until time.Time
	fails map[string]int
	last  map[string]time.Time
}

const (
	fetchBackoffStart = 10 * time.Minute
	fetchBackoffMax   = 6 * time.Hour
)

func (s *Service) holdOff(until time.Time) {
	s.back.mu.Lock()
	defer s.back.mu.Unlock()
	if until.After(s.back.until) {
		s.back.until = until
	}
}

// heldOff says whether the scheduled jobs wait for the rate limit of GitHub.
func (s *Service) heldOff() bool {
	s.back.mu.Lock()
	defer s.back.mu.Unlock()
	return s.now().Before(s.back.until)
}

// fetchDue says whether a scheduled fetch of the version may start now, and notes the attempt when it may.
func (s *Service) fetchDue(version string) bool {
	s.back.mu.Lock()
	defer s.back.mu.Unlock()
	if s.back.fails == nil {
		s.back.fails, s.back.last = map[string]int{}, map[string]time.Time{}
	}
	if n := s.back.fails[version]; n > 0 {
		wait := fetchBackoffStart << (n - 1)
		if wait > fetchBackoffMax || wait <= 0 {
			wait = fetchBackoffMax
		}
		if s.now().Sub(s.back.last[version]) < wait {
			return false
		}
	}
	s.back.fails[version]++
	s.back.last[version] = s.now()
	return true
}

// fetchStored forgets the failures of a version that is stored.
func (s *Service) fetchStored(version string) {
	s.back.mu.Lock()
	defer s.back.mu.Unlock()
	delete(s.back.fails, version)
	delete(s.back.last, version)
}
