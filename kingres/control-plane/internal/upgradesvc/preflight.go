// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

// The preflight (design section 9, P1 to P14) as a function of facts. Gathering the facts (asking every server, the helpers, the databases) is the job of a FactSource; the
// rules live here, so that every one of them is tested without a cluster. A check is ok, a warning, or blocked; a blocked check refuses the start.

// ServerFacts is what is known of one server.
type ServerFacts struct {
	ID, Version, Platform string
	Reachable             bool
	ServiceRunning        bool
	InstancesRunning      bool
	StoppedOnPurpose      bool
	FromImage             bool   // the server runs from the container image: it has no helper and is replaced, not upgraded
	Orchestrator          string // none or kubernetes: what the server says of itself
	ImageRun              bool   // the kingresd of the server has the image run (an older version does not say it, which is false)
	HelperPresent         bool
	HelperVersion         string
	StoreVerified         bool     // the files of its set are in the store and its helper verified them
	DryRunOK              bool     // the package manager's dry run of the set found no unmet dependency and no conflict
	DryRunReason          string   // what the dry run said when it did not pass
	InstalledOptional     []string // the optional parts that are installed ("plpython", "jit")
	UnknownInstalled      []string // packages of the family that the helper does not upgrade
	DiskFreeStore         int64    // free bytes of the volume of the store
	DiskFreeOpt           int64    // free bytes of /opt (the helper's copy and the installed tree)
	DiskFreeData          int64    // free bytes of the volume of the data of the instances
	DataBytes             int64    // size of that data
	ConfigKeys            []string // the keys of kingresd.json of this server
}

// GroupFacts is what is known of one group of shards.
type GroupFacts struct {
	ID                    int64
	SynchronousCommit     bool // the group commits synchronously: it needs its standby in sync
	StandbyInSync         bool
	HasSynchronousStandby bool
	ExpectedPauseSeconds  *int // from the measured numbers, nil when none exist
}

// ExtensionFacts is an extension installed in a database.
type ExtensionFacts struct {
	Database, Name, Version string
}

// VisibilityDB is a database in an atomic visibility mode above off.
type VisibilityDB struct{ Name, Mode string }

// Facts is everything the preflight reads.
type Facts struct {
	Servers          []ServerFacts
	Groups           []GroupFacts
	FailoverRunning  bool
	LeaseLost        bool
	State            string // none or mixed
	StateTarget      string
	ActiveTaskKinds  []string // unfinished tasks
	CheckClusterBad  []string // databases whose check_cluster() reports a problem
	CriticalAlerts   int
	AlertsPartial    bool // the alerts of a server could not be counted
	KeyOpRunning     bool
	Extensions       []ExtensionFacts
	Visibility       []VisibilityDB
	InternalVersion  string // of the installed kingresd
	SysdbReadableMax int    // the highest schema version that the installed code can read
	SignedByTrusted  bool   // a trusted key signed the sums of the release (the helpers check again)
	ReleaseVerified  bool
	Manifest         *upgradestore.Manifest // nil: the release has no manifest, which cannot be evaluated
	FileSizes        map[string]int64       // size of each package file of the release, by name
	Major            int                    // the PostgreSQL major of the cluster
	// Variant is "image" when every server runs from the container image, "packages" when none does, "mixed" otherwise; Driver is "operator" when the start is the operator's and
	// "console" (or empty) when it is the console's or the command line's.
	Variant string
	Driver  string
	// Unread names the facts that this build cannot read yet (a part of kingresd that is not connected). A check that depends on one of them cannot be answered, so the start is
	// refused with the list, never passed on a guess.
	Unread []string
}

const (
	reserveBytes  = 512 << 20 // free space that must remain on the store volume after the files
	dataFreeShare = 10        // percent of the size of the data that must be free (the installed tree and the logs grow while the servers restart)
)

func lessVersion(a, b string) bool { return versionLess(a, b) }

