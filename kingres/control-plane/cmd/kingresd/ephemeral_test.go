// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
)

func procFiles(t *testing.T, rng, reserved string) (string, string) {
	t.Helper()
	d := t.TempDir()
	r, v := filepath.Join(d, "range"), filepath.Join(d, "reserved")
	if rng != "" {
		if err := os.WriteFile(r, []byte(rng), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if reserved != "" {
		if err := os.WriteFile(v, []byte(reserved), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return r, v
}

func TestEphemeralWarning(t *testing.T) {
	spans := []portSpan{{"pg-port", 5432, 5432}, {"the standby ports", 57200, 57298}, {"listen", 8091, 8091}, {"internal-listen", 40001, 40001}}
	r, v := procFiles(t, "32768\t60999\n", "")
	w := ephemeralWarning(r, v, spans)
	for _, want := range []string{"32768-60999", "the standby ports 57200-57298 (99 of its ports)", "internal-listen 40001", "ip_local_reserved_ports"} {
		if !strings.Contains(w, want) {
			t.Errorf("missing %q in %q", want, w)
		}
	}
	if strings.Contains(w, "pg-port") || strings.Contains(w, "listen 8091") {
		t.Errorf("ports below the range are not named: %q", w)
	}
	// Reserved ports are not named; a partly reserved range names what is left.
	r, v = procFiles(t, "32768 60999", "40001,57200-57249")
	w = ephemeralWarning(r, v, spans)
	if strings.Contains(w, "internal-listen") || !strings.Contains(w, "(49 of its ports)") {
		t.Errorf("reserved ports: %q", w)
	}
	// Everything reserved, a range that excludes the ports, an unreadable or odd file: nothing.
	r, v = procFiles(t, "32768 60999", "40001,57200-57298")
	if w := ephemeralWarning(r, v, spans); w != "" {
		t.Errorf("all reserved: %q", w)
	}
	r, v = procFiles(t, "32768 49151", "")
	if w := ephemeralWarning(r, v, spans[:2]); w != "" {
		t.Errorf("a range below the ports: %q", w)
	}
	for _, bad := range []string{"", "garbage", "1 2 3", "9 1"} {
		r, v = procFiles(t, bad, "")
		if w := ephemeralWarning(r, v, spans); w != "" {
			t.Errorf("file %q: %q", bad, w)
		}
	}
}

func TestConfigPortSpans(t *testing.T) {
	cfg := config.Defaults()
	cfg.PGPort, cfg.Listen, cfg.InternalListen = 5432, "0.0.0.0:8091", "0.0.0.0:8092"
	got := configPortSpans(&cfg)
	if len(got) != 4 || got[1].lo != 6432 || got[1].hi != 6930 {
		t.Fatalf("%+v", got)
	}
	cfg.HA.StandbyPortBase, cfg.HA.StandbyPortEnd = 40000, 40009
	if s := configPortSpans(&cfg)[1]; s.lo != 40000 || s.hi != 40009 {
		t.Fatalf("%+v", s)
	}
}
