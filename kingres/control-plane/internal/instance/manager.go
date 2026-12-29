// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package instance manages the local PostgreSQL instances of kingresd (design
// control-plane-2.md, D3): it creates a data directory with initdb, renders
// the managed configuration and pg_hba.conf, and starts, stops, restarts and
// reloads the instance with pg_ctl, waiting for readiness.
//
// Layout below the root (<data-dir>/instances):
//
//	<id>/kingresd-instance.json   the marker: this directory is ours
//	<id>/pgdata/                  the PostgreSQL data directory
//	<id>/run/                     unix socket directory
//
// The manager refuses to act on a directory without a matching marker, never
// follows a path outside the root, and never runs as root.
package instance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// MarkerName is the name of the marker file inside an instance directory.
const MarkerName = "kingresd-instance.json"

// Errors.
var (
	// ErrNotManaged means the directory has no valid marker of ours.
	ErrNotManaged = errors.New("instance directory is not managed by kingresd")
	// ErrExists means an instance with that id already exists.
	ErrExists = errors.New("instance already exists")
	// ErrNotRunning means the instance is not running.
	ErrNotRunning = errors.New("instance is not running")
	// ErrLeaseRequired means the instance may not be started as a primary now: the
	// start gate (SetStartGate) refused it because its group lease was lost.
	ErrLeaseRequired = errors.New("instance may not start without a lease")
)

// Marker is the content of the marker file.
type Marker struct {
	// NodeID is the id of the instance (the directory name).
	NodeID int `json:"nodeId"`
	// Port is the TCP port the instance was created for.
	Port int `json:"port"`
	// CreatedAt is the creation time.
	CreatedAt time.Time `json:"createdAt"`
	// Magic identifies the file as kingresd's.
	Magic string `json:"magic"`
	// WalPath is the directory pg_wal links to below the WAL root (empty: the WAL is in the data directory).
	WalPath string `json:"walPath,omitempty"`
}

const markerMagic = "kingresd-instance-v1"

// Options configure a Manager.
type Options struct {
	// Root is the directory that holds the instance directories; created if
	// missing.
	Root string
	// BinDir holds initdb and pg_ctl.
	BinDir string
	// SocketDir is the directory below which each instance gets a private
	// directory <id> for its unix socket (default <Root>/<id>/run). It must
	// not be in /tmp.
	SocketDir string
	// Logger receives diagnostic messages; never passwords.
	Logger *slog.Logger
	// StartTimeout and StopTimeout bound pg_ctl waits (default 90s and 60s).
	StartTimeout, StopTimeout time.Duration
	// AllowRoot disables the refusal to run as root (tests of the refusal only).
	AllowRoot bool
	// WalRoot replaces the fixed WAL root (walcheck.Root); tests only.
	WalRoot string
}

// Manager manages the instances below Root.
type Manager struct {
	root, bin, sockBase string
	log                 *slog.Logger
	startTO             time.Duration
	stopTO              time.Duration
	held                holds
	roleMu              sync.Mutex           // guards the read and write of a role file (WriteRole keeps the epoch)
	serviceStopping     atomic.Bool          // StopForShutdown was called: no start follows a wait for a shutdown
	stopTOHook          func() time.Duration // tests only (SetStopTimeoutHook)
	serviceStopCheck    func() bool          // SetServiceStopCheck
	gate                func(id int) error
	started             func(id int) // SetStartedHook
	// beforeStart runs before every start of an instance that is not running, after the gate (SetBeforeStart).
	beforeStart func(ctx context.Context, id int) error
	hookMu      sync.RWMutex      // guards hookKeyFile and hookRecheck
	hookKeyFile HookKeyFileReader // SetHookKeyFileReader
	hookRecheck func()            // SetHookRecheck
	// runner replaces the execution of the PostgreSQL programs in a test (nil: run them).
	runner func(ctx context.Context, prog string, args ...string) (string, error)
	// fsLstat and fsReadDir replace os.Lstat and os.ReadDir in the proofs of RemoveHalfMadeStandby in a test (nil: the os functions).
	fsLstat   func(string) (os.FileInfo, error)
	fsReadDir func(string) ([]os.DirEntry, error)
	// fsRemoveAll replaces os.RemoveAll in removeTree in a test.
	fsRemoveAll func(string) error
	fsReadlink  func(string) (string, error)
	// secrets and ldapVerified are the render policy of this server (SetRenderPolicy): the secrets of its own store and the verification of the LDAP TLS.
	secrets      SecretResolver
	hookLibrary  func() bool // nil: look in the library directory of pg_config (a test sets it)
	ldapVerified func() bool
	// buildOptions replaces the reading of share/BUILD-OPTIONS in a test (nil: read the file).
	buildOptions func() BuildOptions
	// afterPortStep ends setStandbyPort after a step in a test, as a crash would (nil: never).
	afterPortStep func(step string) error
	// The WAL root (phase 20): its path, the reader of a file system type and of the token of an instance under a move, and the starts it refused.
	walRoot      string
	walFsType    func(path string) (string, error)
	walMoveToken WalMoveExpect
	walRef       walRefused
	// procs replaces the reading of /proc in the check of stale lock files in a test (nil: read /proc); see stalelock.go.
	procs procView
	// shm replaces the lookup of shared memory segments in a test (nil: read /proc/sysvipc/shm).
	shm shmView
	// sockProbe replaces the connection to a postmaster socket in the liveness test of a lock, in a test (nil: connect to the Unix socket).
	sockProbe func(path string) bool
	// crashNotes holds the instances whose postmaster was seen to crash and that did not run or stop in an orderly way since (see crashed.go).
	crashMu    sync.Mutex
	crashNotes map[int]bool
}

// New validates the options and returns a Manager.
func New(o Options) (*Manager, error) {
	if os.Geteuid() == 0 && !o.AllowRoot {
		return nil, errors.New("instance: refusing to manage PostgreSQL instances as root")
	}
	root, err := filepath.Abs(o.Root)
	if err != nil || o.Root == "" {
		return nil, invalid("root directory %q", trunc(o.Root))
	}
	bin, err := filepath.Abs(o.BinDir)
	if err != nil || o.BinDir == "" {
		return nil, invalid("PostgreSQL binary directory %q", trunc(o.BinDir))
	}
	for _, exe := range []string{"initdb", "pg_ctl"} {
		st, err := os.Stat(filepath.Join(bin, exe))
		if err != nil || st.IsDir() {
			return nil, fmt.Errorf("instance: %s not found in %s", exe, bin)
		}
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("instance: creating %s: %w", root, err)
	}
	log := o.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	sockBase := ""
	if o.SocketDir != "" {
		if sockBase, err = filepath.Abs(o.SocketDir); err != nil {
			return nil, invalid("socket directory %q", trunc(o.SocketDir))
		}
		if err := os.MkdirAll(sockBase, 0o750); err != nil {
			return nil, fmt.Errorf("instance: creating %s: %w", sockBase, err)
		}
	}
	m := &Manager{sockBase: sockBase, root: root, bin: bin, log: log, startTO: o.StartTimeout, stopTO: o.StopTimeout, walRoot: o.WalRoot}
	if m.startTO == 0 {
		m.startTO = 90 * time.Second
	}
	if m.stopTO == 0 {
		m.stopTO = 60 * time.Second
	}
	return m, nil
}

