// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
)

// memAlerts is the alert table in memory.
type memAlerts struct {
	open map[partsched.OpenAlert]string
	log  []string
}

func newMemAlerts() *memAlerts { return &memAlerts{open: map[partsched.OpenAlert]string{}} }

func (m *memAlerts) Open(_ context.Context, kinds []string) ([]partsched.OpenAlert, error) {
	var out []partsched.OpenAlert
	for k := range m.open {
		for _, x := range kinds {
			if k.Kind == x {
				out = append(out, k)
			}
		}
	}
	return out, nil
}

func (m *memAlerts) Raise(_ context.Context, kind, severity, subject, message string) error {
	if severity != "warning" {
		panic("severity " + severity)
	}
	m.open[partsched.OpenAlert{Kind: kind, Subject: subject}] = message
	m.log = append(m.log, "raise "+kind+" "+subject)
	return nil
}

func (m *memAlerts) Clear(_ context.Context, kind, subject string) error {
	delete(m.open, partsched.OpenAlert{Kind: kind, Subject: subject})
	m.log = append(m.log, "clear "+kind+" "+subject)
	return nil
}

func (m *memAlerts) keys() string {
	var k []string
	for a := range m.open {
		k = append(k, a.Kind+" "+a.Subject)
	}
	sort.Strings(k)
	return strings.Join(k, "\n")
}

func TestNoAlertsForAHealthyCluster(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.install("fx_pure", "1.0")
	al := newMemAlerts()
	if err := c.leader().CheckExtensionAlerts(context.Background(), al); err != nil || len(al.open) != 0 {
		t.Fatalf("%v %v", err, al.keys())
	}
}

func TestExtensionUnmanagedAlert(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.install("stranger", "3.1")
	al := newMemAlerts()
	if err := c.leader().CheckExtensionAlerts(context.Background(), al); err != nil {
		t.Fatal(err)
	}
	if al.keys() != "extensionUnmanaged database:shop|aspect:stranger" && al.keys() != "extensionUnmanaged database:postgres|aspect:stranger\nextensionUnmanaged database:shop|aspect:stranger" {
		t.Fatalf("alerts %q", al.keys())
	}
	// The extension is dropped: the alert is cleared.
	for _, s := range c.cp.states {
		delete(s.Installed, "stranger")
	}
	if err := c.leader().CheckExtensionAlerts(context.Background(), al); err != nil || len(al.open) != 0 {
		t.Fatalf("%v %q", err, al.keys())
	}
	// An extension of KingresDB is never unmanaged.
	c.install("kingres_sketch", "1.0")
	if err := c.leader().CheckExtensionAlerts(context.Background(), al); err != nil || len(al.open) != 0 {
		t.Fatalf("%v %q", err, al.keys())
	}
}

func TestExtensionDiffersAlert(t *testing.T) {
	cases := []struct {
		name  string
		setup func(c *extCluster)
		want  string // part of the message
	}{
		{"versions", func(c *extCluster) {
			c.cp.states["a"].Installed["fx_pure"] = extInstalled{Version: "1.0", Schema: "public"}
			c.cp.states["b"].Installed["fx_pure"] = extInstalled{Version: "9.9", Schema: "public"}
		}, "the versions differ"},
		{"schemas", func(c *extCluster) {
			c.cp.states["a"].Installed["fx_pure"] = extInstalled{Version: "1.0", Schema: "public"}
			c.cp.states["b"].Installed["fx_pure"] = extInstalled{Version: "1.0", Schema: "ext"}
		}, "the schemas differ"},
		{"a server lacks it", func(c *extCluster) {
			c.cp.states["a"].Installed["fx_pure"] = extInstalled{Version: "1.0", Schema: "public"}
		}, "servers without it: b"},
		{"a file differs", func(c *extCluster) {
			c.install("fx_files", "1.0")
			c.cp.states["b"].Digests["$extdir/fx_files/fx_files.so"] = dBad
		}, "files that do not match the registry on: b"},
		{"a file is missing", func(c *extCluster) {
			c.install("fx_files", "1.0")
			c.cp.states["a"].Digests["$extdir/fx_files/fx_files.control"] = ""
		}, "files that do not match the registry on: a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newExtCluster(t, "a", "b")
			tc.setup(c)
			al := newMemAlerts()
			if err := c.leader().CheckExtensionAlerts(context.Background(), al); err != nil {
				t.Fatal(err)
			}
			found := false
			for k, msg := range al.open {
				if k.Kind == AlertExtensionDiffers && strings.Contains(msg, tc.want) {
					found = true
				}
			}
			if !found {
				t.Fatalf("alerts %q", al.keys())
			}
		})
	}
}

