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
		if up, _ := m.Running(ctx, id); !up {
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

// keyFileApplied tells whether the postmaster of the instance with data directory data runs with the setting kingres_ldap_password.key_file as the renderer writes
// it now (line, from wantedKeyFileLine): the managed file carries exactly that line and was written before the postmaster started. A file that names another path
// (the key file was changed) is not applied. An instance that is not running counts as applied (it reads the file when it starts).
func keyFileApplied(data, line string) bool {
	pb, err := os.ReadFile(filepath.Join(data, "postmaster.pid")) //nolint:gosec // path below the manager root
	if err != nil {
		return true
	}
	lines := strings.Split(string(pb), "\n")
	if len(lines) < 3 {
		return true
	}
	start, err := strconv.ParseInt(strings.TrimSpace(lines[2]), 10, 64)
	if err != nil {
		return true
	}
	conf := filepath.Join(data, "kingres-managed.conf")
	cb, err := os.ReadFile(conf) //nolint:gosec // path below the manager root
	if err != nil || line == "" || keyFileLine(string(cb)) != line {
		return false
	}
	fi, err := os.Stat(conf)
	return err == nil && fi.ModTime().Unix() <= start
}

// HookKeyFileApplied is true when every running local instance that has the library runs with kingres_ldap_password.key_file (see keyFileApplied).
func (m *Manager) HookKeyFileApplied(ctx context.Context) bool {
	for _, id := range m.IDs() {
		if !libraryIn(m.fixedPreloadFor(id), HookLibrary) {
			continue
		}
		if up, _ := m.Running(ctx, id); !up {
			continue
		}
		if data, err := m.DataDir(id); err == nil && !keyFileApplied(data, wantedKeyFileLine(m.fixedPreloadFor(id))) {
			return false
		}
	}
	return true
}
