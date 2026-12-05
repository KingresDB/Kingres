// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// FSInfo is what the checks of a directory repository need to know about a file system.
type FSInfo struct {
	// Type is a name for the file system (ext4, xfs, btrfs, nfs, tmpfs, overlay, zfs, fuse, cifs) or "unknown"; Magic is the number statfs gave.
	Type  string
	Magic int64
	// TotalBytes and FreeBytes are the size and the space a normal user may still use.
	TotalBytes, FreeBytes uint64
	// Dev is the device number of the file system: two paths on the same device are on the same file system.
	Dev uint64
}

// Problem codes of the checks of a directory (design 8.3). Each is an error to compare with errors.Is and the code of the problem the API answers with.
var (
	ErrFSUnsafe            = errors.New("repository_fs_unsafe")
	ErrNFSUnsafe           = errors.New("repository_nfs_unsafe")
	ErrPlainDirectoryNoAck = errors.New("repository_plain_directory_not_acknowledged")
	ErrNotWritable         = errors.New("repository_not_writable")
)

// Warning is a finding that does not refuse the repository but that the console shows (the administrator acknowledges the one in red).
type Warning struct{ Code, Text string }

// WarnOnDataDisk is the warning that the repository is on the file system of the instances: a copy beside the original, not a backup against the loss of the disk.
const WarnOnDataDisk = "repository_on_data_disk"

// DirReport is the result of the checks of a directory.
type DirReport struct {
	Resolved   string
	FS         FSInfo
	MountPoint bool
	// Mount is the entry of /proc/self/mountinfo that holds the path (empty when it could not be read).
	Mount    MountEntry
	Warnings []Warning
}

// DirCheck are the inputs of CheckDirectory.
type DirCheck struct {
	Path string
	// Base is the place the repository must lie below (see DirOptions).
	Base string
	// DataPaths are the directories of the instances and of the WAL; a repository on the same device as one of them is on the data disk.
	DataPaths []string
	// AcknowledgePlainDirectory is the administrator's confirmation that Path is a plain directory and not a mount (design 8.3 item 2).
	AcknowledgePlainDirectory bool
	// Mountinfo, when set, is read instead of /proc/self/mountinfo (tests).
	Mountinfo io.Reader
}

// CheckDirectory runs the checks of design 8.3 that one server can make alone: the path exists, is a directory below Base, is writable by this process, is not on a
// file system known to lose renames or fsync, is not an unsafe NFS mount (version 3, or a soft mount), is a mount point or acknowledged as a plain directory, and
// whether it shares a device with the data. The cross-server checks (the same share on every server, the user id) are made by the probe with the markers of every
// server (WriteSharedMarker, CheckSharedMarkers).
func CheckDirectory(c DirCheck) (DirReport, error) {
	st, err := NewDirStore(c.Path, DirOptions{Base: c.Base})
	if err != nil {
		return DirReport{}, err
	}
	rep := DirReport{Resolved: st.Root()}
	if f, err := os.CreateTemp(st.Root(), TempPrefix+"check-*"); err != nil {
		return rep, fmt.Errorf("%w: %v", ErrNotWritable, err)
	} else {
		name := f.Name()
		_ = f.Close()
		_ = os.Remove(name)
	}
	fsi, err := StatFS(st.Root())
	if err != nil {
		return rep, fmt.Errorf("reading the file system of the repository: %w", err)
	}
	rep.FS = fsi
	switch fsi.Type {
	case "tmpfs", "overlay":
		return rep, fmt.Errorf("%w: a %s file system may lose what is written to it", ErrFSUnsafe, fsi.Type)
	}
	mi := c.Mountinfo
	if mi == nil {
		f, merr := openMountinfo()
		if merr == nil {
			defer f.Close()
			mi = f
		}
	}
	if mi != nil {
		if e, ok := FindMount(mi, st.Root()); ok {
			rep.Mount = e
			if e.FSType == "nfs" || e.FSType == "nfs4" {
				if err := CheckNFSOptions(e); err != nil {
					return rep, err
				}
			}
		}
	}
	mp, _ := IsMountPoint(st.Root())
	rep.MountPoint = mp
	if !mp && !c.AcknowledgePlainDirectory {
		return rep, fmt.Errorf("%w: %s is not a mount point; confirm that it is a plain directory, which is a copy beside the original and no protection against the loss of the disk", ErrPlainDirectoryNoAck, st.Root())
	}
	for _, d := range c.DataPaths {
		di, derr := StatFS(d)
		if derr == nil && di.Dev == fsi.Dev {
			rep.Warnings = append(rep.Warnings, Warning{WarnOnDataDisk, "the repository is on the file system of the instances: a copy beside the original is no backup against the loss of the disk or the server"})
			break
		}
	}
	return rep, nil
}