// Evaluate runs the 14 checks for the upgrade to version. It never fails: a fact that is missing is a blocked check that says so.
func Evaluate(f Facts, version string) Preflight {
	out := Preflight{Version: version, Checks: []Check{}, Groups: []GroupPause{}, VisibilityDatabases: []string{}}
	add := func(id, name, status, reason string) {
		out.Checks = append(out.Checks, Check{ID: id, Name: name, Status: status, Reason: reason})
	}
	ok, warn, block := clusterupgrade.CheckOK, clusterupgrade.CheckWarning, clusterupgrade.CheckBlocked
	m := f.Manifest

	// P1 every server answers and is healthy; a server stopped on purpose blocks (an upgrade does not start it)
	{
		var bad []string
		for _, s := range f.Servers {
			switch {
			case !s.Reachable:
				bad = append(bad, s.ID+" does not answer")
			case s.StoppedOnPurpose:
				bad = append(bad, s.ID+" is stopped on purpose (an upgrade does not start it)")
			case !s.ServiceRunning || !s.InstancesRunning:
				bad = append(bad, s.ID+" has a service or an instance that is not running")
			}
		}
		if f.FailoverRunning {
			bad = append(bad, "a failover is under way")
		}
		if f.LeaseLost {
			bad = append(bad, "a lease is lost")
		}
		if len(f.Servers) == 0 {
			bad = append(bad, "no server is known")
		}
		if len(bad) > 0 {
			add("P1", "Servers", block, strings.Join(bad, "; "))
		} else {
			add("P1", "Servers", ok, "every server answers and is healthy")
		}
	}

	// P2 a helper on every server, and a trusted key signed the sums
	{
		var bad []string
		for _, s := range f.Servers {
			if s.FromImage {
				continue // P3 says it
			}
			if !s.HelperPresent || s.HelperVersion == "" {
				bad = append(bad, s.ID+" has no upgrade helper")
			}
		}
		if !f.SignedByTrusted {
			bad = append(bad, "no key that the servers trust signed the sums of the release")
		}
		if len(bad) > 0 {
			add("P2", "Helper and key", block, strings.Join(bad, "; "))
		} else {
			add("P2", "Helper and key", ok, "every server has the helper, and a trusted key signed the release")
		}
	}

	if m == nil {
		add("P3", "Files", block, "the release has no manifest, so it cannot be evaluated: use the manual procedure")
		for _, id := range []string{"P4", "P7", "P10", "P14"} {
			add(id, "Manifest", block, "needs the manifest of the release")
		}
	}

	// P3 for an image cluster: every server runs from the image, is driven by Kubernetes and has the image run, and the start is the operator's
	if m != nil && f.Variant == VariantImage {
		var bad []string
		for _, s := range f.Servers {
			switch {
			case s.Orchestrator != "kubernetes":
				bad = append(bad, s.ID+" does not report orchestrator kubernetes: nothing replaces its pod when the run asks")
			case !s.ImageRun:
				bad = append(bad, s.ID+" runs a version of kingresd that has no image run: the step into the version that has it is the manual procedure")
			}
		}
		if f.Driver != DriverOperator {
			bad = append(bad, "every server runs from the container image: change the resource of the Kubernetes operator, which starts the run (a start from the console or the command line is not offered)")
		}
		if len(bad) > 0 {
			add("P3", "Files", block, strings.Join(bad, "; "))
		} else {
			add("P3", "Files", ok, "every server runs from the image under the operator, which starts the run; the release has its signed manifest")
		}
	} else if m != nil && f.Variant == VariantMixed {
		var img, pkg []string
		for _, s := range f.Servers {
			if s.FromImage {
				img = append(img, s.ID)
			} else {
				pkg = append(pkg, s.ID)
			}
		}
		add("P3", "Files", block, "the cluster mixes servers that run from the container image ("+strings.Join(img, ", ")+") and servers that run from packages ("+strings.Join(pkg, ", ")+"): neither run is offered, use the manual procedure")
	} else if m != nil && f.Driver == DriverOperator {
		add("P3", "Files", block, "no operator drives this cluster: its servers run from packages, and the run is started from the console or the command line")
	} else if m != nil {
		var bad []string
		for _, s := range f.Servers {
			if s.FromImage {
				bad = append(bad, s.ID+" runs from the container image: replace the image, an upgrade from the console does not apply")
				continue
			}
			files, err := m.Files(f.majorFor(m), s.Platform)
			if err != nil {
				bad = append(bad, s.ID+": "+err.Error())
				continue
			}
			if !s.StoreVerified {
				bad = append(bad, s.ID+": the files of its set are not verified on it yet")
			}
			if opt := missingOptional(s.InstalledOptional, files); len(opt) > 0 {
				bad = append(bad, s.ID+" has "+strings.Join(opt, ", ")+" installed, which the release does not build: remove it by hand first, or stay on the old release")
			}
			if !s.DryRunOK {
				r := s.DryRunReason
				if r == "" {
					r = "the package manager's dry run was not made or did not pass"
				}
				bad = append(bad, s.ID+": "+r)
			}
			if len(s.UnknownInstalled) > 0 {
				bad = append(bad, s.ID+" has packages that the helper does not upgrade ("+strings.Join(s.UnknownInstalled, ", ")+"): install the upgrade by hand")
			}
		}
		if len(bad) > 0 {
			add("P3", "Files", block, strings.Join(bad, "; "))
		} else {
			add("P3", "Files", ok, "every platform has its set, verified")
		}
	}

	// P4 versions
	if m != nil {
		var bad []string
		lowest := ""
		allAtTarget := len(f.Servers) > 0
		for _, s := range f.Servers {
			if lessVersion(version, s.Version) {
				bad = append(bad, s.ID+" is newer ("+s.Version+") than the target "+version)
			}
			if s.Version != version {
				allAtTarget = false
			}
			if lowest == "" || lessVersion(s.Version, lowest) {
				lowest = s.Version
			}
		}
		if allAtTarget {
			bad = append(bad, "every server runs "+version+" already")
		}
		if lowest != "" && lessVersion(lowest, m.MinFrom) {
			bad = append(bad, "the lowest version is "+lowest+", the release upgrades from "+m.MinFrom+" at the earliest")
		}
		if f.InternalVersion != "" && m.InternalVersion != f.InternalVersion {
			bad = append(bad, "the internal API changes ("+f.InternalVersion+" to "+m.InternalVersion+"): a rolling upgrade is not possible, use the offline procedure")
		}
		if m.SysdbVersion > f.SysdbReadableMax {
			bad = append(bad, fmt.Sprintf("the schema of the system database of the release (%d) is newer than the installed code reads (%d)", m.SysdbVersion, f.SysdbReadableMax))
		}
		if len(bad) > 0 {
			add("P4", "Versions", block, strings.Join(bad, "; "))
		} else {
			add("P4", "Versions", ok, "the target is newer than every server, from "+m.MinFrom+", the internal API is the same")
		}
	}

	// P5 the state and the unfinished tasks
	{
		var bad []string
		if f.State == "mixed" && f.StateTarget != version {
			bad = append(bad, "the cluster is mixed after an upgrade to "+f.StateTarget)
		}
		for _, k := range f.ActiveTaskKinds {
			if upgradeRefusedKinds[k] {
				bad = append(bad, "a task of kind "+k+" is unfinished")
			}
		}
		if len(bad) > 0 {
			add("P5", "State and tasks", block, strings.Join(bad, "; "))
		} else {
			add("P5", "State and tasks", ok, "the state is "+f.State+" and no task that excludes an upgrade is unfinished")
		}
	}

	// P6 the cluster is sound
	{
		var bad []string
		if len(f.CheckClusterBad) > 0 {
			bad = append(bad, "check_cluster() reports a problem in "+strings.Join(f.CheckClusterBad, ", "))
		}
		if f.CriticalAlerts > 0 {
			bad = append(bad, fmt.Sprintf("%d critical alerts are open", f.CriticalAlerts))
		}
		if f.AlertsPartial {
			bad = append(bad, "the open alerts of some servers cannot be counted")
		}
		for _, g := range f.Groups {
			if g.SynchronousCommit && !g.StandbyInSync {
				bad = append(bad, fmt.Sprintf("group %d commits synchronously and its standby is not in sync", g.ID))
			}
		}
		if len(bad) > 0 {
			add("P6", "The cluster", block, strings.Join(bad, "; "))
		} else {
			add("P6", "The cluster", ok, "check_cluster() is clean, no critical alert, every synchronous group has its standby")
		}
	}

	// P7 an update path for each installed extension
	if m != nil {
		var bad, third []string
		for _, e := range f.Extensions {
			me, known := m.Extensions[e.Name]
			switch {
			case !strings.HasPrefix(e.Name, "kingres_"):
				if !known {
					third = append(third, e.Database+"/"+e.Name)
				}
			case !known:
				bad = append(bad, e.Database+"/"+e.Name+" is not in the manifest of the release")
			case lessVersion(e.Version, me.UpdatesFrom) && e.Version != me.UpdatesFrom:
				bad = append(bad, e.Database+"/"+e.Name+" "+e.Version+" has no update path: the release updates from "+me.UpdatesFrom)
			}
		}
		switch {
		case len(bad) > 0:
			add("P7", "Extensions", block, strings.Join(bad, "; "))
		case len(third) > 0:
			sort.Strings(third)
			add("P7", "Extensions", warn, "extensions of other projects are not updated by the upgrade: "+strings.Join(third, ", "))
		default:
			add("P7", "Extensions", ok, "every installed extension has an update path")
		}
	}

	// P8 disk space
	if m != nil {
		var need int64
		for _, n := range f.FileSizes {
			need += n
		}
		var bad []string
		for _, s := range f.Servers {
			switch {
			case f.Variant == VariantImage:
				// an image run copies no file: there is no store to fill and no package tree, and only the room of the data volume counts
				if s.DataBytes > 0 && s.DiskFreeData*100 < s.DataBytes*dataFreeShare {
					bad = append(bad, fmt.Sprintf("%s: the volume of the data has %d bytes free, less than %d percent of the data", s.ID, s.DiskFreeData, dataFreeShare))
				}
			case s.DiskFreeStore < need+reserveBytes:
				bad = append(bad, fmt.Sprintf("%s: the volume of the store has %d bytes free, the files and the reserve need %d", s.ID, s.DiskFreeStore, need+reserveBytes))
			case s.DiskFreeOpt < 2*need:
				bad = append(bad, fmt.Sprintf("%s: /opt has %d bytes free, the helper's copy and the installed tree need %d", s.ID, s.DiskFreeOpt, 2*need))
			case s.DataBytes > 0 && s.DiskFreeData*100 < s.DataBytes*dataFreeShare:
				bad = append(bad, fmt.Sprintf("%s: the volume of the data has %d bytes free, less than %d percent of the data", s.ID, s.DiskFreeData, dataFreeShare))
			}
		}
		if len(bad) > 0 {
			add("P8", "Disk space", block, strings.Join(bad, "; "))
		} else {
			add("P8", "Disk space", ok, "the store, /opt and the data volume have the room")
		}
	}

	// P9 outage and stall: what each group will see; a group without a synchronous standby is an outage that the start must accept
	{
		var out0 []string
		for _, g := range f.Groups {
			out.Groups = append(out.Groups, GroupPause{GroupID: g.ID, ExpectedPauseSeconds: g.ExpectedPauseSeconds, SynchronousStandby: g.HasSynchronousStandby})
			if !g.HasSynchronousStandby {
				out0 = append(out0, fmt.Sprintf("%d", g.ID))
			}
		}
		if len(out0) > 0 {
			add("P9", "Outage and stall", warn, "group(s) "+strings.Join(out0, ", ")+" have no synchronous standby: their restart is an outage, which the start must accept for each. Bulk INSERT, INSERT ... SELECT, COPY and a row with a non-constant key into distributed tables are refused while the routing settings are off; the ledger writes no blocks from the first restart until its update has run")
		} else {
			add("P9", "Outage and stall", ok, "every group has a synchronous standby; bulk writes into distributed tables are refused while the routing settings are off, and the ledger writes no blocks from the first restart until its update has run")
		}
	}

	// P10 the preload list does not change
	if m != nil {
		if m.PreloadChanges {
			add("P10", "Preload list", block, "the preload list changes in this release: use the manual procedure (a restart in the order of the guide)")
		} else {
			add("P10", "Preload list", ok, "the preload list does not change")
		}
	}

	// P11 the backup: the task cannot check it
	add("P11", "Backup", warn, "the upgrade does not check that a backup exists and can be restored; the restore point of the run is a WAL marker, not a backup. The start asks you to confirm it")

	// P12 no key operation
	if f.KeyOpRunning {
		add("P12", "Keys", block, "a key operation is running")
	} else {
		add("P12", "Keys", ok, "no key operation is running")
	}

	// P13 atomic visibility
	if len(f.Visibility) > 0 {
		var n []string
		for _, v := range f.Visibility {
			n = append(n, v.Name+" ("+v.Mode+")")
			out.VisibilityDatabases = append(out.VisibilityDatabases, v.Name)
		}
		add("P13", "Atomic visibility", warn, "these databases use atomic visibility and run unprotected during the upgrade (a recording gap): "+strings.Join(n, ", ")+". The start must accept the gap")
	} else {
		add("P13", "Atomic visibility", ok, "no database uses atomic visibility")
	}

	// P14 the configuration file of each server against the changes of the release
	if m != nil {
		var bad []string
		for _, s := range f.Servers {
			have := map[string]bool{}
			for _, k := range s.ConfigKeys {
				have[k] = true
			}
			for _, k := range m.ConffileChanges.Removed {
				if have[k] {
					bad = append(bad, s.ID+": kingresd.json has the key "+k+", which the new kingresd does not know and stops at")
				}
			}
			for old, nw := range m.ConffileChanges.Renamed {
				if have[old] {
					bad = append(bad, s.ID+": kingresd.json has the key "+old+", which is "+nw+" in the new release")
				}
			}
			for _, k := range m.ConffileChanges.NewMandatory {
				if !have[k] {
					bad = append(bad, s.ID+": kingresd.json lacks the key "+k+", which the new release needs")
				}
			}
		}
		if len(bad) > 0 {
			add("P14", "Configuration files", block, strings.Join(bad, "; "))
		} else {
			add("P14", "Configuration files", ok, "no key of kingresd.json would stop the new kingresd")
		}
	}

	if len(f.Unread) > 0 {
		add("P0", "Facts", block, "this build does not read yet: "+strings.Join(f.Unread, "; ")+". The start waits for the part of kingresd that reads them.")
	}

	sort.SliceStable(out.Checks, func(i, j int) bool { return checkNum(out.Checks[i].ID) < checkNum(out.Checks[j].ID) })
	out.Startable = true
	for _, c := range out.Checks {
		if c.Status == block {
			out.Startable = false
		}
	}
	return out
}

