// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradepeer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

// Planner is the upgradesvc.Planner: it gathers the facts of the preflight from the servers, the helpers, the store and the cluster, and builds the inputs of the two tasks.
// The rules are upgradesvc.Evaluate's; this code only reads the facts and says which are missing.
type Planner struct {
	Repo    upgradesvc.Repo
	Store   *upgradestore.Store
	Members Members
	Obs     Observer
	Peers   upgradepeer.Remote
	Keys    func(ctx context.Context) ([]upgradestore.Key, error)
}

var _ upgradesvc.Planner = (*Planner)(nil)

// StatusTimeout is how long the status of one server is waited for (a variable so that tests can shorten it).
var StatusTimeout = 20 * time.Second

// serverRead is what one server answered.
type serverRead struct {
	m      Member
	status upgradepeer.StatusResult
	err    error
}

// readServers asks every server for its status at once.
func (p *Planner) readServers(ctx context.Context, ref *upgradepeer.ReleaseRef) ([]serverRead, error) {
	members, err := p.Members.Servers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]serverRead, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		out[i].m = m
		wg.Add(1)
		go func() {
			defer wg.Done()
			// one server whose helper does not answer must not hold up the page for every other: the status of a helper is a read of a few files
			sctx, cancel := context.WithTimeout(ctx, StatusTimeout)
			defer cancel()
			out[i].status, out[i].err = p.Peers.Status(sctx, m.ID, ref, "")
		}()
	}
	wg.Wait()
	return out, nil
}

func (p *Planner) keys(ctx context.Context) ([]upgradestore.Key, error) {
	if p.Keys == nil {
		return nil, nil
	}
	return p.Keys(ctx)
}

// Preflight gathers the facts and evaluates them. A fact that cannot be read is a blocked check that says so, never a silent pass: Evaluate sees the zero value of a server that
// did not answer, and P1 names it.
func (p *Planner) Preflight(ctx context.Context, version, driver string) (upgradesvc.Preflight, error) {
	f, err := p.Facts(ctx, version, driver)
	if err != nil {
		return upgradesvc.Preflight{}, err
	}
	return upgradesvc.Evaluate(f, version), nil
}

// Facts reads everything that the preflight evaluates.
func (p *Planner) Facts(ctx context.Context, version, driver string) (upgradesvc.Facts, error) {
	var f upgradesvc.Facts
	f.Driver = driver
	major, err := p.Members.Major(ctx)
	if err != nil {
		return f, err
	}
	f.Major = major
	keys, err := p.keys(ctx)
	if err != nil {
		return f, err
	}
	rel, relErr := LoadRelease(p.Store, keys, version, major)
	if relErr == nil {
		m := rel.Manifest
		f.Manifest = &m
		f.SignedByTrusted = len(rel.Signers) > 0
		f.FileSizes = map[string]int64{}
		for _, e := range rel.Entries {
			if _, size, err := sizeOfStored(p.Store, version, major, e.Name); err == nil {
				f.FileSizes[e.Name] = size
			}
		}
	}
	if recs, err := p.Repo.Releases(ctx); err == nil {
		for _, r := range recs {
			if r.Version == version {
				f.ReleaseVerified = r.Verified && relErr == nil
			}
		}
	}
	st, target, err := p.Repo.State(ctx)
	if err != nil {
		return f, err
	}
	f.State, f.StateTarget = st, target

	cf, err := p.Obs.Cluster(ctx)
	if err != nil {
		return f, fmt.Errorf("the state of the cluster cannot be read: %w", err)
	}
	f.Groups, f.FailoverRunning, f.LeaseLost = cf.Groups, cf.FailoverRunning, cf.LeaseLost
	f.ActiveTaskKinds, f.CheckClusterBad, f.CriticalAlerts, f.KeyOpRunning = cf.ActiveTaskKinds, cf.CheckClusterBad, cf.CriticalAlerts, cf.KeyOpRunning
	if oa, ok := upgradesvc.OpenAlertsFrom(ctx); ok {
		f.CriticalAlerts, f.AlertsPartial = max(f.CriticalAlerts, oa.Critical), oa.Partial
	}
	f.Extensions, f.Visibility = cf.Extensions, cf.Visibility
	f.InternalVersion, f.SysdbReadableMax = cf.InternalVersion, cf.SysdbReadableMax
	f.Unread = cf.Unread

	reads, err := p.readServers(ctx, &upgradepeer.ReleaseRef{Version: version, Major: major})
	if err != nil {
		return f, err
	}
	f.Variant = variantOf(reads)
	for _, r := range reads {
		f.Servers = append(f.Servers, p.serverFacts(ctx, r, rel, relErr == nil, major, version, cf.Servers[r.m.ID]))
	}
	return f, nil
}

