// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package walcheck checks the one fixed root of the WAL of the instances of a server (phase 20, design section 17, ADR 0051). The checks are pure
// logic over the facts a Host reports; the Linux Host reads the facts through one handle of the directory (opened with O_DIRECTORY and O_NOFOLLOW),
// so what is checked is what is used. Nothing here writes except the probe file, which is created, synced and removed in the root.
package walcheck

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

// Root is the only directory accepted for the WAL of the instances; DataRoot is the data path of the service.
const (
	Root     = "/var/lib/kingres/wal"
	DataRoot = "/var/lib/kingres"
	// RootMarker is the file that says which cluster and server the root was prepared for.
	RootMarker = ".kingres-wal-root"
	// ProbePrefix begins the name of the file of the write probe of a check. Several checks of one server can run at the same time (the move, the alerts and
	// the console each ask), so every probe has its own name and a check never counts a probe file, its own or another one's, as something that is in the root.
	ProbePrefix = ".kingres-wal-probe"
	// InstanceMarker is the file that says which cluster and instance a directory below the root belongs to.
	InstanceMarker = ".kingres-wal"
)

// The codes of a finding (the reasons of the problem code wal_directory_unusable).
const (
	Container              = "container"
	OutsideWalRoot         = "outside_wal_root"
	NotAMountPoint         = "not_a_mount_point"
	SameDeviceAsData       = "same_device_as_data"
	FilesystemNotSupported = "filesystem_not_supported"
	NotOwned               = "not_owned"
	NotEmpty               = "not_empty"
	WalDeviceTooSmall      = "wal_device_too_small"
	NotWritable            = "not_writable"
	SELinuxContext         = "selinux_context"
)

// Finding is one result of the check; Error findings refuse, Warning findings only say.
type Finding struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Text     string `json:"text"`
}

// Result is the answer of Check.
type Result struct {
	Findings    []Finding `json:"findings"`
	MountSource string    `json:"mountSource,omitempty"`
	MountPoint  string    `json:"mountPoint,omitempty"`
	FsType      string    `json:"filesystemType,omitempty"`
	FreeBytes   int64     `json:"freeBytes"`
	// Foreign says that the root marker of another cluster or server was found with no instance directory beside it (it is accepted and rewritten).
	Foreign bool `json:"foreign,omitempty"`
}

// OK is true when no finding is an error.
func (r Result) OK() bool {
	_, bad := r.First()
	return !bad
}

// First returns the first error finding, if any.
func (r Result) First() (Finding, bool) {
	for _, f := range r.Findings {
		if f.Severity == "error" {
			return f, true
		}
	}
	return Finding{}, false
}

// Facts are what the host says of the directory, read through one handle.
type Facts struct {
	IsDir, IsSymlink bool
	Dev              uint64
	// ParentDev is the device of the data root (/var/lib/kingres).
	ParentDev uint64
	UID       int
	Mode      uint32
	FsType    string
	FreeBytes int64
	// ParentIsSymlink says that /var/lib/kingres itself is a symbolic link.
	ParentIsSymlink bool
}

// Mount is a line of /proc/self/mountinfo.
type Mount struct{ Point, Source, FsType string }

// Host is the operating system seen by the check.
type Host interface {
	// InContainer says that the server runs in a container (no WAL volume exists there in this release).
	InContainer() bool
	// Open reads the facts of the root through one handle; ok is false when the directory does not exist.
	Open(root string) (Facts, bool, error)
	Mounts() ([]Mount, error)
	// List names the entries of the root.
	List(root string) ([]string, error)
	// ReadFile reads a file below the root (a marker); an absent file is an error.
	ReadFile(p string) ([]byte, error)
	// Probe creates, syncs and removes a file in the root through the handle.
	Probe(root string) error
	// SELinuxEnforcing tells a denial of the probe by SELinux apart from another one.
	SELinuxEnforcing() bool
	// ServiceUID is the owner the root must have.
	ServiceUID() int
}

// Options are the inputs of a check.
type Options struct {
	Path      string
	ClusterID string
	ServerID  string
	// NeedBytes is the computed size the device must have (0: not checked).
	NeedBytes int64
}

// SupportedFilesystems is the allowlist of file system types (M27): on the others the WAL is lost at a power loss with every acknowledged commit,
// or the file system lacks what PostgreSQL needs.
var SupportedFilesystems = map[string]bool{"ext4": true, "ext3": true, "ext2": true, "xfs": true, "btrfs": true, "zfs": true}

func errf(code, format string, a ...any) Finding {
	return Finding{Code: code, Severity: "error", Text: fmt.Sprintf(format, a...)}
}

// MarkerText is the content of the root marker.
func MarkerText(clusterID, serverID string) string {
	return fmt.Sprintf("kingres-wal-root cluster=%s server=%s\n", clusterID, serverID)
}

