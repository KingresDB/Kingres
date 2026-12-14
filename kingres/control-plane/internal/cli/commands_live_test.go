// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"net/http"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// The flags of `live-transfer set` are the settings of the server, in its order: a setting added there and not here fails this test.
func TestLiveFlagsAreTheSettings(t *testing.T) {
	var got []string
	for _, f := range liveSettingFlags {
		got = append(got, f.body)
		if strings.ToLower(strings.ReplaceAll(f.name, "-", "")) != strings.ToLower(f.body) {
			t.Errorf("flag --%s does not spell %s", f.name, f.body)
		}
		if f.kind != "bool" && f.kind != "int" {
			t.Errorf("--%s has kind %s", f.name, f.kind)
		}
	}
	if want := livetransfer.Names(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("flags %v, settings %v", got, want)
	}
}

func TestLiveTransferSettingsCommands(t *testing.T) {
	cases := []struct {
		name string
		args []string
		body string
	}{
		{"enable", []string{"live-transfer", "enable"}, `{"liveTransfer":{"enabled":true}}`},
		{"disable", []string{"live-transfer", "disable"}, `{"liveTransfer":{"enabled":false}}`},
		{"set", []string{"live-transfer", "set", "--max-active", "3", "--give-way=false", "--max-retained-wal-bytes", "2147483648", "--copy-max-mbps", "0"},
			`{"liveTransfer":{"maxActive":3,"giveWay":false,"maxRetainedWalBytes":2147483648,"copyMaxMBps":0}}`},
		{"set paused", []string{"live-transfer", "set", "--paused"}, `{"liveTransfer":{"paused":true}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) { writeJSONBody(w, 200, `{}`) })
			e := newEnv(t, f)
			if code, out, errs := e.run(c.args...); code != ExitOK {
				t.Fatalf("exit %d\n%s%s", code, out, errs)
			}
			r := f.last()
			if r.Method != http.MethodPatch || r.Path != "/api/v1/settings/cluster" {
				t.Errorf("%s %s", r.Method, r.Path)
			}
			if got, want := string(normJSON(t, r.Body)), string(normJSON(t, []byte(c.body))); got != want {
				t.Errorf("body\n got %s\nwant %s", got, want)
			}
		})
	}
}

func TestLiveTransferSettingsShowsTheBlock(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		writeJSONBody(w, 200, `{"liveTransfer":{"enabled":true,"maxActive":2,"copyWorkers":4}}`)
	})
	e := newEnv(t, f)
	code, out, errs := e.run("live-transfer", "settings")
	if code != ExitOK {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
	if !strings.Contains(out, "max active") || !strings.Contains(out, "copy workers") {
		t.Errorf("the settings are not shown:\n%s", out)
	}
	if r := f.last(); r.Method != http.MethodGet || r.Path != "/api/v1/settings/cluster" {
		t.Errorf("%s %s", r.Method, r.Path)
	}
}

func TestLiveTransferConnectionCommands(t *testing.T) {
	cases := []struct {
		name   string
		args   []string
		stdin  string
		method string
		path   string
		body   string
	}{
		{"list", []string{"live-transfer", "connection", "list"}, "", "GET", "/api/v1/transfer-connections", ""},
		{"show", []string{"live-transfer", "connection", "show", "7"}, "", "GET", "/api/v1/transfer-connections/7", ""},
		{"create", []string{"live-transfer", "connection", "create", "push-1", "--purpose", "target", "--host", "db.example.org", "--port", "5432", "--database", "app", "--user", "kingres_push",
			"--sslmode", "verify-full", "--single-use", "--password-file", "-"}, "s3cret-pw\n", "POST", "/api/v1/transfer-connections",
			`{"name":"push-1","purpose":"target","host":"db.example.org","port":5432,"databaseName":"app","userName":"kingres_push","sslmode":"verify-full","singleUse":true,"password":"s3cret-pw"}`},
		{"update with the password again", []string{"live-transfer", "connection", "update", "7", "--host", "db2.example.org", "--password-file", "-"}, "new-pw\n", "PUT", "/api/v1/transfer-connections/7",
			`{"host":"db2.example.org","password":"new-pw"}`},
		{"update the database only", []string{"live-transfer", "connection", "update", "7", "--database", "other"}, "", "PUT", "/api/v1/transfer-connections/7", `{"databaseName":"other"}`},
		{"delete", []string{"live-transfer", "connection", "delete", "7", "--yes"}, "", "DELETE", "/api/v1/transfer-connections/7", ""},
		{"test", []string{"live-transfer", "connection", "test", "7"}, "", "POST", "/api/v1/transfer-connections/7/test", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
				writeJSONBody(w, 200, `{"items":[],"code":"ok","serverVersion":180003,"checks":[]}`)
			})
			e := newEnv(t, f)
			e.stdin = c.stdin
			code, out, errs := e.run(c.args...)
			if code != ExitOK {
				t.Fatalf("exit %d\n%s%s", code, out, errs)
			}
			if strings.Contains(out+errs, "s3cret-pw") || strings.Contains(out+errs, "new-pw") {
				t.Errorf("a password is in the output:\n%s%s", out, errs)
			}
			r := f.last()
			if r.Method != c.method || r.Path != c.path {
				t.Errorf("%s %s, want %s %s", r.Method, r.Path, c.method, c.path)
			}
			if c.body == "" {
				if len(r.Body) != 0 {
					t.Errorf("unexpected body %s", r.Body)
				}
			} else if got, want := string(normJSON(t, r.Body)), string(normJSON(t, []byte(c.body))); got != want {
				t.Errorf("body\n got %s\nwant %s", got, want)
			}
		})
	}
	// A password is never an argument: the flag names a file.
	f := newFake(t, nil)
	e := newEnv(t, f)
	if code, _, _ := e.run("live-transfer", "connection", "create", "x", "--purpose", "source", "--host", "h", "--port", "1", "--database", "d", "--user", "u", "--sslmode", "verify-full", "--password", "pw"); code != ExitUsage {
		t.Errorf("a password as an argument: exit %d", code)
	}
}

// An environment variable that is set for another command does not rotate the password of the connection that an update names.
func TestUpdateNeverReadsThePasswordFromTheEnvironment(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) { writeJSONBody(w, 200, `{}`) })
	e := newEnv(t, f)
	e.vars["KINGRES_TRANSFER_PASSWORD"] = "the-password-of-another-connection"
	if code, out, errs := e.run("live-transfer", "connection", "update", "7", "--database", "other"); code != ExitOK {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
	if r := f.last(); strings.Contains(string(r.Body), "another-connection") || strings.Contains(string(r.Body), "password") {
		t.Errorf("the environment reached the request: %s", r.Body)
	}
	// A create still reads it: it is the only password of the new connection.
	if code, _, errs := e.run("live-transfer", "connection", "create", "x", "--purpose", "source", "--host", "h", "--port", "1", "--database", "d", "--user", "u", "--sslmode", "verify-full"); code != ExitOK {
		t.Fatalf("create: %d %s", code, errs)
	}
	if r := f.last(); !strings.Contains(string(r.Body), "another-connection") {
		t.Errorf("a create no longer reads the variable: %s", r.Body)
	}
	if code, _, _ := e.run("live-transfer", "connection", "update", "--help"); code != ExitOK {
		t.Errorf("help: %d", code)
	}
}

// The standard input has one reader; and a document that does not parse is answered with a fixed text that carries none of it.
func TestDataAndPasswordCannotShareTheStandardInput(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	e.stdin = "pw\n"
	code, _, errs := e.run("live-transfer", "connection", "update", "7", "--data", "@-", "--password-file", "-")
	if code != ExitUsage || !strings.Contains(errs, "standard input") {
		t.Errorf("%d %s", code, errs)
	}
	e = newEnv(t, newFake(t, nil))
	code, _, errs = e.run("live-transfer", "connection", "update", "7", "--data", `{"password": "leaky-secret"`)
	if code != ExitUsage || strings.Contains(errs, "leaky-secret") || strings.Contains(errs, "EOF") {
		t.Errorf("%d %s", code, errs)
	}
}

func TestLiveTransferOutgoingCommands(t *testing.T) {
	cases := []struct {
		name         string
		args         []string
		method, path string
		body         string
	}{
		{"list", []string{"live-transfer", "list"}, "GET", "/api/v1/live-transfers", ""},
		{"show", []string{"live-transfer", "show", "9"}, "GET", "/api/v1/live-transfers/9", ""},
		{"start", []string{"live-transfer", "start", "app", "--connection", "4", "--acknowledge", "trusted_target,columnar_order", "--adopt-table", "public.a,public.b", "--preflight-digest", "abc"},
			"POST", "/api/v1/live-transfers",
			`{"databaseName":"app","mode":"push","connectionId":4,"acknowledge":["trusted_target","columnar_order"],"adoptTables":["public.a","public.b"],"preflightDigest":"abc"}`},
		{"start with the target addresses", []string{"live-transfer", "start", "app", "--connection", "4", "--acknowledge", "trusted_target", "--target-address", "203.0.113.5,198.51.100.0/24"},
			"POST", "/api/v1/live-transfers",
			`{"databaseName":"app","mode":"push","connectionId":4,"acknowledge":["trusted_target"],"targetAddresses":["203.0.113.5","198.51.100.0/24"]}`},
		{"abandon", []string{"live-transfer", "abandon", "9", "--yes"}, "POST", "/api/v1/live-transfers/9/abandon", ""},
		{"rotate-secret", []string{"live-transfer", "rotate-secret", "9"}, "POST", "/api/v1/live-transfers/9/secret-rotations", ""},
		{"set-sequences", []string{"live-transfer", "set-sequences", "9"}, "POST", "/api/v1/live-transfers/9/sequence-settings", ""},
		{"abandon with the target gone", []string{"live-transfer", "abandon", "9", "--yes", "--target-gone"}, "POST", "/api/v1/live-transfers/9/abandon", `{"targetGone":true}`},
		{"abandon with tables", []string{"live-transfer", "abandon", "9", "--yes", "--remove-target-tables", "--drop-untracked-slots", "pg_1_sync_2_3"}, "POST", "/api/v1/live-transfers/9/abandon",
			`{"removeTargetTables":true,"dropUntrackedSlots":["pg_1_sync_2_3"]}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
				writeJSONBody(w, 200, `{"items":[],"transferId":9,"state":"copying"}`)
			})
			e := newEnv(t, f)
			if code, out, errs := e.run(c.args...); code != ExitOK {
				t.Fatalf("exit %d\n%s%s", code, out, errs)
			}
			r := f.last()
			if r.Method != c.method || r.Path != c.path {
				t.Errorf("%s %s, want %s %s", r.Method, r.Path, c.method, c.path)
			}
			if c.body == "" {
				if len(r.Body) != 0 {
					t.Errorf("unexpected body %s", r.Body)
				}
			} else if got, want := string(normJSON(t, r.Body)), string(normJSON(t, []byte(c.body))); got != want {
				t.Errorf("body\n got %s\nwant %s", got, want)
			}
		})
	}
}