// Dir returns the instance directory of id after checking the id.
func (m *Manager) Dir(id int) (string, error) {
	if id < 1 || id > 1<<20 {
		return "", invalid("instance id %d", id)
	}
	return filepath.Join(m.root, strconv.Itoa(id)), nil
}

// DataDir returns the PostgreSQL data directory of id.
func (m *Manager) DataDir(id int) (string, error) {
	d, err := m.Dir(id)
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "pgdata"), nil
}

// SocketDir returns the unix socket directory of id.
func (m *Manager) SocketDir(id int) (string, error) {
	d, err := m.Dir(id)
	if err != nil {
		return "", err
	}
	if m.sockBase != "" {
		return filepath.Join(m.sockBase, strconv.Itoa(id)), nil
	}
	return filepath.Join(d, "run"), nil
}

// Spec describes an instance to create.
type Spec struct {
	// ID is the node id (and directory name).
	ID int
	// Settings is the managed configuration. SocketDir is filled in by Init.
	Settings ManagedSettings
	// SuperuserPassword is the password of the role ServiceRole.
	SuperuserPassword string
	// HBA are the managed rules and TLSRequired the TLS mode.
	HBA         []HBARule
	TLSRequired bool
	// Locale is passed to initdb as --locale when not empty.
	Locale string
}

// Init creates the instance directory, runs initdb and writes the managed
// configuration and pg_hba.conf. It does not start the instance. A failure
// removes what it created.
func (m *Manager) Init(ctx context.Context, s Spec) (err error) {
	m.HoldStopped(s.ID, false) // a new instance of this id has no operator stop behind it
	dir, err := m.Dir(s.ID)
	if err != nil {
		return err
	}
	if s.SuperuserPassword == "" || strings.ContainsAny(s.SuperuserPassword, "\r\n\x00") {
		return invalid("the superuser password must be set and single-line")
	}
	if s.Locale != "" && !validLocale(s.Locale) {
		return invalid("locale %q", trunc(s.Locale))
	}
	if _, statErr := os.Lstat(dir); statErr == nil {
		return fmt.Errorf("%w: %s", ErrExists, dir)
	}
	sock, err := m.SocketDir(s.ID)
	if err != nil {
		return err
	}
	if len(sock) > 90 {
		return invalid("socket directory path %q is too long (limit 90 bytes)", trunc(sock))
	}
	s.Settings.SocketDir = filepath.ToSlash(sock)
	// Render before touching the disk so that bad input leaves nothing behind.
	s.Settings.Preload = m.preloadListFor(s.ID)
	managed, err := RenderManaged(s.Settings)
	if err != nil {
		return err
	}
	caps := m.BuildOptions()
	hba, err := RenderHBAForBuildPolicy(s.HBA, s.TLSRequired, NodeTrust{}, &caps, m.policy())
	if err != nil {
		return err
	}
	// The WAL directory below the root (phase 20): the root marker is verified before anything is created, so that a device that is not mounted
	// leaves nothing on the empty mount point; the instance directory below the root and its marker are made first.
	var waldir string
	if s.Settings.WantsWal() {
		if waldir, err = m.prepareWal(s.ID, &s.Settings); err != nil {
			return err
		}
		walSettings := s.Settings
		defer func() {
			if err != nil {
				if rmErr := m.removeWalDirectory(s.ID, walSettings); rmErr != nil {
					m.log.Error("removing the WAL directory of a failed instance", "instance", s.ID, "error", rmErr)
				}
			}
		}()
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return fmt.Errorf("instance: creating %s: %w", dir, err)
	}
	defer func() {
		if err != nil {
			// Only our own fresh directory is removed.
			if rmErr := m.removeTree(dir); rmErr != nil {
				m.log.Error("removing failed instance directory", "dir", dir, "error", rmErr)
			}
		}
	}()
	if err := os.MkdirAll(sock, 0o700); err != nil {
		return err
	}
	if m.sockBase != "" {
		defer func() {
			if err != nil {
				_ = os.RemoveAll(sock)
			}
		}()
	}
	mk, _ := json.Marshal(Marker{NodeID: s.ID, Port: s.Settings.Port, CreatedAt: time.Now().UTC(), Magic: markerMagic, WalPath: waldir})
	if err := os.WriteFile(filepath.Join(dir, MarkerName), mk, 0o600); err != nil {
		return err
	}
	// The instance serves the group the catalog names for its host and port; that is not known yet.
	if err := m.WriteRole(s.ID, Role{Group: GroupUnknown, Role: RolePrimary, Origin: OriginOwn}); err != nil {
		return err
	}
	pw := filepath.Join(dir, "pwfile")
	if err := os.WriteFile(pw, []byte(s.SuperuserPassword+"\n"), 0o600); err != nil {
		return err
	}
	data := filepath.Join(dir, "pgdata")
	args := []string{"-D", data, "-U", ServiceRole, "-E", "UTF8", "--pwfile=" + pw,
		"--auth-local=scram-sha-256", "--auth-host=scram-sha-256", "--data-checksums", "--no-instructions"}
	if s.Locale != "" {
		args = append(args, "--locale="+s.Locale)
	}
	if waldir != "" {
		args = append(args, "--waldir="+waldir)
	}
	out, runErr := m.run(ctx, "initdb", args...)
	_ = os.Remove(pw) // the password does not stay on disk
	if runErr != nil {
		return fmt.Errorf("instance: initdb: %w: %s", runErr, out)
	}
	if err := os.WriteFile(filepath.Join(data, "kingres-managed.conf"), []byte(managed), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(data, ConfigFileName), []byte("# Generated by kingresd. Do not edit: changes are overwritten.\n"), 0o600); err != nil {
		return err
	}
	if err := m.saveSettings(s.ID, s.Settings); err != nil {
		return err
	}
	conf, err := os.OpenFile(filepath.Join(data, "postgresql.conf"), os.O_APPEND|os.O_WRONLY, 0) //nolint:gosec // path below the manager root
	if err != nil {
		return err
	}
	_, werr := conf.WriteString("\n# Managed by kingresd; the settings in this file win.\ninclude 'kingres-managed.conf'\n")
	if cerr := conf.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return werr
	}
	return os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte(hba), 0o600)
}

func validLocale(l string) bool {
	for i := 0; i < len(l); i++ {
		c := l[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' && c != '.' && c != '-' && c != '@' {
			return false
		}
	}
	return l != "" && len(l) < 64
}

// Managed reports whether the directory of id carries our marker, and
// returns the marker.
func (m *Manager) Managed(id int) (Marker, error) {
	dir, err := m.Dir(id)
	if err != nil {
		return Marker{}, err
	}
	// The marker must be a regular file of our own (no symlink).
	p := filepath.Join(dir, MarkerName)
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() {
		return Marker{}, fmt.Errorf("%w: %s", ErrNotManaged, dir)
	}
	b, err := os.ReadFile(p) //nolint:gosec // path below the manager root
	if err != nil {
		return Marker{}, fmt.Errorf("%w: %s", ErrNotManaged, dir)
	}
	var mk Marker
	if err := json.Unmarshal(b, &mk); err != nil || mk.Magic != markerMagic || mk.NodeID != id {
		return Marker{}, fmt.Errorf("%w: %s", ErrNotManaged, dir)
	}
	return mk, nil
}

