// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controlfiles

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func members(t *testing.T, b []byte) map[string]string {
	t.Helper()
	out := map[string]string{}
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		out[h.Name] = string(body)
	}
}

// The fixed list is the whole of what is read; a key is never written; every run says what it included and what it left out.
func TestOnlyTheFixedListIsCollectedAndNoPrivateKeyIsWritten(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "pki/ca.crt", "certificate")
	write(t, dir, "pki/ca.key", "SECRET CA KEY")
	write(t, dir, "pki/server.key", "SECRET SERVER KEY")
	write(t, dir, "pki/revoked.json", "[]")
	write(t, dir, "ledger/keys/set.json", "sealed keys")
	write(t, dir, "failover/journal.json", "{}")
	write(t, dir, "transfer/transfer.key", "temporary")
	write(t, dir, "backup/credentials/main.json", "a credential")
	write(t, dir, "instances/1/pgdata/PG_VERSION", "18")
	write(t, dir, "lease/x", "lease")
	write(t, dir, "failover/huge", strings.Repeat("x", MaxFileBytes+1))
	var buf bytes.Buffer
	rep, err := Collect(dir, "s1", time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), &buf)
	if err != nil {
		t.Fatal(err)
	}
	got := members(t, buf.Bytes())
	for _, want := range []string{"pki/ca.crt", "pki/revoked.json", "ledger/keys/set.json", "failover/journal.json"} {
		if _, ok := got[want]; !ok {
			t.Errorf("%s is not in the tar: %v", want, rep.Included)
		}
	}
	for name, body := range got {
		if strings.Contains(body, "SECRET") || strings.HasSuffix(name, ".key") {
			t.Errorf("a key was written: %s", name)
		}
		for _, no := range []string{"transfer/", "backup/", "instances/", "lease/", "failover/huge"} {
			if strings.HasPrefix(name, no) {
				t.Errorf("%s is not on the list", name)
			}
		}
	}
	left := map[string]string{}
	for _, l := range rep.Left {
		left[l.Path] = l.Reason
	}
	for _, p := range []string{"pki/ca.key", "pki/server.key"} {
		if !strings.Contains(left[p], "private key") {
			t.Errorf("%s is not reported as left out: %v", p, left)
		}
	}
	if !strings.Contains(left["failover/huge"], "larger than") || !strings.Contains(left["/etc/kingres/kingresd.json, /etc/kingres/kingresd.env"], "configuration management") {
		t.Errorf("%v", left)
	}
	if rep.Files != len(got) || rep.Files != len(rep.Included) || rep.Server != "s1" {
		t.Errorf("%+v %d", rep, len(got))
	}
}

func TestADataDirectoryWithNoControlFilesGivesAnEmptyTar(t *testing.T) {
	var buf bytes.Buffer
	rep, err := Collect(t.TempDir(), "s1", time.Now(), &buf)
	if err != nil || rep.Files != 0 || len(members(t, buf.Bytes())) != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
}

func TestTheTotalIsBounded(t *testing.T) {
	dir := t.TempDir()
	chunk := strings.Repeat("y", MaxFileBytes)
	for i := 0; i < 20; i++ { // 80 MiB in files that are each allowed
		write(t, dir, "failover/f"+string(rune('a'+i)), chunk)
	}
	var buf bytes.Buffer
	rep, err := Collect(dir, "s1", time.Now(), &buf)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Bytes > MaxTotalBytes {
		t.Fatalf("%d bytes were collected", rep.Bytes)
	}
	var over int
	for _, l := range rep.Left {
		if strings.Contains(l.Reason, "the total would pass") {
			over++
		}
	}
	if over == 0 {
		t.Fatal("what did not fit is not reported")
	}
}

func TestTheKeyOfATarNamesTheServerAndTheTime(t *testing.T) {
	if k := Key("s1", time.Date(2026, 12, 1, 12, 0, 5, 0, time.UTC)); k != "control/s1/20261201T120005Z.tar" {
		t.Fatal(k)
	}
}
