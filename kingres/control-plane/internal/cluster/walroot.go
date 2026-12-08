// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"errors"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The WAL root at the setup and at the join (phase 20, design section 17): the two refusals of 0.2.0 are replaced by the checks of the root, by its
// preparation (the root marker) and by the creation of the instance with its WAL below the root.

// defaultMaxWalSize is the max_wal_size PostgreSQL has unless a setting says otherwise (1 GiB); the setup writes none.
const defaultMaxWalSize = int64(1) << 30

// SetupWalNeed is the size the WAL device needs for the instance the setup (or the join) creates: one instance of the server with the default WAL
// settings, the slot retention of the standbys of its group (replicas), one max_wal_size as the margin for the logical slot of a bucket move, and the
// allowance of other features (zero here: no feature that keeps WAL, such as a live transfer or a backup archive, can run in a cluster that is being made; the later checks add the terms, ops.WalAllowanceBytes).
func SetupWalNeed(replicas int) int64 { return SetupWalNeedWith(replicas, 0) }

// SetupWalNeedWith is SetupWalNeed with the allowance of other features for the one instance (bytes; the leader reads it at the join, backup and live transfer add theirs).
func SetupWalNeedWith(replicas int, allowanceBytes int64) int64 {
	if replicas < 0 {
		replicas = 0
	}
	slot := config.DefaultHA().SlotLimitBytes
	return walcheck.NeedBytes([]walcheck.InstanceNeed{{MaxWalSizeBytes: defaultMaxWalSize, Standbys: replicas}}, slot, func(int) int64 { return allowanceBytes })
}

// SetWalLocal replaces the check of the WAL root of this machine (tests).
func (s *Service) SetWalLocal(l walcheck.Local) { s.wal = &l }

func (s *Service) walLocal() walcheck.Local {
	if s.wal != nil {
		return *s.wal
	}
	return walcheck.NewLocal()
}

// CheckWalDirectory checks the WAL root of this machine for a server that is not yet in a cluster (the markers of another cluster are refused, a root
// marker of a reset server alone is accepted). It is the answer of the setup form's check and the refusal of the setup and the join.
func (s *Service) CheckWalDirectory(dir string, replicas int) wire.WalCheckResponse {
	need := SetupWalNeed(replicas)
	r := s.walLocal().Check(walcheck.Options{Path: dir, ServerID: s.cfg.ServerHost, NeedBytes: need})
	return walcheck.ResponseOf(r, need)
}

// prepareWalRoot runs the checks again and writes the root marker of this cluster and server; it returns the device (the mount source and the file
// system type) for the report, or a refusal.
func (s *Service) prepareWalRoot(clusterID string, replicas int) (device string, err error) {
	return s.prepareWalRootWith(clusterID, replicas, 0)
}

// prepareWalRootWith is prepareWalRoot with the allowance of other features for the instance that is made (the join sends it).
func (s *Service) prepareWalRootWith(clusterID string, replicas int, allowanceBytes int64) (device string, err error) {
	need := SetupWalNeedWith(replicas, allowanceBytes)
	r, err := s.walLocal().Prepare(walcheck.Options{Path: walcheck.Root, ClusterID: clusterID, ServerID: s.cfg.ServerHost, NeedBytes: need})
	if err != nil {
		return "", err
	}
	if f, bad := r.First(); bad {
		return "", fmt.Errorf("the WAL directory %s cannot be used: %s: %s", walcheck.Root, f.Code, f.Text)
	}
	return r.MountSource + " " + r.FsType, nil
}

// withWal places the WAL of the instance settings below the root.
func (s *Service) withWal(set instance.ManagedSettings, clusterID, device string) instance.ManagedSettings {
	return set.WithWal(walcheck.Root, clusterID, s.cfg.ServerHost, device)
}

var errWalNoCluster = errors.New("the WAL root needs the id of the cluster")

// maybeWal places the WAL of the settings below the root when wanted (a function that changes only the WAL fields).
func (s *Service) maybeWal(set instance.ManagedSettings, want bool, clusterID string) instance.ManagedSettings {
	if !want {
		return set
	}
	return s.withWal(set, clusterID, s.walDevice())
}

// walDevice is the mount source and the file system type of the root, for the report.
func (s *Service) walDevice() string {
	r := s.walLocal().Check(walcheck.Options{Path: walcheck.Root})
	if r.MountSource == "" && r.FsType == "" {
		return ""
	}
	return r.MountSource + " " + r.FsType
}