// Exists reports whether instance id exists and is ours.
func (m *Manager) Exists(id int) bool {
	_, err := m.Managed(id)
	return err == nil
}

// Running reports whether the instance is running (pg_ctl status).
func (m *Manager) Running(ctx context.Context, id int) (bool, error) {
	if _, err := m.Managed(id); err != nil {
		return false, err
	}
	data, _ := m.DataDir(id)
	_, err := m.run(ctx, "pg_ctl", "status", "-D", data)
	if err == nil {
		// pg_ctl status asks only whether the process id of postmaster.pid is alive. After a restart of the container or of the host that id can belong to
		// any new process; a lock file that is proved stale is removed and the instance is not running (issue 65, stalelock.go).
		if m.clearStaleDataLock(id) {
			return false, nil
		}
		return true, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 3 {
		return false, nil
	}
	return false, fmt.Errorf("instance: pg_ctl status: %w", err)
}

// RunningOrUnfinishedCopy is Running for the one case where a data directory that is missing or empty is not an error: the directory of an instance that carries
// the positive mark of an unfinished copy (CopyUnfinishedMarker). A copy that was cut off (pg_basebackup removes its own target when it ends on SIGTERM, or it
// was cut off before its first file) is like that: pg_ctl status answers exit 4 ("not a database cluster directory"), and nothing runs in a directory that has no
// postmaster.pid, so the answer is "not running" and the copy can be thrown away. Without the mark the answer of Running stands, an error: a primary whose
// data directory is missing or empty (an unmounted volume) must stay an error for the callers that decide on it (the start at boot, the failover, the rebuild).
func (m *Manager) RunningOrUnfinishedCopy(ctx context.Context, id int) (bool, error) {
	up, err := m.Running(ctx, id)
	if err == nil || !m.CopyUnfinished(id) {
		return up, err
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 4 {
		data, _ := m.DataDir(id)
		if _, serr := os.Stat(filepath.Join(data, "postmaster.pid")); errors.Is(serr, os.ErrNotExist) {
			return false, nil
		}
	}
	return false, err
}

// Start starts the instance and waits until it accepts connections. Starting
// a running instance is not an error.
func (m *Manager) Start(ctx context.Context, id int) error {
	if err := m.moveGuard(ctx, id, opStart); err != nil {
		return err
	}
	unlock, err := m.lifecycle(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	return m.start(ctx, id)
}

// start brings the instance up. An instance that is up has no operator's stop to keep: every start path (the operator's, a failover, a promotion, a rebuild, a restart)
// ends here, and a start that succeeded clears the mark of HoldStopped.
func (m *Manager) start(ctx context.Context, id int) error {
	err := m.startInstance(ctx, id)
	if err == nil {
		m.HoldStopped(id, false)
	}
	return err
}

func (m *Manager) startInstance(ctx context.Context, id int) error {
	if _, err := m.Managed(id); err != nil {
		return err
	}
	if _, held := m.Restoring(id); held && !startedByRestore(ctx) && !m.RestoringPromoted(id) {
		// An instance that the restore started and that runs is found running: a kingresd that was started again in the middle of a cluster restore (the claim step asks every
		// kingresd to exit) does not start it and does not fail. Only a start of an instance that is down, going down, or of which nothing is known, is refused.
		if up, rerr := m.Running(ctx, id); rerr == nil && up && !postmasterStopping(m.dataDirOf(id)) {
			return nil
		}
		return ErrRestoring
	}
	up, err := m.Running(ctx, id)
	if err != nil {
		return err
	}
	if !up && m.serviceAskedStop() {
		// The orderly stop of the service has begun (this process was asked, or kingresd -stop-instances left its mark): nothing that runs in this kingresd starts an
		// instance now (a restart, the standby agent, the lease manager, a failover); the next start of the service removes the mark and starts what is to run.
		return ErrServiceStopping
	}
	if up {
		// A postmaster that is shutting down is not a running instance: pg_ctl status still says so until the pid file is gone, and a start
		// that took it for running would report success while the instance goes down (a rollback after a stop that outlasted its call).
		// The shutdown is waited for, bounded, and the instance is started after it; a shutdown that does not end is an error.
		if !postmasterStopping(m.dataDirOf(id)) {
			// Found running (a start whose pg_ctl -w ran out of time, but whose postmaster went on): it bound its port, so the
			// port is not provisional any more.
			m.clearNeverStarted(id)
			return nil
		}
		if err := m.waitShutdown(ctx, id); err != nil {
			return err
		}
		if m.serviceAskedStop() {
			return ErrServiceStopping
		}
	}
	if m.gate != nil {
		if err := m.gate(id); err != nil {
			return err
		}
	}
	if err := m.startableData(id); err != nil {
		return err
	}
	// The WAL directory is recognised again at every start by its marker (phase 20): an instance that has a WalRoot, or a move under way, is not started
	// when the directory is not the one its settings name (a device that is not mounted); the retry is the caller's, every 30 seconds.
	if err := m.checkWalAtStart(id); err != nil {
		return err
	}
	if m.beforeStart != nil {
		if err := m.beforeStart(ctx, id); err != nil {
			return fmt.Errorf("instance %d: before the start: %w", id, err)
		}
	}
	// A change of the port of a standby that never ran may have been cut short: the files follow the marker before the start.
	if err := m.reconcileStandbyPort(id); err != nil {
		return err
	}
	// The socket directory may be gone (a reboot empties /run): it is created
	// before every start, not only when the instance is created.
	sock, serr := m.SocketDir(id)
	if serr != nil {
		return serr
	}
	if err := os.MkdirAll(sock, 0o700); err != nil {
		return fmt.Errorf("instance: creating the socket directory: %w", err)
	}
	// The lock of the socket of an instance that is not running: one that names a process that cannot be its postmaster would stop the start (issue 65).
	if data, derr := m.DataDir(id); derr == nil {
		m.clearStaleSocketLocks(sock, data)
	}
	// The rules are made to fit the build that starts now (a method that the build lacks is a reject rule: the server does not start with such a line).
	if n, err := m.refilterHBA(id); err != nil {
		return fmt.Errorf("instance: making the access rules fit the build: %w", err)
	} else if n > 0 {
		m.log.Warn("access rules of a method that this build lacks were written as reject", "instance", id, "rules", n)
	}
	data, _ := m.DataDir(id)
	logPath := filepath.Join(data, "kingres-startup.log")
	// The startup log is appended to by every start: the reason of this start is what comes after the size it had before it.
	var logFrom int64
	var logDirBefore map[string]int64
	logDir, _ := m.LogDir(id)
	pgStart := func() (string, error) {
		var out string
		for try := 1; ; try++ {
			logDirBefore = logDirSizes(logDir)
			if st, serr := os.Stat(logPath); serr == nil {
				logFrom = st.Size()
			} else {
				logFrom = 0
			}
			// pg_ctl runs under its own deadline, not the one of the request: a request that is cancelled in the middle
			// of a start (the caller gave up, the leader ended) must not kill pg_ctl and leave a postmaster that nobody waits for.
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.startTO+startBackstop)
			var err error
			args := []string{"start", "-D", data, "-w", "-t", secs(m.startTO), "-l", logPath}
			if o := startOptionsOf(ctx); o != "" {
				args = append(args, "-o", o)
			}
			out, err = m.run(sctx, "pg_ctl", args...)
			cancel()
			if err != nil || !m.lostListenAddress(id, logPath, logFrom, logDir, logDirBefore) {
				return out, err
			}
			// PostgreSQL goes on when it can bind some of its listen addresses (only a warning, "could not create listen socket"): the instance
			// is up but unreachable on the address that kingresd and the other servers use (the port was taken for a moment, for example as the
			// source port of a connection on the loopback when the port lies in the range the kernel gives to those). Kept, it answers on its
			// socket and nowhere else, and the server never serves. It is stopped and started again, as a start that failed on its port.
			m.log.Warn("the instance started without one of its listen addresses (address already in use); it is stopped and started again", "instance", id, "attempt", try)
			stctx, stcancel := context.WithTimeout(context.WithoutCancel(ctx), m.stopTO+startBackstop)
			sout, serr := m.run(stctx, "pg_ctl", "stop", "-D", data, "-m", "fast", "-w", "-t", secs(m.stopTO))
			stcancel()
			if serr != nil {
				return out, fmt.Errorf("instance: stopping the instance that started without a listen address: %w: %s", serr, sout)
			}
			if try >= listenTries {
				// A port clash by name, not by the luck of a log line: the caller does not try the last good configuration for it.
				return out, &startError{err: errors.New("instance: the instance started without one of its listen addresses (address already in use) on every try; it is stopped"), portInUse: true, listenLost: true}
			}
			select {
			case <-ctx.Done():
				return out, ctx.Err()
			case <-time.After(listenRetryPause):
			}
			// The orderly stop of the service may have begun during the pause: nothing starts an instance then.
			if m.serviceAskedStop() {
				return out, ErrServiceStopping
			}
		}
	}
	out, err := pgStart()
	if err != nil {
		var lost *startError
		if errors.As(err, &lost) && lost.listenLost || errors.Is(err, ErrServiceStopping) || ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return err
		}
		// A start that fails on an override file of the console (a value the host cannot honour) is tried once more with the
		// last file the instance ran with, whoever starts it: a restart of the configuration task, the start after a
		// reboot or a crash, the start of an operator. The fact is left in a mark for the task that asked (P13S-01).
		if up, _ := m.Running(ctx, id); !up && m.fallBackToGoodConfig(id, firstLineOf(out+" "+err.Error())) {
			out, err = pgStart()
		}
		if err != nil {
			// pg_ctl only says that the postmaster stopped; the reason (a port that is taken, a recovery that
			// failed) is in the startup log, so the end of it goes into the error, which the log of kingresd keeps.
			tail, bind := startupLogSince(logPath, logFrom)
			// With the logging collector on the reason of a bind failure is in the log directory, not in the startup log.
			if collected := logDirSince(logDir, logDirBefore); collected != "" {
				bind = bind || bindFailure(collected)
				tail = strings.TrimPrefix(tail+" | log directory: "+foldTail(collected), " | ")
			}
			if tail != "" {
				out += "\nstartup log: " + tail
			}
			return &startError{err: fmt.Errorf("instance: pg_ctl start: %w: %s", err, out), portInUse: bind}
		}
	}
	// The instance ran: its port is not provisional any more (StartStandby).
	m.clearNeverStarted(id)
	// The instance started with this file: every value of it was read at the start, so it is the last good one.
	if gerr := m.MarkConfigGood(id); gerr != nil && !os.IsNotExist(gerr) {
		m.log.Warn("keeping the running override file failed", "instance", id, "error", gerr)
	}
	// A fence that arrived while the start ran wrote its marker and found nothing to stop (FO-14): the gate is asked
	// again, and an instance that came up against it is stopped at once, whoever started it.
	if m.gate != nil {
		if gerr := m.gate(id); gerr != nil {
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.stopTO)
			defer cancel()
			_ = m.StopImmediate(sctx, id)
			return gerr
		}
	}
	if m.started != nil {
		m.started(id)
	}
	m.recheckHook()
	return nil
}

