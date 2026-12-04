// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package hostcheck reads what the host says about memory that matters to PostgreSQL: the huge pages that are reserved, the transparent huge
// pages, the swappiness and the overcommit policy (phase 20, design section 16). It reads files that every user can read, never as root, and
// changes nothing: a figure that cannot be read is nil, never zero. The root script of the package (kingres-memory-host.sh) is the only thing
// that writes a sysctl.
package hostcheck

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Host is what the host reports. A nil member could not be read (a container where /proc/sys is hidden, a kernel without the file).
type Host struct {
	PageSizeKiB      *int
	HugePagesTotal   *int64
	HugePagesFree    *int64
	HugePagesRsvd    *int64
	HugePagesSurp    *int64
	THPEnabled       *string // the selected word of /sys/kernel/mm/transparent_hugepage/enabled
	THPDefrag        *string
	Swappiness       *int
	OvercommitMemory *int
	OvercommitRatio  *int
	MemTotalKiB      *int64
}

// Recommendation is one line of the report: the current value, the recommended one and the reason. Nothing here is applied by kingresd.
type Recommendation struct {
	Key         string
	Current     *string
	Recommended string
	Text        string
}

func readTrim(path string) (string, bool) {
	b, err := os.ReadFile(path) //nolint:gosec // a fixed file below the root of the host
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(b)), true
}

func readInt(path string) *int {
	s, ok := readTrim(path)
	if !ok {
		return nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return nil
	}
	return &n
}

// selected returns the word in brackets of a line such as "always [madvise] never".
func selected(s string) *string {
	i, j := strings.Index(s, "["), strings.Index(s, "]")
	if i < 0 || j < i {
		return nil
	}
	w := s[i+1 : j]
	return &w
}

// Read reads the host below root ("" is the real root; the tests give a directory with a fake /proc and /sys).
func Read(root string) Host {
	var h Host
	if b, ok := readTrim(filepath.Join(root, "proc/meminfo")); ok {
		for _, l := range strings.Split(b, "\n") {
			f := strings.Fields(l)
			if len(f) < 2 {
				continue
			}
			n, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil {
				continue
			}
			switch f[0] {
			case "HugePages_Total:":
				h.HugePagesTotal = &n
			case "HugePages_Free:":
				h.HugePagesFree = &n
			case "HugePages_Rsvd:":
				h.HugePagesRsvd = &n
			case "HugePages_Surp:":
				h.HugePagesSurp = &n
			case "Hugepagesize:":
				k := int(n)
				h.PageSizeKiB = &k
			case "MemTotal:":
				h.MemTotalKiB = &n
			}
		}
	}
	if s, ok := readTrim(filepath.Join(root, "sys/kernel/mm/transparent_hugepage/enabled")); ok {
		h.THPEnabled = selected(s)
	}
	if s, ok := readTrim(filepath.Join(root, "sys/kernel/mm/transparent_hugepage/defrag")); ok {
		h.THPDefrag = selected(s)
	}
	h.Swappiness = readInt(filepath.Join(root, "proc/sys/vm/swappiness"))
	h.OvercommitMemory = readInt(filepath.Join(root, "proc/sys/vm/overcommit_memory"))
	h.OvercommitRatio = readInt(filepath.Join(root, "proc/sys/vm/overcommit_ratio"))
	return h
}

// InUse is the number of pages that a mapping holds now: total minus free plus the pages that are reserved and not yet touched. nil when
// the host does not report them.
func (h Host) InUse() *int64 {
	if h.HugePagesTotal == nil || h.HugePagesFree == nil {
		return nil
	}
	n := *h.HugePagesTotal - *h.HugePagesFree
	if h.HugePagesRsvd != nil {
		n += *h.HugePagesRsvd
	}
	return &n
}

// Reservation is the recommended value of vm.nr_hugepages for the instances of a server that need the given pages each: the sum plus one
// page per instance as slack (a restart needs no more, because an instance stops before it starts again). -1 or 0 pages (a platform without
// huge pages, or an instance that was not read) count for nothing.
func Reservation(needPages []int64) int64 {
	var sum int64
	for _, p := range needPages {
		if p > 0 {
			sum += p + 1
		}
	}
	return sum
}

// MaxReservableBytes is the hard limit of the root script: 60 percent of the memory of the machine (huge pages are not swappable and serve
// neither the page cache nor the private memory of a backend). 0 when the memory is not known.
func (h Host) MaxReservableBytes() int64 {
	if h.MemTotalKiB == nil {
		return 0
	}
	return *h.MemTotalKiB * 1024 * 60 / 100
}

func str(p *string) *string { return p }

func itoa(p *int) *string {
	if p == nil {
		return nil
	}
	s := strconv.Itoa(*p)
	return &s
}

// Recommendations lists the lines of the report for the pages that the instances need (pass nil when they were not read).
func (h Host) Recommendations(needPages []int64) []Recommendation {
	var out []Recommendation
	need := Reservation(needPages)
	cur := (*string)(nil)
	if h.HugePagesTotal != nil {
		s := strconv.FormatInt(*h.HugePagesTotal, 10)
		cur = &s
	}
	if need > 0 {
		text := "The instances of this server need " + strconv.FormatInt(need, 10) + " huge pages (the pages of each instance plus one as slack). With huge_pages = try an instance that finds too few pages starts without them, and a reservation that is lost after a reboot is lost silently."
		if h.HugePagesTotal != nil && *h.HugePagesTotal >= need {
			text = "The host has reserved enough huge pages for the instances of this server."
		}
		out = append(out, Recommendation{Key: "vm.nr_hugepages", Current: cur, Recommended: strconv.FormatInt(need, 10), Text: text})
	}
	if h.THPEnabled != nil {
		out = append(out, Recommendation{Key: "transparent_hugepage.enabled", Current: str(h.THPEnabled), Recommended: "madvise",
			Text: "The recommended value is provisional until the measurements of the phase; transparent huge pages are reported, never changed."})
	}
	if h.Swappiness != nil {
		out = append(out, Recommendation{Key: "vm.swappiness", Current: itoa(h.Swappiness), Recommended: "10",
			Text: "A low value keeps the buffers of the database in memory; provisional until the measurements of the phase."})
	}
	if h.OvercommitMemory != nil {
		text := "Mode 2 keeps the kernel from killing a server for memory (the PostgreSQL documentation recommends it for a server that must not meet the OOM killer); it needs a sensible overcommit_ratio."
		if *h.OvercommitMemory == 2 {
			text = "Mode 2 is set: the kernel does not overcommit."
		}
		out = append(out, Recommendation{Key: "vm.overcommit_memory", Current: itoa(h.OvercommitMemory), Recommended: "2", Text: text})
	}
	return out
}
