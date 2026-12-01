// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package pgtest starts throwaway PostgreSQL instances for integration tests,
// created and managed by the instance manager itself. A test calls Start; it
// is skipped unless KINGRES_PG_BIN names the directory with the KingresDB
// binaries (the tests run inside WSL against the Linux build).
//
// Environment: KINGRES_PG_BIN (required), KINGRES_TEST_ROOT (parent of the
// throwaway directories, default the system temp directory) and
// KINGRES_TEST_PORT_BASE/KINGRES_TEST_PORT_END (default 56000 and 56199).
package pgtest

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
)

// Password is the password of the service role of every test instance.
const Password = "pgtest-service-secret"

// Instance is a running test instance.
type Instance struct {
	// Manager manages it; ID is its node id.
	Manager *instance.Manager
	ID      int
	// Port is the TCP port on 127.0.0.1.
	Port int
	// Root is the directory of the manager.
	Root string
}

// DSN returns a connection string for the service role and database db.
func (i *Instance) DSN(db string) string {
	dsn, err := pgconninfo.Format(pgconninfo.Pair{Key: "host", Value: "127.0.0.1"}, pgconninfo.Pair{Key: "port", Value: strconv.Itoa(i.Port)}, pgconninfo.Pair{Key: "dbname", Value: db},
		pgconninfo.Pair{Key: "user", Value: instance.ServiceRole}, pgconninfo.Pair{Key: "password", Value: Password}, pgconninfo.Pair{Key: "sslmode", Value: "disable"})
	if err != nil {
		panic(err) // test helper: db is a literal
	}
	return dsn
}

