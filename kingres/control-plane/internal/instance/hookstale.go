// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// An instance maps the library kingres_ldap_password once, when its postmaster starts. A package upgrade replaces the file, but an instance that has not been
// restarted since still runs the library of the release before, which reads neither the key ring nor the key file of the shared store (design 18 of
// credential-store-040.md): a rekey, or a key file that the administrator provides, would silently turn its stored-password logins off. HookLibraryStale is the check
// that refuses first, before any file of the store is touched.

// hookStaleness tells whether the postmaster of the instance with data directory data runs an older library than the file at soPath. maps reads /proc/<pid>/maps
// (nil or an error: unknown). An instance that is not running (no postmaster.pid) is never stale. The reasons: the file is newer than the start of the postmaster; the
// mapped file is "(deleted)" (replaced by a new inode); the library is in no mapping although the file exists (the instance started before the library was in the
// package).
func hookStaleness(data, soPath string, maps func(pid int) ([]byte, error)) (bool, string) {
	b, err := os.ReadFile(filepath.Join(data, "postmaster.pid")) //nolint:gosec // path below the manager root
	if err != nil {
		return false, ""
	}
	lines := strings.Split(string(b), "\n")
	if len(lines) < 3 {
		return false, ""
	}
	pid, perr := strconv.Atoi(strings.TrimSpace(lines[0]))
	start, serr := strconv.ParseInt(strings.TrimSpace(lines[2]), 10, 64)
	fi, ferr := os.Stat(soPath)
	if perr != nil || pid < 1 || ferr != nil {
		return false, ""
	}
	if maps != nil {
		if m, err := maps(pid); err == nil && len(m) > 0 {
			mapped := false
			for _, ln := range strings.Split(string(m), "\n") {
				if !strings.Contains(ln, HookLibrary) {
					continue
				}
				mapped = true
				if strings.Contains(ln, "(deleted)") {
					return true, "the library file was replaced after the instance started"
				}
			}
			if !mapped {
				return true, "the instance has not loaded the library"
			}
		}
	}
	if serr == nil && fi.ModTime().Unix() > start {
		return true, "the library file is newer than the start of the instance (" + time.Unix(start, 0).UTC().Format(time.RFC3339) + ")"
	}
	return false, ""
}

func procMaps(pid int) ([]byte, error) {
	return os.ReadFile("/proc/" + strconv.Itoa(pid) + "/maps") //nolint:gosec // the maps of a process of this host
}

// HookLibraryStale returns an error that names the first running instance of this server whose preload list has kingres_ldap_password and whose postmaster
// runs an older library than the one installed ("restart the instance first"); nil when every such instance is current or not running.
func (m *Manager) HookLibraryStale(ctx context.Context) error {
	out, err := m.run(ctx, "pg_config", "--pkglibdir")
	if err != nil || out == "" {
		return nil // no installation to compare with: nothing to say
	}
	so := filepath.Join(strings.TrimSpace(out), HookLibrary+".so")
	for _, id := range m.IDs() {
		if !libraryIn(m.fixedPreloadFor(id), HookLibrary) {
			continue
		}
		up, rerr := m.Running(ctx, id)
		if rerr != nil {
			return fmt.Errorf("instance %d: whether it runs cannot be told (%v), so the library it has mapped cannot be checked", id, rerr)
		}
		if !up {
			continue
		}
		data, err := m.DataDir(id)
		if err != nil {
			continue
		}
		if stale, why := hookStaleness(data, so, procMaps); stale {
			return fmt.Errorf("instance %d still runs an older kingres_ldap_password library (%s): restart the instance first, so that the stored LDAP bind password stays readable", id, why)
		}
	}
	return nil
}

// HookKeyFileSetting is the name of the setting that gives the library its key file.
const HookKeyFileSetting = HookLibrary + ".key_file"

// SetHookKeyFileReader installs the question "what value does the running postmaster of instance id have for kingres_ldap_password.key_file". The answer is the
// value the postmaster uses (a PGC_POSTMASTER setting changes only at a restart), not the file on disk: a rendered file says what the NEXT start will use. An error
// or an empty answer means "cannot tell" and counts as not applied. kingresd installs it with a service connection (a read of pg_settings); without it every
// running instance counts as not applied (fail closed).
func (m *Manager) SetHookKeyFileReader(f func(ctx context.Context, id int) (string, error)) {
	m.hookKeyFile = f
}

// SetHookRecheck installs a call that runs, in a goroutine of its own, after EnsureConfig changed a managed file or reloaded an instance because of it, and after
// an instance was started: the points where the answer of HookKeyFileApplied can change between two ticks of the hold. It must be safe to run at any time.
func (m *Manager) SetHookRecheck(f func()) { m.hookRecheck = f }

func (m *Manager) recheckHook() {
	if f := m.hookRecheck; f != nil {
		go f()
	}
}

// keyFileInFile tells whether the managed file of the instance with data directory data carries exactly the line. It is what an instance that is not running
// reads when it starts.
func keyFileInFile(data, line string) bool {
	cb, err := os.ReadFile(filepath.Join(data, "kingres-managed.conf")) //nolint:gosec // path below the manager root
	return err == nil && line != "" && keyFileLine(string(cb)) == line
}

// HookKeyFileApplied is true when every local instance that has the library is, or will be at its next start, on the current kingres_ldap_password.key_file.
// It is evaluated afresh on every call (no memory of an earlier answer, no file time):
//
//   - a running instance is asked for the value its postmaster uses (SetHookKeyFileReader) and it must equal the key file of kingresd; an instance that cannot
//     be asked (no reader, a failed connection or query, an unknown setting) is NOT applied;
//   - a state that cannot be read (Running fails) is NOT applied;
//   - an instance that is not running cannot use a stored password. It counts as applied only when its managed file already carries the current line, which is
//     what its next start reads; a file without the current line keeps the gate closed until EnsureConfig has rendered it, so an instance that is started from
//     an old file is never seen as applied;
//   - a wanted line that cannot be built (no key file, a path with a newline) is NOT applied.
func (m *Manager) HookKeyFileApplied(ctx context.Context) bool {
	for _, id := range m.IDs() {
		preload := m.fixedPreloadFor(id)
		if !libraryIn(preload, HookLibrary) {
			continue
		}
		line := wantedKeyFileLine(preload)
		if line == "" {
			return false
		}
		data, err := m.DataDir(id)
		if err != nil {
			return false
		}
		up, err := m.Running(ctx, id)
		if err != nil {
			return false
		}
		if !up {
			if !keyFileInFile(data, line) {
				return false
			}
			continue
		}
		if m.hookKeyFile == nil {
			return false
		}
		if v, err := m.hookKeyFile(ctx, id); err != nil || v == "" || v != LdapSecretKeyFile() {
			return false
		}
	}
	return true
}