func checkNum(id string) int {
	n := 0
	for _, c := range id[1:] {
		n = n*10 + int(c-'0')
	}
	return n
}

// majorFor is the PostgreSQL major of the cluster: the fact when it is given, else the lowest major that the manifest lists (a manifest of one major).
func (f Facts) majorFor(m *upgradestore.Manifest) int {
	if f.Major != 0 {
		return f.Major
	}
	return majorOf(m)
}

func majorOf(m *upgradestore.Manifest) int {
	best := 0
	for k := range m.Packages {
		n := 0
		for _, c := range strings.TrimPrefix(k, "pg") {
			n = n*10 + int(c-'0')
		}
		if best == 0 || n < best {
			best = n
		}
	}
	return best
}

// missingOptional lists the installed optional parts that the set of the release does not have.
func missingOptional(installed, files []string) []string {
	var out []string
	for _, part := range installed {
		found := false
		for _, f := range files {
			if strings.Contains(f, "-"+part+"_") || strings.Contains(f, "-"+part+"-") {
				found = true
			}
		}
		if !found {
			out = append(out, part)
		}
	}
	return out
}

// upgradeRefusedKinds are the task kinds that exclude an upgrade while they are unfinished (the same kinds that the exclusion by state refuses once it is mixed, and the restores of the backup feature: KX014 of migration 0054, and the table and database restores load through the cluster that the upgrade restarts).
var upgradeRefusedKinds = map[string]bool{"rebalance": true, "bucket.split": true, "schema.distribute": true, "schema.move": true, "schema.undistribute": true,
	"table.distribute": true, "table.undistribute": true, "table.alter": true, "table.partition": true, "table.setStorage": true, "partition.maintain": true,
	"database.approximateAggregates": true, "table.export": true, "table.import": true, "database.export": true, "database.import": true, "database.create": true,
	"server.add": true, "server.remove": true, "server.leave": true, "server.failover": true, "replication.restorePreferredPrimaries": true, "config.restart": true,
	"config.apply": true, "preload.update": true, "preload.check": true, "extension.install": true, "extension.update": true, "extension.remove": true,
	"ledger.upgrade": true, "upgrade.fetch": true,
	"database.clone": true, "database.snapshot.create": true, "database.snapshot.revert": true, "database.snapshot.delete": true,
	"table.snapshot.create": true, "table.snapshot.revert": true, "table.snapshot.delete": true, "backup.verify": true, "backup.enable": true,
	"backup.restore.cluster": true, "backup.restore.instance": true, "backup.restore.rollback": true, "backup.restore.cleanup": true, "backup.restore.table": true, "backup.restore.database": true}

// The variants of the run, as Facts.Variant says them, and the two drivers of a start.
const (
	VariantImage    = "image"
	VariantPackages = "packages"
	VariantMixed    = "mixed"
	// DriverOperator is the driver of the start that the Kubernetes operator makes; DriverConsole is every other start (the default).
	DriverOperator = "operator"
	DriverConsole  = "console"
)

type openAlertsKey struct{}

// OpenAlertFact is the count of the open critical alerts of the whole cluster, as the overview of the cluster counts them (every server counts its own store and the leader adds them
// up). Partial says that a server could not be counted.
type OpenAlertFact struct {
	Critical int
	Partial  bool
}

// WithOpenAlerts puts the count of the cluster into the context of a preflight, so that P6 reads the alerts that the overview shows and not only those of the leader's table.
func WithOpenAlerts(ctx context.Context, f OpenAlertFact) context.Context {
	return context.WithValue(ctx, openAlertsKey{}, f)
}

// OpenAlertsFrom reads what WithOpenAlerts put there.
func OpenAlertsFrom(ctx context.Context) (OpenAlertFact, bool) {
	f, ok := ctx.Value(openAlertsKey{}).(OpenAlertFact)
	return f, ok
}