// MountEntry is one line of /proc/self/mountinfo, the fields a check needs.
type MountEntry struct {
	MountPoint string
	FSType     string
	Source     string
	Options    string // the mount options and the super options, comma-separated
}

// FindMount returns the mount that holds path: the entry with the longest mount point that is a prefix of path. The format is that of mountinfo(5):
// "36 35 98:0 /root /mnt rw,noatime master:1 - ext3 /dev/root rw,errors=continue".
func FindMount(r io.Reader, path string) (MountEntry, bool) {
	var best MountEntry
	found := false
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		pre, post, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		f := strings.Fields(pre)
		g := strings.Fields(post)
		if len(f) < 6 || len(g) < 3 {
			continue
		}
		mp := unescapeMount(f[4])
		if !(path == mp || mp == "/" || strings.HasPrefix(path, strings.TrimSuffix(mp, "/")+"/")) {
			continue
		}
		if found && len(mp) < len(best.MountPoint) {
			continue
		}
		best = MountEntry{MountPoint: mp, FSType: g[0], Source: g[1], Options: f[5] + "," + g[2]}
		found = true
	}
	return best, found
}

// unescapeMount undoes the octal escapes of mountinfo (a space is \040).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			var v int
			if _, err := fmt.Sscanf(s[i+1:i+4], "%03o", &v); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// CheckNFSOptions refuses an NFS mount that the repository cannot rely on (design 8.3 item 6): a soft mount can return success for a write that was not stored,
// and version 3 has no reliable exclusive create without a lock manager.
func CheckNFSOptions(e MountEntry) error {
	opts := strings.Split(e.Options, ",")
	vers := ""
	soft := false
	for _, o := range opts {
		switch {
		case o == "soft":
			soft = true
		case strings.HasPrefix(o, "vers="), strings.HasPrefix(o, "nfsvers="):
			_, vers, _ = strings.Cut(o, "=")
		}
	}
	if e.FSType == "nfs4" && vers == "" {
		vers = "4"
	}
	if soft {
		return fmt.Errorf("%w: the mount of %s is soft, and a soft mount can report a write that was not stored", ErrNFSUnsafe, e.MountPoint)
	}
	if vers != "" && !strings.HasPrefix(vers, "4") {
		return fmt.Errorf("%w: the mount of %s is NFS version %s; version 4 is needed for a reliable exclusive create", ErrNFSUnsafe, e.MountPoint, vers)
	}
	return nil
}

// FreePercent is the share of the file system of a directory that is free to an unprivileged writer, in percent of its size. It is the figure of design 11.3 (a repository
// over repository.fullPercentFree is full) and of the hard floor of the helper (repository.hardFloorPercentFree).
func FreePercent(dir string) (float64, error) {
	fi, err := StatFS(dir)
	if err != nil {
		return 0, err
	}
	if fi.TotalBytes == 0 {
		return 0, errors.New("the file system reports no size")
	}
	return float64(fi.FreeBytes) * 100 / float64(fi.TotalBytes), nil
}
