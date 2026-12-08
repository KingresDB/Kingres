// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package storageprobe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
)

// probeDir is where the probe writes, below the data directory of the instance: the same file system as base/<oid> of the default tablespace on every supported layout.
const probeDir = "base/pgsql_tmp"

// probePrefix is the start of the name of every file of the probe; CleanStale removes what a probe that was killed left.
const probePrefix = "kingres_probe_"

// cloneFile shares the blocks of src with dst (FICLONE); a test replaces it to drive every verdict.
var cloneFile = func(dst, src *os.File) error { return unix.IoctlFileClone(int(dst.Fd()), int(src.Fd())) }

// StatFS reads the free and total bytes of the file system of dir, its type and its device.
func StatFS(dir string) (FS, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return FS{}, err
	}
	var dev syscall.Stat_t
	if err := syscall.Stat(dir, &dev); err != nil {
		return FS{}, err
	}
	bs := int64(st.Bsize)
	return FS{
		TotalBytes: int64(st.Blocks) * bs,
		FreeBytes:  int64(st.Bavail) * bs,
		Type:       fmt.Sprintf("0x%x", uint64(st.Type)),
		Device:     strconv.FormatUint(uint64(dev.Dev), 16),
	}, nil
}

// CleanStale removes every file of a probe that was killed (the files below probeDir whose name starts with kingres_probe_) and returns how many it removed. A
// server calls it at its start.
func CleanStale(dataDir string) int {
	matches, _ := filepath.Glob(filepath.Join(dataDir, probeDir, probePrefix+"*"))
	n := 0
	for _, m := range matches {
		if os.Remove(m) == nil {
			n++
		}
	}
	return n
}

// Verdict maps the error of FICLONE to the answer of 16.4: success means the extents can be shared (F1); EOPNOTSUPP, EINVAL and EXDEV mean they cannot; another error is
// unknown.
func Verdict(err error) clonesnap.Share {
	switch {
	case err == nil:
		return clonesnap.ShareYes
	case errors.Is(err, unix.EOPNOTSUPP), errors.Is(err, unix.EINVAL), errors.Is(err, unix.EXDEV), errors.Is(err, unix.ENOTSUP):
		return clonesnap.ShareNo
	}
	return clonesnap.ShareUnknown
}

// Probe measures, in the data directory of an instance, whether blocks can be shared and how fast a file is copied. sampleBytes is the size of the sample of the speed
// (SampleBytes); 0 skips the speed. It never leaves a file behind, also when it fails or the context ends.
func Probe(ctx context.Context, dataDir string, sampleBytes int64) Result {
	res := Result{Share: clonesnap.ShareUnknown, At: time.Now()}
	dir := filepath.Join(dataDir, probeDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return res
	}
	base := filepath.Join(dir, fmt.Sprintf("%s%d_", probePrefix, os.Getpid()))
	a, b := base+"a", base+"b"
	defer func() { _ = os.Remove(a); _ = os.Remove(b) }()

	src, err := os.OpenFile(a, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return res
	}
	defer src.Close()
	const small = 8 << 20
	if err := fill(ctx, src, small); err != nil {
		return res
	}
	dst, err := os.OpenFile(b, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return res
	}
	res.Share = Verdict(cloneFile(dst, src))
	_ = dst.Close()
	_ = os.Remove(b)
	_ = src.Close()
	_ = os.Remove(a)

	if sampleBytes > 0 {
		res.CopyBytesPerSecond = copySpeed(ctx, base, sampleBytes)
	}
	return res
}

// fill writes n bytes of data that does not compress to f and syncs it.
func fill(ctx context.Context, f *os.File, n int64) error {
	buf := make([]byte, 1<<20)
	for i := range buf {
		buf[i] = byte(i*131 + 7)
	}
	for w := int64(0); w < n; {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		chunk := int64(len(buf))
		if n-w < chunk {
			chunk = n - w
		}
		if _, err := f.Write(buf[:chunk]); err != nil {
			return err
		}
		w += chunk
	}
	return f.Sync()
}

// copySpeed writes a sample, syncs it, copies it with copy_file_range, syncs the copy and returns bytes per second of the copy (0 when anything fails).
func copySpeed(ctx context.Context, base string, size int64) int64 {
	sa, sb := base+"sample_a", base+"sample_b"
	defer func() { _ = os.Remove(sa); _ = os.Remove(sb) }()
	src, err := os.OpenFile(sa, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0
	}
	defer src.Close()
	if fill(ctx, src, size) != nil {
		return 0
	}
	dst, err := os.OpenFile(sb, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0
	}
	defer dst.Close()
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return 0
	}
	start := time.Now()
	var done int64
	for done < size {
		if ctx.Err() != nil {
			return 0
		}
		n, err := unix.CopyFileRange(int(src.Fd()), nil, int(dst.Fd()), nil, int(min(size-done, 64<<20)), 0)
		if err != nil || n == 0 {
			return 0
		}
		done += int64(n)
	}
	if dst.Sync() != nil {
		return 0
	}
	el := time.Since(start)
	if el <= 0 {
		el = time.Microsecond
	}
	return int64(float64(size) / el.Seconds())
}

// MemoryBytes is the memory of the server (MemTotal of /proc/meminfo), 0 when it cannot be read: the sample of the speed is then the smallest.
func MemoryBytes() int64 {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "MemTotal:" {
			if kb, err := strconv.ParseInt(f[1], 10, 64); err == nil {
				return kb << 10
			}
		}
	}
	return 0
}
