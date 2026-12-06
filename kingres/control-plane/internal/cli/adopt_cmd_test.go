// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"net/http"
	"strings"
	"testing"
)

// database adopt-check shows the checks, and ends with the conflict code when the database cannot be adopted, in the text form and with --json.
func TestAdoptCheckEndsWithTheConflictCodeWhenTheDatabaseCannotBeAdopted(t *testing.T) {
	refused := `{"adoptable":false,"checks":[{"code":"shard_extension_present","severity":"refuse","message":"use the import","object":"kingres_shard"},{"code":"size","severity":"info","message":"5 bytes"}],"detected":{"owner":"app","encoding":"UTF8","lcCollate":"C","lcCtype":"C","localeProvider":"libc","durability":"sync","ledger":{"present":false,"version":null,"chainId":null},"extensions":["plpgsql 1.0"],"existsOn":["a"],"missingOn":[]}}`
	ok := strings.Replace(strings.Replace(refused, `"adoptable":false`, `"adoptable":true`, 1), "refuse", "info", 1)
	for _, tc := range []struct {
		name string
		body string
		args []string
		want int
	}{
		{"refused", refused, []string{"database", "adopt-check", "kexp"}, ExitConflict},
		{"refused json", refused, []string{"--json", "database", "adopt-check", "kexp"}, ExitConflict},
		{"adoptable", ok, []string{"database", "adopt-check", "kexp"}, ExitOK},
		{"adoptable json", ok, []string{"--json", "database", "adopt-check", "kexp"}, ExitOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) { writeJSONBody(w, 200, tc.body) })
			e := newEnv(t, f)
			code, out, errs := e.run(tc.args...)
			if code != tc.want {
				t.Fatalf("exit %d, want %d\n%s%s", code, tc.want, out, errs)
			}
			if f.last().Path != "/api/v1/databases/kexp/adoption" {
				t.Errorf("path %q", f.last().Path)
			}
			if !strings.Contains(tc.name, "json") && !strings.Contains(out, "shard_extension_present") {
				t.Errorf("the checks are not shown:\n%s", out)
			}
		})
	}
}
