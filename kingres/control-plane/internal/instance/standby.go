// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// StandbyBaseID is added to a shard group id to make the directory id of the
// standby of that group on a server: the primary of a server is instance 1, so
// the standbys live in 100, 101, ... A server runs at most one standby per
// group (never two instances of one group on one server), so the id is unique on
// the server and deterministic: a restarted kingresd finds its standbys again
// without a database.
const StandbyBaseID = 100

// StandbyDirID is the instance directory id of the standby of a group.
func StandbyDirID(group int32) int { return StandbyBaseID + int(group) }

// IsStandbyDirID reports whether an instance directory id is a standby's.
func IsStandbyDirID(id int) bool { return id >= StandbyBaseID }

// StandbySpec describes a standby to create from a base backup of its primary.
type StandbySpec struct {
	// ID is the directory id (StandbyDirID).
	ID int
	// Settings is the managed configuration (port, TLS, the recovery settings in
	// Extra). SocketDir is filled in.
	Settings ManagedSettings
	// Trust is the set of servers the instance trusts (recorded like the
	// primary's, so that it keeps working after a promotion in a later phase).
	Trust NodeTrust
	// Conninfo is the replication connection string of pg_basebackup: host, port,
	// user and the certificate options, never a password.
	Conninfo string
	// PickPort, when set, chooses the port of the instance after the base backup, right before the first start, and
	// Settings.Port is ignored (the port is chosen at the last moment, so that another program cannot take it during the copy).
	PickPort func() (int, error)
	// Slot is the physical slot created on the primary beforehand.
	Slot string
	// Edit, when set, is used by RebaseStandby: it is applied after the copy to the settings as they are then (under the lock of the managed settings), instead
	// of writing Settings, so that a change another writer made during the copy stays. Settings is then only what the request is checked against.
	Edit func(*ManagedSettings)
	// Point, when set, is called at the named points of the creation ("dir-made": the directory exists and nothing is written in it; "marked": the marker, the
	// mark of an unfinished copy and the role are written; "copying": right before pg_basebackup). Tests only (the fault hook of kingresd): it lets a test end the
	// process in the middle of a creation. Nil in production.
	Point func(point string)
}

// IDs lists the ids of the instance directories that carry our marker, ascending.
func (m *Manager) IDs() []int {
	entries, err := os.ReadDir(m.root)
	if err != nil {
		return nil
	}
	var ids []int
	for _, e := range entries {
		if id, err := strconv.Atoi(e.Name()); err == nil && m.Exists(id) {
			ids = append(ids, id)
		}
	}
	sort.Ints(ids)
	return ids
}

