// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command kingres-upgrade-helper is the root-owned helper of the upgrade of a KingresDB cluster from the console (phase 19; ADR 0036, 0037, 0038, 0039;
// design/cluster-upgrade-phase19.md). It has two uses.
//
//	kingres-upgrade-helper serve
//	    Handle the one request of the connection that systemd passed (the socket unit kingres-upgrade.socket). Started by the unit only.
//	kingres-upgrade-helper keys list
//	kingres-upgrade-helper keys add-local (--key-string K | --key-file F) [--fingerprint HEX]
//	kingres-upgrade-helper keys retire FINGERPRINT
//	kingres-upgrade-helper keys unretire FINGERPRINT
//	kingres-upgrade-helper recover
//	    The local commands, run by root on one server. add-local is the step of decision U8 for a release key that no trusted key endorsed.
//
// The program that installs packages is built twice from this source, with -ldflags "-X main.packageManager=dpkg" for the Debian package and
// "-X main.packageManager=rpm" for the RPM. It refuses to run without one of them. See README.md.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/safefile"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/upgrade"
)

// packageManager is set at build time: dpkg or rpm. The request cannot choose it.
var packageManager string

// version is set at build time with -ldflags "-X main.version=...".
var version = "0.1.0"

// The places. They are constants: no flag and no environment variable moves them, because whoever could move them is root already or must not.
const (
	stateDir   = "/var/lib/kingres-upgrade"
	shippedDir = "/opt/kingres/share/release-keys"
)

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

func manager() (upgrade.Manager, error) {
	switch packageManager {
	case "dpkg":
		return upgrade.Dpkg{R: upgrade.ExecRunner{}}, nil
	case "rpm":
		return upgrade.RPM{R: upgrade.ExecRunner{}}, nil
	}
	return nil, errors.New("this build has no package manager (-X main.packageManager=dpkg or rpm)")
}

func keyStore() *upgrade.KeyStore {
	return &upgrade.KeyStore{ShippedDir: shippedDir, AddedDir: filepath.Join(stateDir, "keys"), SeenDir: filepath.Join(stateDir, "seen")}
}

func run(args []string, in io.Reader, out, errw io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errw, "usage: kingres-upgrade-helper serve | keys list | keys add-local ... | keys retire FINGERPRINT | keys unretire FINGERPRINT | recover | version")
		return 2
	}
	switch args[0] {
	case "version", "--version":
		fmt.Fprintf(out, "kingres-upgrade-helper %s (%s)\n", version, packageManager)
		return 0
	case "serve":
		return serve(errw)
	case "keys":
		if os.Geteuid() != 0 {
			fmt.Fprintln(errw, "kingres-upgrade-helper keys: run it as root, on the server whose keys it changes")
			return 2
		}
		return runKeys(keyStore(), args[1:], in, out, errw, audit(errw), func() (func(), error) { return upgrade.LockDir(stateDir) })
	case "recover":
		if os.Geteuid() != 0 {
			fmt.Fprintln(errw, "kingres-upgrade-helper recover: run it as root")
			return 2
		}
		unlock, err := upgrade.LockDir(stateDir)
		if err != nil {
			fmt.Fprintln(errw, "kingres-upgrade-helper recover: another request is running:", err)
			return 1
		}
		defer unlock()
		if err := upgrade.ClearMarker(stateDir); err != nil {
			fmt.Fprintln(errw, "kingres-upgrade-helper recover:", err)
			return 1
		}
		fmt.Fprintln(out, "the marker of the interrupted install is removed; look at the package manager state first (dpkg --audit, rpm -qa), and ask for the upgrade again")
		return 0
	}
	fmt.Fprintf(errw, "kingres-upgrade-helper: unknown command %q\n", args[0])
	return 2
}

// audit opens the audit log of the helper: a file of root that is only appended to, and the standard error (the journal).
func audit(errw io.Writer) io.Writer {
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return errw
	}
	f, err := upgrade.OpenAudit(filepath.Join(stateDir, "audit.log"), 1<<20, 4, func() (func(), error) { return upgrade.LockFile(stateDir, "audit.rotate") })
	if err != nil {
		return errw
	}
	return io.MultiWriter(f, errw)
}