// InstanceMarkerText is the content of the marker of an instance directory.
func InstanceMarkerText(clusterID string, instanceID int, token string) string {
	return fmt.Sprintf("kingres-wal cluster=%s instance=%d token=%s\n", clusterID, instanceID, token)
}

// Check runs the checks of the design in their order. It stops where the rest would be meaningless (nothing mounted, a path outside the root).
func Check(h Host, o Options) Result {
	var r Result
	add := func(f Finding) { r.Findings = append(r.Findings, f) }
	if h.InContainer() {
		add(errf(Container, "This server runs in a container; a WAL volume is not available there in this release."))
		return r
	}
	if o.Path != Root {
		add(errf(OutsideWalRoot, "Only %s is accepted. Mount the device there; the WAL of every instance of this server lives below it.", Root))
		return r
	}
	facts, ok, err := h.Open(Root)
	if err != nil {
		add(errf(NotWritable, "The directory %s cannot be opened: %v", Root, err))
		return r
	}
	if !ok {
		add(errf(NotAMountPoint, "%s does not exist. Mount the device at %s.", Root, Root))
		return r
	}
	if facts.IsSymlink || facts.ParentIsSymlink || !facts.IsDir {
		add(errf(OutsideWalRoot, "%s and %s must be real directories, not symbolic links.", Root, DataRoot))
		return r
	}
	r.FsType, r.FreeBytes = facts.FsType, facts.FreeBytes
	// 2 and 3: a file system is really mounted there, and it is not the one of the data.
	mounts, err := h.Mounts()
	if err != nil {
		add(errf(NotAMountPoint, "The list of mounts cannot be read: %v", err))
		return r
	}
	var mount *Mount
	for i := range mounts {
		if mounts[i].Point == Root {
			mount = &mounts[i]
		}
	}
	if mount == nil {
		add(errf(NotAMountPoint, "Nothing is mounted at %s. Mount the device there (for example a line in /etc/fstab), then start the service again.", Root))
		return r
	}
	if facts.Dev == facts.ParentDev {
		add(errf(SameDeviceAsData, "%s is on the same device as the data directory; the WAL needs a device of its own.", Root))
		return r
	}
	r.MountSource, r.MountPoint = mount.Source, mount.Point
	// 4: the type of the file system.
	if !SupportedFilesystems[facts.FsType] {
		add(errf(FilesystemNotSupported, "The file system type %q is not supported for the WAL (ext4, xfs, btrfs and zfs are).", facts.FsType))
	}
	// 5: owner and mode.
	if facts.UID != h.ServiceUID() || facts.Mode&0o7777 != 0o700 {
		add(errf(NotOwned, "%s must be owned by the service user with mode 0700. The ownership rule of the package runs at the next start of the service; a restart of the manager alone is enough.", Root))
	}
	// 6: nothing but lost+found, the root marker of this cluster and server, and instance directories whose markers are ours.
	names, err := h.List(Root)
	if err != nil {
		add(errf(NotWritable, "The directory %s cannot be listed: %v", Root, err))
		return r
	}
	sort.Strings(names)
	var dirs []string
	var marker string
	for _, n := range names {
		switch n {
		case "lost+found":
		case RootMarker:
			if b, err := h.ReadFile(path.Join(Root, n)); err == nil {
				marker = string(b)
			} else {
				marker = "unreadable"
			}
		default:
			if strings.HasPrefix(n, ProbePrefix) {
				continue // a probe of a check that runs now, or one that a kill left
			}
			dirs = append(dirs, n)
		}
	}
	switch {
	case marker == "" && len(dirs) == 0:
	case marker == MarkerText(o.ClusterID, o.ServerID):
		for _, d := range dirs {
			b, err := h.ReadFile(path.Join(Root, d, InstanceMarker))
			if err != nil || !strings.Contains(string(b), "cluster="+o.ClusterID+" ") {
				add(errf(NotEmpty, "%s holds %q, which is not an instance directory of this cluster.", Root, d))
			}
		}
	case marker != "" && marker != "unreadable" && len(dirs) == 0:
		r.Foreign = true // the marker of a reset server: accepted, and rewritten by the preparation
	default:
		add(errf(NotEmpty, "%s holds files that KingresDB did not put there. It never uses a directory that holds data of somebody else.", Root))
	}
	// 7: the size.
	if o.NeedBytes > 0 && facts.FreeBytes < o.NeedBytes {
		add(errf(WalDeviceTooSmall, "The device has %d bytes free and the instances of this server need %d for their WAL.", facts.FreeBytes, o.NeedBytes))
	}
	// 8: the write probe, only when nothing before it refused.
	if r.OK() {
		if err := h.Probe(Root); err != nil {
			if h.SELinuxEnforcing() {
				add(errf(SELinuxContext, "The service cannot create a file in %s although it owns it: the SELinux context of the file system may forbid it.", Root))
			} else {
				add(errf(NotWritable, "The service cannot create a file in %s: %v", Root, err))
			}
		}
	}
	return r
}
