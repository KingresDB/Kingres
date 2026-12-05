// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterupgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// KindFetch is the short task that brings the files of a release into the store of the manager leader and has every server verify them. It installs nothing (U5).
const (
	KindFetch      = "upgrade.fetch"
	SubjectFetchID = "upgrade-fetch"
)

// The names of the steps of upgrade.fetch. FROZEN like the step list of cluster.upgrade.
const (
	StepFetch    = "Fetch the files of the release"
	StepVerifyOn = "Verify on server "
)

// FetchInput is the input of upgrade.fetch.
type FetchInput struct {
	// Version is the version of the release (the tag says it; the signed manifest decides).
	Version string `json:"version"`
	// Major is the PostgreSQL major of the cluster.
	Major int `json:"major"`
	// Servers are the servers with the platform of each; the set of files of a server is read from the manifest by its platform.
	Servers []Server `json:"servers"`
	// Variant is VariantImage for a cluster whose servers run from the image: the fetch then brings the signed sums, the note and the manifest only (an image has no package files), the
	// servers need no platform, and there is no per-server verify.
	Variant string `json:"variant,omitempty"`
}

// Validate checks the input.
func (in FetchInput) Validate() error {
	if !ValidVersion(in.Version) {
		return fmt.Errorf("the version %q is not three numbers separated by dots", in.Version)
	}
	if in.Major != 18 && in.Major != 19 {
		return fmt.Errorf("the PostgreSQL major %d is not 18 or 19", in.Major)
	}
	if len(in.Servers) == 0 || len(in.Servers) > MaxServers {
		return fmt.Errorf("the fetch needs between 1 and %d servers", MaxServers)
	}
	seen := map[string]bool{}
	for _, s := range in.Servers {
		if in.Variant == VariantImage && s.ID != "" && !seen[s.ID] && s.Platform == "" {
			seen[s.ID] = true
			continue
		}
		if s.ID == "" || seen[s.ID] || s.Platform == "" {
			return fmt.Errorf("server %q is empty, listed twice, or has no platform", s.ID)
		}
		seen[s.ID] = true
	}
	return nil
}

// Fetcher is what the fetch asks of the control plane: bring the files into the store (the GitHub client, or the files that were uploaded: the source is the store's), and
// have the helper of a server verify the files of its platform's set. The real implementation joins internal/githubrel, internal/upgradestore and internal/helperclient.
type Fetcher interface {
	// Fetch fetches the release into the store, verified (signed sums, manifest, hashes) before anything is kept. It is idempotent: a release that is in the store and
	// verified is left alone.
	Fetch(ctx context.Context, in FetchInput) error
	// VerifyOn sends the files of the server's set to its helper over the internal API and has it verify them (nothing is installed).
	VerifyOn(ctx context.Context, in FetchInput, s Server) error
}

// FetchDefinition is the definition of upgrade.fetch: one step to fetch and one step for each server to verify.
func FetchDefinition(f Fetcher) task.Definition {
	return task.Definition{
		Kind: KindFetch,
		Dynamic: func(raw json.RawMessage) ([]task.Step, error) {
			var in FetchInput
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, fmt.Errorf("the input of the fetch is not valid: %w", err)
			}
			if err := in.Validate(); err != nil {
				return nil, err
			}
			steps := []task.Step{{Name: StepFetch, Run: func(ctx context.Context, _ *task.Env) error {
				if err := f.Fetch(ctx, in); err != nil {
					return fail(CodeFetchFailed, "%v", err)
				}
				return nil
			}}}
			if in.Variant == VariantImage {
				return steps, nil // an image has no files to verify on a server
			}
			for _, s := range in.Servers {
				s := s
				steps = append(steps, task.Step{Name: StepVerifyOn + s.ID, Run: func(ctx context.Context, _ *task.Env) error {
					if err := f.VerifyOn(ctx, in, s); err != nil {
						if he, ok := asHelper(err); ok && retryable[he.Code] {
							return task.Pause(fmt.Sprintf("the helper of server %s is %s. Resume the fetch when it is free.", s.ID, busyWords(he.Code)))
						}
						return fail(CodeFetchFailed, "server %s: %v", s.ID, err)
					}
					return nil
				}})
			}
			return steps, nil
		},
	}
}

// CodeFetchFailed is the code of a fetch that ended with an error.
const CodeFetchFailed = "upgrade_fetch_failed"

// ErrUnavailable is what the backend of a build that has none answers.
var ErrUnavailable = errors.New("the upgrade backend is not built into this server")

// Unavailable is the Cluster and Fetcher of a build that has no backend: the kinds are registered, so that the engine knows them and a task that exists can be read and
// ended, but every step says why it cannot run. The preflight is blocked, so the start is refused with a reason before anything is done.
type Unavailable struct{}

var (
	_ Cluster = Unavailable{}
	_ Fetcher = Unavailable{}
)

func (Unavailable) Preflight(context.Context, Input) ([]Check, error) {
	return []Check{{ID: "P0", Status: CheckBlocked, Reason: ErrUnavailable.Error()}}, nil
}
func (Unavailable) RecordStart(context.Context, int64, Input) error { return ErrUnavailable }
func (Unavailable) Verify(context.Context, Server) error            { return ErrUnavailable }
func (Unavailable) RestorePoint(context.Context) error              { return ErrUnavailable }
func (Unavailable) SwitchRoutingOff(context.Context, Input) error   { return ErrUnavailable }
func (Unavailable) InstallStatus(context.Context, Server, string) (string, error) {
	return "", ErrUnavailable
}
func (Unavailable) MarkMixed(context.Context, string) error            { return ErrUnavailable }
func (Unavailable) Install(context.Context, Server, string) error      { return ErrUnavailable }
func (Unavailable) PauseRequested(context.Context) (bool, error)       { return false, nil }
func (Unavailable) ClearPauseRequest(context.Context) error            { return nil }
func (Unavailable) LeaderServer(context.Context) (string, error)       { return "", ErrUnavailable }
func (Unavailable) Observe(context.Context, Server) (Health, error)    { return Health{}, ErrUnavailable }
func (Unavailable) MigrateSystem(context.Context) (int, error)         { return 0, ErrUnavailable }
func (Unavailable) UpdateExtensions(context.Context, Input) error      { return ErrUnavailable }
func (Unavailable) RestoreRouting(context.Context) error               { return ErrUnavailable }
func (Unavailable) RestoreVisibility(context.Context) error            { return ErrUnavailable }
func (Unavailable) PrimariesDisplaced(context.Context) (bool, error)   { return false, ErrUnavailable }
func (Unavailable) RestorePrimaries(context.Context) error             { return ErrUnavailable }
func (Unavailable) FinalCheck(context.Context, Input) error            { return ErrUnavailable }
func (Unavailable) ClearMixed(context.Context) error                   { return ErrUnavailable }
func (Unavailable) CleanStore(context.Context) error                   { return ErrUnavailable }
func (Unavailable) Fetch(context.Context, FetchInput) error            { return ErrUnavailable }
func (Unavailable) VerifyOn(context.Context, FetchInput, Server) error { return ErrUnavailable }
