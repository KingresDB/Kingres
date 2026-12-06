// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterupgrade

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
)

// Check is one line of the preflight (P1 to P14 of the design).
type Check struct {
	ID     string
	Status string // CheckOK, CheckWarning or CheckBlocked
	Reason string
}

// The statuses of a check.
const (
	CheckOK      = "ok"
	CheckWarning = "warning"
	CheckBlocked = "blocked"
)

// Install states, as the helper reports them for a request key (design section 8, "status").
const (
	InstallUnknown     = ""            // the helper has no record of the key
	InstallRunning     = "running"     // an install of this key is going on (the leader's own install restarts the kingresd that asks)
	InstallDone        = "done"        // installed
	InstallInterrupted = "interrupted" // the install started and the helper was killed; root runs `kingres-upgrade-helper recover`
	InstallFailed      = "failed"      // the install ended with an error
)

// Health is what the leader reads from one server, directly, in the Wait step. It is not inferred from an alert.
type Health struct {
	// Reachable: the kingresd of the server answers.
	Reachable bool
	// StoppedOnPurpose: the server's service or instances were stopped by an operator (the service-stop mark of release 0.2.0, left by `kingresd -stop-instances`
	// and removed at the next start). An upgrade never starts such a server, and the run waits for the operator: it pauses. The implementation reads the mark through
	// the instance manager (Manager.Restart, ErrServiceStopping, SetServiceStopCheck); this package never starts an instance.
	StoppedOnPurpose bool
	// InstancesRunning: every instance of the server is running.
	InstancesRunning bool
	// VersionIsTarget: the server's own kingresd reports the target version.
	VersionIsTarget bool
	// StandbysInSync: every standby on the server is streaming and, where the durability requires it, back in synchronous_standby_names, and the standby of this server's
	// own group on the next server is streaming and in sync (streaming is not sync state; design section 9, step 5).
	StandbysInSync bool
	// LeasesHeld: the leases of the server (group primaries, the map group) are held.
	LeasesHeld bool
	// Detail says in words what is missing, for the task's detail and the pause reason.
	Detail string
}

// Ready reports whether the server is back as the design requires.
func (h Health) Ready() bool {
	return h.Reachable && h.InstancesRunning && h.VersionIsTarget && h.StandbysInSync && h.LeasesHeld
}

// HelperError is a refusal of the helper of a server, with the code of the helper (E_BUSY, E_TIMEOUT, E_HASH, E_SPACE, ...).
type HelperError struct {
	Server string
	Code   string
	Msg    string
}

func (e *HelperError) Error() string {
	return fmt.Sprintf("the helper of server %s refused (%s): %s", e.Server, e.Code, e.Msg)
}

// The codes of the helper that the run treats in a way of its own. Every other code ends the run (before the point of no return the task fails and the state stays as
// it is).
const (
	CodeBusy       = "E_BUSY"
	CodeTimeout    = "E_TIMEOUT"
	CodeHash       = "E_HASH"
	CodeSpace      = "E_SPACE"
	CodeDeps       = "E_DEPENDENCIES"
	CodeHalf       = "E_HALF_INSTALLED"
	CodeInterrupts = "E_INTERRUPTED"
)

// retryable are the refusals that are waited out and asked again (a growing delay, three times), then paused: E_BUSY (another request copies, or the pause after failed
// copies) and E_TIMEOUT (a copy took longer than its deadline). operatorFixable are the refusals that an operator fixes on the server; the run pauses with the reason.
var (
	retryable       = map[string]bool{CodeBusy: true, CodeTimeout: true}
	operatorFixable = map[string]bool{CodeSpace: true, CodeDeps: true, CodeHalf: true, CodeInterrupts: true}
)

