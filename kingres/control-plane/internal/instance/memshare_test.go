// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import "testing"

func memOf(t *testing.T, share int, p Profile) InstanceMem {
	t.Helper()
	v, err := MemoryPlan(MemoryInput{ShareMB: share, Profile: p})
	if err != nil {
		t.Fatal(err)
	}
	return v.Mem(1, 100)
}

// A standby made on a server set up with the profile cache must not copy the whole quota: two instances at 0.4 of a quota that is most of the
// memory would be the whole memory. The share is the memory less the reserve divided among the instances, then lowered until the sum of the shares
// fits (the first instance holds the whole quota).
func TestNewInstanceOnACacheServerGetsAShareThatFits(t *testing.T) {
	const phys = 64 << 10 // 64 GiB
	in := ShareInput{PhysicalMB: phys, Params: DefaultCalcParams(), Profile: ProfileCache, MaxConnections: 100,
		Existing: []ExistingMem{{QuotaMB: 32768, Mem: memOf(t, 32768, ProfileCache)}}}
	got, constrained := NewInstanceShare(in)
	avail := phys * 90 / 100
	if constrained {
		t.Fatal("this server has room")
	}
	if got+32768 > avail {
		t.Errorf("the sum of the shares %d is above the memory less the reserve %d", got+32768, avail)
	}
	if got < avail-32768-1 || got >= 32768 {
		t.Errorf("share %d: not the largest that fits (%d) or not below the quota", got, avail-32768)
	}
	// the share is never the whole quota when the quota is the whole memory
	in.Existing = []ExistingMem{{QuotaMB: phys, Mem: memOf(t, phys, ProfileCache)}}
	got, _ = NewInstanceShare(in)
	if got >= phys || got < MinShareMB {
		t.Errorf("share %d with a quota of the whole memory", got)
	}
}

func TestNewInstanceTakesTheSmallestShareOfTheServer(t *testing.T) {
	in := ShareInput{PhysicalMB: 64 << 10, Params: DefaultCalcParams(), MaxConnections: 100, Existing: []ExistingMem{
		{ShareMB: 8192, QuotaMB: 32768, Mem: memOf(t, 8192, "")}, {ShareMB: 4096, QuotaMB: 32768, Mem: memOf(t, 4096, "")}}}
	if got, c := NewInstanceShare(in); got != 4096 || c {
		t.Errorf("share %d constrained %v, want the smallest, 4096", got, c)
	}
}

// The creation is never refused: when even 512 MiB breaks a bound the instance gets 512 MiB and the answer says so.
func TestNewInstanceNeverBelowTheSmallestShareAndSaysWhenConstrained(t *testing.T) {
	in := ShareInput{PhysicalMB: 2048, Params: DefaultCalcParams(), Profile: ProfileCache, MaxConnections: 100,
		Existing: []ExistingMem{{QuotaMB: 2048, Mem: memOf(t, 2048, ProfileCache)}}}
	got, constrained := NewInstanceShare(in)
	if got != MinShareMB || !constrained {
		t.Errorf("share %d constrained %v", got, constrained)
	}
}

// The ceiling bounds the shared buffers of every instance together.
func TestNewInstanceStaysUnderTheCeiling(t *testing.T) {
	p := DefaultCalcParams()
	p.CeilingPercent = 15
	in := ShareInput{PhysicalMB: 64 << 10, Params: p, Profile: ProfileCache, MaxConnections: 100,
		Existing: []ExistingMem{{ShareMB: 16384, QuotaMB: 32768, Mem: memOf(t, 16384, ProfileCache)}}}
	got, c := NewInstanceShare(in)
	if c {
		t.Fatal("constrained")
	}
	taken := int64(memOf(t, 16384, ProfileCache).SharedBuffersMB) + int64(memOf(t, got, ProfileCache).SharedBuffersMB)
	if ceiling := int64(64<<10) * 15 / 100; taken > ceiling {
		t.Errorf("taken %d MiB is above the ceiling %d MiB with a share of %d", taken, ceiling, got)
	}
	if got >= 16384 {
		t.Errorf("the share %d was not lowered below the share of the other instance", got)
	}
}

