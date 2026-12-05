// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package emptyrestore is the repository side of a restore into an empty cluster (design 13.7): what the setup can learn about the lost cluster from the
// repository alone, before any system database exists, and the checklist that the administrator has to meet before the restore may start.
//
// It reads, never writes. What it does not do (and so what is not built): the setup mode that calls it, the restore of the control files onto the servers, the join of
// the other servers in the restore-member mode, and steps 6 to 17 of design 13.2 without anything to stop. The catalogue objects of this release hold the restore
// points and the backups but not the servers of the cluster (the topology object of design 8.1 is not written), and the control files that a repository holds never
// include a private key (controlfiles.Collect leaves every .key out), so every destination of this kind is the guided manual procedure of R-P22-2: the
// administrator supplies the identity files and the servers, and this package says whether the repository can serve the restore point that was chosen.
package emptyrestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorepoint"
)

// Backup is a complete backup of a group as the repository records it.
type Backup struct {
	Label      string    `json:"label"`
	Kind       string    `json:"kind"`
	PGMajor    int       `json:"pgMajor"`
	FinishedAt time.Time `json:"finishedAt"`
}

// Group is a lineage of the repository: one group and one system identifier.
type Group struct {
	GroupID          int      `json:"groupId"`
	SystemIdentifier string   `json:"systemIdentifier"`
	Backups          []Backup `json:"backups"`
}

// Point is a restore point that the repository holds.
type Point struct {
	Name    string    `json:"name"`
	TakenAt time.Time `json:"takenAt"`
	Trigger string    `json:"trigger"`
	Groups  []int     `json:"groups"`
	// AllArrived is true when the WAL that holds the point reached the repository for every node of the point.
	AllArrived bool `json:"allArrived"`
}

// Inventory is what the repository says about the cluster that wrote it.
type Inventory struct {
	ClusterID string `json:"clusterId"`
	// Encrypted is true when the identity file names a key.
	Encrypted bool    `json:"encrypted"`
	Groups    []Group `json:"groups"`
	Points    []Point `json:"points"`
	// ControlServers are the servers that have a tar of control files in the repository.
	ControlServers []string `json:"controlServers"`
	Warnings       []string `json:"warnings,omitempty"`
}

// Refusal codes of the assessment.
const (
	CodeNoRepository      = "repository_not_a_repository"
	CodePointUnknown      = "restore_point_unknown"
	CodePointNotArchived  = "restore_point_not_archived"
	CodeNoBackupBefore    = "no_backup_before_point"
	CodeNoServers         = "no_servers_named"
	CodeControlFilesNeeds = "control_files_missing"
)

// Inspect reads the identity file, the lineages with their complete backups, the restore points of the catalogue and the control tars. A repository with no identity
// file is not one of this product (ErrNotARepository). A catalogue object that cannot be read is a warning of the inventory, not a failure: the restore may still
// be possible from the others.
func Inspect(ctx context.Context, st repo.Store) (Inventory, error) {
	id, err := repo.ReadIdentity(ctx, st)
	if err != nil {
		if errors.Is(err, repo.ErrIdentityUnreadable) {
			return Inventory{}, err
		}
		return Inventory{}, fmt.Errorf("%w: %v", ErrNotARepository, err)
	}
	inv := Inventory{ClusterID: id.ClusterID, Encrypted: id.KeyID != ""}
	lins, err := repo.Lineages(ctx, st)
	if err != nil {
		return Inventory{}, fmt.Errorf("listing the lineages: %w", err)
	}
	for _, l := range lins {
		recs, _, err := repo.ListBackups(ctx, st, l)
		if err != nil {
			inv.Warnings = append(inv.Warnings, fmt.Sprintf("the backups of group %d could not be listed: %v", l.GroupID, err))
			continue
		}
		g := Group{GroupID: l.GroupID, SystemIdentifier: l.SystemIdentifier}
		for _, r := range recs {
			g.Backups = append(g.Backups, Backup{Label: r.Label, Kind: r.Kind, PGMajor: r.PGMajor, FinishedAt: r.FinishedAt})
		}
		sort.Slice(g.Backups, func(i, j int) bool { return g.Backups[i].FinishedAt.Before(g.Backups[j].FinishedAt) })
		inv.Groups = append(inv.Groups, g)
	}
	objs, err := repo.ReadCatalog(ctx, st)
	if err != nil {
		inv.Warnings = append(inv.Warnings, "the catalogue could not be read: "+err.Error())
	}
	for _, o := range objs {
		if o.Kind != "restorepoint" {
			continue
		}
		var p restorepoint.Point
		if err := json.Unmarshal(o.Payload, &p); err != nil {
			inv.Warnings = append(inv.Warnings, fmt.Sprintf("the restore point %s could not be read: %v", o.Name, err))
			continue
		}
		if p.State != "taken" {
			continue
		}
		pt := Point{Name: p.Name, TakenAt: p.TakenAt, Trigger: p.Trigger, AllArrived: len(p.Nodes) > 0}
		seen := map[int]bool{}
		for _, n := range p.Nodes {
			if !n.WALArrived {
				pt.AllArrived = false
			}
			if !seen[n.GroupID] {
				seen[n.GroupID] = true
				pt.Groups = append(pt.Groups, n.GroupID)
			}
		}
		sort.Ints(pt.Groups)
		inv.Points = append(inv.Points, pt)
	}
	sort.Slice(inv.Points, func(i, j int) bool { return inv.Points[i].TakenAt.After(inv.Points[j].TakenAt) })
	ctl, err := st.Children(ctx, repo.ControlDir+"/")
	if err == nil {
		inv.ControlServers = append(inv.ControlServers, ctl...)
		sort.Strings(inv.ControlServers)
	}
	return inv, nil
}

