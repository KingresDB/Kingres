// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package bench

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// SchemaVersion is the version of the run descriptor format.
const SchemaVersion = 1

// Kind is the kind of a run.
type Kind string

const (
	KindPerformance Kind = "performance"
	KindMove        Kind = "move"
	KindChaos       Kind = "chaos"
	KindAA          Kind = "aa"
)

// Tier is the rig tier. A Tier 0 figure is never a figure (design 14.4).
type Tier string

const (
	Tier0Rig Tier = "tier0"
	Tier1Rig Tier = "tier1"
)

// Descriptor is run.json (design 7.2). It is written at the start of a run and
// completed at its end; the run is invalid without every required field.
type Descriptor struct {
	SchemaVersion int `json:"schema_version"`

	RunID      string    `json:"run_id"`
	Kind       Kind      `json:"kind"`
	CampaignID string    `json:"campaign_id"`
	StartedUTC time.Time `json:"started_utc"`
	EndedUTC   time.Time `json:"ended_utc,omitempty"`
	Operator   string    `json:"operator"`

	Product  Product     `json:"product"`
	System   System      `json:"system"`
	Rig      Rig         `json:"rig"`
	Settings Settings    `json:"settings"`
	Workload WorkloadRun `json:"workload"`

	Repetitions []Repetition `json:"repetitions,omitempty"`

	// Limits is what this run does not show (H11).
	Limits string `json:"limits"`
	// Invalid holds the reason when the run is invalid (H9); an invalid run
	// stays in its campaign.
	Invalid string `json:"invalid,omitempty"`
}

// Product identifies the build under test.
type Product struct {
	Version         string `json:"version"`
	Commit          string `json:"commit"`
	PackageName     string `json:"package_name,omitempty"`
	PackageSHA256   string `json:"package_sha256,omitempty"`
	PGMajor         int    `json:"pg_major"`
	PGMinor         int    `json:"pg_minor"`
	ConfigureFlags  string `json:"configure_flags,omitempty"`
	DebugAssertions bool   `json:"debug_assertions"`
}

// System identifies the system under test.
type System struct {
	ID       SystemID          `json:"id"`
	Topology map[string]string `json:"topology"` // host name to role
	// Hashes of the configuration of Patroni and etcd, when S2.
	ConfigHashes map[string]string `json:"config_hashes,omitempty"`
	// Switches records every switch of phases 20 to 24 and its value; a run
	// with a switch on that the campaign did not declare is refused.
	Switches map[string]string `json:"switches,omitempty"`
}

// Rig identifies the machines.
type Rig struct {
	ID           string `json:"id"`
	Tier         Tier   `json:"tier"`
	DescribeHash string `json:"describe_hash"`
}

// Settings records the common settings and the effective diff (H4).
type Settings struct {
	CommonFileHash string `json:"common_file_hash"`
	CommonFile     string `json:"common_file"`
	// Diff is the allowed difference of effective settings between
	// instances and the common file, each with its reason.
	Diff []SettingDiff `json:"diff"`
	// Tuned lists tuned settings, if the run is a tuned run (H7).
	Tuned []string `json:"tuned,omitempty"`
}

// SettingDiff is one allowed difference from the common settings.
type SettingDiff struct {
	Setting string `json:"setting"`
	Value   string `json:"value"`
	Reason  string `json:"reason"`
}

// WorkloadRun records the workload as it was run.
type WorkloadRun struct {
	ID             string   `json:"id"`
	ScriptsHash    string   `json:"scripts_hash"`
	Commands       []string `json:"commands"`
	Size           Size     `json:"size"`
	Rows           int64    `json:"rows"`
	BytesPerServer int64    `json:"bytes_per_server"`
	Seed           int64    `json:"seed"`
	WarmupSec      int      `json:"warmup_sec"`
	MeasureSec     int      `json:"measure_sec"`
	Clients        int      `json:"clients"`
	Threads        int      `json:"threads"`
	RatePerSec     float64  `json:"rate_per_sec,omitempty"`
	Mode           string   `json:"mode"` // "simple" or "prepared"
}

