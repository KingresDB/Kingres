// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
)

// SamplerPaths are the places the watcher reads.
type SamplerPaths struct {
	Root string // the budget file system
	// Tmp is /tmp, read only to see its free space (nothing is written there).
	Tmp string
	// C is the C: drive as WSL sees it ("" when not watched).
	C string
}

// NewSampler is the real watcher input of Tier 0: /proc and statfs, with the
// processes of the run being the descendants of this process.
func NewSampler(p SamplerPaths) bench.Sampler {
	if p.Tmp == "" {
		p.Tmp = "/tmp"
	}
	if p.C == "" {
		if _, err := os.Stat("/mnt/c"); err == nil {
			p.C = "/mnt/c"
		}
	}
	return &descendantSampler{inner: &bench.ProcSampler{ProcRoot: "/proc", Statfs: bench.RealStatfs, BlockWritten: bench.RealBlockWritten, BudgetPath: p.Root, RootPath: "/", TmpPath: p.Tmp, CPath: p.C},
		root: os.Getpid()}
}

// descendantSampler counts only the processes that this process started:
// the registry of owned processes is rebuilt at every reading from the
// parent links of /proc.
type descendantSampler struct {
	inner *bench.ProcSampler
	root  int
}

func (d *descendantSampler) Sample() (bench.Sample, error) { return d.inner.Sample() }

func (d *descendantSampler) Processes() ([]bench.ProcInfo, error) {
	ents, err := os.ReadDir(d.inner.ProcRoot)
	if err != nil {
		return nil, err
	}
	parent := map[int]int{}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(d.inner.ProcRoot, e.Name(), "stat"))
		if err != nil {
			continue
		}
		if pp, ok := ParentOf(string(b)); ok {
			parent[pid] = pp
		}
	}
	owned := bench.NewOwned()
	for _, pid := range append([]int{d.root}, Descendants(parent, d.root)...) { // the driver itself writes too (the self-test mutant)
		if p, err := bench.ReadProc(d.inner.ProcRoot, pid); err == nil {
			owned.Register(pid, p.StartTime)
		}
	}
	d.inner.Owned = owned
	return d.inner.Processes()
}

// ParentOf reads the parent id from the text of /proc/<pid>/stat.
func ParentOf(stat string) (int, bool) {
	i := strings.LastIndex(stat, ")")
	if i < 0 {
		return 0, false
	}
	f := strings.Fields(stat[i+1:])
	if len(f) < 2 {
		return 0, false
	}
	pp, err := strconv.Atoi(f[1])
	return pp, err == nil
}

// Descendants returns every process below root in the parent map (not root).
func Descendants(parent map[int]int, root int) []int {
	kids := map[int][]int{}
	for c, p := range parent {
		kids[p] = append(kids[p], c)
	}
	var out []int
	stack := []int{root}
	seen := map[int]bool{root: true}
	for len(stack) > 0 {
		p := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, c := range kids[p] {
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
				stack = append(stack, c)
			}
		}
	}
	return out
}
