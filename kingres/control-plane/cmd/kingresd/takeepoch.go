// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clock"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ha"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peers"
)

// The local command that gives a held primary a new epoch (ADR 0091). A primary waits when a newer epoch of its group is recorded than the one of its data
// directory: another server was made the primary, or a promotion took the epoch and did not finish, or a lost or rolled back file made the directory fall
// behind. The product ends the cases it can prove. For the others the operator runs, on the server whose data is to be the primary, with kingresd stopped:
//
//	kingresd -take-epoch -group <n> -accept-data-loss <the settings of the server>
//
// which reads the highest epoch of the group from a majority of the servers and writes the claim of the next one, so that kingresd takes it when it starts.
// It is the operator's word that whatever a newer primary wrote is given up.

type takeEpochArgs struct {
	requested bool
	group     int32
	accept    bool
	// overrule is the second confirmation: the recorded owner of the group still holds a lease or answers as its primary.
	overrule bool
}

// splitTakeEpoch takes the words of the command out of the arguments of kingresd: -take-epoch, -group <n> (or -group=<n>) and -accept-data-loss. Without
// -take-epoch the arguments are left as they are.
func splitTakeEpoch(args []string) (rest []string, r takeEpochArgs, err error) {
	flagName := func(a string) string { return strings.TrimLeft(strings.SplitN(a, "=", 2)[0], "-") }
	isFlag := func(a string) bool { return strings.HasPrefix(a, "-") && len(a) > 1 }
	for _, a := range args {
		r.requested = r.requested || isFlag(a) && flagName(a) == "take-epoch"
	}
	if !r.requested {
		return args, r, nil
	}
	group := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !isFlag(a) {
			rest = append(rest, a)
			continue
		}
		switch flagName(a) {
		case "take-epoch":
		case "accept-data-loss":
			r.accept = true
		case "overrule-running-primary":
			r.overrule = true
		case "group":
			if _, v, ok := strings.Cut(a, "="); ok {
				group = v
			} else if i+1 < len(args) {
				i++
				group = args[i]
			}
		default:
			rest = append(rest, a)
		}
	}
	n, perr := strconv.ParseInt(group, 10, 32)
	if perr != nil || n < 0 || !r.accept {
		return nil, r, errors.New("-take-epoch needs -group <number of the shard group> and -accept-data-loss, your word that what a newer primary of the group wrote is given up")
	}
	r.group = int32(n)
	return rest, r, nil
}

// auditActionTakeGroupEpoch is the action of the audit event of the command (contract 0.62.0).
const auditActionTakeGroupEpoch = "takeGroupEpoch"

// takeEpochEnv is what the command needs of the cluster (a test stands in).
type takeEpochEnv struct {
	// members are the servers of the cluster, this one included.
	members func() ([]string, error)
	// ask asks another server's grantor.
	ask func(ctx context.Context, server string, req lease.Request) (lease.Reply, error)
	// holds says whether the server reports that it holds the lease of the group.
	holds func(ctx context.Context, server string, group int32) (bool, error)
}

func takeGroupEpoch(cfg config.Config, r takeEpochArgs, log *slog.Logger, out io.Writer) error {
	self := cfg.ServerHost
	if self == "" {
		host, err := os.Hostname()
		if err != nil {
			host = "localhost"
		}
		self = host
	}
	var client *peerclient.Client
	var dir *peers.Directory
	return takeGroupEpochWith(cfg, self, r, takeEpochEnv{
		members: func() ([]string, error) {
			var err error
			if dir, err = peers.Open(cfg.DataDir); err != nil {
				return nil, err
			}
			var ids []string
			for _, p := range dir.All() {
				ids = append(ids, p.ServerID)
			}
			client = peerclient.New(peerclient.Config{Self: self, PKIDir: filepath.Join(cfg.DataDir, "pki"), Peers: dir, Timeout: cfg.HA.LeaseDuration})
			return ids, nil
		},
		ask: func(ctx context.Context, server string, req lease.Request) (lease.Reply, error) {
			var rep lease.Reply
			err := client.Do(ctx, server, "POST", "/lease/grant", req, &rep)
			return rep, err
		},
		holds: func(ctx context.Context, server string, group int32) (bool, error) {
			var out leaseState
			if err := client.Do(ctx, server, "GET", "/lease/state", nil, &out); err != nil {
				return false, err
			}
			return slices.ContainsFunc(out.Leases, func(l ha.LeaseInfo) bool { return l.Group == group && l.Holder == server && l.State == lease.StateHeld }), nil
		},
	}, log, out)
}