type startOptionsKey struct{}

func startOptionsOf(ctx context.Context) string {
	s, _ := ctx.Value(startOptionsKey{}).(string)
	return s
}

// StartsAsStandby reports whether the directory holds the file that makes PostgreSQL start as a standby.
func (m *Manager) StartsAsStandby(id int) bool {
	data, err := m.DataDir(id)
	if err != nil {
		return false
	}
	for _, f := range []string{"standby.signal", "recovery.signal"} {
		if _, err := os.Stat(filepath.Join(data, f)); err == nil {
			return true
		}
	}
	return false
}

// startableData refuses the start of a directory that would come up as a primary although it is not one (issue 120): an unfinished copy, and a standby by its role
// file whose data directory has neither standby.signal nor recovery.signal. Both are what an interrupted rebuild of an old primary leaves: the role file already
// says standby, so the lease and the start gate do not look at it, while the data are still those of the old primary. The leader's next rebuild finishes it.
// The refusal wraps ErrLeaseRequired: the instance is held back, which is no error of the start of kingresd.
func (m *Manager) startableData(id int) error {
	if m.CopyUnfinished(id) {
		return fmt.Errorf("%w: instance %d holds an unfinished copy; it is started when its rebuild has finished", ErrLeaseRequired, id)
	}
	if !m.MustRole(id).IsStandby() {
		return nil
	}
	data, err := m.DataDir(id)
	if err != nil {
		return err
	}
	for _, f := range []string{"standby.signal", "recovery.signal"} {
		if _, err := os.Stat(filepath.Join(data, f)); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return fmt.Errorf("%w: instance %d is a standby without standby.signal, it would start as a primary", ErrLeaseRequired, id)
}

// StartWithOptions is the start that the restore of an instance makes (it is the only one that a restoring mark lets through), with settings given on the command line of the postmaster (pg_ctl -o, each as -c name=value): they act for this run only and are
// written to no file. The restore of an instance (design 13.2 step 6) starts the restored directory this way, so that the target of the recovery never survives in a file. The
// names and values are the caller's own constants; a value is quoted for the shell that pg_ctl hands the options to.
func (m *Manager) StartWithOptions(ctx context.Context, id int, options []string) error {
	var parts []string
	for _, o := range options {
		if strings.ContainsAny(o, "\x00\r\n") || !strings.Contains(o, "=") {
			return invalid("start option %q", trunc(o))
		}
		parts = append(parts, "-c '"+strings.ReplaceAll(o, "'", `'\''`)+"'")
	}
	ctx = context.WithValue(context.WithValue(ctx, startOptionsKey{}, strings.Join(parts, " ")), restoreStartKey{}, true)
	return m.Start(ctx, id)
}

// Stop stops the instance with a fast shutdown and waits. Stopping a stopped
// instance is not an error.
func (m *Manager) Stop(ctx context.Context, id int) error {
	if err := m.moveGuard(ctx, id, opStop); err != nil {
		return err
	}
	unlock, err := m.lifecycle(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	return m.stop(ctx, id)
}

func (m *Manager) stop(ctx context.Context, id int) error {
	m.clearCrash(id) // an operator stop of an instance that crashed: it stays down
	if up, err := m.RunningOrUnfinishedCopy(ctx, id); err != nil || !up {
		return err
	}
	data, _ := m.DataDir(id)
	to := m.stopTO
	if m.stopTOHook != nil {
		if d := m.stopTOHook(); d > 0 {
			to = d // tests only: a stop that outlasts its own timeout
		}
	}
	out, err := m.run(ctx, "pg_ctl", "stop", "-D", data, "-m", "fast", "-w", "-t", secs(to))
	if err != nil {
		return fmt.Errorf("instance: pg_ctl stop: %w: %s", err, out)
	}
	return nil
}

// Restart stops (if running) and starts the instance. Its result is about the instance: nil means that it runs again after a stop that was asked for, even when
// pg_ctl gave up waiting for the shutdown (a shutdown checkpoint of a large instance takes minutes, and `pg_ctl stop -t` ends long before) and the postmaster went
// on and ended it later: such a stop is slow, not failed, and the caller must not undo its change for it. An error means that the instance does not run with
// the new configuration: the stop failed and the instance still runs, the start failed or was refused (the start gate: a fence, a lease that is not held),
// or the service is stopping.
//
// Once the stop was begun the instance is always started again, also when the caller's context ends in the middle of it (the lease of the task was not confirmed
// in time): an instance that finishes shutting down would otherwise stay down with nobody to start it. The wait for a postmaster that is still shutting down (at
// most restartShutdownBound) and the start (startTO and some room) run under contexts of their own that the caller cannot cancel, with deadlines of their own.
// A request to stop the service ends the wait and refuses the start: the next start of the service starts the instance.
//
// The lock of the instance is held for the whole of it, so another start, stop or restart of this instance waits behind a long shutdown (its own caller's
// context ends that wait); the operator's restart task stays "running" for as long as the shutdown takes.
func (m *Manager) Restart(ctx context.Context, id int) error {
	if err := m.moveGuard(ctx, id, opStop); err != nil {
		return err
	}
	return m.restart(ctx, id, nil)
}

// restart is Restart with an optional step between the stop and the start (phase 20: the adoption of a staged memory change). The step may return a
// function that is called with the error of a failed start: when it returns nil the instance is started once more with what the function restored.
func (m *Manager) restart(ctx context.Context, id int, before func() (func(error) error, error)) error {
	unlock, err := m.lifecycle(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	stopErr := m.stop(ctx, id)
	if stopErr != nil || ctx.Err() != nil {
		// Slow or cut short: wait for the postmaster, if it is shutting down, before the instance is started again.
		if !m.waitWhileStopping(id, restartShutdownBound) {
			return errors.Join(stopErr, ErrServiceStopping)
		}
		if stopErr != nil {
			if up, rerr := m.Running(context.WithoutCancel(ctx), id); rerr == nil && !up {
				if ctx.Err() != nil {
					m.log.Warn("instance: the stop was cut short by its caller; the shutdown ended and the instance is started", "instance", id, "error", stopErr)
				} else {
					m.log.Warn("instance: the stop took longer than the stop timeout; the shutdown ended later and the instance is started", "instance", id, "error", stopErr)
				}
				stopErr = nil
			}
		}
	}
	if m.serviceAskedStop() {
		return errors.Join(stopErr, ErrServiceStopping)
	}
	startCtx := ctx
	if stopErr != nil || ctx.Err() != nil {
		var cancel context.CancelFunc
		startCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), m.startTO+30*time.Second)
		defer cancel()
	}
	if stopErr == nil {
		// a switch-off of the backup left its block until this restart: the instance is down, so the block goes now and it starts without an archive (archive_mode off)
		if uerr := m.UpdateManaged(ctx, id, dropEndedBackupBlock); uerr != nil && !errors.Is(uerr, os.ErrNotExist) {
			m.log.Warn("instance: the block of the switched-off backup could not be removed at the restart", "instance", id, "error", uerr)
		}
	}
	var undo func(error) error
	if before != nil && stopErr == nil {
		var berr error
		if undo, berr = before(); berr != nil {
			return berr
		}
	}
	if serr := m.start(startCtx, id); serr != nil {
		if undo != nil {
			if uerr := undo(serr); uerr != nil {
				return errors.Join(serr, uerr)
			}
			if serr2 := m.start(startCtx, id); serr2 != nil {
				return errors.Join(serr, serr2)
			}
			return ErrStagedRolledBack
		}
		return errors.Join(stopErr, serr)
	}
	return stopErr // nil for a stop that ended late; the stop error when the instance still runs unchanged
}

// ErrServiceStopping is the answer of Restart when it did not start the instance because the service is being stopped (the next start of the service starts it).
var ErrServiceStopping = errors.New("instance: the service is stopping; the instance was not started")

// lifecycleLocks serializes the starts and stops of one instance, by its data directory. `pg_ctl stop -w` waits until the
// pid file of the instance is gone: a start by another caller between the shutdown and that check
// (the standby agent starting a standby that a restart has just stopped) puts a new pid file there and the stop
// waits for the whole of its time and fails, though the instance did shut down. The shutdown paths that must not wait
// (StopImmediate, StopForShutdown) do not take the lock.
var lifecycleLocks sync.Map

// lifecycle takes the lock of an instance and returns the function that gives it back. The wait for the
// lock ends with the caller's context (ST-04): a caller that gave itself a time limit is not held up for as
// long as the holder takes, and the holder's own context is not the waiter's. The lock is a channel of
// one so that it can be waited for with a select.
func (m *Manager) lifecycle(ctx context.Context, id int) (func(), error) {
	data, _ := m.DataDir(id)
	v, _ := lifecycleLocks.LoadOrStore(data, make(chan struct{}, 1))
	ch := v.(chan struct{})
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	default:
	}
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("instance: waiting for another start, stop or restart of instance %d: %w", id, ctx.Err())
	}
}

