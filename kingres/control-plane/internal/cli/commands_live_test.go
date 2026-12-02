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