// serverFacts turns the answers about one server into its facts. The dry run of the package manager is the helper's verify, which is asked only when every file of the set is in
// the store of the server (the call copies the files, so it is not made for nothing).
func (p *Planner) serverFacts(ctx context.Context, r serverRead, rel Release, haveRel bool, major int, version string, flags ServerFlags) upgradesvc.ServerFacts {
	s := upgradesvc.ServerFacts{ID: r.m.ID, Version: r.m.Version, ServiceRunning: flags.ServiceRunning, InstancesRunning: flags.InstancesRunning,
		StoppedOnPurpose: flags.StoppedOnPurpose, ConfigKeys: flags.ConfigKeys}
	if r.err != nil || !r.m.Reachable {
		return s // not reachable: P1 says it
	}
	s.Reachable = true
	st := r.status
	s.Platform, s.FromImage, s.HelperPresent, s.HelperVersion = st.Platform, st.FromImage, st.HelperPresent, st.HelperVersion
	s.Orchestrator, s.ImageRun = st.Orchestrator, st.ImageRun
	if len(s.ConfigKeys) == 0 {
		s.ConfigKeys = st.ConfigKeys
	}
	s.DiskFreeStore, s.DiskFreeOpt, s.DiskFreeData, s.DataBytes = st.Space.FreeStore, st.Space.FreeOpt, st.Space.FreeData, st.Space.DataBytes
	if v, parts, ok := upgradepeer.Inventory(st.Installed); ok {
		s.InstalledOptional = parts
		if s.Version == "" {
			s.Version = v
		}
	}
	if !haveRel || s.FromImage || !s.HelperPresent {
		return s
	}
	if s.Version == version {
		// it runs the target already (a run that stopped after it was installed): there is nothing to install on it, and the dry run of the set would say that it is not newer
		s.StoreVerified, s.DryRunOK = true, true
		return s
	}
	names, err := SetFor(rel.Manifest, major, s.Platform, s.InstalledOptional)
	if err != nil {
		s.DryRunReason = err.Error()
		return s
	}
	have := map[string]bool{}
	for _, n := range st.Files {
		have[n] = true
	}
	need := append(append(append([]string{}, names...), upgradestore.ManifestName(version)), rel.SignedFiles()...)
	for _, n := range need {
		if !have[n] {
			s.DryRunReason = "the files of its set are not on the server yet: fetch the release first"
			return s
		}
	}
	s.StoreVerified = true
	_, err = p.Peers.Verify(ctx, s.ID, upgradepeer.SetRequest{ReleaseRef: upgradepeer.ReleaseRef{Version: version, Major: major}, Names: names, Check: true})
	var he *helperclient.Error
	switch {
	case err == nil:
		s.DryRunOK = true
	case errors.As(err, &he):
		s.DryRunReason = he.Code + ": " + he.Message
		if he.Code == helperUnknownInstalled {
			s.UnknownInstalled = []string{he.Message}
		}
	default:
		s.DryRunReason = "the helper did not answer the verify: " + err.Error()
	}
	return s
}

// helperUnknownInstalled is the code of the helper for an installed package of the family that it does not upgrade.
const helperUnknownInstalled = "E_UNKNOWN_INSTALLED"

// BuildInput builds the input of the run: the target, the servers in the order of the run (the leader last), the set of files of each, the schema version of the release.
func (p *Planner) BuildInput(ctx context.Context, req upgradesvc.StartRequest) (clusterupgrade.Input, error) {
	var in clusterupgrade.Input
	major, err := p.Members.Major(ctx)
	if err != nil {
		return in, err
	}
	keys, err := p.keys(ctx)
	if err != nil {
		return in, err
	}
	rel, err := LoadRelease(p.Store, keys, req.Version, major)
	if err != nil {
		return in, err
	}
	reads, err := p.readServers(ctx, nil)
	if err != nil {
		return in, err
	}
	image := variantOf(reads) == upgradesvc.VariantImage
	for _, r := range reads {
		if r.err != nil || !r.m.Reachable {
			return in, fmt.Errorf("server %s does not answer: the run is built from what every server says of itself", r.m.ID)
		}
		if r.m.Version == req.Version {
			continue // the next run to the same target leaves out a server that runs it already
		}
		if image {
			in.Servers = append(in.Servers, clusterupgrade.Server{ID: r.m.ID}) // an image has no platform and no files
			continue
		}
		_, parts, _ := upgradepeer.Inventory(r.status.Installed)
		files, err := SetFor(rel.Manifest, major, r.status.Platform, parts)
		if err != nil {
			return in, fmt.Errorf("server %s: %w", r.m.ID, err)
		}
		in.Servers = append(in.Servers, clusterupgrade.Server{ID: r.m.ID, Platform: r.status.Platform, Files: files})
	}
	leader, err := p.Members.Leader(ctx)
	if err != nil {
		return in, err
	}
	in.Version = req.Version
	in.Servers = clusterupgrade.OrderServers(in.Servers, leader)
	in.SysdbVersion = rel.Manifest.SysdbVersion
	in.AcceptOutageGroups, in.AcceptVisibilityGap = req.AcceptOutageGroups, req.AcceptVisibilityGap
	if image {
		in.Variant, in.Driver, in.ApprovedBy, in.ImageDigest = clusterupgrade.VariantImage, req.Driver, req.ApprovedBy, req.ImageDigest
	}
	return in, in.Validate()
}

