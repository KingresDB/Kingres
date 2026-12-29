// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsettings"
)

// The flags of `cdc set` are the settings of the server, in its order (the host settings are not part of the cluster document): a setting added there and not here fails this test.
func TestCdcFlagsAreTheSettings(t *testing.T) {
	var got, want []string
	kinds := map[string]string{}
	for _, s := range cdcsettings.Table {
		if s.Host {
			continue
		}
		want = append(want, s.Name)
		switch s.Kind {
		case cdcsettings.Bool:
			kinds[s.Name] = "bool"
		case cdcsettings.Int:
			kinds[s.Name] = "int"
		default:
			kinds[s.Name] = "string"
		}
	}
	for _, f := range cdcSettingFlags {
		got = append(got, f.body)
		if strings.ToLower(strings.NewReplacer("-", "", ".", "").Replace(f.name)) != strings.ToLower(strings.ReplaceAll(f.body, ".", "")) {
			t.Errorf("flag --%s does not spell %s", f.name, f.body)
		}
		if kinds[f.body] != f.kind {
			t.Errorf("--%s has kind %s, the setting is %s", f.name, f.kind, kinds[f.body])
		}
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("flags %v, settings %v", got, want)
	}
}

func TestCdcSettingsCommands(t *testing.T) {
	cases := []struct {
		name string
		args []string
		body string
	}{
		{"enable", []string{"cdc", "enable"}, `{"cdc":{"enabled":true}}`},
		{"disable", []string{"cdc", "disable"}, `{"cdc":{"enabled":false}}`},
		{"set", []string{"cdc", "set", "--max-mirrors", "3", "--give-way=false", "--snapshot-chunk-rows", "5000", "--cutover-quiet-seconds", "60"},
			`{"cdc":{"maxMirrors":3,"giveWay":false,"snapshot":{"chunkRows":5000},"cutover":{"quietSeconds":60}}}`},
		{"set paused", []string{"cdc", "set", "--paused"}, `{"cdc":{"paused":true}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t, nil)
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
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		writeJSONBody(w, 200, `{"cdc":{"enabled":true,"maxMirrors":4,"snapshot":{"chunkRows":10000}}}`)
	})
	e := newEnv(t, f)
	code, out, errs := e.run("cdc", "settings")
	if code != ExitOK || !strings.Contains(out, "max mirrors") || !strings.Contains(out, "snapshot chunk rows") {
		t.Errorf("exit %d, the settings are not shown:\n%s%s", code, out, errs)
	}
	if r := f.last(); r.Method != http.MethodGet || r.Path != "/api/v1/settings/cluster" {
		t.Errorf("%s %s", r.Method, r.Path)
	}
}

type cdcCase struct {
	name         string
	args         []string
	stdin        string
	method, path string
	body         string
}

func runCdcCases(t *testing.T, cases []cdcCase, secrets ...string) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
				writeJSONBody(w, 200, `{"items":[],"code":"ok","serverVersion":"16.1","checks":[],"sourceId":1,"mirrorId":2}`)
			})
			e := newEnv(t, f)
			e.stdin = c.stdin
			code, out, errs := e.run(c.args...)
			if code != ExitOK {
				t.Fatalf("exit %d\n%s%s", code, out, errs)
			}
			for _, s := range secrets {
				if strings.Contains(out+errs, s) {
					t.Errorf("a secret is in the output:\n%s%s", out, errs)
				}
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

func TestCdcSourceCommands(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "client.key")
	cert := filepath.Join(dir, "client.crt")
	ca := filepath.Join(dir, "ca.crt")
	for p, v := range map[string]string{key: "KEY-PEM-TEXT\n", cert: "CERT-PEM-TEXT\n", ca: "CA-PEM-TEXT\n"} {
		if err := os.WriteFile(p, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runCdcCases(t, []cdcCase{
		{"list", []string{"cdc", "source", "list"}, "", "GET", "/api/v1/cdc/sources", ""},
		{"show", []string{"cdc", "source", "show", "4"}, "", "GET", "/api/v1/cdc/sources/4", ""},
		{"create", []string{"cdc", "source", "create", "orders", "--kind", "mysql", "--host", "db.example.org", "--port", "3306", "--database", "shop", "--user", "kingres_cdc",
			"--sslmode", "verify-full", "--password-file", "-"}, "s3cret-pw\n", "POST", "/api/v1/cdc/sources",
			`{"name":"orders","kind":"mysql","host":"db.example.org","port":3306,"databaseName":"shop","userName":"kingres_cdc","sslmode":"verify-full","password":"s3cret-pw"}`},
		{"create with certificates", []string{"cdc", "source", "create", "ora", "--kind", "oracle", "--host", "h", "--port", "1521", "--database", "svc", "--user", "u", "--sslmode", "verify-ca",
			"--container", "PDB1", "--client-key-file", key, "--client-certificate-file", cert, "--root-certificate-file", ca}, "", "POST", "/api/v1/cdc/sources",
			`{"name":"ora","kind":"oracle","host":"h","port":1521,"databaseName":"svc","userName":"u","sslmode":"verify-ca","container":"PDB1","clientKey":"KEY-PEM-TEXT\n","clientCertificate":"CERT-PEM-TEXT\n","rootCertificate":"CA-PEM-TEXT\n"}`},
		{"update with the password again", []string{"cdc", "source", "update", "4", "--host", "db2.example.org", "--password-file", "-"}, "new-pw\n", "PUT", "/api/v1/cdc/sources/4",
			`{"host":"db2.example.org","password":"new-pw"}`},
		{"update the sslmode only", []string{"cdc", "source", "update", "4", "--sslmode", "verify-ca"}, "", "PUT", "/api/v1/cdc/sources/4", `{"sslmode":"verify-ca"}`},
		{"delete", []string{"cdc", "source", "delete", "4", "--yes"}, "", "DELETE", "/api/v1/cdc/sources/4", ""},
		{"test", []string{"cdc", "source", "test", "4"}, "", "POST", "/api/v1/cdc/sources/4/test", ""},
	}, "s3cret-pw", "new-pw", "KEY-PEM-TEXT", "CERT-PEM-TEXT")
	// A password is never an argument: the flag names a file.
	e := newEnv(t, newFake(t, nil))
	if code, _, _ := e.run("cdc", "source", "create", "x", "--kind", "postgres", "--host", "h", "--port", "1", "--database", "d", "--user", "u", "--sslmode", "verify-full", "--password", "pw"); code != ExitUsage {
		t.Errorf("a password as an argument: exit %d", code)
	}
	// A delete without --yes and without a terminal is refused before a request.
	f := newFake(t, nil)
	e = newEnv(t, f)
	if code, _, _ := e.run("cdc", "source", "delete", "4"); code == ExitOK || f.count() != 0 {
		t.Errorf("a delete without --yes: exit %d, %d requests", code, f.count())
	}
}

// An environment variable that is set for another command does not rotate the password of the source that an update names; a create still reads it.
func TestCdcSourceUpdateNeverReadsThePasswordFromTheEnvironment(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	e.vars["KINGRES_CDC_PASSWORD"] = "the-password-of-another-source"
	if code, out, errs := e.run("cdc", "source", "update", "4", "--database", "other"); code != ExitOK {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
	if r := f.last(); strings.Contains(string(r.Body), "another-source") || strings.Contains(string(r.Body), "password") {
		t.Errorf("the environment reached the request: %s", r.Body)
	}
	if code, _, errs := e.run("cdc", "source", "create", "x", "--kind", "postgres", "--host", "h", "--port", "1", "--database", "d", "--user", "u", "--sslmode", "verify-full"); code != ExitOK {
		t.Fatalf("create: %d %s", code, errs)
	}
	if r := f.last(); !strings.Contains(string(r.Body), "another-source") {
		t.Errorf("a create no longer reads the variable: %s", r.Body)
	}
}

func TestCdcMirrorCommands(t *testing.T) {
	runCdcCases(t, []cdcCase{
		{"list", []string{"cdc", "mirror", "list"}, "", "GET", "/api/v1/cdc/mirrors", ""},
		{"show", []string{"cdc", "mirror", "show", "2"}, "", "GET", "/api/v1/cdc/mirrors/2", ""},
		{"create", []string{"cdc", "mirror", "create", "shop", "--source", "1", "--database", "app", "--on-truncate", "apply", "--snapshot-mode", "initial",
			"--tables", `[{"sourceSchema":"public","sourceTable":"orders","onTruncate":"block"}]`}, "", "POST", "/api/v1/cdc/mirrors",
			`{"name":"shop","sourceId":1,"databaseName":"app","onTruncate":"apply","snapshotMode":"initial","tables":[{"sourceSchema":"public","sourceTable":"orders","onTruncate":"block"}]}`},
		{"create db2 heartbeat", []string{"cdc", "mirror", "create", "shop", "--source", "1", "--database", "app", "--options", `{"acknowledge":["connector_writes:db2"]}`, "--heartbeat-table", "SRC.KINGRES_HB", "--heartbeat-seconds", "3"}, "", "POST", "/api/v1/cdc/mirrors",
			`{"name":"shop","sourceId":1,"databaseName":"app","options":{"acknowledge":["connector_writes:db2"],"heartbeatTable":"SRC.KINGRES_HB","heartbeatTableSeconds":3}}`},
		{"update heartbeat", []string{"cdc", "mirror", "update", "2", "--heartbeat-table", "SRC.HB2"}, "", "PUT", "/api/v1/cdc/mirrors/2", `{"options":{"heartbeatTable":"SRC.HB2"}}`},
		{"update", []string{"cdc", "mirror", "update", "2", "--name-case", "exact", "--on-blocked-table", "skip"}, "", "PUT", "/api/v1/cdc/mirrors/2", `{"nameCase":"exact","onBlockedTable":"skip"}`},
		{"delete", []string{"cdc", "mirror", "delete", "2", "--yes"}, "", "DELETE", "/api/v1/cdc/mirrors/2", ""},
		{"preflight", []string{"cdc", "mirror", "preflight", "2"}, "", "POST", "/api/v1/cdc/mirrors/2/preflight", ""},
		{"start", []string{"cdc", "mirror", "start", "2", "--preflight-digest", "abc", "--acknowledge", "a_code,b_code"}, "", "POST", "/api/v1/cdc/mirrors/2/start",
			`{"preflightDigest":"abc","acknowledge":["a_code","b_code"]}`},
		{"pause", []string{"cdc", "mirror", "pause", "2"}, "", "POST", "/api/v1/cdc/mirrors/2/pause", ""},
		{"resume", []string{"cdc", "mirror", "resume", "2"}, "", "POST", "/api/v1/cdc/mirrors/2/resume", ""},
		{"stop", []string{"cdc", "mirror", "stop", "2", "--tables", "keep", "--yes"}, "", "POST", "/api/v1/cdc/mirrors/2/stop", `{"tables":"keep","confirm":"stop the mirror"}`},
		{"resnapshot", []string{"cdc", "mirror", "resnapshot", "2", "--table", "public.a,public.b", "--acknowledge", "table_unavailable:public.a,table_unavailable:public.b", "--yes"},
			"", "POST", "/api/v1/cdc/mirrors/2/resnapshot",
			`{"confirm":"copy the tables again","tables":["public.a","public.b"],"acknowledge":["table_unavailable:public.a","table_unavailable:public.b"]}`},
		{"repair-guard", []string{"cdc", "mirror", "repair-guard", "2", "--yes"}, "", "POST", "/api/v1/cdc/mirrors/2/guard/repair", `{"confirm":"repair the guard"}`},
		{"resume-after-restore", []string{"cdc", "mirror", "resume-after-restore", "2"}, "", "POST", "/api/v1/cdc/mirrors/2/resume-after-restore", ""},
		{"release", []string{"cdc", "mirror", "release", "app", "--table", "public.a,public.b", "--yes"}, "", "POST", "/api/v1/cdc/release",
			`{"databaseName":"app","tables":["public.a","public.b"],"confirm":"release the tables"}`},
		{"settings get", []string{"cdc", "mirror", "settings", "get", "2"}, "", "GET", "/api/v1/cdc/mirrors/2", ""},
		{"settings set", []string{"cdc", "mirror", "settings", "set", "2", "--on-truncate", "apply", "--table", "public.a=block", "--table", "public.b=inherit"}, "", "PATCH", "/api/v1/cdc/mirrors/2/settings",
			`{"onTruncate":"apply","tables":[{"schema":"public","table":"a","onTruncate":"block"},{"schema":"public","table":"b","onTruncate":"inherit"}]}`},
	})
}

func TestCdcTableAndObservationCommands(t *testing.T) {
	runCdcCases(t, []cdcCase{
		{"table list", []string{"cdc", "table", "list", "2"}, "", "GET", "/api/v1/cdc/mirrors/2/tables", ""},
		{"table retry", []string{"cdc", "table", "retry", "2", "public", "orders"}, "", "POST", "/api/v1/cdc/mirrors/2/tables/public/orders/retry", ""},
		{"table exclude", []string{"cdc", "table", "exclude", "2", "public", "orders", "--yes"}, "", "POST", "/api/v1/cdc/mirrors/2/tables/public/orders/exclude", ""},
		{"table apply-truncate", []string{"cdc", "table", "apply-truncate", "2", "public", "orders", "--yes"}, "", "POST", "/api/v1/cdc/mirrors/2/tables/public/orders/apply-truncate", ""},
		{"events", []string{"cdc", "events", "2", "--limit", "10", "--cursor", "c1"}, "", "GET", "/api/v1/cdc/mirrors/2/events?cursor=c1&limit=10", ""},
		{"servers", []string{"cdc", "servers"}, "", "GET", "/api/v1/cdc/servers", ""},
		{"driver confirm", []string{"cdc", "driver", "confirm", "2", "--kind", "mysql", "--digest", "sha256:abc"}, "", "POST", "/api/v1/cdc/mirrors/2/drivers/confirm",
			`{"kind":"mysql","digest":"sha256:abc"}`},
	})
}

func TestCdcCutoverAndFinishCommands(t *testing.T) {
	runCdcCases(t, []cdcCase{
		{"plan", []string{"cdc", "cutover", "plan", "2"}, "", "POST", "/api/v1/cdc/mirrors/2/cutover/plan", ""},
		{"run", []string{"cdc", "cutover", "run", "2", "--plan-digest", "d1", "--verification", "keys", "--owner", "app_owner", "--sequence-margin", "5000",
			"--table-verification", `{"public.a":"checksums"}`, "--acknowledge", "x_code", "--yes"}, "", "POST", "/api/v1/cdc/mirrors/2/cutover",
			`{"confirm":"the writers of the source are stopped","planDigest":"d1","verification":"keys","owner":"app_owner","sequenceMargin":5000,"tableVerification":{"public.a":"checksums"},"acknowledge":["x_code"]}`},
		{"cancel", []string{"cdc", "cutover", "cancel", "2", "--yes"}, "", "POST", "/api/v1/cdc/mirrors/2/cutover/cancel", ""},
		{"show", []string{"cdc", "cutover", "show", "2"}, "", "GET", "/api/v1/cdc/mirrors/2/cutover", ""},
		{"finish", []string{"cdc", "finish", "2", "--owner", "app_owner", "--yes"}, "", "POST", "/api/v1/cdc/mirrors/2/finish",
			`{"confirm":"finish the mirror: this cannot be undone","owner":"app_owner"}`},
	})
}

// A command that needs a confirmation sends nothing without --yes (no terminal here), and a missing required flag is refused before a request.
func TestCdcConfirmationsAndRequiredFlags(t *testing.T) {
	refused := [][]string{
		{"cdc", "mirror", "stop", "2", "--tables", "keep"},
		{"cdc", "mirror", "resnapshot", "2"},
		{"cdc", "mirror", "repair-guard", "2"},
		{"cdc", "mirror", "release", "app", "--table", "public.a"},
		{"cdc", "mirror", "delete", "2"},
		{"cdc", "table", "exclude", "2", "public", "a"},
		{"cdc", "table", "apply-truncate", "2", "public", "a"},
		{"cdc", "cutover", "run", "2", "--plan-digest", "d", "--verification", "counts", "--owner", "o"},
		{"cdc", "cutover", "cancel", "2"},
		{"cdc", "finish", "2", "--owner", "o"},
		// required flags
		{"cdc", "mirror", "stop", "2", "--yes"},
		{"cdc", "finish", "2", "--yes"},
		{"cdc", "cutover", "run", "2", "--yes", "--owner", "o"},
		{"cdc", "mirror", "start", "2"},
		{"cdc", "driver", "confirm", "2", "--kind", "mysql"},
		{"cdc", "mirror", "create", "x", "--source", "1"},
		{"cdc", "mirror", "settings", "set", "2", "--table", "public.a=maybe"},
	}
	for _, args := range refused {
		f := newFake(t, nil)
		e := newEnv(t, f)
		if code, _, _ := e.run(args...); code == ExitOK || f.count() != 0 {
			t.Errorf("%v: exit %d, %d requests", args, code, f.count())
		}
	}
}

// A 202 answer is shown as a task, as for the live transfer.
func TestCdcTaskAnswer(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		w.Header().Set("Location", "/api/v1/tasks/5")
		writeJSONBody(w, 202, `{"id":5,"kind":"cdc.preflight","state":"queued","progress":{"percent":0},"subject":{"type":"cdc","id":"2"},"createdBy":"root_admin","updatedAt":"2026-12-12T10:00:00Z"}`)
	})
	e := newEnv(t, f)
	code, out, errs := e.run("cdc", "mirror", "preflight", "2")
	if code != ExitOK || !strings.Contains(out+errs, "cdc.preflight") {
		t.Errorf("exit %d\n%s%s", code, out, errs)
	}
}

func TestCdcMirrorStopAll(t *testing.T) {
	stops := 0
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/cdc/mirrors"):
			writeJSONBody(w, 200, `{"items":[{"mirrorId":1,"state":"streaming"},{"mirrorId":2,"state":"stopped"},{"mirrorId":3,"state":"paused"},{"mirrorId":4,"state":"draft"}]}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
			stops++
			if !strings.Contains(string(body), `"confirm":"stop the mirror"`) || !strings.Contains(string(body), `"tables":"keep"`) {
				t.Errorf("stop body %s", body)
			}
			writeJSONBody(w, 202, `{"id":7,"kind":"cdc.stop","state":"pending"}`)
		case strings.Contains(r.URL.Path, "/tasks/7"):
			writeJSONBody(w, 200, `{"id":7,"kind":"cdc.stop","state":"done","percent":100,"steps":[]}`)
		default:
			writeJSONBody(w, 200, `{}`)
		}
	})
	e := newEnv(t, f)
	// without --yes and without a terminal nothing is stopped
	if code, _, _ := e.run("cdc", "mirror", "stop-all"); code == ExitOK || stops != 0 {
		t.Fatalf("an unconfirmed emergency stop: exit %d, stops %d", code, stops)
	}
	if code, out, errs := e.run("--yes", "cdc", "mirror", "stop-all"); code != ExitOK || stops != 2 || !strings.Contains(out, "mirror 1 stopped") || !strings.Contains(out, "mirror 3 stopped") {
		t.Fatalf("exit %d stops %d\n%s%s", code, stops, out, errs)
	}
}

// "cdc cutover show" prints the column defaults that the cutover will set (issue 121).
func TestCutoverShowPrintsTheColumnDefaults(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		writeJSONBody(w, 200, `{"mirrorId":4,"phase":"plan","plan":{"columnDefaults":[{"table":"app.orders","column":"status","expression":"'new'::text"}],"defaultsPlanned":true,"notCarried":["app.orders: default of column x (f()): no"]}}`)
	})
	e := newEnv(t, f)
	code, out, errs := e.run("cdc", "cutover", "show", "4")
	if code != 0 {
		t.Fatalf("exit %d %q", code, errs)
	}
	for _, want := range []string{"plan.columnDefaults", `"column":"status"`, "default of column x"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}
