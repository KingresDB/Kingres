// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"flag"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// The commands of the upgrade of a cluster of phase 19 (contract 0.39.0): the state and the settings, the check for a release and the fetch
// of its files, the preflight, the run (start, show, pause, resume, cancel), the state "mixed" and the release keys. A change that starts a task answers with the
// task, and --wait follows it as for every other command.
// The local commands of the helper on a server (keys add-local, recover) are run by root and are not part of this tool.

var (
	versionArg = ArgSpec{Name: "VERSION", Path: "version"}
	upKeyArg   = ArgSpec{Name: "FINGERPRINT", Path: "fingerprint"}
	releaseCol = []Col{{Head: "version", Path: "version"}, {Head: "source", Path: "source"}, {Head: "stored", Path: "stored"}, {Head: "verified", Path: "verified"}, {Head: "signed by", Path: "signedBy"}}
)

var upgradeSpecs = []Spec{
	{Name: "upgrade status", Short: "the state of the upgrade: the state of the cluster, the version, platform and helper of every server, the newer release, the run; for a cluster that runs from the container image also the variant and the server that the run waits for", Op: "getUpgradeStatus"},
	{Name: "upgrade check", Short: "ask GitHub now for a newer release (the request shows the address of the cluster to GitHub)", Op: "checkUpgrade", Items: "items", Cols: releaseCol},
	{Name: "upgrade settings show", Short: "whether the cluster checks for a newer release, how often, and whether it fetches one", Op: "getUpgradeSettings"},
	{Name: "upgrade settings set", Short: "replace the settings of the check (all three are given; nothing is installed by a check or a fetch)", Op: "updateUpgradeSettings",
		Flags: []FlagSpec{{Name: "check-enabled", Body: "checkEnabled", Kind: "bool", Help: "ask GitHub for a newer release at the interval", Required: true},
			{Name: "check-interval", Body: "checkIntervalSeconds", Kind: "duration", Help: "the time between two checks, at least 1h (24h, 90m, or seconds)", Required: true},
			{Name: "fetch-enabled", Body: "fetchEnabled", Kind: "bool", Help: "fetch the files of a release that a check found", Required: true}}},
	{Name: "upgrade release list", Short: "the releases that the last check found or that were uploaded", Op: "listUpgradeReleases", Items: "items", Cols: releaseCol},
	{Name: "upgrade release fetch", Short: "fetch the files of a release into the store and have every server verify them (installs nothing)", Op: "fetchUpgradeRelease", Async: true, Args: []ArgSpec{versionArg}},
	{Name: "upgrade preflight", Short: "the checks of an upgrade to a version, with the expected pause of every group (a dry run, changes nothing)", Op: "getUpgradePreflight", Args: []ArgSpec{{Name: "VERSION", Body: "version"}}, Items: "checks",
		Cols: []Col{{Head: "check", Path: "id"}, {Head: "name", Path: "name"}, {Head: "status", Path: "status"}, {Head: "reason", Path: "reason"}}},
	{Name: "upgrade start", Short: "start the upgrade of the cluster; --confirm must be the version, --confirm-backup says that a restorable backup exists (a cluster that runs from the container image on Kubernetes is refused: change the version in the resource, and the operator starts the run)", Op: "startUpgrade", Async: true, Args: []ArgSpec{{Name: "VERSION", Body: "version"}},
		Flags: []FlagSpec{{Name: "confirm", Body: "confirm", Kind: "string", Help: "the target version, typed again", Required: true},
			{Name: "confirm-backup", Body: "confirmBackup", Kind: "bool", Help: "a backup exists and can be restored (the upgrade does not check)", Required: true},
			bf("accept-outage", "acceptOutageGroups", "intlist", "a group (number) whose outage is accepted, repeated or comma separated"),
			bf("accept-visibility-gap", "acceptVisibilityGap", "bool", "accept that statements of a database with atomic visibility run unprotected for the window")}},
	{Name: "upgrade show", Short: "one run of the upgrade with its steps", Op: "getTask", Args: []ArgSpec{taskArg}, Cols: taskCols},
	{Name: "upgrade pause", Short: "pause a run at the next step boundary", Op: "pauseUpgrade", Args: []ArgSpec{taskArg}, Cols: taskCols},
	{Name: "upgrade resume", Short: "resume a paused run from the step that paused", Op: "resumeUpgrade", Args: []ArgSpec{taskArg}, Cols: taskCols},
	{Name: "upgrade cancel", Short: "end a run (the state stays mixed once a server was installed; after the first extension update this only records a note)", Op: "cancelUpgrade", Args: []ArgSpec{taskArg},
		Flags: []FlagSpec{{Name: "confirm", Body: "confirm", Kind: "string", Help: "the target version of the run, typed", Required: true}}, Cols: taskCols},
	{Name: "upgrade state clear", Short: "clear the state mixed when every server is at the target (--force for servers that never return)", Op: "declareUpgradeConsistent", SendBody: true,
		Flags: []FlagSpec{bf("force", "force", "bool", "clear the state although servers are left out; needs --confirm and --server"),
			bf("confirm", "confirm", "string", "the target version, typed (with --force)"),
			bf("server", "servers", "list", "a server that is left out, repeated or comma separated (with --force)")}},
	{Name: "upgrade state restore-primaries", Short: "restore the preferred primaries after a stopped run (starts a task)", Op: "restoreUpgradePrimaries", Soft: true, Confirm: "hand the leadership back to the preferred primaries after the stopped upgrade", Async: true},
	{Name: "upgrade key list", Short: "the release keys that the servers trust, with their state on every server", Op: "listUpgradeKeys", Items: "items",
		Cols: []Col{{Head: "fingerprint", Path: "fingerprint"}, {Head: "state", Path: "state"}, {Head: "endorsed", Path: "endorsed"}}},
	{Name: "upgrade key add", Short: "add a release key; with an endorsement of the project every server trusts it, without one it stays pending until root adds it on each server", Op: "addUpgradeKey",
		Flags: []FlagSpec{{Name: "key-string", Body: "key", Kind: "string", Help: "the public key string of the release tool", Required: true},
			{Name: "endorsement-file", Body: "endorsement", Kind: "file", Help: "the endorsement of the project (a file, or - for the standard input)"}}},
	{Name: "upgrade key retire", Short: "retire a release key with the retirement statement of the project (an administrator's request alone retires nothing)", Op: "retireUpgradeKey", Args: []ArgSpec{upKeyArg},
		Flags: []FlagSpec{{Name: "statement-file", Body: "statement", Kind: "file", Help: "the retirement statement (a file, or - for the standard input)", Required: true}}},
}

