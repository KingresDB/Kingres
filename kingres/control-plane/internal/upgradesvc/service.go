// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/githubrel"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

// ServerInfo is what the topology says of a server for the Upgrade page.
type ServerInfo struct {
	ID, Name, Version, Platform string
	FromImage                   bool
	Orchestrator                string
	ImageRun                    bool
	Packages                    []string
	HelperVersion               string
	HelperPresent               bool
	StoreVerified               bool
	TrustedKeys                 []string
}

// Topology reads the servers of the cluster and what runs on them.
type Topology interface {
	Servers(ctx context.Context) ([]ServerInfo, error)
	// Major is the PostgreSQL major of the cluster.
	Major(ctx context.Context) (int, error)
}

// Tasks is the part of the task engine that the service uses.
type Tasks interface {
	Start(ctx context.Context, kind, subjectType, subjectID string, input any, actor string) (task.Task, error)
	Get(ctx context.Context, id int64) (task.Task, error)
	Resume(ctx context.Context, id int64) error
	Cancel(ctx context.Context, id int64) error
	// Unfinished returns the unfinished task of the kind, or nil.
	Unfinished(ctx context.Context, kind string) (*task.Task, error)
}

// ReleaseSource asks GitHub for the releases (githubrel.Client).
type ReleaseSource interface {
	List(ctx context.Context, major int, oldest, etag string) ([]githubrel.Release, string, bool, error)
}

// KeyHelper adds and retires a key on every server through the helpers. A key that no server accepted is an error; the answer says nothing else.
type KeyHelper interface {
	Add(ctx context.Context, keyString string, endorsement []byte) error
	Retire(ctx context.Context, fingerprint string, statement []byte) error
	// States returns the state of every key on every server, by fingerprint, from the helpers (absent keys are not listed).
	States(ctx context.Context) (map[string][]KeyServer, error)
}

// Planner is the cluster-reading part of a start: the checks of the preflight and the input of the task.
type Planner interface {
	// Preflight reads the facts and evaluates the checks; driver is DriverOperator for the start of an operator and DriverConsole for every other.
	Preflight(ctx context.Context, version, driver string) (Preflight, error)
	BuildInput(ctx context.Context, req StartRequest) (clusterupgrade.Input, error)
	// FetchInput builds the input of upgrade.fetch.
	FetchInput(ctx context.Context, version string) (clusterupgrade.FetchInput, error)
}

// Service is the service of the Upgrade tag.
type Service struct {
	Repo    Repo
	Topo    Topology
	Tasks   Tasks
	Source  ReleaseSource
	Keys    KeyHelper
	Planner Planner
	Uploads *Uploads
	Store   *upgradestore.Store
	Now     func() time.Time
	// Restore starts the restore of the preferred primaries (the task replication.restorePreferredPrimaries).
	Restore func(ctx context.Context, actor string) (task.Task, error)
	// Clean has the servers other than the one that runs the job remove the releases that keep says no unfinished task uses (nil: the stores of the other servers are not cleaned).
	Clean func(ctx context.Context, keep func(version string, major int) bool) error
	back  backoff
	// FinalCheck is the final check of the run, for a clear by hand: the servers that are left out are not asked (nil: no check, for tests).
	FinalCheck func(ctx context.Context, target string, left []string) error
	// RestoreRouting sets the recorded routing settings back and clears the record (nil: nothing is recorded, for tests).
	RestoreRouting func(ctx context.Context) error
}

var versionRE = regexp.MustCompile(`^(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})$`)
var fingerprintRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func fieldErr(detail, field, msg, code string) error {
	return problem.Validation(detail, problem.FieldError{Field: field, Message: msg, Code: code})
}

// ---- status