// installLog opens the log that only installs and key changes write to; no refusal can rotate it away (it is rotated by size, eight files of 4 MiB).
func installLog(errw io.Writer) io.Writer {
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return nil
	}
	w := upgrade.ReopenWriter{Open: func() (*os.File, error) {
		return upgrade.OpenAudit(filepath.Join(stateDir, "install.log"), 4<<20, 8, func() (func(), error) { return upgrade.LockFile(stateDir, "install.rotate") })
	}}
	if f, err := w.Open(); err != nil {
		fmt.Fprintln(errw, "kingres-upgrade-helper: the install log cannot be opened:", err)
		return nil
	} else {
		f.Close()
	}
	return w
}

func serve(errw io.Writer) int {
	if os.Geteuid() != 0 {
		fmt.Fprintln(errw, "kingres-upgrade-helper serve: not root; refusing")
		return 1
	}
	mgr, err := manager()
	if err != nil {
		fmt.Fprintln(errw, "kingres-upgrade-helper:", err)
		return 1
	}
	conn, err := upgrade.ConnFromSystemd()
	if err != nil {
		fmt.Fprintln(errw, "kingres-upgrade-helper:", err)
		return 1
	}
	h := upgrade.New(upgrade.Config{
		StateDir: stateDir, Keys: keyStore(), Mgr: mgr,
		ExpectedUID: upgrade.ServiceUID, Lock: upgrade.LockDir, FreeBytes: upgrade.FreeBytes,
		Audit: audit(errw), InstallAudit: installLog(errw), Version: version, LogInterval: 10 * time.Second,
		LockFile: upgrade.LockFile, Alive: upgrade.ProcessAlive, ProcStart: upgrade.ProcStart,
	})
	h.ServeConn(context.Background(), conn)
	return 0
}

// runKeys is the local key commands. It is separate from run so that a test gives it a key store of its own.
func runKeys(store *upgrade.KeyStore, args []string, in io.Reader, out, errw, auditw io.Writer, lock func() (func(), error)) int {
	if len(args) == 0 {
		fmt.Fprintln(errw, "usage: kingres-upgrade-helper keys list | add-local ... | retire FINGERPRINT")
		return 2
	}
	logf := func(op, fp, code string) {
		fmt.Fprintf(auditw, `{"time":%q,"op":%q,"local":true,"sha256":%q,"code":%q}`+"\n", time.Now().UTC().Format(time.RFC3339), op, fp, code)
	}
	// every command that changes the set takes the lock that the socket path takes, so that two changes cannot both pass the rule about the last key
	// "record-shipped" takes none: the helper holds that lock while dpkg or rpm run the maintainer script of the package it installs, and the script calls it (review
	// Q1); it only creates files that do not exist yet, so two of them at once do no harm
	if args[0] != "list" && args[0] != "record-shipped" && lock != nil {
		unlock, err := lock()
		if err != nil {
			fmt.Fprintln(errw, "kingres-upgrade-helper keys: another request is running (or the lock cannot be taken):", err)
			return 1
		}
		defer unlock()
	}
	switch args[0] {
	case "record-shipped":
		// for the postinst of a package: the keys that the installed package ships are written down, so that a later package that drops one cannot have it
		// brought back by an old endorsement (review P7)
		if err := store.RecordShipped(); err != nil {
			fmt.Fprintln(errw, "kingres-upgrade-helper keys record-shipped:", err)
			return 1
		}
		fmt.Fprintln(out, "recorded")
		return 0
	case "list":
		keys, err := store.Load()
		if err != nil {
			fmt.Fprintln(errw, "kingres-upgrade-helper keys list:", err)
			return 1
		}
		for _, k := range keys {
			state := "trusted"
			if k.Retired {
				state = "retired"
			}
			how := k.Source
			if k.How != "" {
				how += "/" + k.How
			}
			fmt.Fprintf(out, "%s  %-7s  %s\n", k.Fingerprint, state, how)
		}
		return 0
	case "retire":
		if len(args) != 2 {
			fmt.Fprintln(errw, "usage: kingres-upgrade-helper keys retire FINGERPRINT")
			return 2
		}
		err := store.Retire(args[1], "local-root")
		if err != nil {
			logf("key-retire", cleanFP(args[1]), "refused")
			fmt.Fprintln(errw, "kingres-upgrade-helper keys retire:", err)
			return 1
		}
		logf("key-retire", args[1], "ok")
		fmt.Fprintln(out, "retired", args[1])
		return 0
	case "unretire":
		if len(args) != 2 {
			fmt.Fprintln(errw, "usage: kingres-upgrade-helper keys unretire FINGERPRINT")
			return 2
		}
		if err := store.Unretire(args[1]); err != nil {
			logf("key-unretire", cleanFP(args[1]), "refused")
			fmt.Fprintln(errw, "kingres-upgrade-helper keys unretire:", err)
			return 1
		}
		logf("key-unretire", args[1], "ok")
		fmt.Fprintln(out, "unretired", args[1])
		return 0
	case "add-local":
		return addLocal(store, args[1:], in, out, errw, logf)
	}
	fmt.Fprintf(errw, "kingres-upgrade-helper keys: unknown command %q\n", args[0])
	return 2
}

