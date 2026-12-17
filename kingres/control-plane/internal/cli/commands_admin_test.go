// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The administration commands that had none (grants, partitions, storage, the ledger of a table, ledger keys and anchor targets, certificates, the CA escrow)
// send the shape of the contract: the bound of a partition as the text after FOR VALUES, the table to attach as a TableRef, the signature policy fixed to
// "required", the typed confirmations, and credentials only from a file.
func TestAdministrationCommandsSendTheContractShape(t *testing.T) {
	dir := t.TempDir()
	cred := filepath.Join(dir, "cred.json")
	if err := os.WriteFile(cred, []byte(`{"accessKey":"a","secretKey":"b"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFake(t, nil)
	e := newEnv(t, f)
	for _, c := range []struct {
		args         []string
		method, path string
		body         string // the JSON the body must equal; empty: not checked
	}{
		{[]string{"grant", "create", "--grantee", "app", "--level", "table", "--database", "shop", "--schema", "public", "--table", "orders", "--privileges", "select,insert"},
			"POST", "/api/v1/grants", `{"database":"shop","grantee":"app","level":"table","privileges":["select","insert"],"schema":"public","table":"orders"}`},
		{[]string{"grant", "apply-template", "--template", "readOnly", "--grantee", "report", "--database", "shop"},
			"POST", "/api/v1/grants/template-applications", `{"database":"shop","grantee":"report","template":"readOnly"}`},
		{[]string{"table", "partition", "create", "shop/public.events", "--name", "events_2026_01", "--bound", "FROM ('2026-01-01') TO ('2026-02-01')"},
			"POST", "/api/v1/databases/shop/schemas/public/tables/events/partitions", `{"bound":"FROM ('2026-01-01') TO ('2026-02-01')","name":"events_2026_01"}`},
		{[]string{"table", "partition", "attach", "shop/public.events", "--from-schema", "archive", "--from-table", "events_2025", "--bound", "DEFAULT"},
			"POST", "/api/v1/databases/shop/schemas/public/tables/events/partitions/attach", `{"bound":"DEFAULT","table":{"schema":"archive","table":"events_2025"}}`},
		{[]string{"table", "partition", "drop", "shop/public.events", "events_2025_01", "--yes"},
			"DELETE", "/api/v1/databases/shop/schemas/public/tables/events/partitions/events_2025_01", ""},
		{[]string{"table", "partition-policy", "set", "shop/public.events", "--partition-every", "P1M", "--create-ahead", "P3M", "--retention", "P2Y", "--retention-action", "drop"},
			"PUT", "/api/v1/databases/shop/schemas/public/tables/events/partition-policy", `{"createAhead":"P3M","partitionEvery":"P1M","retention":"P2Y","retentionAction":"drop"}`},
		{[]string{"table", "storage", "shop/public.events", "--access-method", "columnar", "--compression", "zstd", "--dry-run"},
			"PUT", "/api/v1/databases/shop/schemas/public/tables/events/storage?dryRun=true", `{"accessMethod":"columnar","compression":"zstd"}`},
		{[]string{"table", "signature-policy", "shop/public.events", "--yes"},
			"PUT", "/api/v1/databases/shop/schemas/public/tables/events/ledger/signature-policy", `{"policy":"required"}`},
		{[]string{"ledger", "signing-key", "revoke", "ab12cd", "--compromised-since", "2026-12-01T00:00:00Z", "--reason", "leaked", "--yes"},
			"POST", "/api/v1/ledger/signing/keys/ab12cd/revoke", `{"compromisedSince":"2026-12-01T00:00:00Z","confirm":"ab12cd","reason":"leaked"}`},
		{[]string{"ledger", "acknowledge-divergence", "shop", "g-1", "--kind", "restore", "--reason", "restored from backup", "--yes"},
			"POST", "/api/v1/databases/shop/ledger/chains/g-1/acknowledge", `{"confirm":"shop","kind":"restore","reason":"restored from backup"}`},
		{[]string{"ledger", "anchor-target", "create", "--kind", "worm", "--name", "vault", "--target-config", `{"bucket":"b"}`, "--credentials-file", cred},
			"POST", "/api/v1/ledger/anchor-targets", `{"config":{"bucket":"b"},"credentials":{"accessKey":"a","secretKey":"b"},"kind":"worm","name":"vault"}`},
		{[]string{"server", "certificates", "renew", "db-2"}, "POST", "/api/v1/servers/db-2/certificates/renewals", ""},
		{[]string{"ca-escrow", "set", "--enabled=true", "--yes"}, "PUT", "/api/v1/certificate-authority/escrow", `{"enabled":true}`},
	} {
		_, out, errs := e.run(c.args...)
		r := f.last()
		if r.Method != c.method || r.Path != c.path {
			t.Errorf("%v: %s %s, want %s %s (%s %s)", c.args, r.Method, r.Path, c.method, c.path, out, errs)
			continue
		}
		if c.body == "" {
			continue
		}
		var got, want any
		if err := json.Unmarshal(r.Body, &got); err != nil {
			t.Errorf("%v: body %q: %v", c.args, r.Body, err)
			continue
		}
		_ = json.Unmarshal([]byte(c.body), &want)
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		if string(g) != string(w) {
			t.Errorf("%v: body %s, want %s", c.args, g, w)
		}
	}

	// the credentials never come from the command line: the value of --credentials-file is a path, and JSON given there is no file
	n := f.count()
	if code, _, _ := e.run("ledger", "anchor-target", "create", "--kind", "worm", "--name", "v", "--target-config", "{}", "--credentials-file", `{"secretKey":"b"}`); code == ExitOK || f.count() != n {
		t.Errorf("inline credentials were sent: %d", code)
	}
	// a revocation of the certificates of a server asks first
	n = f.count()
	if code, _, errs := e.run("server", "certificates", "revoke", "db-2"); code == ExitOK || f.count() != n {
		t.Errorf("a revocation without the confirmation went through: %d %s", code, errs)
	} else if !strings.Contains(errs, "db-2") && errs == "" {
		t.Errorf("no message")
	}
}

// A command whose help tells the user to give a member with --data accepts --data (database update once did not).
func TestCommandsThatNameDataTakeData(t *testing.T) {
	for _, s := range specs {
		if (strings.Contains(s.Short, "--data") || strings.Contains(s.Long, "--data")) && !s.hasBody() {
			t.Errorf("%s: the help names --data but the command has no body", s.Name)
		}
	}
	f := newFake(t, nil)
	e := newEnv(t, f)
	// nothing to send: a usage error and no request, not an empty request that the server answers with 400 or 415
	for _, args := range [][]string{{"database", "update", "shop"}, {"ledger", "settings-set"}} {
		n := f.count()
		if code, _, errs := e.run(args...); code != ExitUsage || !strings.Contains(errs, "at least one flag") || f.count() != n {
			t.Errorf("%v: exit %d %q", args, code, errs)
		}
	}
	// a file that is not JSON is refused without the decoder's words, which can name a character of a secret
	bad := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(bad, []byte("xs3cr3t"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errs := e.run("ledger", "anchor-target", "create", "--kind", "worm", "--name", "v", "--target-config", "{}", "--credentials-file", bad)
	if code != ExitUsage || strings.Contains(errs, "'x'") || strings.Contains(errs, "invalid character") {
		t.Errorf("exit %d %q", code, errs)
	}
	if code, _, _ := e.run("api", "call", "createDatabase", "--data", "null", "--yes"); code != ExitUsage {
		t.Errorf("api call --data null: exit %d", code)
	}
}
