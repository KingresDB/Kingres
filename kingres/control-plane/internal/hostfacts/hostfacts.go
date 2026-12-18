// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package hostfacts reads what this server's operating system has of the things that the authentication methods and the optional packages of phase 16
// depend on: the options of the installation (share/BUILD-OPTIONS), the optional packages (share/packages/<name>.json), the Kerberos keytab file, the PAM
// service file and the TLS verification setting of the LDAP client library. Every read is read-only and bounded; a keytab is only looked at (owner, mode,
// size), never read.
package hostfacts

import (
	"encoding/json"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// The places that the packages and the guide fix.
const (
	KeytabPath = "/etc/kingres/krb5.keytab"
	PamPath    = "/etc/pam.d/kingres"
)

// maxFile bounds what is read of a small text file.
const maxFile = 64 << 10

// FileInfo is what the check of a file needs of it.
type FileInfo struct {
	Size     int64
	Mode     os.FileMode
	UID, GID int
	IsDir    bool
}

// Reader reads the facts of one server. The zero value of every field takes the default of the installed layout; tests set them.
type Reader struct {
	// CdcDir is the directory of the record of the change data capture package (kingres-cdc.json); empty takes DefaultCdcDir.
	CdcDir string
	// CdcRoot, CdcSocket and Meminfo are the tree of the change data capture package, its runner socket and /proc/meminfo (empty: the defaults; tests set them).
	CdcRoot, CdcSocket, Meminfo string
	// BinDir is the binary directory of the installation (its parent holds share).
	BinDir string
	// Keytab and Pam are the paths of the two files.
	Keytab, Pam string
	// LdapConfs are the system files of the LDAP client library, in the order of precedence (later wins).
	LdapConfs []string
	// Home is the home directory of the service user (its .ldaprc counts). Dirs lists the data directories of the instances: a backend runs with its data
	// directory as the current directory, and OpenLDAP reads ldaprc from there.
	Home string
	Dirs func() []string
	// Getenv reads the environment of the service (os.Getenv by default).
	Getenv func(string) string
	// Stat gives the owner and the mode of a file (the operating system's by default).
	Stat func(path string) (FileInfo, error)
	// CanRead reports whether the service user can open the file for reading (it opens it by default).
	CanRead func(path string) bool
	// ServiceGID gives the numeric id of the service group (the group "kingres" of the packages; the group of the running process when there is none). A negative
	// value means the group cannot be told, and the group of the keytab is not judged.
	ServiceGID func() int
}

// DefaultCdcDir is where the package of change data capture installs (its files are under /opt/kingres-cdc, not in the prefix of the installation).
const DefaultCdcDir = "/opt/kingres-cdc/share/packages"

// DefaultLdapConfs are the files of the Debian and of the RPM families.
var DefaultLdapConfs = []string{"/etc/ldap/ldap.conf", "/etc/openldap/ldap.conf"}

func (r Reader) keytab() string {
	if r.Keytab != "" {
		return r.Keytab
	}
	return KeytabPath
}

func (r Reader) pam() string {
	if r.Pam != "" {
		return r.Pam
	}
	return PamPath
}

func (r Reader) getenv(k string) string {
	if r.Getenv != nil {
		return r.Getenv(k)
	}
	return os.Getenv(k)
}

// Read returns the package state of this server (the server id is the caller's to set).
func (r Reader) Read() api.ServerPackageState {
	b := instance.ReadBuildOptions(r.BinDir)
	return api.ServerPackageState{
		BuildOptions: api.ServerBuildOptions{GSSAPI: b.GSSAPI, LDAP: b.LDAP, PAM: b.PAM, PLPython: b.PLPython, PLPerl: b.PLPerl, JIT: b.JIT},
		Packages:     r.Packages(),
		Keytab:       r.KeytabState(),
		PamService:   r.PamState(),
		LdapTLS:      r.LdapTLS(),
	}
}

var packageNames = map[string]bool{api.PackagePLPython: true, api.PackagePLPerl: true, api.PackageJIT: true}

// Packages lists the optional packages that are installed: the files share/packages/<name>.json that the packages ship (name, version, the files with
// their digests), and the record of the change data capture package, which lives with its files under /opt/kingres-cdc. Only the names of the release count; a file that
// cannot be read or whose name differs from its file name is ignored.
func (r Reader) Packages() []api.InstalledPackage {
	out := []api.InstalledPackage{}
	if r.BinDir != "" {
		out = append(out, readPackageDir(filepath.Join(filepath.Dir(filepath.Clean(r.BinDir)), "share", "packages"), packageNames)...)
	}
	cdc := r.CdcDir
	if cdc == "" {
		cdc = DefaultCdcDir
	}
	out = append(out, readPackageDir(cdc, map[string]bool{api.PackageCDC: true})...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func readPackageDir(dir string, names map[string]bool) []api.InstalledPackage {
	var out []api.InstalledPackage
	ents, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range ents {
		name := strings.TrimSuffix(e.Name(), ".json")
		if e.IsDir() || name == e.Name() || !names[name] {
			continue
		}
		b, err := readSmall(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var p struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		}
		if json.Unmarshal(b, &p) != nil || p.Name != name || p.Version == "" || len(p.Version) > 100 {
			continue
		}
		out = append(out, api.InstalledPackage{Name: name, Version: p.Version})
	}
	return out
}

func readSmall(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // a fixed place of the installation
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxFile))
}

// KeytabState checks the keytab file of the server (decision Q7): it exists, is a regular non-empty file owned by root, has no mode wider than 0640, is in the service group when a group may read it, and can
// be read by the service user. The keys are never read.
func (r Reader) KeytabState() api.ServerFileState {
	p := r.keytab()
	out := api.ServerFileState{Path: p}
	stat := r.Stat
	if stat == nil {
		stat = osStat
	}
	fi, err := stat(p)
	switch {
	case err != nil && os.IsNotExist(err):
		out.State = api.FileMissing
		return out
	case err != nil:
		out.State = api.FileUnknown
		return out
	case fi.IsDir || !fi.Mode.IsRegular():
		out.State = api.FileMissing // not a file: nothing to authenticate with
		return out
	case fi.Size == 0:
		out.State = api.FileEmpty
		return out
	case fi.UID != 0:
		out.State = api.FileWrongOwner
		return out
	case fi.Mode.Perm()&^0o640 != 0:
		out.State = api.FileTooOpen
		return out
	case fi.Mode.Perm()&0o040 != 0 && fi.GID >= 0 && r.serviceGID() >= 0 && fi.GID != r.serviceGID():
		// A group may read the keytab, and it is not the service group: every member of that group can read the keys (security review of increment 11, L3).
		out.State = api.FileTooOpen
		return out
	}
	can := r.CanRead
	if can == nil {
		can = openable
	}
	if !can(p) {
		out.State = api.FileNotReadable
		return out
	}
	out.State = api.FileOK
	return out
}

func openable(path string) bool {
	f, err := os.Open(path) //nolint:gosec // opened to test the right to read, closed at once, never read
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

// PamState says whether the PAM service file is the one of the package (which denies every login) or has been changed.
func (r Reader) PamState() api.ServerFileState {
	p := r.pam()
	out := api.ServerFileState{Path: p}
	b, err := readSmall(p)
	switch {
	case err != nil && os.IsNotExist(err):
		out.State = api.FileMissing
	case err != nil:
		out.State = api.FileUnreadable
	case isDefaultPam(string(b)):
		out.State = api.FileDefault
	default:
		out.State = api.FileModified
	}
	return out
}

// isDefaultPam is true for the file that denies everything: after the comments and the blank lines, exactly the auth and account lines with pam_deny.so.
func isDefaultPam(text string) bool {
	var lines []string
	for _, ln := range strings.Split(text, "\n") {
		if i := strings.Index(ln, "#"); i >= 0 {
			ln = ln[:i]
		}
		if f := strings.Fields(ln); len(f) > 0 {
			lines = append(lines, strings.Join(f, " "))
		}
	}
	sort.Strings(lines)
	return len(lines) == 2 && lines[0] == "account required pam_deny.so" && lines[1] == "auth required pam_deny.so"
}

var reqcertRE = regexp.MustCompile(`(?i)^\s*TLS_REQCERT\s+(\S+)\s*$`)

// LdapTLS reads the effective TLS_REQCERT of the LDAP client library, in the order of OpenLDAP (the later wins): the system ldap.conf (or the file that LDAPCONF
// names), then ldaprc and .ldaprc in the home of the service user, then the file that LDAPRC names, then ldaprc and .ldaprc in the current directory of a backend
// (the data directory of an instance), and last the environment variable LDAPTLS_REQCERT; with nothing set the library's default, demand, holds. Only demand and
// hard verify the certificate of the directory (never, allow and try do not). A file that exists and cannot be read gives Request "unreadable" and Verified false:
// the caller turns that into a reject only when it repeats (design 4.3a A.9 (c)); a value turns it at once.
func (r Reader) LdapTLS() api.LdapTLSState {
	req, src := "demand", "default"
	confs := r.LdapConfs
	if confs == nil {
		confs = DefaultLdapConfs
	}
	if v := r.getenv("LDAPCONF"); v != "" && filepath.IsAbs(v) {
		confs = []string{v}
	}
	var unreadable string
	apply := func(path, label string) {
		v, ok, err := reqcertOf(path)
		switch {
		case err != nil:
			unreadable = path
		case ok:
			req, src = v, label
		}
	}
	for _, c := range confs {
		apply(c, "ldap.conf")
	}
	if r.Home != "" {
		for _, n := range []string{"ldaprc", ".ldaprc"} {
			apply(filepath.Join(r.Home, n), ".ldaprc")
		}
	}
	if rc := r.getenv("LDAPRC"); rc != "" && filepath.IsAbs(rc) {
		apply(rc, ".ldaprc")
	}
	if r.Dirs != nil {
		for _, d := range r.Dirs() {
			for _, n := range []string{"ldaprc", ".ldaprc"} {
				apply(filepath.Join(d, n), "ldaprc in the data directory")
			}
		}
	}
	if v := strings.ToLower(strings.TrimSpace(r.getenv("LDAPTLS_REQCERT"))); v != "" {
		req, src = v, "LDAPTLS_REQCERT"
		unreadable = "" // the environment decides, whatever a file says
	}
	if unreadable != "" {
		return api.LdapTLSState{Verified: false, Request: "unreadable", Source: unreadable}
	}
	return api.LdapTLSState{Verified: req == "demand" || req == "hard", Request: req, Source: src}
}

// reqcertOf reads TLS_REQCERT from a file: the value (the last line wins) and whether there was one; a file that does not exist is not an error, a file that
// exists and cannot be read is.
func reqcertOf(path string) (string, bool, error) {
	b, err := readSmall(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	val, found := "", false
	for _, ln := range strings.Split(string(b), "\n") {
		if m := reqcertRE.FindStringSubmatch(strings.TrimRight(ln, "\r")); m != nil {
			val, found = strings.ToLower(m[1]), true // the last line wins
		}
	}
	return val, found, nil
}

// ServiceGroup is the name of the group of the service user in the packages.
const ServiceGroup = "kingres"

func (r Reader) serviceGID() int {
	if r.ServiceGID != nil {
		return r.ServiceGID()
	}
	if g, err := user.LookupGroup(ServiceGroup); err == nil {
		if n, err := strconv.Atoi(g.Gid); err == nil {
			return n
		}
	}
	return os.Getegid()
}