// InitStandby creates the directory of a standby: it takes a base backup of the
// primary over the replication connection (the slot makes the primary keep the
// WAL the standby needs while the copy runs), writes the managed configuration
// of the standby and marks it as a standby with standby.signal. It does not start
// the instance. A failure removes what it created.
func (m *Manager) InitStandby(ctx context.Context, s StandbySpec) (err error) {
	m.HoldStopped(s.ID, false) // a rebuilt standby has no operator stop behind it
	dir, err := m.Dir(s.ID)
	if err != nil {
		return err
	}
	if !IsStandbyDirID(s.ID) {
		return invalid("instance id %d is not a standby id", s.ID)
	}
	if s.Conninfo == "" || s.Slot == "" {
		return invalid("a standby needs a connection string and a slot")
	}
	if err := s.Trust.Validate(); err != nil {
		return err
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
	s.Settings.Preload = m.preloadListFor(s.ID)
	chk := s.Settings
	if s.PickPort != nil {
		chk.Port = 1024 // a placeholder: the real port comes after the copy; this render only checks the other settings
		s.Settings.Port = 0
	}
	if _, err := RenderManaged(chk); err != nil {
		return err
	}
	// The WAL below the root (phase 20): the standby inherited WalRoot from the own instance of the server and makes its own directory and token; the
	// root marker is verified first. A failure removes the directory it made, so that a second try is not refused by a non-empty --waldir.
	var waldir string
	if s.Settings.WantsWal() {
		s.Settings.WalToken = ""
		if waldir, err = m.prepareWal(s.ID, &s.Settings); err != nil {
			return err
		}
		walSettings := s.Settings
		defer func() {
			if err != nil {
				if rmErr := m.removeWalDirectory(s.ID, walSettings); rmErr != nil {
					m.log.Error("removing the WAL directory of a failed standby", "instance", s.ID, "error", rmErr)
				}
			}
		}()
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return fmt.Errorf("instance: creating %s: %w", dir, err)
	}
	defer func() {
		if err != nil {
			if rmErr := os.RemoveAll(dir); rmErr != nil {
				m.log.Error("removing failed standby directory", "dir", dir, "error", rmErr)
			}
			_ = os.RemoveAll(sock)
		}
	}()
	if s.Point != nil {
		s.Point("dir-made")
	}
	if err := os.MkdirAll(sock, 0o700); err != nil {
		return err
	}
	mk, _ := json.Marshal(Marker{NodeID: s.ID, Port: s.Settings.Port, CreatedAt: time.Now().UTC(), Magic: markerMagic, WalPath: waldir})
	if err := writeAtomic(filepath.Join(dir, MarkerName), mk); err != nil {
		return err
	}
	// The mark comes before anything of the copy; the agent removes it when the standby is complete (F2-08).
	if err := m.MarkCopyUnfinished(s.ID); err != nil {
		return err
	}
	if err := m.markNeverStarted(s.ID); err != nil {
		return err
	}
	if err := m.WriteRole(s.ID, Role{Group: int32(s.ID - StandbyBaseID), Role: RoleStandby, Origin: OriginCopy}); err != nil {
		return err
	}
	if err := m.SetTrust(s.ID, s.Trust); err != nil {
		return err
	}
	if s.Point != nil {
		s.Point("marked")
	}
	data := filepath.Join(dir, "pgdata")
	// -X stream: the WAL needed to make the copy consistent travels on a second
	// connection; -w: never ask for a password (the certificate authenticates).
	bbArgs := []string{"-D", data, "-d", s.Conninfo, "-X", "stream", "-S", s.Slot, "--checkpoint=fast", "-w", "--no-password"}
	if waldir != "" {
		bbArgs = append(bbArgs, "--waldir="+waldir)
	}
	if s.Point != nil {
		s.Point("copying")
	}
	out, runErr := m.run(ctx, "pg_basebackup", bbArgs...)
	if runErr != nil {
		return fmt.Errorf("instance: pg_basebackup: %w: %s", runErr, out)
	}
	if err := removeMovedWalDirs(data); err != nil {
		return err
	}
	if err := endCopiedHold(data); err != nil {
		return err
	}
	if s.PickPort != nil {
		// The port is chosen now, after the copy that took the time, so that the time between the choice and the first start
		// is short. The marker is written again with it: until then it said 0.
		p, perr := s.PickPort()
		if perr != nil {
			return perr
		}
		s.Settings.Port = p
		mk, _ := json.Marshal(Marker{NodeID: s.ID, Port: p, CreatedAt: time.Now().UTC(), Magic: markerMagic, WalPath: waldir})
		if err := writeAtomic(filepath.Join(dir, MarkerName), mk); err != nil {
			return err
		}
	}
	// The preload list is read now, after the copy that took the time, and not before it: a change of the list (the preload task writes it on this
	// server) during the copy would otherwise leave the standby with the old list, and the restart order of that task, made before the standby was in
	// the catalog, does not name it, so nothing would load the library there (and a promoted standby without it refuses every DDL statement of pgaudit).
	s.Settings.Preload = m.preloadListFor(s.ID)
	managed, err := RenderManaged(s.Settings)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(data, "kingres-managed.conf"), []byte(managed), 0o600); err != nil {
		return err
	}
	if err := m.seedStandbyOverride(data); err != nil {
		return err
	}
	if err := m.saveSettings(s.ID, s.Settings); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(data, "standby.signal"), nil, 0o600)
}