// Repetition is one repetition of a run.
type Repetition struct {
	Throughput       float64            `json:"throughput"`
	Failures         map[string]int64   `json:"failures,omitempty"`   // by class
	LatencyMs        map[string]float64 `json:"latency_ms,omitempty"` // "p50", "p95", "p99", "p999"
	Digests          map[string]string  `json:"digests,omitempty"`
	ClientBound      bool               `json:"client_bound"`
	TimedCheckpoints map[string]int     `json:"timed_checkpoints,omitempty"`
}

// Marshal returns the canonical JSON of the descriptor.
func (d *Descriptor) Marshal() ([]byte, error) {
	return json.MarshalIndent(d, "", "  ")
}

// ParseDescriptor reads a descriptor.
func ParseDescriptor(b []byte) (*Descriptor, error) {
	var d Descriptor
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("descriptor: %w", err)
	}
	return &d, nil
}

// Missing returns the names of the fields a publishable table needs (H1, H3)
// that the descriptor lacks. A descriptor with a missing field makes the
// report refuse the row.
func (d *Descriptor) Missing() []string {
	var m []string
	add := func(cond bool, name string) {
		if cond {
			m = append(m, name)
		}
	}
	add(d.RunID == "", "run_id")
	add(d.Kind == "", "kind")
	add(d.CampaignID == "", "campaign_id")
	add(d.StartedUTC.IsZero(), "started_utc")
	add(d.Product.Version == "", "product.version")
	add(d.Product.Commit == "", "product.commit")
	add(d.Product.PGMajor == 0, "product.pg_major")
	add(d.System.ID == "", "system.id")
	add(d.Rig.ID == "", "rig.id")
	add(d.Rig.Tier == "", "rig.tier")
	add(d.Rig.DescribeHash == "", "rig.describe_hash")
	add(d.Settings.CommonFileHash == "", "settings.common_file_hash")
	add(d.Workload.ID == "", "workload.id")
	add(d.Workload.ScriptsHash == "", "workload.scripts_hash")
	add(len(d.Workload.Commands) == 0, "workload.commands")
	add(d.Workload.Size == "", "workload.size")
	add(d.Workload.MeasureSec == 0, "workload.measure_sec")
	add(len(d.Repetitions) == 0, "repetitions")
	add(strings.TrimSpace(d.Limits) == "", "limits")
	return m
}

// Valid returns an error naming the missing fields and the invalid reason.
func (d *Descriptor) Valid() error {
	if m := d.Missing(); len(m) > 0 {
		return fmt.Errorf("descriptor of run %q lacks: %s", d.RunID, strings.Join(m, ", "))
	}
	if d.Invalid != "" {
		return fmt.Errorf("run %q is invalid: %s", d.RunID, d.Invalid)
	}
	return nil
}

// Publishable reports whether a figure of this run may ever be published:
// never from Tier 0 and never from a client-bound repetition (14.4).
func (d *Descriptor) Publishable() error {
	if err := d.Valid(); err != nil {
		return err
	}
	if d.Rig.Tier != Tier1Rig {
		return fmt.Errorf("run %q is from rig tier %q: figures of that tier are never published", d.RunID, d.Rig.Tier)
	}
	for i, r := range d.Repetitions {
		if r.ClientBound {
			return fmt.Errorf("run %q: repetition %d is client bound (H5)", d.RunID, i+1)
		}
	}
	return nil
}

// Hash returns the hex SHA-256 of the parts joined with a separator that
// cannot occur inside them.
func Hash(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:", len(p))
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// SettingsDiffKey is the stable text of the diff, for the comparability key.
func (s Settings) SettingsDiffKey() string {
	lines := make([]string, 0, len(s.Diff))
	for _, x := range s.Diff {
		lines = append(lines, x.Setting+"="+x.Value)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}
