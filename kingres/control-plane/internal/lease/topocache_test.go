// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

// stepSource answers with a different topology at every call.
type stepSource struct{ n atomic.Int32 }

func (s *stepSource) Topology(context.Context) (Topology, error) {
	return Topology{Groups: []int32{s.n.Add(1)}, Members: []string{"a"}}, nil
}

func cachedGroups(t *testing.T, m *Manager) []int32 {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(m.c.Dir, topologyFile))
	if err != nil {
		t.Fatal(err)
	}
	var topo Topology
	if err := json.Unmarshal(b, &topo); err != nil {
		t.Fatal(err)
	}
	return topo.Groups
}

// A write of the cache file that was overtaken by a newer one does not put the older topology back.
func TestAnOlderTopologyNeverOverwritesANewerCacheFile(t *testing.T) {
	r := newRig(t, []string{"a"}, false)
	m := r.m
	newer, _ := json.Marshal(Topology{Groups: []int32{9}, Members: []string{"a"}})
	older, _ := json.Marshal(Topology{Groups: []int32{4}, Members: []string{"a"}})
	m.saveTopology(2, newer)
	m.saveTopology(1, older) // took its topology first, reaches the file last
	if g := cachedGroups(t, m); len(g) != 1 || g[0] != 9 {
		t.Fatalf("the file went back to an older topology: %v", g)
	}
	m.saveTopology(3, older)
	if g := cachedGroups(t, m); g[0] != 4 {
		t.Fatalf("a newer one is written: %v", g)
	}
}

// Refreshes that run at once leave in the file what the manager holds in memory.
func TestConcurrentRefreshesLeaveTheNewestTopologyInTheFile(t *testing.T) {
	r := newRig(t, []string{"a"}, false)
	m := r.m
	m.c.Source = &stepSource{}
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.refreshTopology(context.Background())
		}()
	}
	wg.Wait()
	m.mu.Lock()
	mem := m.topo.Groups[0]
	m.mu.Unlock()
	if g := cachedGroups(t, m); g[0] != mem {
		t.Fatalf("the file holds group %d, the manager %d", g[0], mem)
	}
}