// Reload asks a running instance to re-read its configuration files.
func (m *Manager) Reload(ctx context.Context, id int) error {
	up, err := m.Running(ctx, id)
	if err != nil {
		return err
	}
	if !up {
		return ErrNotRunning
	}
	data, _ := m.DataDir(id)
	if out, err := m.run(ctx, "pg_ctl", "reload", "-D", data); err != nil {
		return fmt.Errorf("instance: pg_ctl reload: %w: %s", err, out)
	}
	return nil
}

// WriteHBA validates and renders the rules and replaces pg_hba.conf
// atomically; the caller reloads the instance. On a rendering error the file
// is untouched.
func (m *Manager) WriteHBA(id int, rules []HBARule, tlsRequired bool) error {
	return m.writeHBA(id, func() ([]HBARule, bool, error) { return rules, tlsRequired, nil }, true)
}

// WriteHBAKeepingNetwork rewrites pg_hba.conf for a change of something other than the network rules (the transfer rules): the network rules written are the ones that
// the last WriteHBA of this instance wrote, read inside the lock of the rules, so a change of the network rules that was applied meanwhile is never written over with the
// older rules that the caller read before it. An instance that has no such record yet (no WriteHBA of this build has run on it) takes fallback, which is not recorded.
func (m *Manager) WriteHBAKeepingNetwork(id int, fallback []HBARule, fallbackTLS bool) error {
	dir, err := m.Dir(id)
	if err != nil {
		return err
	}
	return m.writeHBA(id, func() ([]HBARule, bool, error) {
		b, err := os.ReadFile(filepath.Join(dir, NetworkFile)) //nolint:gosec // fixed name below the manager root
		if errors.Is(err, os.ErrNotExist) {
			return fallback, fallbackTLS, nil
		}
		if err != nil {
			return nil, false, err
		}
		var rec networkRecord
		if err := json.Unmarshal(b, &rec); err != nil {
			return nil, false, fmt.Errorf("instance: %s: %w", NetworkFile, err)
		}
		return rec.Rules, rec.TLSRequired, nil
	}, false)
}