// ErrNotARepository is returned when the root has no identity file of this product.
var ErrNotARepository = errors.New(CodeNoRepository)

// Refusal is one reason the restore cannot start, with a code.
type Refusal struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// Choice is the backup that the restore of a group starts from (the newest complete backup that finished before the point).
type Choice struct {
	GroupID int    `json:"groupId"`
	Backup  string `json:"backup"`
}

// Assessment says whether the chosen restore point can be restored into an empty cluster from this repository, and what the administrator still has to do.
type Assessment struct {
	Point    string    `json:"point"`
	Ready    bool      `json:"ready"`
	Refusals []Refusal `json:"refusals"`
	Starts   []Choice  `json:"starts"`
	// Required is every identity file the administrator has to supply (the procedure of R-P22-2), and Missing the part of it that was not.
	Required []string `json:"required"`
	Missing  []string `json:"missing"`
	Notes    []string `json:"notes"`
}

// RequiredFiles are the files of the identity of the old cluster that no repository of this release holds: the certificate authority and the keys of the ledger, and
// the certificate and key of each server (which must carry the same address). The text is what the guide tells the administrator to keep.
func RequiredFiles(servers []string) []string {
	out := []string{"pki/ca.crt", "pki/ca.key", "ledger/keys/"}
	for _, s := range servers {
		out = append(out, "pki/ (the certificate and the key of "+s+")")
	}
	return out
}

// Assess checks a restore point against the inventory and the answers of the administrator: the servers that are installed (the same addresses as before) and the
// identity files that were supplied (by the exact names of RequiredFiles). It decides nothing about the PostgreSQL major: that is the planner's refusal
// (engine_major_mismatch) once the system database of the restored cluster exists.
func Assess(inv Inventory, point string, servers, supplied []string) Assessment {
	a := Assessment{Point: point, Refusals: []Refusal{}, Starts: []Choice{}, Missing: []string{}, Notes: []string{}}
	a.Required = RequiredFiles(servers)
	var pt *Point
	for i := range inv.Points {
		if inv.Points[i].Name == point {
			pt = &inv.Points[i]
		}
	}
	if pt == nil {
		a.Refusals = append(a.Refusals, Refusal{CodePointUnknown, "the repository has no restore point named " + point})
		return a
	}
	if !pt.AllArrived {
		a.Refusals = append(a.Refusals, Refusal{CodePointNotArchived, "the WAL that holds the restore point did not reach the repository for every node"})
	}
	if len(servers) == 0 {
		a.Refusals = append(a.Refusals, Refusal{CodeNoServers, "name the servers that are installed: they must have the addresses that the old servers had"})
	}
	byGroup := map[int]Group{}
	for _, g := range inv.Groups {
		byGroup[g.GroupID] = g
	}
	for _, gid := range pt.Groups {
		g, ok := byGroup[gid]
		var pick string
		if ok {
			for _, b := range g.Backups {
				if b.FinishedAt.Before(pt.TakenAt) {
					pick = b.Label
				}
			}
		}
		if pick == "" {
			a.Refusals = append(a.Refusals, Refusal{CodeNoBackupBefore, fmt.Sprintf("group %d has no complete backup that finished before the restore point", gid)})
			continue
		}
		a.Starts = append(a.Starts, Choice{GroupID: gid, Backup: pick})
	}
	have := map[string]bool{}
	for _, s := range supplied {
		have[s] = true
	}
	for _, r := range a.Required {
		if !have[r] {
			a.Missing = append(a.Missing, r)
		}
	}
	if len(a.Missing) > 0 {
		a.Refusals = append(a.Refusals, Refusal{CodeControlFilesNeeds, "the identity files of the old cluster were not supplied: " + strings.Join(a.Missing, ", ")})
	}
	if len(inv.ControlServers) == 0 {
		a.Notes = append(a.Notes, "the repository holds no control files: it is not encrypted, or no run has written them")
	} else {
		a.Notes = append(a.Notes, "the repository holds control files of "+strings.Join(inv.ControlServers, ", ")+", but never a private key: the keys come from the administrator's own backup")
	}
	if inv.Encrypted {
		a.Notes = append(a.Notes, "the repository is encrypted: the setup asks for the key (or the recovery sheet) before it reads anything")
	}
	a.Ready = len(a.Refusals) == 0
	return a
}
