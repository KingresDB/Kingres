// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"strings"
	"testing"
)

func backupBaseSettings() ManagedSettings { return ManagedSettings{Port: 5432} }

func block() *BackupBlock {
	return &BackupBlock{Instance: 3, Helper: "/opt/kingres/bin/kingres-backup", DataDir: "/var/lib/kingres", TimeoutSeconds: 300, KeepDays: 14, Summarize: true}
}

// R1: the block is rendered only while Backup is set; with none, no line of the archive reaches the managed file.
func TestTheBlockIsRenderedOnlyWhenItIsSet(t *testing.T) {
	off, err := RenderManaged(backupBaseSettings())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"archive_mode", "archive_command", "archive_timeout", "wal_summary_keep_time", "summarize_wal"} {
		if strings.Contains(off, k) {
			t.Errorf("%s is in the managed file while the feature is off:\n%s", k, off)
		}
	}
	s := backupBaseSettings()
	s.Backup = block()
	on, err := RenderManaged(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"archive_mode = 'always'", "archive_command = '/opt/kingres/bin/kingres-backup push --instance 3 --data-dir /var/lib/kingres %p'",
		"archive_timeout = '300s'", "wal_summary_keep_time = '14d'", "summarize_wal = 'on'"} {
		if !strings.Contains(on, want) {
			t.Errorf("missing %q in\n%s", want, on)
		}
	}
	// the block is in the fixed part, after the include of the override file: an override cannot beat it
	if strings.Index(on, "archive_mode") < strings.Index(on, "include_if_exists") {
		t.Error("the block comes before the include of the override file")
	}
}

// Design 9.1a: only the primary runs the summarizer.
func TestTheSummarizerRunsOnlyWhereTheBlockSaysSo(t *testing.T) {
	s := backupBaseSettings()
	b := *block()
	b.Summarize = false
	s.Backup = &b
	out, _ := RenderManaged(s)
	if !strings.Contains(out, "summarize_wal = 'off'") || strings.Contains(out, "summarize_wal = 'on'") {
		t.Fatalf("a standby must render summarize_wal off:\n%s", out)
	}
}

// K1/K2: the archive parameters stay refused everywhere else, also when the block is set.
func TestExtraStillRefusesTheArchiveParameters(t *testing.T) {
	for _, k := range []string{"archive_command", "archive_mode", "archive_timeout", "summarize_wal", "wal_summary_keep_time", "restore_command"} {
		for _, withBlock := range []bool{false, true} {
			s := backupBaseSettings()
			s.Extra = map[string]string{k: "x"}
			if withBlock {
				s.Backup = block()
			}
			if _, err := RenderManaged(s); err == nil && (withBlock || k != "archive_timeout" && k != "summarize_wal" && k != "wal_summary_keep_time" && k != "archive_mode") {
				t.Errorf("Extra %s was accepted (block %v)", k, withBlock)
			}
		}
	}
}