// Cluster is everything the run asks of the cluster and of the helpers. The real implementation is increment C1; the tests use a fake. Every method is idempotent in
// the sense that the task needs: it may be called again after an interruption.
type Cluster interface {
	// Preflight runs the checks P1 to P14 against the cluster and the release of in.Version. It changes nothing.
	Preflight(ctx context.Context, in Input) ([]Check, error)
	// RecordStart writes the audit event `upgrade.start` for the task, once (a second call for the same task writes nothing).
	RecordStart(ctx context.Context, taskID int64, in Input) error

	// Verify has the helper of the server copy the set to its private area and check every file against the signed sums. Nothing is installed.
	Verify(ctx context.Context, s Server) error
	// RestorePoint takes the restore point of the run (a WAL marker, not a backup).
	RestorePoint(ctx context.Context) error
	// SwitchRoutingOff records, once and durably, the routing settings of the cluster (and, when the start accepted the visibility gap, the atomic visibility modes
	// above off) outside the task, tagged "set by the upgrade", and then switches them off. A second call finds the record and changes nothing.
	SwitchRoutingOff(ctx context.Context, in Input) error

	// InstallStatus asks the helper of the server for the state of an install key.
	InstallStatus(ctx context.Context, s Server, key string) (string, error)
	// MarkMixed sets the durable state of the cluster to mixed with the target version, if it is not (the first install does it; the exclusion by state starts here).
	MarkMixed(ctx context.Context, target string) error
	// Install asks the helper of the server to install the set under the key. It may return before the install ends, or fail with a transport error when the helper
	// restarts the very kingresd that asks (the leader's own server); the step then asks InstallStatus.
	Install(ctx context.Context, s Server, key string) error
	// PauseRequested says whether an administrator asked for a pause (pauseUpgrade); ClearPauseRequest forgets the request. The steps look at it before they start, so a pause
	// comes at a step boundary and the steps that are done stay done.
	PauseRequested(ctx context.Context) (bool, error)
	ClearPauseRequest(ctx context.Context) error
	// LeaderServer returns the id of the server that holds the manager leader now (it moves with a failover of group 0).
	LeaderServer(ctx context.Context) (string, error)
	// Observe reads the health of the server, directly.
	Observe(ctx context.Context, s Server) (Health, error)

	// MigrateSystem migrates the system database on the current primary of group 0, whoever it is, and returns the schema version it reads back.
	MigrateSystem(ctx context.Context) (int, error)
	// UpdateExtensions runs `ALTER EXTENSION ... UPDATE` in every database on every server, in the order of the guide (the ledger included), and checks the extension
	// packages. It is idempotent: an extension at the target version is left alone.
	UpdateExtensions(ctx context.Context, in Input) error

	// RestoreRouting sets the recorded routing settings back and clears the record.
	RestoreRouting(ctx context.Context) error
	// RestoreVisibility restores the recorded atomic visibility modes through phase 8's own operation. A mode that cannot be restored does not fail the run: it stays
	// recorded and an alert names it; the method returns nil then.
	RestoreVisibility(ctx context.Context) error
	// PrimariesDisplaced reports whether a group failed over during the run, so that two primaries sit on one server.
	PrimariesDisplaced(ctx context.Context) (bool, error)
	// RestorePrimaries restores the preferred primaries, or raises the alert and leaves it to the administrator when the load headroom does not allow it.
	RestorePrimaries(ctx context.Context) error

	// FinalCheck reads each server's version and extension versions directly, `check_cluster()` in every database, the extension packages, the instances and the
	// standbys. It returns an error that says what is wrong.
	FinalCheck(ctx context.Context, in Input) error
	// ClearMixed sets the state of the cluster back to none.
	ClearMixed(ctx context.Context) error
	// CleanStore deletes the files of the release from the store (they stay while the state is mixed).
	CleanStore(ctx context.Context) error
}

// Clock is the time of the run. Tests give a clock whose Sleep moves it; production uses time.Now and a sleep that ends when the context does.
type Clock struct {
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
}

