// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package upgradebackend is the real backend of the upgrade of a cluster from the console (phase 19): the Cluster and the Fetcher that the task steps call, the Planner that
// reads the facts of the preflight and builds the input of a run, the topology and the key helper of the service. It joins the store of release files, the GitHub client, the
// internal calls to the helper of every server (package upgradepeer) and a few ports to the rest of kingresd.
//
// Everything that is not a file, a helper or the repository is a port (Members, Observer, Operator): the code here owns the order of the calls, the idempotence, the
// translation of refusals and the rules of what is asked of whom, and is tested with fakes; the ports are implemented in cmd/kingresd over the instance manager, the system
// database, the configuration push and the extension code, and are tested there.
package upgradebackend

import (
	"context"
	"errors"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

// Member is a server of the cluster as the members table says it.
type Member struct {
	ID, Name string
	// Version is the version that the kingresd of the server reports (GET /state); empty when it did not answer.
	Version   string
	Reachable bool
}

// Members reads the servers of the cluster.
type Members interface {
	// Servers lists the servers that are active members.
	Servers(ctx context.Context) ([]Member, error)
	// Major is the PostgreSQL major of the cluster.
	Major(ctx context.Context) (int, error)
	// Leader is the id of the server that holds the manager leader now.
	Leader(ctx context.Context) (string, error)
}

// ServerFlags are what the instance manager says of a server, which the helper cannot.
type ServerFlags struct {
	ServiceRunning, InstancesRunning bool
	// StoppedOnPurpose: the server's service or instances were stopped by an operator (the service-stop mark).
	StoppedOnPurpose bool
	// ConfigKeys are the keys of the kingresd.json of the server (P14).
	ConfigKeys []string
}

// ClusterFacts is what the preflight reads that is neither a helper's nor the store's.
type ClusterFacts struct {
	Groups          []upgradesvc.GroupFacts
	FailoverRunning bool
	LeaseLost       bool
	// ActiveTaskKinds are the kinds of the unfinished tasks.
	ActiveTaskKinds []string
	// CheckClusterBad are the databases whose check_cluster() reports a problem.
	CheckClusterBad []string
	CriticalAlerts  int
	KeyOpRunning    bool
	Extensions      []upgradesvc.ExtensionFacts
	Visibility      []upgradesvc.VisibilityDB
	// InternalVersion is the internal API version of the installed kingresd, SysdbReadableMax the highest schema version that it can read.
	InternalVersion  string
	SysdbReadableMax int
	Servers          map[string]ServerFlags
	// Unread names the facts that the observer of this build does not read yet (see upgradesvc.Facts.Unread).
	Unread []string
}

// Observer reads the health of the cluster directly.
type Observer interface {
	// Cluster reads the facts of the preflight.
	Cluster(ctx context.Context) (ClusterFacts, error)
	// Health reads one server, for the wait step of a run to the version target.
	Health(ctx context.Context, server, target string) (clusterupgrade.Health, error)
	// FinalCheck reads each server's version and extension versions directly, runs check_cluster() in every database and the extension packages, and returns an error that
	// says what is wrong.
	FinalCheck(ctx context.Context, in clusterupgrade.Input) error
}

// Operator changes the cluster in the ways that the existing code of kingresd already knows. Every method is idempotent in the sense of the task: it may be called again
// after an interruption.
type Operator interface {
	// RecordStart writes the audit event `upgrade.start` of the task once.
	RecordStart(ctx context.Context, taskID int64, in clusterupgrade.Input) error
	// RestorePoint writes the restore point (a WAL marker, not a backup).
	RestorePoint(ctx context.Context) error
	// ReadSettings reads the cluster-wide values of settings (the routing settings of the release); a name the cluster does not know is an error.
	ReadSettings(ctx context.Context, names []string) (map[string]string, error)
	// WriteSettings sets the values through the configuration push (each tagged "set by the upgrade") and waits until every server holds them.
	WriteSettings(ctx context.Context, values map[string]string) error
	// SwitchVisibilityOff records the atomic visibility modes above off and sets them off (only when the start accepted the gap); RestoreVisibility restores them through
	// the operation of phase 8 and returns the databases it could not restore (they stay recorded and an alert names them).
	SwitchVisibilityOff(ctx context.Context) error
	RestoreVisibility(ctx context.Context) ([]string, error)
	// MigrateSystem migrates the system database on the current primary of group 0 and returns the schema version it reads back.
	MigrateSystem(ctx context.Context) (int, error)
	// UpdateExtensions runs ALTER EXTENSION ... UPDATE in every database on every server, in the order of the guide, the ledger included, idempotently.
	UpdateExtensions(ctx context.Context, in clusterupgrade.Input) error
	// PrimariesDisplaced reports whether a group failed over during the run; RestorePrimaries restores the preferred primaries or raises the alert.
	PrimariesDisplaced(ctx context.Context) (bool, error)
	RestorePrimaries(ctx context.Context) error
}

// ErrNotWired is what a port that kingresd does not provide yet answers: the code that needs it refuses with the name of the port instead of doing less.
var ErrNotWired = errors.New("the upgrade needs a part of kingresd that is not connected in this build")