// Connect opens a connection as the service role.
func (i *Instance) Connect(t testing.TB, db string) *pgx.Conn {
	t.Helper()
	cfg, err := pgx.ParseConfig(i.DSN(db))
	if err != nil {
		t.Fatal(err)
	}
	c, err := pgx.ConnectConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("connecting to the test instance: %v", err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

var (
	portMu    sync.Mutex
	usedPorts = map[int]bool{}
)

// BinDir returns KINGRES_PG_BIN or "".
func BinDir() string { return os.Getenv("KINGRES_PG_BIN") }

// Available reports whether instances can be started.
func Available() bool { return BinDir() != "" }

// FreePort finds a free TCP port in the test range.
func FreePort(t testing.TB) int {
	t.Helper()
	portMu.Lock()
	defer portMu.Unlock()
	lo, hi := envInt("KINGRES_TEST_PORT_BASE", 56000), envInt("KINGRES_TEST_PORT_END", 56199)
	for p := lo; p <= hi; p++ {
		if usedPorts[p] {
			continue
		}
		l, err := net.Listen("tcp", ":"+strconv.Itoa(p))
		if err != nil {
			continue
		}
		_ = l.Close()
		usedPorts[p] = true // never hand out the same port twice in one test binary
		return p
	}
	t.Fatalf("no free port in %d..%d", lo, hi)
	return 0
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return def
}

// startAttempts is how many ports Start tries before it gives up: a clash is rare, so a second clash in a row
// means something else is wrong with the range.
const startAttempts = 5

// afterPortChosen is a hook of the tests of this package, called with the port an attempt is about to use, before
// the instance is created. Nil in every other test.
var afterPortChosen func(port int)

// portClash is a failed start whose server log names a bind failure on the TCP port.
type portClash struct{ error }

func (e portClash) Unwrap() error { return e.error }

func isPortClash(err error) bool {
	var pc portClash
	return errors.As(err, &pc)
}

// bindFailureInLogs reports whether a log file of the data directory shows that a TCP port could not be bound
// because it was taken. The startup log of pg_ctl is not enough: the test instances run the logging collector, which
// takes the messages of the postmaster before it binds, so the reason is in the files of the log directory. A
// failure on the Unix-domain socket and every other failure is not a clash.
func bindFailureInLogs(dataDir string) bool {
	files, _ := filepath.Glob(filepath.Join(dataDir, "log", "*"))
	files = append(files, filepath.Join(dataDir, "kingres-startup.log"))
	for _, f := range files {
		b, err := os.ReadFile(f) //nolint:gosec // a log of the test instance
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			if (strings.Contains(line, "could not bind IPv4 address") || strings.Contains(line, "could not bind IPv6 address")) &&
				strings.Contains(line, "Address already in use") {
				return true
			}
		}
	}
	return false
}

// retryOnClash runs attempt up to n times, as long as it fails with a port clash; any other error ends it at once.
// The reason: FreePort checks a port and frees it, and the postmaster binds it later, so two test processes with
// the same range can choose one port and the second postmaster exits. The second one then takes a new port.
func retryOnClash(n int, attempt func(i int) error) error {
	var err error
	for i := 0; i < n; i++ {
		if err = attempt(i); err == nil || !isPortClash(err) {
			return err
		}
	}
	return err
}

// create makes, initialises and starts an instance in a new directory. A start that fails on a bind failure
// is repeated in a new directory with a new port (never any other failure); the port of the failed attempt stays
// reserved in this process. replication adds the rule of a standby's base backup.
func create(t testing.TB, hba []instance.HBARule, replication, cleanup bool) *Instance {
	t.Helper()
	if !Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the test that needs a real PostgreSQL instance")
	}
	if hba == nil {
		hba = []instance.HBARule{{Type: "host", Databases: []string{"all"}, Users: []string{"all"},
			Address: "127.0.0.0/8", Method: "scram-sha-256"}}
	}
	var in *Instance
	err := retryOnClash(startAttempts, func(int) error {
		root, err := os.MkdirTemp(os.Getenv("KINGRES_TEST_ROOT"), "kgt-")
		if err != nil {
			t.Fatal(err)
		}
		mgr, err := instance.New(instance.Options{Root: root, BinDir: BinDir()})
		if err != nil {
			_ = os.RemoveAll(root)
			t.Fatal(err)
		}
		cand := &Instance{Manager: mgr, ID: 1, Port: FreePort(t), Root: root}
		if afterPortChosen != nil {
			afterPortChosen(cand.Port)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if err := mgr.Init(ctx, instance.Spec{ID: 1, SuperuserPassword: Password, HBA: hba,
			Settings: instance.ManagedSettings{Port: cand.Port, ListenAddresses: "127.0.0.1", MaxConnections: 50}}); err != nil {
			_ = os.RemoveAll(root)
			t.Fatalf("init: %v", err)
		}
		if replication {
			// Replication connections need a rule that the managed rules cannot
			// express (the keyword "replication" would be quoted); test instances only.
			hbaPath := filepath.Join(root, "1", "pgdata", "pg_hba.conf")
			b, _ := os.ReadFile(hbaPath)
			b = append(b, []byte("host replication kingresd 127.0.0.1/32 scram-sha-256\n")...)
			if err := os.WriteFile(hbaPath, b, 0o600); err != nil {
				_ = os.RemoveAll(root)
				t.Fatal(err)
			}
		}
		if err := mgr.Start(ctx, 1); err != nil {
			clash := instance.IsPortInUse(err) || bindFailureInLogs(filepath.Join(root, "1", "pgdata"))
			_ = os.RemoveAll(root)
			if clash {
				t.Logf("the port %d was taken between the check and the start; trying another: %v", cand.Port, err)
				return portClash{err}
			}
			t.Fatalf("start: %v", err)
		}
		in = cand
		return nil
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if cleanup {
		t.Cleanup(func() {
			c, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			_ = in.Manager.Stop(c, 1)
			_ = os.RemoveAll(in.Root)
		})
	}
	return in
}

// Start creates, starts and registers cleanup of an instance with the given
// managed rules (nil gets a rule that lets any local role in with a password).
func Start(t testing.TB, hba []instance.HBARule) *Instance {
	t.Helper()
	return create(t, hba, false, true)
}

// StartNoCleanup is Start for helpers that outlive one test (a fixture shared
// by the tests of a package): the caller stops and removes the instance with
// Stop. A fixed set of HBA rules lets the service role replicate from
// 127.0.0.1 (for a standby made with pg_basebackup).
func StartNoCleanup(t testing.TB, hba []instance.HBARule) *Instance {
	t.Helper()
	return create(t, hba, true, false)
}

// Stop stops the instance and removes its directory.
func (i *Instance) Stop() {
	c, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_ = i.Manager.Stop(c, 1)
	_ = os.RemoveAll(i.Root)
}

// ConnectRaw opens a service connection to database postgres without test
// cleanup; the caller closes it.
func (i *Instance) ConnectRaw() (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(i.DSN("postgres"))
	if err != nil {
		return nil, err
	}
	return pgx.ConnectConfig(context.Background(), cfg)
}

// FreePortPair returns p and p+1, both free on 127.0.0.1 (a server's REST API
// and the internal API above it).
func FreePortPair(t testing.TB) int {
	t.Helper()
	portMu.Lock()
	defer portMu.Unlock()
	lo, hi := envInt("KINGRES_TEST_PORT_BASE", 56000), envInt("KINGRES_TEST_PORT_END", 56199)
	for p := lo; p < hi; p++ {
		if usedPorts[p] || usedPorts[p+1] {
			continue
		}
		l1, err := net.Listen("tcp", ":"+strconv.Itoa(p))
		if err != nil {
			continue
		}
		l2, err := net.Listen("tcp", ":"+strconv.Itoa(p+1))
		_ = l1.Close()
		if err != nil {
			continue
		}
		_ = l2.Close()
		usedPorts[p], usedPorts[p+1] = true, true
		return p
	}
	t.Fatalf("no free pair of ports in %d..%d", lo, hi)
	return 0
}

// ReleasePorts makes ports handed out by FreePort or FreePortPair available
// again. Only a test that owns every process that used them may call it (the
// multi-server tests do, after stopping their nodes); the shared cluster of a
// test binary never does.
func ReleasePorts(ports ...int) {
	portMu.Lock()
	defer portMu.Unlock()
	for _, p := range ports {
		delete(usedPorts, p)
	}
}

// Major returns the PostgreSQL major of the instance c is connected to (18 or 19), from the
// server's own server_version_num, so that a test asserts the behaviour of the major it runs on.
func Major(t testing.TB, c *pgx.Conn) int {
	t.Helper()
	var s string
	if err := c.QueryRow(context.Background(), "SHOW server_version_num").Scan(&s); err != nil {
		t.Fatalf("server_version_num: %v", err)
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatalf("server_version_num %q: %v", s, err)
	}
	return instance.MajorOfVersionNum(n)
}

// SplitPortRange gives the i-th of n equal parts of the ports lo..hi (the first and the last port of the part). The
// parts do not overlap and each has at least one port; ok is false when the range is too small for n parts or the
// arguments are not valid.
func SplitPortRange(lo, hi, i, n int) (first, last int, ok bool) {
	if n < 1 || i < 0 || i >= n || lo < 1 || hi < lo || (hi-lo+1)/n < 1 {
		return 0, 0, false
	}
	w := (hi - lo + 1) / n
	return lo + i*w, lo + (i+1)*w - 1, true
}

// StandbyPortRange is the range of ports for the standby instances of node i of an n-node cluster in this run:
// KINGRES_TEST_STANDBY_PORT_BASE..KINGRES_TEST_STANDBY_PORT_END (set by scripts/run-wsl-tests.sh, a range of the
// run's own that no other run and no slice of test ports overlaps), cut into n parts, one per node, so that two
// nodes of the cluster never choose the same port either. ok is false when the run has no such range (a test binary
// started by hand): the standby port is then the default of kingresd, the port of the server plus 1000.
func StandbyPortRange(i, n int) (first, last int, ok bool) {
	lo, hi := envInt("KINGRES_TEST_STANDBY_PORT_BASE", 0), envInt("KINGRES_TEST_STANDBY_PORT_END", 0)
	if lo == 0 || hi == 0 {
		return 0, 0, false
	}
	return SplitPortRange(lo, hi, i, n)
}
