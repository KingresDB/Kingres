// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// probeKey is the key of the stored light probe in kingres_cp.cluster_setting (step 11, coordinator decision: getAutoPrewarm answers from it and
// reads no server).
const probeKey = "warmup.probe"

// StoredProbe is the last light probe of the servers: per server and instance the automatic prewarm as the probe read it, and the time of the reading.
// It is a reading, never a setting: nothing reads it to decide anything but what the page shows.
type StoredProbe struct {
	ObservedAt time.Time           `json:"observedAt"`
	Servers    []StoredProbeServer `json:"servers"`
}

// StoredProbeServer is one server of the probe; Reachable is false when the call to it failed.
type StoredProbeServer struct {
	ServerID  string                `json:"serverId"`
	Reachable bool                  `json:"reachable"`
	Instances []StoredProbeInstance `json:"instances"`
}

// StoredProbeInstance is one instance; AutoPrewarm is nil when the instance could not be read.
type StoredProbeInstance struct {
	InstanceID  int                   `json:"instanceId"`
	Role        string                `json:"role,omitempty"`
	Reachable   bool                  `json:"reachable"`
	AutoPrewarm *wire.WarmAutoPrewarm `json:"autoPrewarm,omitempty"`
}

// BuildProbe turns the answers of the servers of a probe into the stored form. down lists the servers whose call failed.
func BuildProbe(servers []ServerInspect, down map[string]bool, now time.Time) StoredProbe {
	out := StoredProbe{ObservedAt: now.UTC(), Servers: []StoredProbeServer{}}
	for _, sv := range servers {
		ps := StoredProbeServer{ServerID: sv.ServerID, Reachable: true, Instances: []StoredProbeInstance{}}
		for _, in := range sv.Instances {
			pi := StoredProbeInstance{InstanceID: in.InstanceID, Role: in.Role, Reachable: in.Error == ""}
			if pi.Reachable {
				pi.AutoPrewarm = in.AutoPrewarm
			}
			ps.Instances = append(ps.Instances, pi)
		}
		sort.Slice(ps.Instances, func(i, j int) bool { return ps.Instances[i].InstanceID < ps.Instances[j].InstanceID })
		out.Servers = append(out.Servers, ps)
	}
	for id := range down {
		if id != "" {
			out.Servers = append(out.Servers, StoredProbeServer{ServerID: id, Instances: []StoredProbeInstance{}})
		}
	}
	sort.Slice(out.Servers, func(i, j int) bool { return out.Servers[i].ServerID < out.Servers[j].ServerID })
	return out
}

var probeMu sync.Mutex

// StoreProbe replaces the stored probe. It is the only writer of the key.
func (c *Core) StoreProbe(ctx context.Context, p StoredProbe) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	probeMu.Lock()
	defer probeMu.Unlock()
	return c.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, probeKey, raw)
		return err
	})
}

// LoadProbe returns the stored probe, or nil when none was made yet (a read never reaches a server).
func (c *Core) LoadProbe(ctx context.Context) (*StoredProbe, error) {
	var raw []byte
	err := c.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, probeKey).Scan(&raw)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p StoredProbe
	if json.Unmarshal(raw, &p) != nil {
		return nil, nil
	}
	return &p, nil
}

// ProbeOnly is the tick of a job whose only part on is autoPrewarm: it reads the light probe of every server and stores it. It touches no table,
// plans no pass and raises no alert.
func (k *KeeperEngine) ProbeOnly(ctx context.Context, _ scheduler.Term, _ Settings) error {
	servers, down := k.inspectServers(ctx, wire.WarmInspectRequest{Probe: true, ReadingDatabase: "postgres"})
	return k.Core.StoreProbe(ctx, BuildProbe(servers, down, k.now()))
}