func TestServerTouched(t *testing.T) {
	plain := ManagedSettings{MemoryMegabytes: 4096}
	if ServerTouched([]ManagedSettings{plain, plain}) {
		t.Error("a plain server is touched")
	}
	for name, s := range map[string]ManagedSettings{
		"share":   {MemoryMegabytes: 4096, MemoryShareMB: 1024},
		"staged":  {MemoryMegabytes: 4096, Staged: &StagedMemory{}},
		"profile": {MemoryMegabytes: 4096, Profile: ProfileCache},
	} {
		if !ServerTouched([]ManagedSettings{plain, s}) {
			t.Errorf("%s: not touched", name)
		}
	}
	if ServerTouched([]ManagedSettings{{MemoryMegabytes: 4096, Profile: ProfileBalanced}}) {
		t.Error("balanced counts as touched")
	}
}

func TestForNewInstance(t *testing.T) {
	base := ManagedSettings{MemoryMegabytes: 4096, MemoryShareMB: 2048, Profile: ProfileCache, Staged: &StagedMemory{MemoryState: MemoryState{MemoryMegabytes: 8192}},
		Extra: map[string]string{"shared_buffers": "1024MB", "work_mem": "8MB", "max_wal_size": "4GB"}}
	// a plain copy (a server the phase has not touched): the settings as in 0.2.0, no staged record
	plain := ManagedSettings{MemoryMegabytes: 4096, Extra: map[string]string{"shared_buffers": "1024MB"}}
	if got := plain.ForNewInstance(nil, 0); got.MemoryShareMB != 0 || got.Extra["shared_buffers"] != "1024MB" || got.Staged != nil {
		t.Errorf("plain copy: %+v", got)
	}
	// a new instance on a touched server: its share, the lines of the setup dropped, the staged record of the other never copied
	got := base.ForNewInstance(nil, 1024)
	if got.MemoryShareMB != 1024 || got.Staged != nil || got.Profile != ProfileCache {
		t.Errorf("new: %+v", got)
	}
	if _, ok := got.Extra["shared_buffers"]; ok || got.Extra["max_wal_size"] != "4GB" {
		t.Errorf("new extra: %v", got.Extra)
	}
	if base.Extra["shared_buffers"] != "1024MB" {
		t.Error("the settings of the copied instance were changed")
	}
	// the archive block of the copied instance is never taken over: it names that instance
	with := ManagedSettings{Backup: &BackupBlock{Instance: 1}}
	if got := with.ForNewInstance(nil, 0); got.Backup != nil || with.Backup == nil {
		t.Errorf("the backup block: %+v", got.Backup)
	}
	// an instance made again in place keeps its own memory fields
	old := ManagedSettings{MemoryShareMB: 3000, Profile: ProfileAnalytic, Staged: &StagedMemory{MemoryState: MemoryState{MemoryMegabytes: 9999}}, Extra: map[string]string{"work_mem": "16MB"}}
	got = base.ForNewInstance(&old, 1024)
	if got.MemoryShareMB != 3000 || got.Profile != ProfileAnalytic || got.Staged == nil || got.Staged.MemoryMegabytes != 9999 {
		t.Errorf("rebuilt: %+v", got)
	}
	if _, ok := got.Extra["shared_buffers"]; ok || got.Extra["work_mem"] != "16MB" || got.Extra["max_wal_size"] != "4GB" {
		t.Errorf("rebuilt extra: %v", got.Extra)
	}
}

// A share is never above the quota the instances hold, however much memory the machine has.
func TestNewInstanceShareIsNeverAboveTheQuota(t *testing.T) {
	in := ShareInput{PhysicalMB: 64 << 10, Params: DefaultCalcParams(), Profile: ProfileCache, MaxConnections: 100,
		Existing: []ExistingMem{{QuotaMB: 4096, Mem: memOf(t, 4096, ProfileCache)}}}
	if got, c := NewInstanceShare(in); got != 4096 || c {
		t.Errorf("share %d constrained %v, want the quota 4096", got, c)
	}
}
