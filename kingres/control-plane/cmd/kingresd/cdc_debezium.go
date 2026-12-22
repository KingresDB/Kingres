// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcframe"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnaming"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcrun"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcruntime"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsettings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsource"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

// The runner of the Debezium kinds is a process of the optional package kingres-cdc: kingresd starts one by connecting to its socket (systemd's socket unit, or the launcher of
// the image), and stops it by closing the connection (design section 8, "The transport", and section 13). The path of the socket is the package's; KINGRES_CDC_SOCKET names
// another one (the cluster trials start the runner by their own means).

const defaultCdcRunnerSocket = "/run/kingres-cdc/runner.sock"

func cdcRunnerSocket() string {
	if p := os.Getenv("KINGRES_CDC_SOCKET"); p != "" {
		return p
	}
	return defaultCdcRunnerSocket
}

func dialCdcRunner(ctx context.Context) (io.ReadWriteCloser, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", cdcRunnerSocket())
	if err != nil {
		return nil, err
	}
	return c, nil
}

// cdcMirrorRunnerID is the id the runner knows a mirror by (letters, digits, dash and underscore).
func cdcMirrorRunnerID(id int64) string { return fmt.Sprint(id) }

// checkSourceHost applies the address rule of the live transfer to the host of a source of a Debezium kind each time a runner is given the stored login, not only when the
// source was made or its address changed: the runner resolves the name itself, so a name that pointed to a public address then and now points to the metadata service of
// the cloud host, the loopback or a server of this cluster is refused here (a name that changes between this check and the runner's own lookup is the remaining window; the
// rule cannot be applied inside the runner, which connects by name for the certificate check).
func (d *cdcDialers) checkSourceHost(ctx context.Context, host string) error {
	if _, err := d.guard.Check(ctx, host); err != nil {
		if r, ok := transferconn.IsRefused(err); ok {
			return fmt.Errorf("the cluster does not connect to the address of this source (%s)", r.Reason)
		}
		return err
	}
	return nil
}

// cdcSpec builds the properties of the closed list (design section 8) for a mirror's source. The password is in them and goes to the runner's memory only.
func (d *cdcDialers) cdcSpec(ctx context.Context, m cdcstore.Mirror, tables []string, snapshotMode string, heartbeat int, acks []string) (cdcstore.Source, map[string]any, error) {
	src, sec, err := d.sources.Use(ctx, m.SourceID)
	if err != nil {
		return src, nil, err
	}
	if err := d.checkSourceHost(ctx, src.Host); err != nil {
		return src, nil, err
	}
	p := map[string]any{
		"host": src.Host, "port": src.Port, "user": src.User, "password": string(sec[cdcsource.SecretPassword]),
		"ssl": src.SSLMode, "tables": tables, "snapshotMode": snapshotMode, "heartbeatSeconds": heartbeat,
	}
	if root := sec[cdcsource.SecretRootCertificate]; len(root) > 0 {
		p["sslRootCert"] = string(root)
	}
	switch src.Kind {
	case "mysql", "mariadb":
		p["serverId"] = cdcnaming.ReplicaID(m.ID)
	case "sqlserver":
		p["databaseNames"] = src.Database
	case "oracle":
		p["database"] = src.Database
		if src.Container != "" {
			p["pdb"] = src.Container
		}
	case "db2":
		p["database"] = src.Database
	}
	// the heartbeat table of a Db2 source and its interval (P25-19); the runner refuses the start without the acknowledgement connector_writes:db2
	for k, v := range cdcruntime.HeartbeatSpec(src.Kind, m.Options) {
		p[k] = v
	}
	if len(acks) > 0 {
		p["acknowledge"] = acks
	}
	return src, p, nil
}

// debeziumObserver implements cdcruntime.Observer.
type debeziumObserver struct {
	d *cdcDialers
}

func (o debeziumObserver) Observe(ctx context.Context, m cdcstore.Mirror, _ cdcstore.Source, tables, what []string) (*cdcframe.ObserveResult, error) {
	src, props, err := o.d.cdcSpec(ctx, m, tables, "initial", 10, nil)
	if err != nil {
		return nil, err
	}
	conn, err := dialCdcRunner(ctx)
	if err != nil {
		return nil, fmt.Errorf("the runner of the change data capture package cannot be reached: %w", err)
	}
	f := cdcframe.NewObserveSession(1, cce.Kind(src.Kind), cdcMirrorRunnerID(m.ID), props, what, tables)
	octx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	return cdcframe.RunObserver(octx, conn, cdcframe.Options{Observe: &f})
}