func init() { specs = append(specs, upgradeSpecs...) }

func init() {
	specs = append(specs,
		Spec{Name: "upgrade upload show", Short: "one upload of a release file: its state and the offset at which the next chunk starts", Op: "getUpgradeUpload", Args: []ArgSpec{{Name: "UPLOAD-ID", Path: "uploadId"}}},
		Spec{Name: "upgrade upload delete", Short: "delete an upload of a release file and free its reservation", Op: "deleteUpgradeUpload", Soft: true, Confirm: "delete the upload %s of a release file", Args: []ArgSpec{{Name: "UPLOAD-ID", Path: "uploadId"}}, Done: "the upload was deleted"},
	)
}

// upgradeUploadCommand sends the files of a release, one upload each, in chunks, for a cluster that cannot reach GitHub. The sums and their signed note go first (the
// server refuses a file that the signed sums do not list), so the command sorts them to the front; the order of the others is the order given.
func upgradeUploadCommand() *Command {
	var resume string
	cmd := &Command{Name: "upgrade upload add", Short: "upload the files of a release (the sums, the note, the manifest and the packages) to the manager leader", Usage: "FILE...",
		Ops: []string{"createUpgradeUpload", "getUpgradeUpload", "uploadUpgradeChunk"}}
	cmd.Flags = func(fs *flag.FlagSet) {
		fs.StringVar(&resume, "resume-upload", "", "continue the upload with this id instead of making a new one (one file only)")
	}
	cmd.Run = func(c *Ctx, args []string) error {
		if len(args) == 0 {
			return usagef("upgrade upload add needs at least one file")
		}
		if resume != "" && len(args) != 1 {
			return usagef("--resume-upload continues one upload: give the one file")
		}
		first := func(p string) int {
			b := filepath.Base(p)
			switch {
			case b == "kingres-SHA256SUMS" || strings.HasPrefix(b, "kingres-SHA256SUMS-") && !strings.HasSuffix(b, ".note"):
				return 0 // a sums file: the single file of a release up to 0.4.1, or one part of 0.5.0
			case strings.HasPrefix(b, "kingres-SHA256SUMS") && strings.HasSuffix(b, ".note"):
				return 1
			}
			return 2
		}
		files := append([]string(nil), args...)
		sort.SliceStable(files, func(i, j int) bool { return first(files[i]) < first(files[j]) })
		for _, f := range files {
			id, err := c.uploadVia(f, "", resume, uploadOps{create: "createUpgradeUpload", get: "getUpgradeUpload", chunk: "uploadUpgradeChunk"})
			if err != nil {
				return err
			}
			fmt.Fprintf(c.Out(), "%s\t%s\n", id, filepath.Base(f))
		}
		return nil
	}
	return cmd
}