// NetworkFile is the name of the file in an instance directory that records the network rules that WriteHBA wrote last.
const NetworkFile = "kingres-network.json"

type networkRecord struct {
	Rules       []HBARule `json:"rules"`
	TLSRequired bool      `json:"tlsRequired"`
}

// writeHBA renders and writes pg_hba.conf from the rules that current returns once the lock of the rules is held; record keeps them in NetworkFile.
func (m *Manager) writeHBA(id int, current func() ([]HBARule, bool, error), record bool) error {
	if _, err := m.Managed(id); err != nil {
		return err
	}
	data, err := m.DataDir(id)
	if err != nil {
		return err
	}
	// The trust and the settings are read, and the rules rendered, under the lock: a change of the trust that commits between the read and the write
	// (ReplaceNodeTrust) would otherwise be written over with the old node rules.
	defer hbaLock(data)()
	rules, tlsRequired, err := current()
	if err != nil {
		return err
	}
	trust, err := m.Trust(id)
	if err != nil {
		return err
	}
	// A record of the transfer rules that cannot be read fails closed for the transfers and not for everybody: the rules of the
	// transfers are left out (the roles of the transfers cannot connect until the record is written again), the error is logged and
	// kept visible (TransferDamaged), and every other write of pg_hba.conf goes on.
	transfer, terr := m.Transfer(id)
	m.noteTransfer(id, terr)
	if terr != nil {
		transfer = TransferRules{}
	}
	caps := m.BuildOptions()
	pol := m.policy()
	pol.Transfer = transfer
	text, err := RenderHBAForBuildPolicy(rules, tlsRequired, trust, &caps, pol)
	if err != nil {
		return err
	}
	if record {
		// the record goes with the rules that are about to be written, inside the same lock
		dirp, derr := m.Dir(id)
		if derr != nil {
			return derr
		}
		b, merr := json.Marshal(networkRecord{Rules: rules, TLSRequired: tlsRequired})
		if merr != nil {
			return merr
		}
		if werr := writeDurable(filepath.Join(dirp, NetworkFile), b); werr != nil {
			return werr
		}
	}
	// A promoted standby is a copy of another server's data: its service role has that server's password, so kingresd reaches it over
	// its private socket by peer authentication (StandbyIdentMap). The rule must survive the rewrite of the rules that a primary gets.
	text = withStandbyAccessRule(text, m.IsCopy(id))
	cur, _ := m.Settings(id)
	text = withBackupAccessRule(text, cur.Backup != nil && !cur.Backup.Off, m.IsCopy(id))
	removeStaleHBATemps(data)
	if !m.IsWritable(id) {
		dropHold(data) // a standby has no hold: the rules written for it are the rules
	}
	// The rules of the transfers are written again at every step of a transfer and on a timer. A file that says so already is left as it is: its time tells what
	// the postmaster can have loaded (DoorStamp).
	if !record && rulesUnchanged(data, text) {
		return nil
	}
	// While the instance is held the rules are written behind the hold, not over it (F4-10).
	return writeRulesAt(data, text)
}

// WriteManaged replaces kingres-managed.conf atomically; changes of port,
// listen addresses and preloaded libraries need a restart, others a reload.
func (m *Manager) WriteManaged(id int, s ManagedSettings) error {
	data, err := m.DataDir(id)
	if err != nil {
		return err
	}
	l := settingsLock(data)
	l.Lock()
	defer l.Unlock()
	return m.writeManagedLocked(id, s)
}

// writeManagedLocked is WriteManaged for a caller that holds the lock of the settings.
func (m *Manager) writeManagedLocked(id int, s ManagedSettings) error {
	mk, err := m.Managed(id)
	if err != nil {
		return err
	}
	if s.Port == 0 {
		s.Port = mk.Port
	}
	sock, _ := m.SocketDir(id)
	s.SocketDir = filepath.ToSlash(sock)
	s.Preload = m.preloadListFor(id)
	text, err := RenderManaged(s)
	if err != nil {
		return err
	}
	data, _ := m.DataDir(id)
	if err := writeAtomic(filepath.Join(data, "kingres-managed.conf"), []byte(text)); err != nil {
		return err
	}
	m.markColumnarPreload(id, text)
	s.Preload = ""
	// The placement of the WAL is the manager's and the move's: a caller that built the settings from its own copy keeps it (a writer that changes
	// its own fields and never the WAL fields).
	if cur, cerr := m.Settings(id); cerr == nil && s.WalRoot == "" {
		s.WalRoot, s.WalCluster, s.WalServer, s.WalToken, s.WalDevice = cur.WalRoot, cur.WalCluster, cur.WalServer, cur.WalToken, cur.WalDevice
	}
	return m.saveSettings(id, s)
}

// LogDir returns the directory that holds the instance's log files: the
// log_directory of its managed settings (an administrator can move it through
// updateThisServerSettings), the "log" directory of the data directory when
// none is set.
func (m *Manager) LogDir(id int) (string, error) {
	d, err := m.DataDir(id)
	if err != nil {
		return "", err
	}
	if s, err := m.Settings(id); err == nil && s.LogDirectory != "" {
		return s.LogDirectory, nil
	}
	return filepath.Join(d, "log"), nil
}

func writeAtomic(path string, b []byte) error {
	// A file that can hold a secret (pg_hba.conf and its copies hold the bind password of an ldap rule): a stale temp file is removed first, never written over
	// (its mode would stay), the new one is made with O_EXCL and 0600, written and fsynced, renamed, and the directory is fsynced (design 4.3a A.5).
	defer pathLock(path)()
	tmp := path + ".tmp"
	if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // next to the file that is replaced
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDirOf(filepath.Dir(path))
}

// startBackstop is how long past the -t of pg_ctl its process may live before it is killed (pg_ctl ends itself at -t).
const startBackstop = 30 * time.Second

// startError is the error of a failed pg_ctl start. portInUse says that the startup log written by this start names
// a bind failure ("Address already in use", "could not bind"): the port of the instance is taken by another program.
type startError struct {
	err       error
	portInUse bool
	// listenLost: the instance came up without one of its listen addresses on every try and was stopped (not a failure of pg_ctl).
	listenLost bool
}

func (e *startError) Error() string { return e.err.Error() }
func (e *startError) Unwrap() error { return e.err }

// IsPortInUse reports whether err is a failed start whose startup log shows that the port could not be bound.
func IsPortInUse(err error) bool {
	var se *startError
	return errors.As(err, &se) && se.portInUse
}

