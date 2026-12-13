// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Finding is one thing that the check of the surroundings of the store found (design 6.7). The text names a path and a rule, never a value.
type Finding struct {
	Code   string `json:"code"`
	Path   string `json:"path,omitempty"`
	Detail string `json:"detail"`
}

// The codes of the findings.
const (
	FindDirMode     = "directoryMode"
	FindDirOwner    = "directoryOwner"
	FindFileMode    = "fileMode"
	FindSymlink     = "symlink"
	FindStaleTemp   = "staleTempFile"
	FindKeyUnread   = "keyUnreadable"
	FindKeyLocation = "secretKeyLocationWarning"
	// FindLocalKeyBesideExternal: a key file of the default provider still exists although an external key is configured (the old key lies on the disk of the files).
	FindLocalKeyBesideExternal = "localKeyBesideExternalKey"
	// FindLdapLibraryStale: the LDAP kind is held on this server because a running instance still has an older kingres_ldap_password library mapped.
	FindLdapLibraryStale = "ldapLibraryStale"
)

// SurroundOptions are what the check needs from outside the store.
type SurroundOptions struct {
	// BackupRoots are the paths that the product's own documents name for a file backup (for example /var/lib/kingres). With the default key provider, a root that
	// holds both the key and the sealed files means a backup of that path carries both.
	BackupRoots []string
	// Now is the clock (tests).
	Now time.Time
}

// CheckSurroundings is the check that runs at start and every hour (design 6.7): the directory is 0700 and owned by the service user; no file is wider than 0600;
// the key provider is readable; no sealed file is a symlink; no temp file is older than a minute; and a key that lies below a path that the product's backup
// names, with the files. It returns findings; refusing to start is the caller's decision (the umask and the directory of the process are the caller's too).
func (s *Store) CheckSurroundings(o SurroundOptions) []Finding {
	now := o.Now
	if now.IsZero() {
		now = time.Now()
	}
	var out []Finding
	add := func(code, path, detail string) { out = append(out, Finding{Code: code, Path: path, Detail: detail}) }
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(s.dir); err == nil {
			if info.Mode().Perm()&0o077 != 0 {
				add(FindDirMode, s.dir, "the directory of the secrets must be mode 0700")
			}
			if !ownedByService(info) {
				add(FindDirOwner, s.dir, "the directory of the secrets must be owned by the service user")
			}
		}
	}
	ents, err := os.ReadDir(s.dir)
	if err == nil {
		for _, e := range ents {
			p := filepath.Join(s.dir, e.Name())
			li, lerr := os.Lstat(p)
			if lerr != nil {
				continue
			}
			if li.Mode()&os.ModeSymlink != 0 {
				add(FindSymlink, p, "a file of the secrets store is a symbolic link")
				continue
			}
			if runtime.GOOS != "windows" && li.Mode().IsRegular() && li.Mode().Perm()&0o077 != 0 {
				add(FindFileMode, p, "a file of the secrets store must be mode 0600")
			}
			if strings.HasSuffix(e.Name(), ".tmp") && now.Sub(li.ModTime()) > time.Minute {
				add(FindStaleTemp, p, "a temp file older than a minute is left in the secrets store")
			}
		}
	}
	if s.KeyProvider() == "external" {
		if _, err := os.Lstat(filepath.Join(s.dir, keyFile)); err == nil {
			add(FindLocalKeyBesideExternal, filepath.Join(s.dir, keyFile), "an external key is configured and the old key file still lies beside the sealed files: remove it once the files are sealed under the external key")
		}
		if _, err := s.externalRing(); err != nil {
			add(FindKeyUnread, s.keyPath, "the key file of the external provider cannot be read: every secret is unreadable on this server")
		}
	} else if err := s.KeyState(); err != nil {
		add(FindKeyUnread, s.KeyLocation(), "the key of this server cannot be read: every secret is unreadable on this server")
	}
	// The key is a danger only beside sealed files: a store that holds no secret yet (every fresh cluster) has nothing for a backup to carry along with it, and the alert
	// (one for each server, a banner on every page) was raised on the first start (C14). It is raised when the first secret is sealed.
	sealed := false
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".sealed") {
			sealed = true
			break
		}
	}
	if s.KeyProvider() == "file" && sealed {
		dir := filepath.Clean(s.dir)
		for _, r := range o.BackupRoots {
			r = filepath.Clean(r)
			if r == dir || strings.HasPrefix(dir, r+string(filepath.Separator)) {
				add(FindKeyLocation, s.KeyLocation(), "the key is stored beside the sealed files below "+r+": a file backup of that path carries both; set secrets.keyFile to a file outside it")
				break
			}
		}
	}
	s.mu.Lock()
	x := s.extra
	s.mu.Unlock()
	if x != nil {
		out = append(out, x()...)
	}
	return out
}

// WipeAll removes every file of this store: the sealed slots, the tombstones, the temp files and, with the default provider, the key. A key of the external provider
// is the administrator's and stays. It is the wipe of a server that was removed from the cluster or left it (design 8.2).
func (s *Store) WipeAll() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(n, ".sealed") || strings.HasSuffix(n, ".tombstone") || strings.HasSuffix(n, ".tmp") || strings.HasSuffix(n, asideSuffix) || (n == keyFile && s.keyPath == "") {
			if err := removeFile(filepath.Join(s.dir, n)); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return syncDir(s.dir)
}