func takeGroupEpochWith(cfg config.Config, self string, r takeEpochArgs, env takeEpochEnv, log *slog.Logger, out io.Writer) error {
	leaseDir := filepath.Join(cfg.DataDir, leaseDirName)
	if st, err := os.Stat(leaseDir); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not the data directory of a KingresDB server (it has no %s directory)", cfg.DataDir, leaseDirName)
	}
	unlock, err := lockDataDirOpts(cfg.DataDir, 0, false)
	if err != nil {
		return fmt.Errorf("%w: stop kingresd on this server first (data directory %s)", err, cfg.DataDir)
	}
	defer unlock()
	// Only the server that holds a primary directory of the group may claim it.
	dirs, err := primaryDirectories(cfg.DataDir, r.group)
	if err != nil {
		return err
	}
	if len(dirs) != 1 {
		return fmt.Errorf("this server has %d primary instances of shard group %d; run the command on the server whose data is to be the primary", len(dirs), r.group)
	}
	sink, err := audit.OpenFile(cfg.AuditFile, time.Now)
	if err != nil {
		return fmt.Errorf("opening the audit log: %w", err)
	}
	defer sink.Close()
	ctx := context.Background()
	if err := sink.Ready(ctx); err != nil {
		return fmt.Errorf("the audit log cannot take a record, so nothing is changed: %w", err)
	}
	members, err := env.members()
	if err != nil {
		return fmt.Errorf("reading the servers of the cluster: %w", err)
	}
	// The highest epoch that a majority has recorded. A server that lost its records counts here: the operator is the one who decides.
	grantor, err := lease.NewGrantor(clock.NewReal(), cfg.HA.LeaseMargin, leaseDir)
	if err != nil {
		return fmt.Errorf("opening the lease grantor: %w", err)
	}
	local := grantor.Epochs()[r.group]
	top, owner, answered := local.Epoch, local.Owner, 1
	live := map[string]bool{} // holders of a lease of the group that has not run out, by the grantors of the other servers
	for _, s := range members {
		if s == self {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, cfg.HA.LeaseDuration)
		rep, aerr := env.ask(cctx, s, lease.Request{Group: r.group, DurationMs: cfg.HA.LeaseDuration.Milliseconds(), DryRun: true, NoData: true})
		cancel()
		if aerr != nil {
			log.Warn("a server does not answer", "server", s, "error", aerr)
			continue
		}
		answered++
		if !rep.Granted && rep.Holder != "" {
			live[rep.Holder] = true
		}
		if rep.Epoch > top {
			top, owner = rep.Epoch, rep.Owner
		}
	}
	total := max(len(members), 1)
	if answered < total/2+1 {
		return fmt.Errorf("only %d of %d servers answered: the highest epoch of shard group %d is not known, so nothing is changed", answered, total, r.group)
	}
	if owner != "" && owner != self && !r.overrule {
		cctx, cancel := context.WithTimeout(ctx, cfg.HA.LeaseDuration)
		holds, _ := env.holds(cctx, owner, r.group)
		cancel()
		if holds || live[owner] {
			return fmt.Errorf("%s, the recorded primary of shard group %d, holds a lease of the group now: it is running, or stopped less than a lease time ago. Stop it (or fail it over) and repeat the command; only if you must give up what it is writing now, add -overrule-running-primary", owner, r.group)
		}
	}
	// A hand-over that was not finished would keep this server from asking for the lease at all.
	marker := lease.MarkerPath(leaseDir, lease.RelinquishedMarker, r.group)
	removed := os.Remove(marker) == nil
	cerr := lease.ClaimEpoch(leaseDir, r.group, lease.Claim{At: top, Forced: true, Overrule: r.overrule, Made: time.Now()})
	// Nobody is left to end the hold rules of a switchover whose mark is gone.
	restored := false
	if cerr == nil {
		restored, cerr = instance.RestoreHeldRules(dirs[0])
	}
	details := map[string]any{"serverId": self, "acceptDataLoss": true, "highestEpoch": top, "owner": owner, "overruleRunningPrimary": r.overrule, "removedHandOverMarker": removed, "restoredAccessRules": restored}
	if u, uerr := user.Current(); uerr == nil {
		details["osUser"] = u.Username
	}
	outcome := audit.OutcomeSuccess
	if cerr != nil {
		outcome, details["error"] = audit.OutcomeFailure, cerr.Error()
	}
	_, aerr := sink.Append(ctx, audit.Event{Actor: "system", Source: "cli", Action: auditActionTakeGroupEpoch, ResourceType: "shardGroup", ResourceID: fmt.Sprint(r.group), Outcome: outcome, Details: details})
	if cerr != nil {
		return cerr
	}
	log.Warn("the operator gives this server a new epoch of the group and accepts the loss of what a newer primary wrote", "group", r.group, "server", self, "highestEpoch", top, "owner", owner)
	fmt.Fprintf(out, "Server %s will take a new epoch of shard group %d (above %d, recorded for %q) when kingresd starts. What another primary of the group wrote since is given up: do not start it with that data again.\nStart kingresd now; the primary starts when this server holds its lease.\n", self, r.group, top, owner)
	if removed {
		fmt.Fprintf(out, "The mark of an unfinished hand-over of the group was removed.\n")
	}
	fmt.Fprintf(out, "The claim is good for %s: start kingresd within that time.\n", lease.ClaimLife)
	if aerr != nil {
		return fmt.Errorf("the claim is written, but the audit record could not be: %w", aerr)
	}
	return nil
}

// primaryDirectories lists the directories of the instances of this server whose role file says primary of the group. The files are read directly: nothing is started
// or created, and no PostgreSQL program is needed.
func primaryDirectories(dataDir string, group int32) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(dataDir, cluster.InstancesDir, "*", instance.RoleFileName))
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, f := range files {
		b, err := os.ReadFile(f) //nolint:gosec // fixed names below the data directory
		if err != nil {
			return nil, err
		}
		var role instance.Role
		if err := json.Unmarshal(b, &role); err != nil {
			return nil, fmt.Errorf("%s is not valid: %w", f, err)
		}
		_, serr := os.Lstat(filepath.Join(filepath.Dir(f), "pgdata", "standby.signal"))
		if instance.ActsAsPrimary(role, serr == nil) && role.Group == group {
			dirs = append(dirs, filepath.Dir(f))
		}
	}
	return dirs, nil
}
