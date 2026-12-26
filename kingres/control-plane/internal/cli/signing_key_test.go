// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"net/http"
	"strings"
	"testing"
)

// The backup of the keys is advised, not required (design ledger-phase7, 9.2): a rotation without --backup-made runs, the command says so, and the help
// does not call the flag required.
func TestSigningKeyCreateRemindsOfTheBackup(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		writeJSONBody(w, 202, `{"id":8,"kind":"ledger.key.rotate","state":"pending"}`)
	})
	e := newEnv(t, f)
	code, _, errs := e.run("ledger", "signing-key", "create", "--yes", "--overlap-days", "7")
	if code != 0 || !strings.Contains(errs, "back up the key directory") {
		t.Errorf("without --backup-made: exit %d, %q", code, errs)
	}
	if got := string(f.last().Body); strings.Contains(got, "backupMade") {
		t.Errorf("body %s", got)
	}
	code, _, errs = e.run("ledger", "signing-key", "create", "--yes", "--backup-made")
	if code != 0 || strings.Contains(errs, "back up the key directory") {
		t.Errorf("with --backup-made: exit %d, %q", code, errs)
	}
	_, out, errs := e.run("ledger", "signing-key", "create", "--help")
	if text := out + errs; strings.Contains(text, "required for a rotation") || !strings.Contains(text, "never required") {
		t.Errorf("help: %q", text)
	}
}