// The command line has no text of a user: whatever the caller passes, only plain absolute paths and numbers reach it.
func TestTheArchiveCommandNeverCarriesAStrangeString(t *testing.T) {
	bad := []string{"", "relative/kingres-backup", "/opt/x y", "/opt/x;id", "/opt/$(id)", "/opt/`id`", "/opt/x'y", "/opt/x\ny", "/opt/../etc/x", "/opt/x&&y", "/opt/x|y", "/opt/x>y", "/opt/x\"y"}
	bad = append(bad, "/opt/x"+string(rune(92))+"y")
	for _, p := range bad {
		for _, which := range []string{"helper", "datadir"} {
			b := *block()
			if which == "helper" {
				b.Helper = p
			} else {
				b.DataDir = p
			}
			s := backupBaseSettings()
			s.Backup = &b
			_, err := RenderManaged(s)
			if which == "datadir" && p == "" {
				if err != nil {
					t.Errorf("an empty data directory is allowed: %v", err)
				}
				continue
			}
			if err == nil {
				t.Errorf("%s %q was accepted", which, p)
			}
		}
	}
	for name, mut := range map[string]func(*BackupBlock){
		"negative instance": func(b *BackupBlock) { b.Instance = -1 },
		"timeout 29":        func(b *BackupBlock) { b.TimeoutSeconds = 29 },
		"timeout 3601":      func(b *BackupBlock) { b.TimeoutSeconds = 3601 },
		"keep days 0":       func(b *BackupBlock) { b.KeepDays = 0 },
		"keep days 91":      func(b *BackupBlock) { b.KeepDays = 91 },
	} {
		b := *block()
		mut(&b)
		s := backupBaseSettings()
		s.Backup = &b
		if _, err := RenderManaged(s); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	b := *block()
	b.TimeoutSeconds = 0 // off
	s := backupBaseSettings()
	s.Backup = &b
	if out, err := RenderManaged(s); err != nil || !strings.Contains(out, "archive_timeout = '0s'") {
		t.Errorf("an archive_timeout of 0 is off: %v\n%s", err, out)
	}
}

// The replication rule is there only while the feature is on, once, after the service role's own local line.
func TestTheReplicationRuleIsThereOnlyWhileTheFeatureIsOn(t *testing.T) {
	hba, err := RenderHBA(nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(hba, "replication") {
		t.Fatalf("a replication rule of the service role is in the rules of a cluster without backup:\n%s", hba)
	}
	on := withBackupAccessRule(hba, true, false)
	if strings.Count(on, backupAccessLine) != 1 {
		t.Fatalf("the rule is not there once:\n%s", on)
	}
	if withBackupAccessRule(on, true, false) != on {
		t.Fatal("adding the rule twice changes the rules")
	}
	if i, j := strings.Index(on, "local   all  "+ServiceRole+"  scram-sha-256"), strings.Index(on, backupAccessLine); j < i || i < 0 {
		t.Fatalf("the rule is not after the service role's local line:\n%s", on)
	}
	if withBackupAccessRule(on, false, false) != hba {
		t.Fatal("taking the rule out does not give the rules back")
	}
}

// A copy of another server's data (a standby, or a promoted standby) has the service password of that server, so the replication connection of pg_basebackup is
// reached by peer authentication, as every other connection of kingresd to it; the scram line of the source is taken out of its rules. Found by the first cluster
// run of the backup after a switchover: pg_basebackup on the promoted standby answered "no password supplied".
func TestTheReplicationRuleOfACopyIsPeerAndNotScram(t *testing.T) {
	hba, err := RenderHBA(nil, false)
	if err != nil {
		t.Fatal(err)
	}
	source := withBackupAccessRule(hba, true, false)
	copyRules := withBackupAccessRule(withStandbyAccessRule(source, true), true, true)
	if strings.Contains(copyRules, backupAccessLine) {
		t.Fatalf("the scram replication line of the source is still in the rules of the copy:\n%s", copyRules)
	}
	if strings.Count(copyRules, copyBackupAccessLine) != 1 {
		t.Fatalf("the peer replication line is not there once:\n%s", copyRules)
	}
	peerAll, peerRepl := strings.Index(copyRules, "local   all  "+ServiceRole+"  peer map="+StandbyIdentMap), strings.Index(copyRules, copyBackupAccessLine)
	if peerAll < 0 || peerRepl < peerAll {
		t.Fatalf("the peer replication line is not after the peer line of the service role:\n%s", copyRules)
	}
	if withBackupAccessRule(copyRules, true, true) != copyRules {
		t.Fatal("adding the rule twice changes the rules of a copy")
	}
	if strings.Contains(withBackupAccessRule(copyRules, false, true), "replication") {
		t.Fatal("a replication rule is left after the feature was switched off")
	}
}

// After a switch-off the file says archive_mode off (PostgreSQL then reports it as waiting for a restart) while the helper stays named for the running instance; the restart
// removes the block.
func TestASwitchedOffBlockRendersArchiveModeOffAndTheRestartDropsIt(t *testing.T) {
	s := backupBaseSettings()
	b := *block()
	b.Off, b.TimeoutSeconds, b.Summarize = true, 0, false
	s.Backup = &b
	txt, err := RenderManaged(s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(txt, "archive_mode = 'off'") || strings.Contains(txt, "archive_mode = 'always'") || !strings.Contains(txt, "kingres-backup push") {
		t.Errorf("a switched-off block:\n%s", txt)
	}
	if err := dropEndedBackupBlock(&s); err != nil || s.Backup != nil {
		t.Errorf("the restart keeps the block of a switch-off: %+v", s.Backup)
	}
	live := backupBaseSettings()
	live.Backup = block()
	_ = dropEndedBackupBlock(&live)
	if live.Backup == nil {
		t.Error("the restart dropped a live block")
	}
}