// FetchInput builds the input of upgrade.fetch: the servers with their platforms (the files of each are read from the manifest when the fetch has it).
func (p *Planner) FetchInput(ctx context.Context, version string) (clusterupgrade.FetchInput, error) {
	var in clusterupgrade.FetchInput
	major, err := p.Members.Major(ctx)
	if err != nil {
		return in, err
	}
	reads, err := p.readServers(ctx, nil)
	if err != nil {
		return in, err
	}
	image := variantOf(reads) == upgradesvc.VariantImage
	for _, r := range reads {
		if image && r.err == nil && r.m.Reachable {
			in.Servers = append(in.Servers, clusterupgrade.Server{ID: r.m.ID})
			continue
		}
		if r.err != nil || !r.m.Reachable || r.status.Platform == "" {
			return in, fmt.Errorf("server %s does not answer or has a platform that no release is built for", r.m.ID)
		}
		in.Servers = append(in.Servers, clusterupgrade.Server{ID: r.m.ID, Platform: r.status.Platform})
	}
	in.Version, in.Major = version, major
	if image {
		in.Variant = clusterupgrade.VariantImage
	}
	return in, in.Validate()
}

// Topology is the upgradesvc.Topology of the page: the servers with what their helpers say.
type Topology struct {
	Members Members
	Peers   upgradepeer.Remote
	Repo    upgradesvc.Repo
}

var _ upgradesvc.Topology = Topology{}

// Major is the PostgreSQL major of the cluster.
func (t Topology) Major(ctx context.Context) (int, error) { return t.Members.Major(ctx) }

// Servers lists the servers with the state of their helpers. A server that does not answer is listed with what is known of it, and without a helper.
func (t Topology) Servers(ctx context.Context) ([]upgradesvc.ServerInfo, error) {
	major, err := t.Members.Major(ctx)
	if err != nil {
		return nil, err
	}
	var ref *upgradepeer.ReleaseRef
	if recs, err := t.Repo.Releases(ctx); err == nil {
		for _, r := range recs { // newest first
			if r.Stored {
				ref = &upgradepeer.ReleaseRef{Version: r.Version, Major: major}
				break
			}
		}
	}
	pl := &Planner{Members: t.Members, Peers: t.Peers}
	reads, err := pl.readServers(ctx, ref)
	if err != nil {
		return nil, err
	}
	out := make([]upgradesvc.ServerInfo, 0, len(reads))
	for _, r := range reads {
		info := upgradesvc.ServerInfo{ID: r.m.ID, Name: r.m.Name, Version: r.m.Version}
		if r.err == nil {
			st := r.status
			info.Platform, info.HelperVersion, info.HelperPresent = st.Platform, st.HelperVersion, st.HelperPresent
			info.FromImage, info.Orchestrator, info.ImageRun = st.FromImage, st.Orchestrator, st.ImageRun
			info.Packages = packagesOf(st.Installed)
			info.StoreVerified = ref != nil && len(st.Files) > 0
			for _, k := range st.Keys {
				if !k.Retired {
					info.TrustedKeys = append(info.TrustedKeys, k.Fingerprint)
				}
			}
		}
		out = append(out, info)
	}
	return out, nil
}

func packagesOf(text string) []string {
	var out []string
	for _, it := range strings.Split(text, ";") {
		if it = strings.TrimSpace(it); it != "" {
			out = append(out, it)
		}
	}
	return out
}

// variantOf says what the servers that answered run from: "image" when every one of them runs from the container image, "packages" when none does, "mixed" otherwise. A server
// that does not answer is not counted (P1 blocks it); with no answer at all the variant is "packages", which is what the cluster of a build without images has.
func variantOf(reads []serverRead) string {
	img, pkg := 0, 0
	for _, r := range reads {
		if r.err != nil || !r.m.Reachable {
			continue
		}
		if r.status.FromImage {
			img++
		} else {
			pkg++
		}
	}
	switch {
	case img > 0 && pkg == 0:
		return upgradesvc.VariantImage
	case img > 0:
		return upgradesvc.VariantMixed
	}
	return upgradesvc.VariantPackages
}