// startupLogSince returns the end (at most 2 KiB, newlines folded to " | ") of what kingres-startup.log got after
// offset from, and whether that text names a bind failure. A log that cannot be read gives "" and false.
func startupLogSince(path string, from int64) (tail string, bind bool) {
	f, err := os.Open(path) //nolint:gosec // a fixed name below the data directory
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return "", false
	}
	if from < 0 || from > st.Size() {
		from = 0 // the log was replaced: all of it belongs to this start
	}
	const keep, readMax = 2048, 64 << 10
	off := from
	if st.Size()-off > readMax {
		off = st.Size() - readMax
	}
	b := make([]byte, st.Size()-off)
	n, _ := f.ReadAt(b, off)
	b = b[:n]
	text := string(b)
	bind = bindFailure(text)
	if len(b) > keep {
		text = string(b[len(b)-keep:])
	}
	return strings.Join(strings.Fields(strings.ReplaceAll(text, "\n", " | ")), " "), bind
}

func secs(d time.Duration) string { return strconv.Itoa(int(d.Seconds())) }

// run executes a PostgreSQL program with a clean environment. Its combined
// output (bounded) is returned for error messages; no program here receives a
// password on its command line or in its environment.
func (m *Manager) run(ctx context.Context, prog string, args ...string) (string, error) {
	if m.runner != nil {
		return m.runner(ctx, prog, args...)
	}
	cmd := exec.CommandContext(ctx, filepath.Join(m.bin, prog), args...) //nolint:gosec // fixed program names; arguments are built from validated values
	cmd.Env = append(programEnv(prog, m.bin, os.LookupEnv), testEnvList()...)
	var buf bytes.Buffer
	cmd.Stdout = &limitWriter{w: &buf, n: 8 << 10}
	cmd.Stderr = cmd.Stdout
	// pg_ctl start leaves the postmaster running after it exits; do not wait
	// for pipes the postmaster inherited.
	cmd.WaitDelay = 5 * time.Second
	if prog == "pg_basebackup" {
		defer bindToParent(cmd)()
	}
	err := cmd.Run()
	return strings.TrimSpace(buf.String()), err
}

type limitWriter struct {
	w *bytes.Buffer
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if room := l.n - l.w.Len(); room > 0 {
		if len(p) > room {
			l.w.Write(p[:room])
		} else {
			l.w.Write(p)
		}
	}
	return len(p), nil
}

// WriteIdent replaces pg_ident.conf atomically with the mapping of osUser to
// roles; the caller reloads the instance.
func (m *Manager) WriteIdent(id int, osUser string, roles []string) error {
	if _, err := m.Managed(id); err != nil {
		return err
	}
	data, err := m.DataDir(id)
	if err != nil {
		return err
	}
	// pg_ident.conf is also read, compared and written by SyncAccess, and it is made from the trust that ReplaceNodeTrust changes: same lock as the rules.
	defer hbaLock(data)()
	trust, err := m.Trust(id)
	if err != nil {
		return err
	}
	text, err := RenderIdentWithNodes(osUser, roles, trust)
	if err != nil {
		return err
	}
	text = withStandbyIdentLine(text, osUser, m.IsCopy(id))
	return writeAtomic(filepath.Join(data, "pg_ident.conf"), []byte(text))
}

// SetStartGate installs a check that runs before an instance that is not running
// is started; an error (conventionally wrapping ErrLeaseRequired) refuses the
// start. The lease manager uses it so that an instance that fenced itself is not
// started as a primary again without a lease. Call it before the first Start.
func (m *Manager) SetStartGate(f func(id int) error) { m.gate = f }

// SetStartedHook installs a call that runs after an instance was started by this manager and passed the start gate (an instance found running calls
// nothing). The lease manager uses it to start the lease watchdog of a primary that was restarted (0.3.1): the watchdog ends with its instance, and a
// switchover or failover asked right after a planned restart must find it running. The hook runs with the lock of the instance held and must not
// start, stop or restart an instance. Call it before the first Start.
func (m *Manager) SetStartedHook(f func(id int)) { m.started = f }

// SetBeforeStart installs a step that runs before every start of an instance that is not running, after the gate: the backup feature stages the archive of an instance
// that was made after the switch-on (design 9.3). It runs with the lifecycle lock of the instance held, so it may change the managed settings (UpdateManaged) but must not
// start, stop or restart an instance. An error refuses the start. Call it before the first Start.
func (m *Manager) SetBeforeStart(f func(ctx context.Context, id int) error) { m.beforeStart = f }

// StopImmediate stops the instance with an immediate shutdown (no checkpoint,
// recovery on the next start) and waits. It is the fence of the lease protocol:
// it must be fast and must not depend on clients disconnecting. A stopped
// instance is not an error.
func (m *Manager) StopImmediate(ctx context.Context, id int) error {
	m.clearCrash(id)
	if up, err := m.Running(ctx, id); err != nil || !up {
		return err
	}
	data, _ := m.DataDir(id)
	out, err := m.run(ctx, "pg_ctl", "stop", "-D", data, "-m", "immediate", "-w", "-t", secs(m.stopTO))
	if err != nil {
		return fmt.Errorf("instance: pg_ctl stop -m immediate: %w: %s", err, out)
	}
	return nil
}

// ShutdownRequest is a fast shutdown that was asked for and not yet awaited (RequestShutdown, AwaitShutdown).
type ShutdownRequest struct {
	ID int
	// Postmaster is the identity of the postmaster that was asked (process id and start time, "" when unknown).
	Postmaster string
	deadline   time.Time
}

// RequestShutdown asks the instance for a fast shutdown without waiting (pg_ctl stop -W) and returns what AwaitShutdown
// needs; a stopped instance is not an error and gives a nil request. The wait for the end is bounded by the stop timeout
// counted from this request.
func (m *Manager) RequestShutdown(ctx context.Context, id int) (*ShutdownRequest, error) {
	m.clearCrash(id)
	m.serviceStopping.Store(true) // a start that is waiting for a shutdown must not bring an instance back during the stop of the service
	if up, err := m.Running(ctx, id); err != nil || !up {
		return nil, err
	}
	data, _ := m.DataDir(id)
	ident := postmasterIdentity(data)
	out, err := m.run(ctx, "pg_ctl", "stop", "-D", data, "-m", "fast", "-W")
	if err != nil {
		if up, rerr := m.Running(ctx, id); rerr == nil && !up {
			return nil, nil // it ended between the check and the request
		}
		return nil, fmt.Errorf("instance: pg_ctl stop: %w: %s", err, out)
	}
	return &ShutdownRequest{ID: id, Postmaster: ident, deadline: time.Now().Add(m.stopTO)}, nil
}