// StandbyIdentMap is the pg_ident.conf map that lets kingresd, running as the
// operating system user it runs as, connect to a standby over the unix socket as
// the service role without a password. A standby is a copy of another server's
// data, so its service role has that server's password, not this one's; the
// socket directory is private to the user, which is the same trust as the password
// file of the data directory.
const StandbyIdentMap = "kingres_standby"

// SyncAccess makes pg_hba.conf and pg_ident.conf of the standby instance to the
// ones of the primary instance from, plus the rule that lets kingresd in through
// the unix socket (StandbyIdentMap), replacing a file only when it differs, and
// reloads the standby when one changed and it runs. It reports whether it changed
// anything.
func (m *Manager) SyncAccess(ctx context.Context, from, to int, osUser string) (bool, error) {
	if from == to && !m.IsCopy(to) {
		// An instance that is the source of its own rules and is not a copy has nothing to add.
		return false, nil
	}
	// from == to for a copy: a server whose only instance is a standby (the old primary that was rebuilt as a standby of the new one, with no
	// primary left on the server) has no other instance to take the rules from. Its own files are made right: the rule that lets kingresd in
	// through the unix socket is added when it is missing (the transformation below does nothing when it is there, so nothing is written
	// at every round). Without it kingresd cannot reach the standby, which has the new primary's service password (round 2).

	src, err := m.DataDir(from)
	if err != nil {
		return false, err
	}
	dst, err := m.DataDir(to)
	if err != nil {
		return false, err
	}
	if _, err := m.Managed(to); err != nil {
		return false, err
	}
	changed, err := m.syncAccessLocked(from, to, osUser, src, dst)
	if err != nil || !changed {
		return false, err
	}
	// The reload is made after the lock is let go: the files are on disk, and the reload of another writer reads them as they are then.
	if up, _ := m.Running(ctx, to); up {
		return true, m.Reload(ctx, to)
	}
	return true, nil
}

// syncAccessLocked is the read, compare and write of SyncAccess, under the lock of the rules of dst.
func (m *Manager) syncAccessLocked(from, to int, osUser, src, dst string) (bool, error) {
	defer hbaLock(dst)()
	q, err := hbaName(osUser)
	if err != nil {
		return false, err
	}
	changed := false
	for _, f := range []string{"pg_hba.conf", "pg_ident.conf"} {
		// A source that is held (its writes are stopped for a switchover) has the hold rules in pg_hba.conf: the rules to copy are the ones it
		// will have again, and the standbys of other groups on this server must keep admitting clients (F4-10).
		var b []byte
		var err error
		if f == "pg_hba.conf" {
			b, err = rulesAt(src)
		} else {
			b, err = os.ReadFile(filepath.Join(src, f)) //nolint:gosec // fixed names below the manager root
		}
		if err != nil && from == to && errors.Is(err, os.ErrNotExist) {
			return false, nil // a directory without rules of its own has nothing to add its rule to
		}
		if err != nil {
			return false, fmt.Errorf("instance: reading %s: %w", f, err)
		}
		var want string
		want = string(b)
		if f == "pg_hba.conf" {
			// The copy is for this host: a rule of a method that its build lacks is a reject rule here.
			want, _ = FilterHBAForBuild(want, m.BuildOptions())
			if m.policy().LdapUnverified {
				want, _ = RejectLdapLines(want) // the TLS of the directory is checked on this host too
			}
			// A source that is itself a standby (or a rewound former primary) has the rule already.
			if !strings.Contains(want, "peer map="+StandbyIdentMap) {
				want = "local   all  " + ServiceRole + "  peer map=" + StandbyIdentMap + "\n" + want
			}
			// A copy has the service password of its source, so the replication rule of the backup connection (scram on the source) is a peer rule here.
			want = withBackupAccessRule(want, strings.Contains(want, backupAccessLine) || strings.Contains(want, copyBackupAccessLine), true)
		} else if line := StandbyIdentMap + " " + q + " " + ServiceRole + "\n"; !strings.Contains(want, line) {
			want += line
		}
		have, err := os.ReadFile(filepath.Join(dst, f)) //nolint:gosec // fixed names below the manager root
		if err == nil && string(have) == want {
			continue
		}
		if err := writeAtomic(filepath.Join(dst, f), []byte(want)); err != nil {
			return false, err
		}
		changed = true
	}
	if !m.IsWritable(to) {
		dropHold(dst) // a standby has no hold; copies made by releases up to 0.5.6 can have the file of a held primary
	}
	// The record of the transfer rules goes with the text: a standby that is promoted writes pg_hba.conf from its own record, and a record that it never had would
	// drop the rules of the transfers at the first write.
	if from != to {
		c, err := m.syncTransferRecord(from, to)
		if err != nil {
			return changed, err
		}
		changed = changed || c
	}
	return changed, nil
}

