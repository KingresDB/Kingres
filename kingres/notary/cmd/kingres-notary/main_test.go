// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func runCmd(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errw bytes.Buffer
	code := run(args, &out, &errw)
	return code, out.String(), errw.String()
}

func TestVersionNamesThePinnedConsensusLibrary(t *testing.T) {
	code, out, _ := runCmd(t, "version")
	if code != 0 || !strings.Contains(out, "CometBFT v0.38.26") {
		t.Fatalf("%d %q", code, out)
	}
}

func TestUnknownAndMissingArguments(t *testing.T) {
	if code, _, _ := runCmd(t); code != 2 {
		t.Fatal("no command")
	}
	if code, _, e := runCmd(t, "frobnicate"); code != 2 || !strings.Contains(e, "unknown command") {
		t.Fatal("unknown command")
	}
	if code, _, _ := runCmd(t, "init"); code == 0 {
		t.Fatal("init without -home")
	}
	if code, _, _ := runCmd(t, "proof"); code == 0 {
		t.Fatal("proof without -origin")
	}
	if code, _, _ := runCmd(t, "submit", "-api", "http://127.0.0.1:1"); code == 0 {
		t.Fatal("submit without -tx")
	}
}

func TestInitShowBackupRestore(t *testing.T) {
	home := filepath.Join(t.TempDir(), "n")
	if code, out, e := runCmd(t, "init", "-home", home, "-chain-id", "c1"); code != 0 || !strings.Contains(out, "node id") {
		t.Fatalf("init: %d %q %q", code, out, e)
	}
	_, val, _ := runCmd(t, "show-validator", "-home", home)
	key, _ := os.ReadFile(filepath.Join(home, "config", "priv_validator_key.json"))
	// the private key never appears in what the tool prints
	for _, line := range strings.Split(string(key), "\n") {
		if i := strings.Index(line, `"value": "`); i >= 0 && len(line) > 80 {
			secret := strings.Trim(strings.TrimSpace(line[i+len(`"value": "`):]), `",`)
			if len(secret) > 40 && strings.Contains(val, secret) {
				t.Fatal("show-validator printed a private key")
			}
		}
	}
	if !strings.Contains(val, `"pub_key"`) || !strings.Contains(val, `"ed25519"`) {
		t.Fatalf("show-validator: %q", val)
	}
	// a data directory with a state file of the validator
	if err := os.WriteFile(filepath.Join(home, "data", "priv_validator_state.json"), []byte(`{"height":"9"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bk := filepath.Join(t.TempDir(), "bk")
	if code, out, e := runCmd(t, "backup", "-home", home, "-out", bk); code != 0 || !strings.Contains(out, "never be restored") {
		t.Fatalf("backup: %d %q %q", code, out, e)
	}
	var found []string
	_ = filepath.Walk(bk, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			found = append(found, filepath.ToSlash(strings.TrimPrefix(p, bk)))
		}
		return nil
	})
	for _, f := range found {
		if strings.Contains(f, "state") {
			t.Fatalf("the backup holds %s", f)
		}
	}
	if len(found) != 5 { // the four files and backup-info.json
		t.Fatalf("backup files %v", found)
	}
	// restore into a new directory gives the same identity and no state file; into a used one it refuses
	nh := filepath.Join(t.TempDir(), "r")
	if code, _, e := runCmd(t, "backup", "-home", home, "-out", bk); code == 0 || !strings.Contains(e, "not empty") {
		t.Fatalf("a backup into a used directory: %q", e)
	}
	if code, _, e := runCmd(t, "restore", "-from", bk, "-home", nh); code == 0 || !strings.Contains(e, "-last-height is required") {
		t.Fatalf("restore without -last-height: %q", e)
	}
	if code, _, e := runCmd(t, "restore", "-from", bk, "-home", nh, "-no-peer-check", "-last-height", "0"); code == 0 {
		t.Fatalf("restore with a zero height: %q", e)
	}
	if code, _, e := runCmd(t, "restore", "-from", bk, "-home", nh, "-no-peer-check", "-last-height", "500"); code != 0 {
		t.Fatalf("restore: %q", e)
	}
	st, err := os.ReadFile(filepath.Join(nh, "data", "priv_validator_state.json"))
	if err != nil || !strings.Contains(string(st), `"height": "500"`) {
		t.Fatalf("the restored signing state must start at the operator height: %v %s", err, st)
	}
	_, id1, _ := runCmd(t, "show-node-id", "-home", home)
	_, id2, _ := runCmd(t, "show-node-id", "-home", nh)
	if id1 != id2 {
		t.Fatal("the restored node has another id")
	}
	if code, _, e := runCmd(t, "restore", "-from", bk, "-home", nh, "-no-peer-check", "-last-height", "500"); code == 0 || !strings.Contains(e, "not empty") {
		t.Fatal("restore into a used directory")
	}
}

func TestTestnetCommand(t *testing.T) {
	dir := t.TempDir()
	code, out, e := runCmd(t, "testnet", "-out", dir, "-validators", "4", "-base-port", "40100")
	if code != 0 || strings.Count(out, "node id") != 4 {
		t.Fatalf("%d %q %q", code, out, e)
	}
	if _, err := os.Stat(filepath.Join(dir, "node3", "config", "genesis.json")); err != nil {
		t.Fatal(err)
	}
}

func TestShowNeverCreatesKeys(t *testing.T) {
	home := filepath.Join(t.TempDir(), "wrong")
	if code, _, _ := runCmd(t, "show-validator", "-home", home); code == 0 {
		t.Fatal("show-validator of a directory with no node")
	}
	if code, _, _ := runCmd(t, "show-node-id", "-home", home); code == 0 {
		t.Fatal("show-node-id of a directory with no node")
	}
	if _, err := os.Stat(home); err == nil {
		t.Fatal("a show command created a directory")
	}
}

func TestInitWritesTheTrustPointForAJoiningNode(t *testing.T) {
	home := filepath.Join(t.TempDir(), "j")
	hash := strings.Repeat("ab", 32)
	if code, _, e := runCmd(t, "init", "-home", home, "-trust-height", "42"); code == 0 || !strings.Contains(e, "together") {
		t.Fatalf("a height without a hash: %q", e)
	}
	if code, _, e := runCmd(t, "init", "-home", home, "-state-sync-rpc", "a:1,b:2"); code == 0 || !strings.Contains(e, "trusted block") {
		t.Fatalf("state sync without a trust point: %q", e)
	}
	if code, _, e := runCmd(t, "init", "-home", home, "-trust-height", "42", "-trust-hash", hash, "-state-sync-rpc", "http://a:1,http://b:2", "-p2p-listen", "tcp://127.0.0.1:30000"); code != 0 {
		t.Fatalf("init: %q", e)
	}
	b, _ := os.ReadFile(filepath.Join(home, "config", "config.toml"))
	for _, want := range []string{"trust_height = 42", `trust_hash = "` + hash + `"`, "enable = true", "tcp://127.0.0.1:30000"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("config.toml lacks %q", want)
		}
	}
}

func TestRestoreNeedsAHeightAboveWhatTheValidatorHadSigned(t *testing.T) {
	home := filepath.Join(t.TempDir(), "n")
	if code, _, e := runCmd(t, "init", "-home", home); code != 0 {
		t.Fatal(e)
	}
	if err := os.WriteFile(filepath.Join(home, "data", "priv_validator_state.json"), []byte(`{"height":"900","round":0,"step":3}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bk := filepath.Join(t.TempDir(), "bk")
	if code, _, e := runCmd(t, "backup", "-home", home, "-out", bk); code != 0 {
		t.Fatal(e)
	}
	b, err := os.ReadFile(filepath.Join(bk, "config", "backup-info.json"))
	if err != nil || !strings.Contains(string(b), `"last_signed_height":900`) {
		t.Fatalf("the backup does not record the signed height: %v %s", err, b)
	}
	nh := filepath.Join(t.TempDir(), "r")
	for _, h := range []string{"500", "900"} {
		code, _, e := runCmd(t, "restore", "-from", bk, "-home", nh, "-no-peer-check", "-last-height", h)
		if code == 0 || !strings.Contains(e, "not above 900") {
			t.Fatalf("-last-height %s: %d %q", h, code, e)
		}
		if _, err := os.Stat(nh); err == nil {
			t.Fatal("a refused restore left files behind")
		}
	}
	if code, _, e := runCmd(t, "restore", "-from", bk, "-home", nh, "-no-peer-check", "-last-height", "910"); code != 0 {
		t.Fatalf("a height above: %q", e)
	}
	// a backup without the record (older version) restores with a warning
	if err := os.Remove(filepath.Join(bk, "config", "backup-info.json")); err != nil {
		t.Fatal(err)
	}
	nh2 := filepath.Join(t.TempDir(), "r2")
	code, out, e := runCmd(t, "restore", "-from", bk, "-home", nh2, "-no-peer-check", "-last-height", "5")
	if code != 0 || !strings.Contains(out, "warning") {
		t.Fatalf("%d %q %q", code, out, e)
	}
}

// Review of p8-int, M3: a restore asks the running validators for the latest height and refuses a -last-height that is not above it.
func TestRestoreIsCheckedAgainstTheLatestHeightOfTheRunningValidators(t *testing.T) {
	home := filepath.Join(t.TempDir(), "n")
	if code, _, e := runCmd(t, "init", "-home", home); code != 0 {
		t.Fatal(e)
	}
	if err := os.WriteFile(filepath.Join(home, "data", "priv_validator_state.json"), []byte(`{"height":"50","round":0,"step":3}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bk := filepath.Join(t.TempDir(), "bk")
	if code, _, e := runCmd(t, "backup", "-home", home, "-out", bk); code != 0 {
		t.Fatal(e)
	}
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"result":{"sync_info":{"latest_block_height":"5000"}}}`))
	}))
	defer peer.Close()
	nh := filepath.Join(t.TempDir(), "r")
	restore := func(extra ...string) (int, string, string) {
		return runCmd(t, append([]string{"restore", "-from", bk, "-home", nh}, extra...)...)
	}
	// no peer given and no -no-peer-check: refused, and nothing is left behind
	if code, _, e := restore("-last-height", "9000"); code == 0 || !strings.Contains(e, "-peer-rpc is required") {
		t.Fatalf("no peer: %d %q", code, e)
	}
	// a height above what the validator signed (50) but below the chain (5000): the case of the review, refused
	if code, _, e := restore("-last-height", "100", "-peer-rpc", peer.URL); code == 0 || !strings.Contains(e, "not above 5000") {
		t.Fatalf("a low height: %d %q", code, e)
	}
	if code, _, e := restore("-last-height", "5000", "-peer-rpc", peer.URL); code == 0 || !strings.Contains(e, "not above 5000") {
		t.Fatalf("the same height: %d %q", code, e)
	}
	// nobody answers: refused
	if code, _, e := restore("-last-height", "9000", "-peer-rpc", "http://127.0.0.1:1"); code == 0 || !strings.Contains(e, "no running validator answered") {
		t.Fatalf("no answer: %d %q", code, e)
	}
	if _, err := os.Stat(nh); err == nil {
		t.Fatal("a refused restore left files behind")
	}
	if code, _, e := restore("-last-height", "5010", "-peer-rpc", peer.URL); code != 0 {
		t.Fatalf("a height above the chain: %q", e)
	}
}

// Review of p8-int, M3: a backup into an existing EMPTY directory with a wider mode ends with the mode of the key it holds; one that holds anything is refused (the
// refusal has its own check in TestInitShowBackupRestore).
func TestBackupIntoAnExistingDirectoryTightensItsMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("modes are not a thing on this system")
	}
	home := filepath.Join(t.TempDir(), "n")
	if code, _, e := runCmd(t, "init", "-home", home); code != 0 {
		t.Fatal(e)
	}
	bk := filepath.Join(t.TempDir(), "bk")
	if err := os.MkdirAll(bk, 0o755); err != nil {
		t.Fatal(err)
	}
	used := filepath.Join(t.TempDir(), "used")
	if err := os.MkdirAll(filepath.Join(used, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code, _, e := runCmd(t, "backup", "-home", home, "-out", used); code == 0 || !strings.Contains(e, "not empty") {
		t.Fatalf("a backup into a directory that holds something: %q", e)
	}
	if err := os.Chmod(bk, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, _, e := runCmd(t, "backup", "-home", home, "-out", bk); code != 0 {
		t.Fatal(e)
	}
	for _, d := range []string{bk, filepath.Join(bk, "config")} {
		if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", d, fi.Mode(), err)
		}
	}
}