// AwaitShutdown waits until the instance of a request is gone or its stop timeout has passed. A nil request is a stopped
// instance and returns at once.
func (m *Manager) AwaitShutdown(ctx context.Context, r *ShutdownRequest) error {
	if r == nil {
		return nil
	}
	for {
		up, err := m.Running(ctx, r.ID)
		if err != nil {
			return err
		}
		if !up {
			return nil
		}
		if time.Now().After(r.deadline) {
			return fmt.Errorf("instance: the instance did not shut down within %s", m.stopTO)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// StopForShutdown is the orderly stop of one instance of the service: it asks the instance for a
// fast shutdown without waiting (pg_ctl stop -W), then calls requested with the
// identity of the postmaster that was asked (process id and start time, "" when
// unknown), and only then waits until the instance is gone or the stop timeout
// has passed. requested runs after PostgreSQL has accepted the request, which
// ends all sessions and admits no new one, so a watchdog told to stand down at
// that moment can no longer cost a write that was acknowledged. Stopping a
// stopped instance is not an error and calls nothing.
func (m *Manager) StopForShutdown(ctx context.Context, id int, requested func(postmaster string)) error {
	return m.StopAllForShutdown(ctx, nil, []int{id}, func(_ int, pm string) {
		if requested != nil {
			requested(pm)
		}
	})
}

// StopAllForShutdown is the orderly stop of the service for all instances of the server. The fast shutdown is asked
// of every instance first, the primaries before the standbys, and only then are the instances awaited. The lease
// watchdog of a primary fences it with an immediate shutdown a few seconds after kingresd stopped renewing the lease,
// unless the stop was requested and the watchdog told to stand down (requested, called with the instance id and the
// postmaster asked), so the request for a primary must never wait for anything else: not for the end of another
// instance's shutdown (a standby in crash recovery on a slow disk, an earlier primary with a long shutdown
// checkpoint) and not for the requests for the standbys, which come after it. An instance that is in both lists is
// asked once, as a primary. Every failure is returned, joined, each with the id of its instance; a failure of one
// instance never keeps the others from being asked and awaited.
func (m *Manager) StopAllForShutdown(ctx context.Context, standbys, primaries []int, requested func(id int, postmaster string)) error {
	var errs []error
	seen := map[int]bool{}
	var asked []*ShutdownRequest
	ask := func(id int, primary bool) {
		if seen[id] {
			return
		}
		seen[id] = true
		r, err := m.RequestShutdown(ctx, id)
		if err != nil {
			errs = append(errs, fmt.Errorf("instance %d: %w", id, err))
			return
		}
		if r != nil && primary && requested != nil {
			requested(id, r.Postmaster)
		}
		asked = append(asked, r)
	}
	for _, id := range primaries {
		ask(id, true)
	}
	for _, id := range standbys {
		ask(id, false)
	}
	for _, r := range asked {
		if err := m.AwaitShutdown(ctx, r); err != nil {
			errs = append(errs, fmt.Errorf("instance %d: %w", r.ID, err))
		}
	}
	return errors.Join(errs...)
}

// postmasterIdentity is the process id and the start time of the postmaster, the
// first and third line of postmaster.pid ("" when unreadable); kingres-watchdog
// reads the same two lines.
func postmasterIdentity(data string) string {
	b, err := os.ReadFile(filepath.Join(data, "postmaster.pid"))
	if err != nil {
		return ""
	}
	lines := strings.Split(string(b), "\n")
	if len(lines) < 3 {
		return ""
	}
	return strings.TrimSpace(lines[0]) + " " + strings.TrimSpace(lines[2])
}

func (m *Manager) dataDirOf(id int) string {
	d, _ := m.DataDir(id)
	return d
}

// postmasterStopping reports that postmaster.pid says the postmaster is shutting down. The file has the pid, the data directory, the start time, the
// port, the socket directory, the listen addresses, the shared memory key and, as line 8, the status ("starting", "ready", "standby", "stopping", padded
// to 8 characters). Both majors write it; the status changes to "stopping" when the shutdown begins, before the shutdown checkpoint, while
// pg_controldata only says "shutting down" once the checkpoint runs. A file with fewer than 8 lines (a postmaster that is still starting) is not
// stopping, and neither is a file whose pid is a zombie or another program (pg_ctl status counts those as running, and a wait for them never ends).
func postmasterStopping(data string) bool {
	b, err := os.ReadFile(filepath.Join(data, "postmaster.pid")) //nolint:gosec // path below the manager root
	if err != nil {
		return false
	}
	lines := strings.Split(strings.ReplaceAll(string(b), string(rune(13)), ""), string(rune(10)))
	if len(lines) < 8 || strings.TrimSpace(lines[7]) != "stopping" {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	return err == nil && pid > 0 && !notAPostmaster(pid)
}

// notAPostmaster reports, from /proc where there is one, that the process pid is a zombie or runs another program than PostgreSQL. Where /proc cannot be
// read nothing is known and the answer is no.
func notAPostmaster(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat") //nolint:gosec // a fixed prefix and a number
	if err != nil {
		return false
	}
	s := string(stat)
	if i := strings.LastIndex(s, ")"); i >= 0 && i+2 < len(s) && s[i+2] == 'Z' {
		return true
	}
	cmd, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline") //nolint:gosec // a fixed prefix and a number
	if err != nil {
		return false
	}
	return !strings.Contains(string(cmd), "postgres") && !strings.Contains(string(cmd), "postmaster")
}

// waitShutdown waits until the instance that is shutting down is gone (the pid file removed), for as long as a stop is allowed to take.
func (m *Manager) waitShutdown(ctx context.Context, id int) error {
	deadline := time.Now().Add(m.stopTO)
	for {
		up, err := m.Running(ctx, id)
		if err != nil {
			return err
		}
		if !up {
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("instance: the postmaster of instance %d is still shutting down after %s; it was not started", id, m.stopTO)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// restartShutdownBound is the longest that Restart waits, after a stop that did not finish in its own time or whose caller went away, for the postmaster to end
// its shutdown before it starts the instance again.
const restartShutdownBound = 30 * time.Minute

// waitWhileStopping waits until a postmaster that is shutting down (its pid file says "stopping") is gone, for at most bound. An instance that runs and is not
// stopping is not waited for. It returns false when the service is asked to stop meanwhile (nothing is started then).
func (m *Manager) waitWhileStopping(id int, bound time.Duration) bool {
	data := m.dataDirOf(id)
	deadline := time.Now().Add(bound)
	for postmasterStopping(data) && time.Now().Before(deadline) {
		if m.serviceAskedStop() {
			return false
		}
		time.Sleep(250 * time.Millisecond)
	}
	return !m.serviceAskedStop()
}

// SetStopTimeoutHook installs a function whose positive value replaces the timeout of the fast stop of Stop and Restart (tests only: a shutdown that outlasts
// the timeout of pg_ctl). Call it before the first stop.
func (m *Manager) SetStopTimeoutHook(f func() time.Duration) { m.stopTOHook = f }

// SetServiceStopCheck installs the check that tells whether the service was asked to stop by the orderly stop of the service (kingresd -stop-instances, a
// separate process, which leaves a mark that the next start of the service removes). While it is true, Restart does not start an instance.
func (m *Manager) SetServiceStopCheck(f func() bool) { m.serviceStopCheck = f }

// serviceAskedStop says that this process was asked to stop the service (RequestShutdown) or that the orderly stop of the service has begun.
func (m *Manager) serviceAskedStop() bool {
	return m.serviceStopping.Load() || (m.serviceStopCheck != nil && m.serviceStopCheck())
}

// ServiceStopping says that the service of this server was asked to stop (this process, or the orderly stop of the service, which leaves a mark): an instance
// is not started then, and a preload change leaves the instances of this server alone.
func (m *Manager) ServiceStopping() bool { return m.serviceAskedStop() }