// Status is the state of the upgrade.
func (s *Service) Status(ctx context.Context) (Status, error) {
	st, target, err := s.Repo.State(ctx)
	if err != nil {
		return Status{}, err
	}
	servers, err := s.Topo.Servers(ctx)
	if err != nil {
		return Status{}, err
	}
	out := Status{State: st, TargetVersion: target, Servers: []ServerState{}, ImageRun: len(servers) > 0}
	oldest := ""
	for _, x := range servers {
		if oldest == "" || versionLess(x.Version, oldest) {
			oldest = x.Version
		}
		out.Servers = append(out.Servers, ServerState{ServerID: x.ID, Name: x.Name, Version: x.Version, Platform: x.Platform, Packages: nonNil(x.Packages),
			HelperVersion: x.HelperVersion, HelperPresent: x.HelperPresent, StoreVerified: x.StoreVerified, Keys: x.TrustedKeys,
			FromImage: x.FromImage, Orchestrator: x.Orchestrator})
		out.ImageRun = out.ImageRun && x.ImageRun
	}
	out.Method = ImageMethod(out.Servers)
	// Servers that run different versions are a mixed cluster whether or not a run recorded it (issue 91): the state says so, without a target (a recorded mixed state has one).
	if out.State != "mixed" {
		first := ""
		for _, x := range servers {
			if x.Version == "" {
				continue
			}
			if first == "" {
				first = x.Version
			} else if x.Version != first {
				out.State = "mixed"
				break
			}
		}
	}
	rels, err := s.Repo.Releases(ctx)
	if err != nil {
		return Status{}, err
	}
	for _, r := range rels {
		if oldest != "" && versionLess(oldest, r.Version) {
			rel := releaseOf(r)
			out.Available = &rel
			break
		}
	}
	if t, err := s.unfinishedRun(ctx); err == nil && t != nil {
		id := t.ID
		out.TaskID = &id
		out.PointOfNoReturn = strings.HasPrefix(t.Mark, "committed:") || t.Mark == task.MarkUnreadable
		out.Variant = VariantPackages
		if t.Kind == clusterupgrade.KindImage {
			out.Variant = VariantImage
			// the marker is read only from a run that goes on: a paused, failed or ended run has another detail (the guard of the design, section 4.2)
			if t.State == task.Running || t.State == task.Pending {
				if a, ok := clusterupgrade.ParseAwaiting(t.Detail); ok {
					out.Awaiting = &Awaiting{ServerID: a.Server, Since: a.Since}
				}
			}
		}
	}
	return out, nil
}