func (o debeziumObserver) ObserveVerify(ctx context.Context, m cdcstore.Mirror, _ cdcstore.Source, spec cdcframe.VerifySpec, onRows func(*cdcframe.Rows) error) (*cdcframe.ObserveResult, error) {
	src, props, err := o.d.cdcSpec(ctx, m, []string{spec.Table}, "initial", 10, nil)
	if err != nil {
		return nil, err
	}
	conn, err := dialCdcRunner(ctx)
	if err != nil {
		return nil, fmt.Errorf("the runner of the change data capture package cannot be reached: %w", err)
	}
	f := cdcframe.NewObserveSession(1, cce.Kind(src.Kind), cdcMirrorRunnerID(m.ID), props, []string{cdcframe.ObserveVerify}, []string{spec.Table})
	f.Verify = &spec
	// a table is read for as long as it takes (the throttle is the runner's); the session ends with the context
	return cdcframe.RunObserver(ctx, conn, cdcframe.Options{Observe: &f, OnRows: onRows})
}

// newDebezium makes the opener of the runs of the Debezium kinds.
// The spool of a large transaction that the cdcframe client assembles lives in kingresd's own state directory (stateDir/spool/<mirror>), under the quota of the cluster
// setting liveTransfer.spoolQuotaBytes: the client runs inside kingresd, so the directory must be one that kingresd may write (the state directory of the kingres-cdc
// package belongs to the runner's user). KINGRES_CDC_SPOOL_DIR, when set, names another directory instead.
func newDebezium(d *cdcDialers, records cdcstore.Records, settings func(ctx context.Context) (cdcsettings.Settings, error), stateDir string, limits func(ctx context.Context) (int64, int64), log *slog.Logger) *cdcrun.Debezium {
	if v := os.Getenv("KINGRES_CDC_SPOOL_DIR"); v != "" {
		stateDir = v
	}
	return &cdcrun.Debezium{Config: cdcrun.DebeziumConfig{
		Dial: dialCdcRunner, Log: log, SpoolLimits: limits,
		FrameMax: func(ctx context.Context) int {
			if settings != nil {
				if s, err := settings(ctx); err == nil {
					return int(s.Int("frameMaxBytes"))
				}
			}
			return 0
		},
		Start: func(ctx context.Context, m cdcstore.Mirror, tables []string, token []byte) (cdcframe.StartFrame, error) {
			hb := 60
			if settings != nil {
				if s, err := settings(ctx); err == nil {
					hb = int(s.Int("heartbeatSeconds"))
				}
			}
			acks := cdcruntime.MirrorAcks(m)
			src, props, err := d.cdcSpec(ctx, m, tables, startSnapshotMode(token), hb, acks)
			if err != nil {
				return cdcframe.StartFrame{}, err
			}
			if settings != nil {
				if s, err := settings(ctx); err == nil {
					props["frameMaxBytes"] = s.Int("frameMaxBytes")                         // the runner uses the bound of the receiver (cdc.frameMaxBytes)
					props["chunkSize"] = clampInt(s.Int("snapshot.chunkRows"), 128, 100000) // the incremental snapshot chunk of the connector
				}
			}
			return cdcframe.NewStart(cce.Kind(src.Kind), cdcMirrorRunnerID(m.ID), token, props), nil
		},
		SpoolDir: func(id int64) string {
			if stateDir == "" {
				return ""
			}
			return filepath.Join(stateDir, "spool", strings.TrimSpace(fmt.Sprint(id)))
		},
	}}
}

// clampInt keeps v between lo and hi (the closed list of the runner takes a narrower range than the setting).
func clampInt(v, lo, hi int64) int64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// probeSource is the session of the test of a source of a Debezium kind (cdcruntime.DebeziumTest.Probe): an observer session of the local runner that asks for the retention and
// the head of the source's log with the stored login. It reads, never writes; the runner id "source-test" names no mirror, and the replica id is the base of the range (a mirror has
// base + its id, so no mirror's reader is disconnected by it).
func (d *cdcDialers) probeSource(ctx context.Context, src cdcstore.Source) error {
	src, props, err := d.cdcSpec(ctx, cdcstore.Mirror{SourceID: src.ID}, []string{}, "initial", 10, nil)
	if err != nil {
		return err
	}
	conn, err := dialCdcRunner(ctx)
	if err != nil {
		return fmt.Errorf("the runner of the change data capture package cannot be reached: %w", err)
	}
	f := cdcframe.NewObserveSession(1, cce.Kind(src.Kind), "source-test", props, []string{cdcframe.ObserveRetention, cdcframe.ObserveHead}, []string{})
	octx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	_, err = cdcframe.RunObserver(octx, conn, cdcframe.Options{Observe: &f})
	return err
}

// startSnapshotMode is the snapshot mode of the Start frame of a Debezium kind. With no token the connector takes its initial snapshot. With a token (a committed position) a start
// is a resume: the connector keeps a schema history of the source (a file in the runner's state directory), and where that file is gone (a new pod or a new leader on Kubernetes, a
// wiped state directory) mode "initial" fails with "the db history topic is missing" and the mirror pauses as runner_failing. "recovery" rebuilds the history from the source's
// current structure and then streams from the token; the mirror's own structure check (rule C8) is the net for a structure that changed meanwhile (ADR 0086, trial K-T3).
func startSnapshotMode(token []byte) string {
	if len(token) > 0 {
		return "recovery"
	}
	return "initial"
}
