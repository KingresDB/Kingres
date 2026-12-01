// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/abandon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// The local exits of the WAL archive (design 9.5), for a server whose archive cannot be drained and whose control plane may not be able to reach its own database:
//
//	kingresd -abandon-archive <instance> -confirm "<instance> abandon" -reason "<why>" <the settings of the server>
//	kingresd -summaries-off  <instance> -confirm "<instance> summaries-off" -reason "<why>" <the settings of the server>
//
// They run as the service user, need no system database and no running kingresd (they work while it runs, which is why they do not take the lock of the data directory:
// the files they change are written by rename and the instance is reloaded over its own socket). kingres-cli backup archive abandon --local and backup summaries off
// --local call this same code. Each writes a line in the journal before it changes anything; the control plane reads the journal when it is back, marks the lineage
// chain_broken, raises the alert and audits the act with the actor and the reason.

// backupExitArgs are the words of the command; they are no settings of the server.
type backupExitArgs struct {
	kind            string // abandon.KindArchive or abandon.KindSummaries, "" when no exit is asked for
	instance        int
	confirm, reason string
}

// splitBackupExit takes -abandon-archive <id>, -summaries-off <id>, -confirm <text> and -reason <text> (each also as -name=value) out of the arguments.
func splitBackupExit(args []string) (rest []string, x backupExitArgs, err error) {
	name := func(a string) string { return strings.TrimLeft(strings.SplitN(a, "=", 2)[0], "-") }
	isFlag := func(a string) bool { return strings.HasPrefix(a, "-") && len(a) > 1 }
	value := func(i *int, n string) (string, error) {
		a := args[*i]
		if _, v, ok := strings.Cut(a, "="); ok {
			return v, nil
		}
		if *i+1 < len(args) {
			*i++
			return args[*i], nil
		}
		return "", fmt.Errorf("-%s needs a value", n)
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !isFlag(a) {
			rest = append(rest, a)
			continue
		}
		n := name(a)
		switch n {
		case "abandon-archive", "summaries-off":
			v, err := value(&i, n)
			if err != nil {
				return nil, x, err
			}
			id, err := strconv.Atoi(v)
			if err != nil || id < 0 {
				return nil, x, fmt.Errorf("-%s needs the id of an instance of this server", n)
			}
			if x.kind != "" {
				return nil, x, errors.New("-abandon-archive and -summaries-off are two commands: give one")
			}
			x.kind, x.instance = abandon.KindArchive, id
			if n == "summaries-off" {
				x.kind = abandon.KindSummaries
			}
		case "confirm", "reason":
			v, err := value(&i, n)
			if err != nil {
				return nil, x, err
			}
			if n == "confirm" {
				x.confirm = v
			} else {
				x.reason = v
			}
		default:
			rest = append(rest, a)
		}
	}
	if x.kind == "" && (x.confirm != "" || x.reason != "") {
		return nil, x, errors.New("-confirm and -reason belong to -abandon-archive and -summaries-off")
	}
	return rest, x, nil
}

// backupExit runs the exit on this server.
func backupExit(cfg config.Config, x backupExitArgs, out io.Writer) error {
	root := filepath.Join(cfg.DataDir, cluster.InstancesDir)
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not the data directory of a KingresDB server (it has no %s directory)", cfg.DataDir, cluster.InstancesDir)
	}
	bin, found, err := cluster.ResolveBinDir(cfg.PGBinDir)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("no PostgreSQL programs found (set pg-bin-dir)")
	}
	m, err := instance.New(instance.Options{Root: root, BinDir: bin, SocketDir: cfg.SocketDir})
	if err != nil {
		return err
	}
	actor := "unknown"
	if u, err := user.Current(); err == nil {
		actor = u.Username
	}
	req := abandon.Request{Instance: x.instance, Confirm: x.confirm, Reason: x.reason, Actor: actor}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var did bool
	if x.kind == abandon.KindSummaries {
		_, did, err = abandon.SummariesOff(ctx, m, cfg.DataDir, req, time.Now())
	} else {
		_, did, err = abandon.Archive(ctx, m, cfg.DataDir, req, time.Now())
	}
	switch {
	case err != nil && did:
		return fmt.Errorf("the exit is recorded and the files are changed, but the instance could not be reloaded (run pg_ctl reload for it, or restart it): %w", err)
	case err != nil:
		return err
	case !did:
		fmt.Fprintf(out, "instance %d is already in that state; nothing was changed\n", x.instance)
	case x.kind == abandon.KindSummaries:
		fmt.Fprintf(out, "instance %d: the WAL summaries are off and the instance was reloaded; the next backup of its group is a full one\n", x.instance)
	default:
		fmt.Fprintf(out, "instance %d: the archive is abandoned and the instance was reloaded; PostgreSQL recycles the held WAL at its next checkpoint; the chain of its lineage is broken and a new full backup is required\n", x.instance)
	}
	return nil
}