// RealClock is the clock of a production run.
func RealClock() Clock {
	return Clock{Now: time.Now, Sleep: func(ctx context.Context, d time.Duration) error {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		}
	}}
}

// Timing holds the waits of the run (design section 9; the values are recommendations, tuned by the measurement of the pause of writes).
type Timing struct {
	// WaitTimeout is how long a server may take to come back (or an install to end) before the run pauses.
	WaitTimeout time.Duration
	// Poll is the time between two reads of a server's health or of an install's status.
	Poll time.Duration
	// BackoffStart, BackoffMax and Tries are the delay of the first retry of a busy or slow helper, its limit, and how many times the call is repeated before the run
	// pauses (the delay doubles).
	BackoffStart, BackoffMax time.Duration
	Tries                    int
	// AwaitTimeout is how long a server may take to run the new image (the operator deletes the pod, Kubernetes pulls the image and starts it) before an image run pauses.
	// Zero is DefaultAwaitTimeout.
	AwaitTimeout time.Duration
}

// DefaultAwaitTimeout is the wait for an image: longer than the install of a package, because a node may have to pull the image.
const DefaultAwaitTimeout = 30 * time.Minute

func (t Timing) awaitTimeout() time.Duration {
	if t.AwaitTimeout > 0 {
		return t.AwaitTimeout
	}
	return DefaultAwaitTimeout
}

// DefaultTiming is what the design recommends.
func DefaultTiming() Timing {
	return Timing{WaitTimeout: 15 * time.Minute, Poll: 5 * time.Second, BackoffStart: 10 * time.Second, BackoffMax: 10 * time.Minute, Tries: 3, AwaitTimeout: DefaultAwaitTimeout}
}

// Deps are what the definition of the task needs.
// StepHook is nil in every build but the one of the cluster tests (the tag kingres_testhooks installs it in kingresd): it is called before each step of a run, with the
// name of the step, and a test uses it to hold the run at a named step.
var StepHook func(ctx context.Context, step string)

type Deps struct {
	Cluster Cluster
	Clock   Clock
	Timing  Timing
}

// failure is the error of a step that carries the code the task is recorded with (task.Coded).
type failure struct {
	code string
	msg  string
}

func (f *failure) Error() string       { return f.msg }
func (f *failure) TaskCode() string    { return f.code }
func (f *failure) TaskRetryable() bool { return false }

// The codes the task is recorded with.
const (
	CodeBlocked        = "upgrade_blocked"
	CodeHashMismatch   = "upgrade_file_damaged"
	CodeSchemaMismatch = "upgrade_schema_mismatch"
	CodeCheckFailed    = "upgrade_check_failed"
	CodeInstallFailed  = "upgrade_install_failed"
)

func fail(code, format string, a ...any) error {
	return &failure{code: code, msg: fmt.Sprintf(format, a...)}
}

// asHelper extracts a HelperError from an error chain.
// asHelper extracts a refusal of a helper from an error chain: the type of this package, and the one of the client of the helper (a refusal that the adapter did not translate is
// still a refusal, never a transport error: an E_HASH must not be read as "the call broke").
func asHelper(err error) (*HelperError, bool) {
	var he *HelperError
	if errors.As(err, &he) {
		return he, true
	}
	var hc *helperclient.Error
	if errors.As(err, &hc) {
		return &HelperError{Server: hc.Server, Code: hc.Code, Msg: hc.Message}, true
	}
	return nil, false
}

// StandbysRebuilding is the answer of the final check when the only thing that is wrong is that the leader is still rebuilding standbys (a server that was failed over comes
// back as a standby by itself, in minutes: the design of the failover hands it to the reconcile loop). The run waits for it; any other finding is an ordinary error.
type StandbysRebuilding struct {
	// Servers are the servers whose standbys are not ready yet, and Detail the whole finding.
	Servers []string
	Detail  string
}

func (e *StandbysRebuilding) Error() string { return e.Detail }