func nonNil(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

func releaseOf(r ReleaseRec) Release {
	return Release{Version: r.Version, Source: r.Source, PublishedAt: r.PublishedAt, Notes: r.Notes, Stored: r.Stored, Verified: r.Verified, SignedBy: r.SignedBy}
}

// ---- settings

// GetSettings returns the settings of the check.
func (s *Service) GetSettings(ctx context.Context) (Settings, error) {
	v, _, _, err := s.Repo.Settings(ctx)
	return v, err
}

// UpdateSettings replaces the settings. The interval is at least one hour and at most 30 days.
func (s *Service) UpdateSettings(ctx context.Context, v Settings) (Settings, error) {
	if v.CheckIntervalSeconds < 3600 || v.CheckIntervalSeconds > 2592000 {
		return Settings{}, fieldErr("The interval is between 3600 and 2592000 seconds.", "/checkIntervalSeconds", "out of range", "range")
	}
	if err := s.Repo.PutSettings(ctx, v); err != nil {
		return Settings{}, err
	}
	return v, nil
}

// ---- releases

// Releases lists the releases that were found or uploaded.
func (s *Service) Releases(ctx context.Context) (ReleaseList, error) {
	recs, err := s.Repo.Releases(ctx)
	if err != nil {
		return ReleaseList{}, err
	}
	_, checked, _, err := s.Repo.Settings(ctx)
	if err != nil {
		return ReleaseList{}, err
	}
	out := ReleaseList{Items: []Release{}, CheckedAt: checked}
	for _, r := range recs {
		out.Items = append(out.Items, releaseOf(r))
	}
	return out, nil
}

// Check asks GitHub now (whatever the setting says) and records what it found. 409 upgrade_check_unavailable when GitHub cannot be reached.
func (s *Service) Check(ctx context.Context) (ReleaseList, error) {
	major, err := s.Topo.Major(ctx)
	if err != nil {
		return ReleaseList{}, err
	}
	servers, err := s.Topo.Servers(ctx)
	if err != nil {
		return ReleaseList{}, err
	}
	oldest := ""
	for _, x := range servers {
		if oldest == "" || versionLess(x.Version, oldest) {
			oldest = x.Version
		}
	}
	// the ETag is not sent for "check now": the administrator asked for an answer
	rels, etag, _, err := s.Source.List(ctx, major, oldest, "")
	if err != nil {
		var rl *githubrel.RateLimitError
		if errors.As(err, &rl) {
			s.holdOff(rl.Until)
		}
		return ReleaseList{}, problem.New(problem.UpgradeCheckUnavailable, "GitHub cannot be reached from the manager leader ("+cut(err.Error(), 200)+"). Upload the files of the release instead.")
	}
	for _, r := range rels {
		old, _ := s.known(ctx, r.Version)
		src := "github"
		if old.Source != "" {
			src = old.Source // a release that was uploaded stays an upload: an air-gapped cluster cannot fetch it from GitHub
		}
		rec := ReleaseRec{Version: r.Version, Source: src, Notes: cut(r.Notes, 60000), Stored: old.Stored, Verified: old.Verified, SignedBy: old.SignedBy}
		if !r.PublishedAt.IsZero() {
			t := r.PublishedAt
			rec.PublishedAt = &t
		}
		if err := s.Repo.PutRelease(ctx, rec); err != nil {
			return ReleaseList{}, err
		}
	}
	if err := s.Repo.MarkChecked(ctx, s.now(), etag); err != nil {
		return ReleaseList{}, err
	}
	return s.Releases(ctx)
}

func (s *Service) known(ctx context.Context, version string) (ReleaseRec, bool) {
	recs, err := s.Repo.Releases(ctx)
	if err != nil {
		return ReleaseRec{}, false
	}
	for _, r := range recs {
		if r.Version == version {
			return r, true
		}
	}
	return ReleaseRec{}, false
}

// cut shortens s to at most n bytes, never in the middle of a character (PostgreSQL refuses invalid UTF-8, and the text would then never be saved).
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Fetch starts the task that fetches a release that is known.
func (s *Service) Fetch(ctx context.Context, version, actor string) (task.Task, error) {
	if !versionRE.MatchString(version) {
		return task.Task{}, fieldErr("The version is three numbers separated by dots.", "version", "not a version", "pattern")
	}
	if _, ok := s.known(ctx, version); !ok {
		return task.Task{}, problem.New(problem.NotFound, "No such release: ask GitHub with checkUpgrade, or upload its files.")
	}
	in, err := s.Planner.FetchInput(ctx, version)
	if err != nil {
		return task.Task{}, err
	}
	return s.Tasks.Start(ctx, clusterupgrade.KindFetch, clusterupgrade.SubjectType, clusterupgrade.SubjectFetchID, in, actor)
}

// ---- preflight and start

// Preflight runs the checks; it changes nothing.
func (s *Service) Preflight(ctx context.Context, version, driver string) (Preflight, error) {
	if driver == "" {
		driver = DriverConsole
	}
	if driver != DriverConsole && driver != DriverOperator {
		return Preflight{}, fieldErr("The driver is console or operator.", "/driver", "not a driver", "enum")
	}
	if !versionRE.MatchString(version) {
		return Preflight{}, fieldErr("The version is three numbers separated by dots.", "/version", "not a version", "pattern")
	}
	if _, ok := s.known(ctx, version); !ok {
		return Preflight{}, problem.New(problem.NotFound, "No such release: ask GitHub with checkUpgrade, or upload its files.")
	}
	p, err := s.Planner.Preflight(ctx, version, driver)
	if err != nil {
		return Preflight{}, err
	}
	p.Version = version
	p.Startable = true
	for _, c := range p.Checks {
		if c.Status == clusterupgrade.CheckBlocked {
			p.Startable = false
		}
	}
	return p, nil
}

// Start starts the run. The refusals, in order: the body (422), an unfinished run (409 upgrade_in_progress), a mixed cluster of another target (409
// cluster_upgrade_in_progress), a blocked check (409 upgrade_blocked).
func (s *Service) Start(ctx context.Context, req StartRequest, actor string) (task.Task, error) {
	var errs []problem.FieldError
	if !versionRE.MatchString(req.Version) {
		errs = append(errs, problem.FieldError{Field: "/version", Message: "not a version", Code: "pattern"})
	}
	if req.Confirm != req.Version {
		errs = append(errs, problem.FieldError{Field: "/confirm", Message: "must be the target version", Code: "mismatch"})
	}
	if !req.ConfirmBackup {
		errs = append(errs, problem.FieldError{Field: "/confirmBackup", Message: "must be true", Code: "required"})
	}
	errs = append(errs, driverErrors(req)...)
	if len(errs) > 0 {
		return task.Task{}, problem.Validation("The request does not say what it must.", errs...)
	}
	if t, err := s.unfinishedRun(ctx); err != nil {
		return task.Task{}, err
	} else if t != nil {
		return task.Task{}, problem.New(problem.UpgradeInProgress, fmt.Sprintf("The upgrade of task %d is unfinished: finish or cancel it first.", t.ID))
	}
	st, target, err := s.Repo.State(ctx)
	if err != nil {
		return task.Task{}, err
	}
	if st == "mixed" && target != req.Version {
		return task.Task{}, problem.New(problem.ClusterUpgradeInProgress, "The cluster is mixed after an upgrade to "+target+": finish that upgrade first.")
	}
	pf, err := s.Preflight(ctx, req.Version, req.Driver)
	if err != nil {
		return task.Task{}, err
	}
	if !pf.Startable {
		var why []string
		for _, c := range pf.Checks {
			if c.Status == clusterupgrade.CheckBlocked {
				why = append(why, c.ID+": "+c.Reason)
			}
		}
		return task.Task{}, problem.New(problem.UpgradeBlocked, "The preflight blocks the upgrade: "+strings.Join(why, "; "))
	}
	// What the administrator must accept in the start: the outage of a group without a synchronous standby (each by number), and the gap of atomic visibility.
	accepted := map[int64]bool{}
	for _, g := range req.AcceptOutageGroups {
		accepted[g] = true
	}
	var unaccepted []string
	for _, g := range pf.Groups {
		if !g.SynchronousStandby && !accepted[g.GroupID] {
			unaccepted = append(unaccepted, fmt.Sprint(g.GroupID))
		}
	}
	if len(unaccepted) > 0 {
		return task.Task{}, problem.New(problem.UpgradeBlocked, "Group(s) "+strings.Join(unaccepted, ", ")+" have no synchronous standby: their restart is an outage. Name them in acceptOutageGroups to accept it.")
	}
	if len(pf.VisibilityDatabases) > 0 && !req.AcceptVisibilityGap {
		return task.Task{}, problem.New(problem.UpgradeBlocked, "These databases use atomic visibility and run unprotected during the upgrade: "+strings.Join(pf.VisibilityDatabases, ", ")+". Set acceptVisibilityGap to accept it.")
	}
	in, err := s.Planner.BuildInput(ctx, req)
	if err != nil {
		return task.Task{}, err
	}
	// a request to pause that nobody consumed belongs to the run before: this run starts without it
	_ = s.Repo.ClearPause(ctx)
	kind := clusterupgrade.Kind
	if in.IsImage() {
		kind = clusterupgrade.KindImage
	}
	return s.Tasks.Start(ctx, kind, clusterupgrade.SubjectType, clusterupgrade.SubjectID, in, actor)
}

// run returns the task of an upgrade by id: another kind or another id is a 404.
func (s *Service) run(ctx context.Context, id int64) (task.Task, error) {
	t, err := s.Tasks.Get(ctx, id)
	if err != nil || !isRun(t) {
		return task.Task{}, problem.New(problem.NotFound, "No such upgrade run.")
	}
	return t, nil
}

// Pause asks for a pause at the next step boundary of a run that is going.
func (s *Service) Pause(ctx context.Context, id int64) (task.Task, error) {
	t, err := s.run(ctx, id)
	if err != nil {
		return t, err
	}
	if t.State != task.Running && t.State != task.Pending {
		return t, problem.New(problem.OperationInProgress, "The run is not going: only a run that is pending or running can be paused.")
	}
	if err := s.Repo.RequestPause(ctx); err != nil {
		return t, err
	}
	return s.Tasks.Get(ctx, id)
}

// Resume resumes a paused run.
func (s *Service) Resume(ctx context.Context, id int64) (task.Task, error) {
	t, err := s.run(ctx, id)
	if err != nil {
		return t, err
	}
	if t.State != task.Paused {
		return t, problem.New(problem.OperationInProgress, "The run is not paused.")
	}
	if err := s.Repo.ClearPause(ctx); err != nil {
		return t, err
	}
	if err := s.Tasks.Resume(ctx, id); err != nil {
		return t, err
	}
	return s.Tasks.Get(ctx, id)
}

// Cancel ends a run. The target version is typed again. Before the first install the run ends and the state stays none; after it the state stays mixed (nothing here
// changes it); after the point of no return the engine pauses the task with a note instead of ending it, and the cancel only records that.
func (s *Service) Cancel(ctx context.Context, id int64, confirm string) (task.Task, error) {
	t, err := s.run(ctx, id)
	if err != nil {
		return t, err
	}
	var in clusterupgrade.Input
	_ = jsonUnmarshal(t.Input, &in)
	version := in.Version
	if version == "" {
		_, version, _ = s.Repo.State(ctx)
	}
	if version == "" || confirm != version {
		return t, fieldErr("The target version must be typed.", "/confirm", "must be the target version of the run", "mismatch")
	}
	if t.State == task.Done || t.State == task.Failed {
		return t, problem.New(problem.OperationInProgress, "The run has ended.")
	}
	if err := s.Tasks.Cancel(ctx, id); err != nil {
		return t, err
	}
	_ = s.Repo.ClearPause(ctx)
	return s.Tasks.Get(ctx, id)
}

// Clear makes the state none again. Without force: every server must be at the target and the final check clean, which the control plane has when the state would be cleared
// by the run itself; this operation asks the planner's facts through Status (a server that is not at the target is 409 upgrade_not_consistent). With force: the typed target
// version and the names of the servers that are left out; each must be unreachable or gone, and every other server must be at the target.
func (s *Service) Clear(ctx context.Context, req ClearRequest) (Status, error) {
	st, target, err := s.Repo.State(ctx)
	if err != nil {
		return Status{}, err
	}
	if st != "mixed" {
		return s.Status(ctx)
	}
	// A run that is unfinished still has steps to do (the migration, the extensions): clearing the state under it would lift the exclusion while it goes on.
	if t, err := s.unfinishedRun(ctx); err != nil {
		return Status{}, err
	} else if t != nil {
		return Status{}, problem.New(problem.UpgradeInProgress, fmt.Sprintf("The upgrade of task %d is unfinished: let it finish or cancel it first.", t.ID))
	}
	servers, err := s.Topo.Servers(ctx)
	if err != nil {
		return Status{}, err
	}
	left := map[string]bool{}
	if req.Force {
		var errs []problem.FieldError
		if req.Confirm != target {
			errs = append(errs, problem.FieldError{Field: "/confirm", Message: "must be the target version", Code: "mismatch"})
		}
		if len(req.Servers) == 0 {
			errs = append(errs, problem.FieldError{Field: "/servers", Message: "name the servers that are left out", Code: "required"})
		}
		if len(errs) > 0 {
			return Status{}, problem.Validation("A forced clear names the target version and the servers that are left out.", errs...)
		}
		for _, n := range req.Servers {
			left[n] = true
		}
		// a server that answers is not left out: it is upgraded or the run is resumed
		for _, x := range servers {
			if left[x.ID] && x.Version != "" {
				return Status{}, problem.New(problem.UpgradeNotConsistent, "Server "+x.ID+" answers (it runs "+x.Version+"): only a server that is unreachable or no longer a member may be left out.")
			}
		}
	}
	var differ []string
	for _, x := range servers {
		if x.Version == target {
			continue
		}
		if !left[x.ID] {
			differ = append(differ, x.ID+" ("+x.Version+")")
		}
	}
	if len(differ) > 0 {
		sort.Strings(differ)
		return Status{}, problem.New(problem.UpgradeNotConsistent, "These servers do not run "+target+": "+strings.Join(differ, ", "))
	}
	if s.FinalCheck != nil {
		var skip []string
		for n := range left {
			skip = append(skip, n)
		}
		sort.Strings(skip)
		if err := s.FinalCheck(ctx, target, skip); err != nil {
			return Status{}, problem.New(problem.UpgradeNotConsistent, "The final check does not pass: "+cut(err.Error(), 400))
		}
	}
	if s.RestoreRouting != nil {
		if err := s.RestoreRouting(ctx); err != nil {
			return Status{}, problem.New(problem.UpgradeNotConsistent, "The routing settings cannot be set back: "+cut(err.Error(), 300))
		}
	}
	if err := s.Repo.ClearState(ctx); err != nil {
		return Status{}, err
	}
	_ = s.Repo.ClearPause(ctx)
	return s.Status(ctx)
}

// RestorePrimaries starts the restore of the preferred primaries.
func (s *Service) RestorePrimaries(ctx context.Context, actor string) (task.Task, error) {
	if s.Restore == nil {
		return task.Task{}, problem.New(problem.UnsupportedOp, "This server cannot restore the preferred primaries.")
	}
	return s.Restore(ctx, actor)
}

// ---- keys

// TrustedKeys are the release keys that the cluster trusts now. When a key is pending, the servers are asked first: every one of them may list it by now (it was just added, or a
// manager leader of an older version took the trust away while a server was being installed), and the pass of the job that would find it comes only once a minute.
func (s *Service) TrustedKeys(ctx context.Context) ([]upgradestore.Key, error) {
	recs, err := s.Repo.Keys(ctx)
	if err != nil {
		return nil, err
	}
	for _, k := range recs {
		if k.State == "pending" {
			s.reconcileKeys(ctx)
			if recs, err = s.Repo.Keys(ctx); err != nil {
				return nil, err
			}
			break
		}
	}
	var out []upgradestore.Key
	for _, k := range recs {
		if k.State != "trusted" {
			continue
		}
		pk, err := upgradestore.ParseKeyString(k.KeyString)
		if err == nil {
			out = append(out, pk)
		}
	}
	return out, nil
}

// reconcileKeys makes the state of each key what the servers say: trusted when every server lists it and none has retired it, pending until then (a trusted key stays so while a server only does not answer; see below) (a key that root added on the
// last server becomes trusted here, and one that a server lost goes back to pending). A key that was retired stays retired. With no answer from the helpers nothing changes.
func (s *Service) reconcileKeys(ctx context.Context) {
	if s.Keys == nil {
		return
	}
	states, err := s.Keys.States(ctx)
	if err != nil {
		return
	}
	servers, err := s.Topo.Servers(ctx)
	if err != nil {
		return
	}
	recs, err := s.Repo.Keys(ctx)
	if err != nil {
		return
	}
	for _, k := range recs {
		list := states[k.Fingerprint]
		if k.State == "retired" || len(list) == 0 {
			continue
		}
		all, noneAgainst := len(list) >= len(servers), true
		for _, ks := range list {
			if ks.State != "trusted" {
				all, noneAgainst = false, false
			}
		}
		// A key that is trusted is not taken back because a server did not answer (a pod that restarts during a run): only a server that says "absent" or "retired" does that. The
		// steps of a run read the trusted keys at every step, and a run must not fail for a restart. A key becomes trusted only when every server lists it.
		if k.State == "trusted" && noneAgainst {
			continue
		}
		want := "pending"
		if all {
			want = "trusted"
		}
		if want != k.State {
			_ = s.Repo.SetKeyState(ctx, k.Fingerprint, want)
		}
	}
	s.adoptShippedKeys(ctx, states, servers, recs)
}

// ShippedKeySource gives the key strings that the servers of an image report from the key files of their image (ADR 0083).
type ShippedKeySource interface {
	Shipped(ctx context.Context) (map[string]string, error)
}

// adoptShippedKeys records, as trusted, a key that every server lists as trusted from the files of its image and that the table does not know yet (not even as retired). The files of the
// image are the evidence, as the files of a helper are; without this the table of an image cluster stays empty and no release can be verified (issue 89). A key that is only in
// the table is still not trusted, and a key that one server lacks, or that any server retired, is not adopted.
func (s *Service) adoptShippedKeys(ctx context.Context, states map[string][]KeyServer, servers []ServerInfo, recs []KeyRec) {
	src, ok := s.Keys.(ShippedKeySource)
	if !ok || len(servers) == 0 {
		return
	}
	known := map[string]bool{}
	for _, r := range recs {
		known[r.Fingerprint] = true
	}
	shipped, err := src.Shipped(ctx)
	if err != nil {
		return
	}
	for fp, ks := range shipped {
		list := states[fp]
		if known[fp] || len(list) < len(servers) {
			continue
		}
		all := true
		for _, x := range list {
			all = all && x.State == "trusted"
		}
		if pk, err := upgradestore.ParseKeyString(ks); !all || err != nil || pk.Fingerprint() != fp {
			continue
		}
		_ = s.Repo.PutKey(ctx, KeyRec{Fingerprint: fp, KeyString: ks, AddedBy: "image", State: "trusted"})
	}
}

// ListKeys lists the keys with their state on every server, from the helpers.
func (s *Service) ListKeys(ctx context.Context) (KeyList, error) {
	s.reconcileKeys(ctx)
	recs, err := s.Repo.Keys(ctx)
	if err != nil {
		return KeyList{}, err
	}
	states := map[string][]KeyServer{}
	if s.Keys != nil {
		if m, err := s.Keys.States(ctx); err == nil {
			states = m
		}
	}
	out := KeyList{Items: []Key{}}
	for _, k := range recs {
		out.Items = append(out.Items, Key{Fingerprint: k.Fingerprint, State: k.State, Endorsed: k.Endorsed, Servers: states[k.Fingerprint]})
	}
	return out, nil
}

// AddKey adds a release key. With an endorsement every helper adds it (a statement of the project signed by a key the servers trust); without one the key is recorded as
// pending, and trusted by no server until root adds it on each. A key that was retired is 409 key_withdrawn.
func (s *Service) AddKey(ctx context.Context, keyString, endorsement, actor string) (Key, error) {
	k, err := upgradestore.ParseKeyString(keyString)
	if err != nil {
		return Key{}, fieldErr("The key is not a release key.", "/key", cut(err.Error(), 200), "pattern")
	}
	fp := k.Fingerprint()
	recs, err := s.Repo.Keys(ctx)
	if err != nil {
		return Key{}, err
	}
	for _, r := range recs {
		if r.Fingerprint == fp {
			if r.State == "retired" {
				return Key{}, problem.New(problem.KeyWithdrawn, "This key was retired and is not added again.")
			}
			return Key{}, problem.New(problem.Conflict, "The key is known already.")
		}
	}
	rec := KeyRec{Fingerprint: fp, KeyString: strings.TrimSpace(keyString), AddedBy: actor, State: "pending"}
	if strings.TrimSpace(endorsement) != "" {
		if s.Keys == nil {
			return Key{}, problem.New(problem.UnsupportedOp, "The helpers cannot be reached from this server.")
		}
		if err := s.Keys.Add(ctx, rec.KeyString, []byte(endorsement)); err != nil {
			var p *problem.Problem
			if errors.As(err, &p) {
				return Key{}, err
			}
			return Key{}, problem.New(problem.StatementInvalid, "No server accepted the endorsement: "+cut(err.Error(), 200))
		}
		// accepted by a server is not trusted by the cluster: trusted needs every server, which reconcileKeys finds out from the helpers (a fake without states trusts the answer)
		rec.State, rec.Endorsed = "trusted", true
		if st, err := s.Keys.States(ctx); err == nil {
			if list := st[fp]; len(list) > 0 {
				servers, _ := s.Topo.Servers(ctx)
				if len(list) < len(servers) {
					rec.State = "pending"
				}
				for _, ks := range list {
					if ks.State != "trusted" {
						rec.State = "pending"
					}
				}
			}
		}
	}
	if err := s.Repo.PutKey(ctx, rec); err != nil {
		if errors.Is(err, ErrKeyExists) {
			return Key{}, problem.New(problem.Conflict, "The key is known already.")
		}
		return Key{}, err
	}
	return Key{Fingerprint: fp, State: rec.State, Endorsed: rec.Endorsed}, nil
}

// maxStatementChars is the maxLength of RetireUpgradeKeyRequest.statement.
const maxStatementChars = 8192

// RetireKey retires a key with the statement of the project. An administrator's request alone retires nothing: the statement is verified by every helper.
func (s *Service) RetireKey(ctx context.Context, fingerprint, statement string) (Key, error) {
	if !fingerprintRE.MatchString(fingerprint) {
		return Key{}, fieldErr("The fingerprint is 64 lower case hexadecimal digits.", "fingerprint", "not a fingerprint", "pattern")
	}
	if strings.TrimSpace(statement) == "" {
		return Key{}, problem.New(problem.StatementInvalid, "A retirement needs the statement of the project, signed by another trusted key.")
	}
	if utf8.RuneCountInString(statement) > maxStatementChars {
		return Key{}, problem.New(problem.StatementInvalid, "The statement of the project is at most 8192 characters.")
	}
	recs, err := s.Repo.Keys(ctx)
	if err != nil {
		return Key{}, err
	}
	var rec *KeyRec
	for i := range recs {
		if recs[i].Fingerprint == fingerprint {
			rec = &recs[i]
		}
	}
	if rec == nil {
		return Key{}, problem.New(problem.NotFound, "No such key.")
	}
	if t, err := s.unfinishedRun(ctx); err == nil && t != nil {
		return Key{}, problem.New(problem.UpgradeInProgress, "A key is not retired while a run goes on.")
	}
	if s.Keys == nil {
		return Key{}, problem.New(problem.UnsupportedOp, "The helpers cannot be reached from this server.")
	}
	if err := s.Keys.Retire(ctx, fingerprint, []byte(statement)); err != nil {
		var p *problem.Problem
		if errors.As(err, &p) {
			return Key{}, err
		}
		return Key{}, problem.New(problem.StatementInvalid, "No helper accepted the statement: "+cut(err.Error(), 200))
	}
	if err := s.Repo.SetKeyState(ctx, fingerprint, "retired"); err != nil {
		return Key{}, err
	}
	return Key{Fingerprint: fingerprint, State: "retired", Endorsed: rec.Endorsed}, nil
}

// unfinishedRun is the unfinished run of the upgrade, of either kind (one run at a time is the subject of the task).
func (s *Service) unfinishedRun(ctx context.Context) (*task.Task, error) {
	for _, kind := range []string{clusterupgrade.Kind, clusterupgrade.KindImage} {
		t, err := s.Tasks.Unfinished(ctx, kind)
		if err != nil {
			return nil, err
		}
		if t != nil {
			return t, nil
		}
	}
	return nil, nil
}

// isRun says that a task is a run of the upgrade, of either kind.
func isRun(t task.Task) bool {
	return t.Kind == clusterupgrade.Kind || t.Kind == clusterupgrade.KindImage
}

var imageDigestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// driverErrors are the faults of the driver members of a start. The operator of Kubernetes says who approved the run and the digest of the image it approved, and nobody else may
// send them; the operator must send both.
func driverErrors(req StartRequest) []problem.FieldError {
	var errs []problem.FieldError
	switch req.Driver {
	case "", DriverConsole:
		if req.ApprovedBy != "" {
			errs = append(errs, problem.FieldError{Field: "/approvedBy", Message: "only with driver operator", Code: "not_allowed"})
		}
		if req.ImageDigest != "" {
			errs = append(errs, problem.FieldError{Field: "/imageDigest", Message: "only with driver operator", Code: "not_allowed"})
		}
	case DriverOperator:
		if n := utf8.RuneCountInString(req.ApprovedBy); n < 1 || n > 256 || strings.ContainsAny(req.ApprovedBy, "\x00\r\n") {
			errs = append(errs, problem.FieldError{Field: "/approvedBy", Message: "the Kubernetes user that approved, 1 to 256 characters on one line", Code: "required"})
		}
		if !imageDigestRE.MatchString(req.ImageDigest) {
			errs = append(errs, problem.FieldError{Field: "/imageDigest", Message: "sha256: and 64 lower-case hexadecimal characters", Code: "pattern"})
		}
	default:
		errs = append(errs, problem.FieldError{Field: "/driver", Message: "console or operator", Code: "enum"})
	}
	return errs
}