// A start without the acknowledgements is refused before a request is made: the flag is required, and trusted_target is the one that
// every start has to name.
func TestLiveTransferStartNeedsTheAcknowledgements(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) { writeJSONBody(w, 200, `{}`) })
	e := newEnv(t, f)
	if code, _, _ := e.run("live-transfer", "start", "app", "--connection", "4"); code == ExitOK {
		t.Error("a start without --acknowledge was sent")
	}
}

// The help of a start says that a login that is not a superuser of the target also needs target_may_log_password, and the acknowledgements travel as given.
func TestLiveTransferStartNamesTheLogAcknowledgement(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		writeJSONBody(w, 200, `{"transferId":9,"state":"preparing"}`)
	})
	e := newEnv(t, f)
	code, out, errs := e.run("live-transfer", "start", "--help")
	if code != ExitOK || !strings.Contains(out+errs, "target_may_log_password") {
		t.Errorf("%d: %s%s", code, out, errs)
	}
	if code, _, errs := e.run("live-transfer", "start", "app", "--connection", "4", "--acknowledge", "trusted_target,target_may_log_password"); code != ExitOK {
		t.Fatalf("%d %s", code, errs)
	}
	if r := f.last(); !strings.Contains(string(r.Body), `"acknowledge":["trusted_target","target_may_log_password"]`) {
		t.Errorf("%s", r.Body)
	}
}