func cleanFP(s string) string {
	if len(s) > 64 {
		s = s[:64]
	}
	return strings.Map(func(r rune) rune {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') {
			return r
		}
		return '_'
	}, s)
}

// addLocal is the local step of decision U8. It shows the fingerprint, and adds the key only when the operator types the same fingerprint back (from
// the project's publication, not copied from this screen: the flag --fingerprint is for a script that holds the published value).
func addLocal(store *upgrade.KeyStore, args []string, in io.Reader, out, errw io.Writer, logf func(op, fp, code string)) int {
	fs := flag.NewFlagSet("add-local", flag.ContinueOnError)
	fs.SetOutput(errw)
	keyString := fs.String("key-string", "", "the key string of the release key, as the project publishes it")
	keyFile := fs.String("key-file", "", "a file that holds the key string")
	fp := fs.String("fingerprint", "", "the fingerprint the project publishes; asked for when it is not given")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return 2
	}
	if (*keyString == "") == (*keyFile == "") {
		fmt.Fprintln(errw, "give exactly one of --key-string and --key-file")
		return 2
	}
	ks := *keyString
	if *keyFile != "" {
		b, err := safefile.ReadArg(*keyFile, 4096)
		if err != nil {
			fmt.Fprintln(errw, "kingres-upgrade-helper keys add-local:", err)
			return 1
		}
		ks = strings.TrimSpace(string(b))
	}
	key, err := upgrade.ParseKeyString(ks)
	if err != nil {
		fmt.Fprintln(errw, "kingres-upgrade-helper keys add-local:", err)
		return 1
	}
	want := upgrade.Fingerprint(key)
	fmt.Fprintf(out, "Release key to add on this server:\n  key string:  %s\n  fingerprint: %s\n\n", ks, want)
	fmt.Fprintln(out, "This key is not endorsed by a key this server trusts. The fingerprint you confirm is the only check:")
	fmt.Fprintln(out, "compare it with the one the project publishes (the verifier README and the wiki page \"The Verifier\"), not with this screen.")
	typed := strings.TrimSpace(*fp)
	if typed == "" {
		fmt.Fprint(out, "Type the fingerprint to add the key: ")
		line, _ := bufio.NewReader(io.LimitReader(in, 256)).ReadString('\n')
		typed = strings.TrimSpace(line)
	}
	if typed != want {
		logf("key-add-local", want, "refused")
		fmt.Fprintln(errw, "\nkingres-upgrade-helper keys add-local: the fingerprint does not match; nothing was added")
		return 1
	}
	info, err := store.AddLocal(ks, typed)
	if err != nil {
		logf("key-add-local", want, "refused")
		fmt.Fprintln(errw, "kingres-upgrade-helper keys add-local:", err)
		return 1
	}
	logf("key-add-local", info.Fingerprint, "ok")
	fmt.Fprintf(out, "\nAdded. This server now trusts the key %s. The console shows it as trusted on this server.\n", info.Fingerprint)
	return 0
}
