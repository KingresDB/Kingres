// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

// The package state of a server (contract 0.40.0, phase 16): what its installation was built with, which optional packages are installed, and the state of
// the files that the administrator places on it.

// The optional packages of a release.
const (
	PackagePLPython = "plpython"
	PackagePLPerl   = "plperl"
	PackageJIT      = "jit"
	// PackageCDC is the optional package of change data capture (phase 25). It installs under /opt/kingres-cdc, so its record is there and not in the share directory of the installation.
	PackageCDC = "kingres-cdc"
)

// The states of ServerFileState.
const (
	FileOK          = "ok"
	FileMissing     = "missing"
	FileNotReadable = "notReadable"
	FileWrongOwner  = "wrongOwner"
	FileTooOpen     = "tooOpen"
	FileEmpty       = "empty"
	FileDefault     = "default"
	FileModified    = "modified"
	FileUnreadable  = "unreadable"
	FileUnknown     = "unknown"
)

// ServerBuildOptions are the options the installation of a server was built with.
type ServerBuildOptions struct {
	GSSAPI   bool `json:"gssapi"`
	LDAP     bool `json:"ldap"`
	PAM      bool `json:"pam"`
	PLPython bool `json:"plpython"`
	PLPerl   bool `json:"plperl"`
	JIT      bool `json:"jit"`
}

// InstalledPackage is an optional package that is installed on a server.
type InstalledPackage struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// ServerFileState is the state of a file that the administrator places on the server as root.
type ServerFileState struct {
	State string `json:"state"`
	Path  string `json:"path,omitempty"`
}

// LdapTLSState is what the LDAP client library will verify.
type LdapTLSState struct {
	Verified bool   `json:"verified"`
	Request  string `json:"request"`
	Source   string `json:"source,omitempty"`
}

// ServerPackageState is the package state of one server.
type ServerPackageState struct {
	ServerID     string             `json:"serverId"`
	BuildOptions ServerBuildOptions `json:"buildOptions"`
	Packages     []InstalledPackage `json:"packages"`
	Keytab       ServerFileState    `json:"keytab"`
	PamService   ServerFileState    `json:"pamService"`
	LdapTLS      LdapTLSState       `json:"ldapTls"`
}

// ServerPackages is the answer of getServerPackages.
type ServerPackages struct {
	Items            []ServerPackageState `json:"items"`
	RequiredPackages []string             `json:"requiredPackages"`
	Differs          bool                 `json:"differs"`
	Partial          bool                 `json:"partial,omitempty"`
	MissingServers   []MissingServer      `json:"missingServers,omitempty"`
}
