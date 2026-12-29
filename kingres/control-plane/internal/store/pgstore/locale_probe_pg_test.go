// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// The list of locales is probed on every server after every start, and a missing one is normal there (en_US is an alias in pg_collation): the probe finds it out
// without an error line in the log of PostgreSQL.
func TestIntegrationLocaleProbeLeavesNoErrorInTheLog(t *testing.T) {
	s := newTestStore(t)
	p, err := s.pool(ctx(t), "")
	if err != nil {
		t.Fatal(err)
	}
	const missing = "zz_ZZ.kingresprobe"
	in := []api.CollationOption{{Name: "C"}, {Name: missing}, {Name: "it's $probe$ %L"}, {Name: "POSIX"}}
	out, err := s.usableLibcLocales(ctx(t), p, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out[0].Name != "C" || out[1].Name != "POSIX" {
		t.Errorf("usable locales: %+v", out)
	}
	var dir, logDir string
	var collector bool
	if err := p.QueryRow(ctx(t), `SELECT current_setting('data_directory'), current_setting('log_directory'), current_setting('logging_collector')::bool`).Scan(&dir, &logDir, &collector); err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(logDir) {
		logDir = filepath.Join(dir, logDir)
	}
	// a line that must be in the log, so that an empty or a wrong file does not pass
	if _, err := p.Exec(ctx(t), `SELECT 'kingres probe marker'::int`); err == nil {
		t.Fatal("the marker statement worked")
	}
	var text strings.Builder
	for _, pat := range []string{filepath.Join(logDir, "*"), filepath.Join(filepath.Dir(dir), "*.log"), filepath.Join(dir, "*.log")} {
		files, _ := filepath.Glob(pat)
		for _, f := range files {
			b, _ := os.ReadFile(f)
			text.Write(b)
		}
	}
	if !strings.Contains(text.String(), "kingres probe marker") {
		t.Fatalf("the log of the instance was not found (collector %v, %s, %s)", collector, dir, logDir)
	}
	if strings.Contains(text.String(), missing) {
		t.Error("the probe of a missing locale wrote an error to the log")
	}
}
