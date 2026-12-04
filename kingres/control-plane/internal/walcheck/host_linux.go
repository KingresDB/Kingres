// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package walcheck

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// SystemHost is the Host of the machine this program runs on. The directory is examined only through one handle opened with O_DIRECTORY and
// O_NOFOLLOW below a handle on the data root, so a symbolic link put in the place of the root is refused, never followed.
type SystemHost struct {
	// Image says that the server runs from the image (KINGRES_PACKAGING=image).
	Image bool
	// Mountinfo replaces /proc/self/mountinfo (tests).
	Mountinfo string
}

// NewSystemHost reads the environment.
func NewSystemHost() SystemHost { return SystemHost{Image: os.Getenv("KINGRES_PACKAGING") == "image"} }

func (h SystemHost) InContainer() bool { return h.Image }
func (SystemHost) ServiceUID() int     { return os.Getuid() }

func (SystemHost) SELinuxEnforcing() bool {
	b, err := os.ReadFile("/sys/fs/selinux/enforce")
	return err == nil && strings.TrimSpace(string(b)) == "1"
}

var fsTypes = map[int64]string{0xEF53: "ext4", 0x58465342: "xfs", 0x9123683E: "btrfs", 0x2FC12FC1: "zfs", 0x01021994: "tmpfs", 0x858458f6: "ramfs", 0x6969: "nfs", 0xFF534D42: "cifs", 0x65735546: "fuse", 0x794c7630: "overlay"}

func (SystemHost) Open(root string) (Facts, bool, error) {
	parent, err := unix.Open(path.Dir(root), unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return Facts{ParentIsSymlink: true}, true, nil
		}
		return Facts{}, false, err
	}
	defer func() { _ = unix.Close(parent) }()
	fd, err := unix.Openat(parent, path.Base(root), unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return Facts{}, false, nil
		}
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return Facts{IsSymlink: true}, true, nil
		}
		return Facts{}, false, err
	}
	defer func() { _ = unix.Close(fd) }()
	var st, pst unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return Facts{}, false, err
	}
	if err := unix.Fstat(parent, &pst); err != nil {
		return Facts{}, false, err
	}
	var fs unix.Statfs_t
	if err := unix.Fstatfs(fd, &fs); err != nil {
		return Facts{}, false, err
	}
	typ := fsTypes[int64(fs.Type)]
	if typ == "" {
		typ = fmt.Sprintf("0x%x", uint64(fs.Type))
	}
	return Facts{IsDir: true, Dev: uint64(st.Dev), ParentDev: uint64(pst.Dev), UID: int(st.Uid), Mode: st.Mode & 0o7777, FsType: typ,
		FreeBytes: int64(fs.Bavail) * int64(fs.Bsize)}, true, nil
}

// Mounts reads the mount points and sources of /proc/self/mountinfo (the fields after the separator " - ": type, source).
func (h SystemHost) Mounts() ([]Mount, error) {
	var sc *bufio.Scanner
	if h.Mountinfo != "" {
		sc = bufio.NewScanner(strings.NewReader(h.Mountinfo))
	} else {
		f, err := os.Open("/proc/self/mountinfo")
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		sc = bufio.NewScanner(f)
	}
	var out []Mount
	for sc.Scan() {
		line := sc.Text()
		i := strings.Index(line, " - ")
		if i < 0 {
			continue
		}
		pre, post := strings.Fields(line[:i]), strings.Fields(line[i+3:])
		if len(pre) < 5 || len(post) < 2 {
			continue
		}
		out = append(out, Mount{Point: unescape(pre[4]), FsType: post[0], Source: unescape(post[1])})
	}
	return out, sc.Err()
}

// unescape reads the octal escapes of mountinfo (a space is \040).
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			var n int
			if _, err := fmt.Sscanf(s[i+1:i+4], "%03o", &n); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func (SystemHost) List(root string) ([]string, error) {
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(ents))
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out, nil
}

func (SystemHost) ReadFile(p string) ([]byte, error) { return os.ReadFile(p) }

// Probe creates, syncs and removes a file in the root. The name is its own (ProbePrefix and a random suffix), because checks of one server overlap; a
// probe file that a kill left more than a minute ago is removed.
func (SystemHost) Probe(root string) error {
	removeStaleProbes(root)
	var rnd [6]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	f, err := os.OpenFile(path.Join(root, ProbePrefix+"."+hex.EncodeToString(rnd[:])), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	name := f.Name()
	_, werr := f.WriteString("probe\n")
	serr := f.Sync()
	cerr := f.Close()
	rerr := os.Remove(name)
	for _, e := range []error{werr, serr, cerr, rerr} {
		if e != nil {
			return e
		}
	}
	return nil
}

// removeStaleProbes removes the probe files that a kill left (older than a minute: a probe that runs now lives for milliseconds).
func removeStaleProbes(root string) {
	ents, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), ProbePrefix) {
			continue
		}
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > time.Minute {
			_ = os.Remove(path.Join(root, e.Name()))
		}
	}
}