// EnsureCopyAccess makes the access files of a data directory that was put into the instance (a restore) let kingresd in, when the instance is a copy of another server's
// data: its service role has that server's password, so kingresd logs in by peer authentication, and a directory that was taken from the instance while it was an
// original has neither the rule nor the line of pg_ident.conf. The rules of a held directory are changed behind the hold and in it. It does nothing for an instance
// that is not a copy (the peer rule of a directory that was taken from a copy lets the original in as well, by the same operating system user). A directory without a
// readable pg_hba.conf or pg_ident.conf is an error. It reports whether it changed anything and reloads a running instance then.
func (m *Manager) EnsureCopyAccess(ctx context.Context, id int, osUser string) (bool, error) {
	if !m.IsCopy(id) {
		return false, nil
	}
	data, err := m.DataDir(id)
	if err != nil {
		return false, err
	}
	changed, err := ensureCopyAccessLocked(data, osUser)
	if err != nil || !changed {
		return false, err
	}
	if up, _ := m.Running(ctx, id); up {
		return true, m.Reload(ctx, id)
	}
	return true, nil
}

func ensureCopyAccessLocked(data, osUser string) (bool, error) {
	defer hbaLock(data)()
	if _, err := hbaName(osUser); err != nil {
		return false, err
	}
	rules, err := rulesAt(data)
	if err != nil {
		return false, fmt.Errorf("instance: reading pg_hba.conf: %w", err)
	}
	active, err := os.ReadFile(filepath.Join(data, "pg_hba.conf")) //nolint:gosec // fixed names below the manager root
	if err != nil {
		return false, fmt.Errorf("instance: reading pg_hba.conf: %w", err)
	}
	identPath := filepath.Join(data, "pg_ident.conf")
	ident, err := os.ReadFile(identPath) //nolint:gosec // fixed names below the manager root
	if err != nil {
		return false, fmt.Errorf("instance: reading pg_ident.conf: %w", err)
	}
	want := withStandbyAccessRule(string(rules), true)
	want = withBackupAccessRule(want, strings.Contains(want, backupAccessLine) || strings.Contains(want, copyBackupAccessLine), true)
	changed := false
	if want != string(rules) || !strings.Contains(string(active), "peer map="+StandbyIdentMap) {
		if err := writeRulesAt(data, want); err != nil {
			return false, err
		}
		changed = true
	}
	if wantIdent := withStandbyIdentLine(string(ident), osUser, true); wantIdent != string(ident) {
		if err := writeAtomic(identPath, []byte(wantIdent)); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

// Rewind (it answers what pg_rewind printed, with --progress) brings the stopped data directory of instance id back in line with the
// primary that conninfo names (pg_rewind): it is for a standby whose history
// diverged from the primary's (a former primary), where it is cheaper than a new
// base backup. The source connection needs a database role, so conninfo names a
// database. The caller falls back to a new base backup when it fails.
//
// A former primary that was stopped with an immediate shutdown (a fence) was not shut down cleanly: pg_rewind then
// starts it in single-user mode to finish its crash recovery and stops it again (the program's default,
// --ensure-shutdown; the configuration of the instance, with the extension in shared_preload_libraries, is the one
// it runs with). A failure of that, or of the rewind itself, is the caller's reason to take a base backup (design
// 6.2 step 3 and 4, open point 11).
func (m *Manager) Rewind(ctx context.Context, id int, conninfo string) (string, error) {
	if err := m.moveGuard(ctx, id, opRebuild); err != nil {
		return "", err
	}
	if err := m.rewindable(ctx, id); err != nil {
		return "", err
	}
	data, _ := m.DataDir(id)
	out, err := m.run(ctx, "pg_rewind", "--progress", "--target-pgdata="+data, "--source-server="+conninfo)
	if err != nil {
		return out, fmt.Errorf("instance: pg_rewind: %w: %s", err, out)
	}
	if err := endCopiedHold(data); err != nil {
		return out, err
	}
	return out, os.WriteFile(filepath.Join(data, "standby.signal"), nil, 0o600)
}

// StartAsStandby makes the stopped directory of a former primary a standby that needs no pg_rewind: it only writes standby.signal. The caller has
// shown that nothing is to be rewound (pg_rewind --dry-run said so on a directory whose state is "shut down"): the shutdown checkpoint of the old
// primary is where the history of the new primary parts from it, so the instance replays the new timeline from its own checkpoint.
func (m *Manager) StartAsStandby(ctx context.Context, id int) error {
	if err := m.moveGuard(ctx, id, opRebuild); err != nil {
		return err
	}
	if err := m.rewindable(ctx, id); err != nil {
		return err
	}
	data, _ := m.DataDir(id)
	return os.WriteFile(filepath.Join(data, "standby.signal"), nil, 0o600)
}

// RewindDryRun runs pg_rewind --dry-run --progress against the same source and returns what it printed: where the
// histories parted and how much would be copied. The target is not modified, except that pg_rewind finishes its crash
// recovery first when it was not shut down cleanly (the shutdown checkpoint it leaves is the end of its WAL).
func (m *Manager) RewindDryRun(ctx context.Context, id int, conninfo string) (string, error) {
	if err := m.rewindable(ctx, id); err != nil {
		return "", err
	}
	data, _ := m.DataDir(id)
	out, err := m.run(ctx, "pg_rewind", "--dry-run", "--progress", "--target-pgdata="+data, "--source-server="+conninfo)
	if err != nil {
		return out, fmt.Errorf("instance: pg_rewind --dry-run: %w: %s", err, out)
	}
	return out, nil
}

func (m *Manager) rewindable(ctx context.Context, id int) error {
	if _, err := m.Managed(id); err != nil {
		return err
	}
	if up, err := m.Running(ctx, id); err != nil || up {
		if err != nil {
			return err
		}
		return errors.New("instance: pg_rewind needs the instance stopped")
	}
	return nil
}

// ControlData reads pg_controldata of the stopped or running instance: the lines "name: value" as a map.
func (m *Manager) ControlData(ctx context.Context, id int) (map[string]string, error) {
	data, err := m.DataDir(id)
	if err != nil {
		return nil, err
	}
	out, err := m.run(ctx, "pg_controldata", "-D", data)
	if err != nil {
		return nil, fmt.Errorf("instance: pg_controldata: %w: %s", err, out)
	}
	res := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			res[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return res, nil
}

// RebaseStandby replaces the data directory of instance id with a base backup of the primary that s.Conninfo names and
// makes it a standby (standby.signal and the managed configuration of s.Settings). Everything outside the data
// directory (marker, role file, trust, settings, the files next to them) stays: it is for a former primary whose
// pg_rewind failed, where the instance directory is the server's own and must not be created again. The instance must
// be stopped, and the caller has proved that it may be overwritten (a role file that says standby and the mark of an
// unfinished copy). A failure leaves the data directory incomplete, which the mark says.
func (m *Manager) RebaseStandby(ctx context.Context, id int, s StandbySpec) error {
	mk, err := m.Managed(id)
	if err != nil {
		return err
	}
	if s.Conninfo == "" || s.Slot == "" {
		return invalid("a standby needs a connection string and a slot")
	}
	if err := m.moveGuard(ctx, id, opRebuild); err != nil {
		return err
	}
	if up, err := m.RunningOrUnfinishedCopy(ctx, id); err != nil || up {
		if err != nil {
			return err
		}
		return errors.New("instance: the instance must be stopped before its data directory is replaced")
	}
	s.Settings.SocketDir = ""
	if sock, err := m.SocketDir(id); err == nil {
		s.Settings.SocketDir = filepath.ToSlash(sock)
	}
	if s.Settings.Port == 0 {
		s.Settings.Port = mk.Port
	}
	s.Settings.Preload = m.preloadListFor(id) // read again after the copy, below
	if _, err := RenderManaged(s.Settings); err != nil {
		return err
	}
	data, err := m.DataDir(id)
	if err != nil {
		return err
	}
	// An instance whose WAL is below the root keeps its placement; before the copy the pg_wal directory below the root is emptied (that directory only, after
	// the marker of the instance matched), because pg_basebackup --waldir refuses a directory that is not empty. Without this the automatic repair of
	// a standby would fail every time.
	bbArgs := []string{"-D", data, "-d", s.Conninfo, "-X", "stream", "-S", s.Slot, "--checkpoint=fast", "-w", "--no-password"}
	if cur, cerr := m.Settings(id); cerr == nil && cur.WantsWal() {
		s.Settings.WalRoot, s.Settings.WalCluster, s.Settings.WalServer, s.Settings.WalToken, s.Settings.WalDevice =
			cur.WalRoot, cur.WalCluster, cur.WalServer, cur.WalToken, cur.WalDevice
		if err := m.checkRootMarker(cur.WalCluster, cur.WalServer); err != nil {
			return err
		}
		waldir, err := m.emptyWalOf(id, cur)
		if err != nil {
			return err
		}
		bbArgs = append(bbArgs, "--waldir="+waldir)
	}
	if err := os.RemoveAll(data); err != nil {
		return fmt.Errorf("instance: removing the old data directory: %w", err)
	}
	out, runErr := m.run(ctx, "pg_basebackup", bbArgs...)
	if runErr != nil {
		return fmt.Errorf("instance: pg_basebackup: %w: %s", runErr, out)
	}
	if err := removeMovedWalDirs(data); err != nil {
		return err
	}
	if err := endCopiedHold(data); err != nil {
		return err
	}
	// The list is read after the copy (see InitStandby): a change during the copy must reach the standby.
	s.Settings.Preload = m.preloadListFor(id)
	// The settings are written under the lock that every writer of them takes; with an edit they are the ones recorded now, not the ones read before the copy.
	l := settingsLock(data)
	l.Lock()
	defer l.Unlock()
	if s.Edit != nil {
		if cur, err := m.Settings(id); err == nil {
			s.Edit(&cur)
			cur.SocketDir, cur.Preload = s.Settings.SocketDir, s.Settings.Preload
			if cur.Port == 0 {
				cur.Port = s.Settings.Port
			}
			s.Settings = cur
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		} else {
			s.Edit(&s.Settings)
		}
	}
	managed, err := RenderManaged(s.Settings)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(data, "kingres-managed.conf"), []byte(managed), 0o600); err != nil {
		return err
	}
	if err := m.saveSettings(id, s.Settings); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(data, "standby.signal"), nil, 0o600)
}

// withStandbyAccessRule adds, for an instance that is a copy of another server's data (a standby, or a promoted standby), the rule
// that lets kingresd in over the unix socket by peer authentication; the text of a primary's rules does not have it.
func withStandbyAccessRule(hba string, isCopy bool) string {
	if !isCopy || strings.Contains(hba, "peer map="+StandbyIdentMap) {
		return hba
	}
	return "local   all  " + ServiceRole + "  peer map=" + StandbyIdentMap + "\n" + hba
}

// withStandbyIdentLine adds the line of pg_ident.conf that maps the operating system user of kingresd to the service role for such
// an instance. A name that pg_hba.conf cannot carry leaves the text as it is.
func withStandbyIdentLine(ident, osUser string, isCopy bool) string {
	if !isCopy {
		return ident
	}
	q, err := hbaName(osUser)
	if err != nil {
		return ident
	}
	line := StandbyIdentMap + " " + q + " " + ServiceRole + "\n"
	if strings.Contains(ident, line) {
		return ident
	}
	if !strings.HasSuffix(ident, "\n") {
		ident += "\n"
	}
	return ident + line
}

// seedStandbyOverride gives a standby copy the override file of this server instead of the one the base backup carried.
// The copy holds the file of the server that ran the primary, with its server-level values; this server's instance 1 holds
// what the configuration task wrote for it, or the empty file when it holds nothing (P13S-05). The files that belong to
// the instance that was copied (the last good file, the previous one, the rollback mark) are removed.
func (m *Manager) seedStandbyOverride(data string) error {
	override := EmptyConfigText
	if t, err := m.ReadConfig(1); err == nil && t != "" {
		override = t
	}
	if err := writeAtomic(filepath.Join(data, ConfigFileName), []byte(override)); err != nil {
		return err
	}
	for _, suffix := range []string{".good", ".prev", ".rolledback"} {
		_ = os.Remove(filepath.Join(data, ConfigFileName+suffix))
	}
	return nil
}

// keptConfigName is the copy of the override file of an instance that is rebuilt, next to its data directory.
const keptConfigName = "kingres-config.kept"

// KeepOwnConfig puts the override file of instance id aside before its data directory is rewound or replaced. A copy
// that is there already stays: it is the one of an attempt that did not finish, and the data directory may hold the
// primary's file by now.
func (m *Manager) KeepOwnConfig(id int) error {
	dir, err := m.Dir(id)
	if err != nil {
		return err
	}
	kept := filepath.Join(dir, keptConfigName)
	if _, err := os.Stat(kept); err == nil || !errors.Is(err, os.ErrNotExist) {
		return err
	}
	text := []byte(EmptyConfigText)
	b, err := os.ReadFile(filepath.Join(dir, "pgdata", ConfigFileName)) //nolint:gosec // fixed names below the manager root
	switch {
	case err == nil:
		text = b
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	return writeAtomic(kept, text)
}

// RestoreOwnConfig writes the file that KeepOwnConfig put aside into the data directory, and removes the files that
// belong to the instance that was copied.
func (m *Manager) RestoreOwnConfig(id int) error {
	dir, err := m.Dir(id)
	if err != nil {
		return err
	}
	kept := filepath.Join(dir, keptConfigName)
	b, err := os.ReadFile(kept) //nolint:gosec // fixed name below the manager root
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	data := filepath.Join(dir, "pgdata")
	if err := writeAtomic(filepath.Join(data, ConfigFileName), b); err != nil {
		return err
	}
	for _, suffix := range []string{".good", ".prev", ".rolledback"} {
		_ = os.Remove(filepath.Join(data, ConfigFileName+suffix))
	}
	return os.Remove(kept)
}
