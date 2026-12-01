// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// The local commands of the WAL archive (phase 22, design 9.4 and 9.5). They run on the server whose archive is in trouble, as the service user, and need neither a
// sign-in nor a control plane that can reach its own database: that is the case they exist for (a repository that does not answer fills the WAL disk of the instance that
// holds the system database). The CLI stays free of the server's packages: the exits are the code of kingresd, which this command runs with the words
// -abandon-archive and -summaries-off; the status reads the alarm file that the monitor of kingresd writes.

// DefaultDataDir is where kingresd keeps its state unless it is told otherwise.
const defaultServerDataDir = "/var/lib/kingres"

// kingresdRun runs the server's binary (replaced in tests).
var kingresdRun = func(path string, args []string, stdout, stderr io.Writer, env []string) error {
	cmd := exec.Command(path, args...) //nolint:gosec // the server binary the operator names or the one beside this program
	cmd.Stdout, cmd.Stderr, cmd.Env = stdout, stderr, env
	return cmd.Run()
}

// findKingresd looks for the server binary: the flag, then the directory of this program, then the path.
func findKingresd(flagValue string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), "kingresd")
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	p, err := exec.LookPath("kingresd")
	if err != nil {
		return "", usagef("kingresd was not found beside kingres-cli or on the path: name it with --kingresd")
	}
	return p, nil
}

// localExitCommand is "backup archive abandon" and "backup summaries off".
func localExitCommand(name, short, long, word, wordFlag, what string) *Command {
	var (
		local         bool
		instance      int
		reason, typed string
		kingresd, dir string
	)
	return &Command{
		Name:  name,
		Short: short,
		Usage: "--local --instance N --reason TEXT [--confirm \"N " + word + "\"]",
		Long:  long,
		Flags: func(fs *flag.FlagSet) {
			local, instance, reason, typed, kingresd, dir = false, -1, "", "", "", ""
			fs.BoolVar(&local, "local", false, "act on this server's instance, with no sign-in and no system database (the only form of this release)")
			fs.IntVar(&instance, "instance", -1, "the instance directory id on this server (required)")
			fs.StringVar(&reason, "reason", "", "why (required; it goes to the audit log)")
			fs.StringVar(&typed, "confirm", "", "the typed confirmation, \"N "+word+"\" (asked for on a terminal when left out)")
			fs.StringVar(&kingresd, "kingresd", "", "the kingresd binary (default: beside kingres-cli or on the path)")
			fs.StringVar(&dir, "data-dir", "", "the data directory of kingresd (default: its own default or setting)")
		},
		Run: func(c *Ctx, args []string) error {
			if len(args) != 0 {
				return usagef("%s takes no arguments", name)
			}
			if !local {
				return usagef("%s works with --local in this release: run it on the server of the instance", name)
			}
			if instance < 0 {
				return usagef("%s needs --instance", name)
			}
			if strings.TrimSpace(reason) == "" {
				return usagef("%s needs --reason", name)
			}
			want := fmt.Sprintf("%d %s", instance, word)
			if typed == "" {
				if !c.App.terminal() {
					return usagef("%s needs --confirm %q: %s", name, want, what)
				}
				fmt.Fprintf(c.App.Stderr, "%s\nType %q to continue: ", what, want)
				line, err := c.readLine()
				if err != nil {
					return exitf(ExitCanceled, "interrupted")
				}
				typed = strings.TrimSpace(line)
			}
			if typed != want {
				return exitf(ExitCanceled, "not confirmed: the confirmation is %q", want)
			}
			bin, err := findKingresd(kingresd)
			if err != nil {
				return err
			}
			a := []string{wordFlag, fmt.Sprint(instance), "-confirm", typed, "-reason", reason}
			if dir != "" {
				a = append(a, "-data-dir", dir)
			}
			if err := kingresdRun(bin, a, c.App.Stdout, c.App.Stderr, os.Environ()); err != nil {
				return exitf(ExitFailure, "%s: %v", filepath.Base(bin), err)
			}
			return nil
		},
	}
}

func backupLocalCommands() []*Command {
	return []*Command{
		localExitCommand("backup archive abandon",
			"abandon the WAL archive of one instance of this server: the exit for an archive that cannot be drained",
			"A full pg_wal stops a primary, so an archive that cannot be drained threatens the database it protects. This command, run as the service user on the server of the\n"+
				"instance, drops what the archive could not push: the segments PostgreSQL holds are recycled at its next checkpoint and the helper lets them go, counting them. The\n"+
				"chain of the lineage is broken and a new full backup is required; backups taken before it can be restored to their own end only. It works with no sign-in and no\n"+
				"system database; the control plane reads the journal when it is back, raises the critical alert archiveAbandoned and audits the act with this reason.\n"+
				"First try to repair the repository (credentials, a full bucket, the network): the backlog then drains by itself.",
			"abandon", "-abandon-archive", "This drops the WAL the archive could not push and breaks the chain of the lineage."),
		localExitCommand("backup summaries off",
			"switch the WAL summaries of one instance of this server off: the exit for a summarizer that holds WAL back",
			"A WAL summarizer that lags or is stuck keeps WAL in pg_wal although the archive is healthy. This command, run as the service user on the server of the instance,\n"+
				"turns summarize_wal off with a reload; PostgreSQL then removes the WAL that waited for the summarizer at its next checkpoint. The archive is untouched; the price is the\n"+
				"incremental chain: the next backup of the group is a full one. The monitor does not turn the summarizer on again until that full backup is done.",
			"summaries-off", "-summaries-off", "This switches the WAL summaries off and breaks the incremental chain."),
	}
}

// withLocalStatus adds --local to "backup status": the local alarm file of this server, which exists when the control plane could not record the alarm.
func withLocalStatus(cmds []*Command) {
	for _, c := range cmds {
		if c.Name != "backup status" {
			continue
		}
		var local bool
		var dir string
		flags, run := c.Flags, c.Run
		c.Flags = func(fs *flag.FlagSet) {
			local, dir = false, ""
			if flags != nil {
				flags(fs)
			}
			fs.BoolVar(&local, "local", false, "print the local alarm of this server (the file the archive monitor writes), with no sign-in")
			fs.StringVar(&dir, "data-dir", "", "the data directory of kingresd with --local (default "+defaultServerDataDir+")")
		}
		c.Run = func(cx *Ctx, args []string) error {
			if !local {
				return run(cx, args)
			}
			d := dir
			if d == "" {
				d = defaultServerDataDir
			}
			b, err := os.ReadFile(filepath.Join(d, "backup", "alarm.json")) //nolint:gosec // the file of this server's monitor
			if errors.Is(err, os.ErrNotExist) {
				fmt.Fprintln(cx.App.Stdout, "no local alarm")
				return nil
			}
			if err != nil {
				return exitf(ExitFailure, "%v", err)
			}
			cx.App.Stdout.Write(b) //nolint:errcheck // the terminal
			if len(b) > 0 && b[len(b)-1] != '\n' {
				fmt.Fprintln(cx.App.Stdout)
			}
			return nil
		}
	}
}