// G5 of the fourth review: set-sequences answers 200 with ok: false when a sequence failed; the command must then fail.
func TestSetSequencesFailsWhenASequenceFailed(t *testing.T) {
	for body, want := range map[string]int{`{"ok":false,"sequences":[]}`: ExitFailure, `{"ok":true,"sequences":[]}`: ExitOK} {
		f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) { writeJSONBody(w, 200, body) })
		e := newEnv(t, f)
		if code, out, errs := e.run("live-transfer", "set-sequences", "9"); code != want {
			t.Errorf("%s: exit %d, want %d\n%s%s", body, code, want, out, errs)
		}
	}
}

func TestIncomingTransferCommands(t *testing.T) {
	cases := []struct {
		name         string
		args         []string
		method, path string
		body         string
	}{
		{"preview", []string{"live-transfer", "preview-incoming", "app", "--connection", "4", "--source-database", "shop", "--acknowledge", "insert_only:public.log"}, "POST", "/api/v1/live-transfers/incoming/preview",
			`{"databaseName":"app","connectionId":4,"sourceDatabase":"shop","acknowledge":["insert_only:public.log"]}`},
		{"start", []string{"live-transfer", "start-incoming", "app", "--connection", "4", "--preflight-digest", "d1", "--source-publication", "mypub",
			"--tables", `[{"schema":"public","name":"orders","kind":"distributed","distribution":{"column":"id","bucketCount":64}},{"schema":"public","name":"tmp","excluded":true}]`}, "POST", "/api/v1/live-transfers/incoming",
			`{"databaseName":"app","connectionId":4,"tables":[{"schema":"public","name":"orders","kind":"distributed","distribution":{"column":"id","bucketCount":64}},{"schema":"public","name":"tmp","excluded":true}],"sourcePublication":"mypub","preflightDigest":"d1"}`},
		{"report", []string{"live-transfer", "report", "9"}, "GET", "/api/v1/live-transfers/9/report", ""},
		{"pause", []string{"live-transfer", "pause", "9"}, "POST", "/api/v1/live-transfers/9/pause", ""},
		{"resume", []string{"live-transfer", "resume", "9"}, "POST", "/api/v1/live-transfers/9/resume", ""},
		{"cutover acknowledging a key", []string{"live-transfer", "cutover", "9", "--confirm", "the writers of the source are stopped", "--acknowledge", "not_valid_constraints:fk1,not_valid_constraints:fk2", "--acknowledge-ledger-restart"}, "POST", "/api/v1/live-transfers/9/cutover",
			`{"confirm":"the writers of the source are stopped","acknowledge":["not_valid_constraints:fk1","not_valid_constraints:fk2"],"acknowledgeLedgerRestart":true}`},
		{"ledger table in the choice", []string{"live-transfer", "preview-incoming", "app", "--connection", "4", "--tables", `[{"schema":"public","name":"log","ledger":"append_only"}]`}, "POST", "/api/v1/live-transfers/incoming/preview",
			`{"databaseName":"app","connectionId":4,"tables":[{"schema":"public","name":"log","ledger":"append_only"}]}`},
		{"cutover", []string{"live-transfer", "cutover", "9", "--confirm", "the writers of the source are stopped", "--verification", "checksums"}, "POST", "/api/v1/live-transfers/9/cutover",
			`{"confirm":"the writers of the source are stopped","verification":"checksums"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
				writeJSONBody(w, 200, `{"transferId":9,"state":"streaming","tables":[]}`)
			})
			e := newEnv(t, f)
			if code, out, errs := e.run(c.args...); code != ExitOK {
				t.Fatalf("exit %d\n%s%s", code, out, errs)
			}
			r := f.last()
			if r.Method != c.method || r.Path != c.path {
				t.Errorf("%s %s, want %s %s", r.Method, r.Path, c.method, c.path)
			}
			if c.body == "" {
				if len(r.Body) != 0 {
					t.Errorf("unexpected body %s", r.Body)
				}
			} else if got, want := string(normJSON(t, r.Body)), string(normJSON(t, []byte(c.body))); got != want {
				t.Errorf("body\n got %s\nwant %s", got, want)
			}
		})
	}
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) { writeJSONBody(w, 200, `{}`) })
	e := newEnv(t, f)
	if code, _, _ := e.run("live-transfer", "cutover", "9"); code == ExitOK {
		t.Error("a cutover without --confirm was sent")
	}
}
