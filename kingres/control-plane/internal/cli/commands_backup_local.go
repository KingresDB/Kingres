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

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/crypt"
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

// localRestoreRollbackCommand is "backup restore rollback-local": the way out of a restore of a cluster that failed before the map group was promoted, for the case that the
// control plane cannot be asked (the system database is the map group, which the restore stopped). It runs on each server, as the service user, with kingresd stopped: kingresd
// reads the journal and the marker of the restore on this server, puts the old data directories back, starts the old instances, lifts the restoring marks and the marker, and
// records what it did in the journal. After a promotion it refuses.
func localRestoreRollbackCommand() *Command {
	var (
		restore       int64
		reason, typed string
		kingresd, dir string
	)
	return &Command{
		Name:  "backup restore rollback-local",
		Short: "roll back a restore of a cluster on this server, with no sign-in and no system database (before the map group was promoted)",
		Usage: "--restore N --reason TEXT [--confirm \"N rollback\"]",
		Long: "A restore of a cluster that fails before the map group is promoted cannot be rolled back through 'backup restore rollback': that task lives in the system database, which\n" +
			"is the map group, which the restore stopped. This command is the way out. Stop kingresd on the server (its instances need not be running), then run it as the service user on\n" +
			"EVERY server of the cluster, first on the server that ran the restore (its journal is the newest): it reads the restore journal and the marker of this server, puts the old\n" +
			"data directories back, starts the old instances, takes off the restoring marks and the marker, and records what it did in the journal. The directories of the restore are kept\n" +
			"beside the data directories for the inspection of the failure. It refuses, changing nothing, once any group was promoted: the old data is then an alternate history and the way\n" +
			"back is a new restore. When the system database is back, end the paused restore with 'backup restore rollback' (it finds nothing to put back) and clean up.",
		Flags: func(fs *flag.FlagSet) {
			restore, reason, typed, kingresd, dir = 0, "", "", "", ""
			fs.Int64Var(&restore, "restore", 0, "the id of the restore (required)")
			fs.StringVar(&reason, "reason", "", "why (required; it goes to the journal)")
			fs.StringVar(&typed, "confirm", "", "the typed confirmation, \"N rollback\" (asked for on a terminal when left out)")
			fs.StringVar(&kingresd, "kingresd", "", "the kingresd binary (default: beside kingres-cli or on the path)")
			fs.StringVar(&dir, "data-dir", "", "the data directory of kingresd (default: its own default or setting)")
		},
		Run: func(c *Ctx, args []string) error {
			if len(args) != 0 {
				return usagef("backup restore rollback-local takes no arguments")
			}
			if restore <= 0 {
				return usagef("backup restore rollback-local needs --restore")
			}
			if strings.TrimSpace(reason) == "" {
				return usagef("backup restore rollback-local needs --reason")
			}
			want := fmt.Sprintf("%d rollback", restore)
			if typed == "" {
				if !c.App.terminal() {
					return usagef("backup restore rollback-local needs --confirm %q: it puts the old data directories back on this server and discards what the restore made", want)
				}
				fmt.Fprintf(c.App.Stderr, "This puts the old data directories back on this server, starts the old instances and discards what the restore made.\nType %q to continue: ", want)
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
			a := []string{"-rollback-restore", fmt.Sprint(restore), "-confirm", typed, "-reason", reason}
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

// localRestoreResumeCommand is "backup restore resume-local": the way on for a paused restore that holds the clients out, so that nobody can sign in to resume it.
func localRestoreResumeCommand() *Command {
	var (
		restore       int64
		reason, typed string
		kingresd, dir string
	)
	return &Command{
		Name:  "backup restore resume-local",
		Short: "resume a paused restore on the server of the map group's primary, with no sign-in",
		Usage: "--restore N --reason TEXT [--confirm \"N resume\"]",
		Long: "A restore that pauses after the map group was promoted keeps the clients held out, and a sign-in is a session of a client: 'backup restore resume' cannot be asked then,\n" +
			"and 'backup restore rollback-local' refuses. (Before the map group is promoted there is no task to resume: restart kingresd on the server that ran the restore.) Deal with the cause that the task names (the log of kingresd says it), then run this as the service user on the server that runs\n" +
			"the primary of the map group, beside the running kingresd: the paused task becomes pending and runs again from the step that failed.",
		Flags: func(fs *flag.FlagSet) {
			restore, reason, typed, kingresd, dir = 0, "", "", "", ""
			fs.Int64Var(&restore, "restore", 0, "the id of the restore (required)")
			fs.StringVar(&reason, "reason", "", "why (required; recorded in the log of kingresd)")
			fs.StringVar(&typed, "confirm", "", "the typed confirmation, \"N resume\" (asked for on a terminal when left out)")
			fs.StringVar(&kingresd, "kingresd", "", "the kingresd binary (default: beside kingres-cli or on the path)")
			fs.StringVar(&dir, "data-dir", "", "the data directory of kingresd (default: its own default or setting)")
		},
		Run: func(c *Ctx, args []string) error {
			if len(args) != 0 {
				return usagef("backup restore resume-local takes no arguments")
			}
			if restore <= 0 {
				return usagef("backup restore resume-local needs --restore")
			}
			if strings.TrimSpace(reason) == "" {
				return usagef("backup restore resume-local needs --reason")
			}
			want := fmt.Sprintf("%d resume", restore)
			if typed == "" {
				if !c.App.terminal() {
					return usagef("backup restore resume-local needs --confirm %q", want)
				}
				fmt.Fprintf(c.App.Stderr, "This runs the paused restore again from the step that failed.\nType %q to continue: ", want)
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
			a := []string{"-resume-restore", fmt.Sprint(restore), "-confirm", typed, "-reason", reason}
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
		backupKeyCommand(),
		localRestoreRollbackCommand(),
		localRestoreResumeCommand(),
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

// backupKeyCommand is "backup key generate": it makes the pair of keys of a public-key repository on this machine. Nothing is sent anywhere: the private key stays with the
// administrator (a file, or the screen to be copied once) and only the public key goes to the cluster, with 'backup repository create --public-key'.
func backupKeyCommand() *Command {
	var privFile string
	return &Command{
		Name:  "backup key generate",
		Short: "make the pair of keys of a public-key repository on this machine (nothing is sent)",
		Usage: "[--private-key-file FILE]",
		Long: "The public key goes to the cluster with 'backup repository create --public-key'. The private key is what opens the repository: keep it where no server of the cluster can reach it. A lost\n" +
			"private key is a lost backup. With --private-key-file the private key is written to the file (mode 0600, the file must not exist) and only the public key is printed.",
		Flags: func(fs *flag.FlagSet) {
			privFile = ""
			fs.StringVar(&privFile, "private-key-file", "", "write the private key to this new file (mode 0600) instead of printing it")
		},
		Run: func(c *Ctx, args []string) error {
			if len(args) != 0 {
				return usagef("backup key generate takes no arguments")
			}
			priv, pub, err := crypt.KeyPairText()
			if err != nil {
				return exitf(ExitFailure, "making the keys: %v", err)
			}
			if privFile != "" {
				f, err := os.OpenFile(privFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the file the administrator names
				if err != nil {
					return exitf(ExitFailure, "%v", err)
				}
				// 0600 means nothing on Windows: the file gets the owner-only access list there, as the config does.
				if err := protectConfigFile(f); err != nil {
					_ = f.Close()
					_ = os.Remove(privFile)
					return exitf(ExitFailure, "protecting %s: %v", privFile, err)
				}
				if _, err := fmt.Fprintln(f, priv); err != nil {
					_ = f.Close()
					return exitf(ExitFailure, "%v", err)
				}
				if err := f.Close(); err != nil {
					return exitf(ExitFailure, "%v", err)
				}
				fmt.Fprintf(c.App.Stdout, "public key: %s\nThe private key is in %s. Keep it where no server of the cluster can reach it: a lost private key is a lost backup.\n", pub, privFile)
				return nil
			}
			fmt.Fprintf(c.App.Stdout, "private key: %s\npublic key:  %s\n", priv, pub)
			fmt.Fprintln(c.App.Stderr, "Keep the private key where no server of the cluster can reach it: a lost private key is a lost backup. It is not shown again.")
			return nil
		},
	}
}
