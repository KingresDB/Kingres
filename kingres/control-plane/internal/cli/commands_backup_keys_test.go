// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/crypt"
)

// The keys of a bucket and of a recovery sheet are read from a file, the environment or the standard input, never from an argument, and are not printed back.
func TestTheKeysOfABucketAreReadFromAFileOrTheEnvironmentAndNeverPrinted(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	secret := "secret-key-" + strings.Repeat("x", 12)
	file := filepath.Join(e.dir, "secret")
	if err := os.WriteFile(file, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := e.run("backup", "repository", "credentials", "3", "--access-key-id", "AKIAEXAMPLE", "--secret-key-file", file)
	if code != ExitOK {
		t.Fatalf("%d %s", code, errs)
	}
	body := jsonOf(t, f.last().Body)
	if body["accessKeyId"] != "AKIAEXAMPLE" || body["secretAccessKey"] != secret || f.last().Path != "/api/v1/backup/repositories/3/credentials" || f.last().Method != "PUT" {
		t.Fatalf("%s %s %v", f.last().Method, f.last().Path, body)
	}
	if strings.Contains(out+errs, secret) {
		t.Fatal("the secret access key is in the output")
	}
	e.vars["KINGRES_S3_SECRET_ACCESS_KEY"] = "from-the-environment"
	e.run("backup", "repository", "credentials", "3", "--access-key-id", "AKIAEXAMPLE")
	if got := jsonOf(t, f.last().Body)["secretAccessKey"]; got != "from-the-environment" {
		t.Fatalf("the environment: %v", got)
	}
	// the secret is not a flag: it cannot be put on a command line where the process list shows it
	if code, _, _ := e.run("backup", "repository", "credentials", "3", "--secret-access-key", "x"); code != ExitUsage {
		t.Fatalf("a secret on the command line was accepted: %d", code)
	}
	// the key of the sheet: from the environment, and a missing one is asked for (no terminal here, so it is a usage error)
	delete(e.vars, "KINGRES_BACKUP_KEY")
	if code, _, errs := e.run("backup", "repository", "check-key", "3"); code != ExitUsage || !strings.Contains(errs, "KINGRES_BACKUP_KEY") {
		t.Fatalf("no key: %d %q", code, errs)
	}
}

func TestAKeyPairIsMadeOnThisMachineAndTheProductReadsItBack(t *testing.T) {
	e := newEnv(t, newFake(t, nil))
	code, out, errs := e.run("backup", "key", "generate")
	if code != ExitOK || e.f.count() != 0 {
		t.Fatalf("%d %q %q (requests %d)", code, out, errs, e.f.count())
	}
	var priv, pub string
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(l, "private key: "); ok {
			priv = strings.TrimSpace(v)
		}
		if v, ok := strings.CutPrefix(l, "public key:  "); ok {
			pub = strings.TrimSpace(v)
		}
	}
	k, err := crypt.PrivateKeyOf(priv)
	if err != nil {
		t.Fatal(err)
	}
	p, err := crypt.PublicKeyOf(pub)
	if err != nil || !k.PublicKey().Equal(p) {
		t.Fatalf("the public key is not that of the private key: %v", err)
	}
	// with a file the private key is not printed
	file := filepath.Join(e.dir, "private.key")
	code, out, _ = e.run("backup", "key", "generate", "--private-key-file", file)
	if code != ExitOK || strings.Contains(out, "private key:") || !strings.Contains(out, "public key: kingres-public-key-v1:") {
		t.Fatalf("%d %q", code, out)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := crypt.PrivateKeyOf(string(b)); err != nil {
		t.Fatalf("the file holds no private key: %v", err)
	}
	if code, _, _ := e.run("backup", "key", "generate", "--private-key-file", file); code == ExitOK {
		t.Fatal("an existing file was overwritten")
	}
}