func TestPreloadDiffersAlert(t *testing.T) {
	c := newExtCluster(t, "a", "b", "c")
	c.cp.states["c"].PreloadConfigured = []string{"kingres_shard", "kingres_ledger", "kingres_columnar", "pg_stat_statements", "kingres_ldap_password", "fxlib", "fxlib2"}
	al := newMemAlerts()
	if err := c.leader().CheckExtensionAlerts(context.Background(), al); err != nil {
		t.Fatal(err)
	}
	if al.keys() != "preloadDiffers server:c" {
		t.Fatalf("alerts %q", al.keys())
	}
	if msg := al.open[partsched.OpenAlert{Kind: AlertPreloadDiffers, Subject: "server:c"}]; !strings.Contains(msg, "fxlib2") || !strings.Contains(msg, "record") {
		t.Errorf("message %q", msg)
	}
	// The lists agree again: cleared. Raising twice does not repeat the alert.
	if err := c.leader().CheckExtensionAlerts(context.Background(), al); err != nil || len(al.open) != 1 {
		t.Fatalf("%v %q", err, al.keys())
	}
	c.cp.states["c"].PreloadConfigured = c.cp.states["a"].PreloadConfigured
	if err := c.leader().CheckExtensionAlerts(context.Background(), al); err != nil || len(al.open) != 0 {
		t.Fatalf("%v %q", err, al.keys())
	}
}

// A server that cannot be read does not clear what it cannot show: its databases and the preload alerts stay as they are, and a server without a list is
// reported once it is read.
func TestAlertsStayWhileAServerCannotBeRead(t *testing.T) {
	c := newExtCluster(t, "a", "b", "c")
	c.cp.states["c"].PreloadConfigured = []string{"kingres_shard"}
	c.install("stranger", "3.1")
	al := newMemAlerts()
	if err := c.leader().CheckExtensionAlerts(context.Background(), al); err != nil {
		t.Fatal(err)
	}
	before := al.keys()
	if !strings.Contains(before, "preloadDiffers server:c") || !strings.Contains(before, "stranger") {
		t.Fatalf("alerts %q", before)
	}
	// The server with another list goes down, and the stranger is removed from the readable servers: nothing is cleared.
	c.cp.down["c"] = true
	for _, s := range c.cp.states {
		delete(s.Installed, "stranger")
	}
	if err := c.leader().CheckExtensionAlerts(context.Background(), al); err != nil {
		t.Fatal(err)
	}
	if al.keys() != before {
		t.Fatalf("alerts changed while a server was down:\n%s\nwas\n%s", al.keys(), before)
	}
	// It is back: everything that is no longer true is cleared.
	c.cp.down["c"] = false
	c.cp.states["c"].PreloadConfigured = c.cp.states["a"].PreloadConfigured
	if err := c.leader().CheckExtensionAlerts(context.Background(), al); err != nil || len(al.open) != 0 {
		t.Fatalf("%v %q", err, al.keys())
	}
	// A server with no configured list at all is reported: its files could not be read or hold none (C9).
	c.cp.states["b"].PreloadConfigured = nil
	if err := c.leader().CheckExtensionAlerts(context.Background(), al); err != nil || al.keys() != "preloadDiffers server:b" {
		t.Fatalf("%v %q", err, al.keys())
	}
}
