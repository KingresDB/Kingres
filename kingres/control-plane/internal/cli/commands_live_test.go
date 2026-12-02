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
