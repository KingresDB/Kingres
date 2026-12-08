// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package config

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func load(t *testing.T, env map[string]string, args ...string) (Config, error) {
	t.Helper()
	return Load(args, envOf(env), &bytes.Buffer{})
}

func TestPeerAddressRefresh(t *testing.T) {
	// Off outside Kubernetes, 5 s on Kubernetes, and the setting wins.
	cfg, err := load(t, nil)
	if err != nil || cfg.PeerRefreshInterval() != 0 {
		t.Errorf("default: %v %v", cfg.PeerRefreshInterval(), err)
	}
	cfg, err = load(t, map[string]string{"KINGRES_ORCHESTRATOR": "kubernetes"})
	if err != nil || cfg.PeerRefreshInterval() != 5*time.Second {
		t.Errorf("kubernetes: %v %v", cfg.PeerRefreshInterval(), err)
	}
	cfg, err = load(t, map[string]string{"KINGRES_ORCHESTRATOR": "kubernetes", "KINGRES_PEER_ADDRESS_REFRESH": "30s"})
	if err != nil || cfg.PeerRefreshInterval() != 30*time.Second {
		t.Errorf("30s: %v %v", cfg.PeerRefreshInterval(), err)
	}
	// Outside Kubernetes a value switches the loop on, for a person who wants it.
	cfg, err = load(t, map[string]string{"KINGRES_PEER_ADDRESS_REFRESH": "1m"})
	if err != nil || cfg.PeerRefreshInterval() != time.Minute {
		t.Errorf("1m: %v %v", cfg.PeerRefreshInterval(), err)
	}
	for _, bad := range []string{"1s", "4s", "2h", "-5s", "soon"} {
		if _, err := load(t, map[string]string{"KINGRES_PEER_ADDRESS_REFRESH": bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := load(t, nil, "-peer-address-refresh", "10s"); err != nil {
		t.Errorf("the flag: %v", err)
	}
}

func TestTrustedProxies(t *testing.T) {
	k8s := map[string]string{"KINGRES_ORCHESTRATOR": "kubernetes"}
	with := func(v string) map[string]string {
		m := map[string]string{"KINGRES_TRUSTED_PROXIES": v}
		for k, x := range k8s {
			m[k] = x
		}
		return m
	}
	cfg, err := load(t, with("10.42.0.0/16, fd00::/32"))
	if err != nil || len(cfg.TrustedProxies) != 2 || cfg.TrustedProxies[0].String() != "10.42.0.0/16" {
		t.Fatalf("%+v %v", cfg.TrustedProxies, err)
	}
	// A host bits are masked: the network is what counts.
	cfg, err = load(t, with("10.42.7.9/16"))
	if err != nil || cfg.TrustedProxies[0].String() != "10.42.0.0/16" {
		t.Errorf("%+v %v", cfg.TrustedProxies, err)
	}
	// Refused at the start, with a message: never every sender, not more than 16, not a name.
	for name, v := range map[string]string{
		"every v4 sender": "0.0.0.0/0", "every v6 sender": "::/0", "wider than /8": "10.0.0.0/7", "wider than /32 in IPv6": "fd00::/16", "a name": "ingress.example.com", "no mask": "10.0.0.1",
		"seventeen": strings.TrimSuffix(strings.Repeat("10.0.0.0/24,", 17), ","),
	} {
		if _, err := load(t, with(v)); err == nil {
			t.Errorf("%s: %q accepted", name, v)
		}
	}
	// Outside Kubernetes the setting is refused, so that a cluster that is not on Kubernetes
	// can never believe a forwarded header by accident.
	for _, env := range []map[string]string{
		{"KINGRES_TRUSTED_PROXIES": "10.0.0.0/8"},
		{"KINGRES_TRUSTED_PROXIES": "10.0.0.0/8", "KINGRES_ORCHESTRATOR": "none"},
	} {
		_, err := load(t, env)
		if err == nil || !strings.Contains(err.Error(), "kubernetes") {
			t.Errorf("%v: %v", env, err)
		}
	}
	// Empty is off, everywhere.
	if cfg, err := load(t, nil); err != nil || len(cfg.TrustedProxies) != 0 {
		t.Errorf("%v %v", cfg.TrustedProxies, err)
	}
}

func TestCertificateDNSNames(t *testing.T) {
	cfg, err := load(t, map[string]string{"KINGRES_CERTIFICATE_DNS_NAMES": "kdb-client, kdb-client.db.svc.cluster.local,KDB-client.db"})
	if err != nil || len(cfg.CertificateDNSNames) != 3 || cfg.CertificateDNSNames[2] != "kdb-client.db" {
		t.Fatalf("%+v %v", cfg.CertificateDNSNames, err)
	}
	for _, bad := range []string{"bad name", "a_b", "-x", "x,*.y", "a,b,c,d,e,f,g,h,i"} {
		if _, err := load(t, map[string]string{"KINGRES_CERTIFICATE_DNS_NAMES": bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if cfg, err := load(t, nil); err != nil || len(cfg.CertificateDNSNames) != 0 {
		t.Errorf("default: %v %v", cfg.CertificateDNSNames, err)
	}
}

func TestCertificateDNSNamesAreCheckedPerLabelAndNeverAnAddress(t *testing.T) {
	for _, bad := range []string{"a..b", "-a.b", "a-.b", "a.b-", "10.0.0.1", "::1", strings.Repeat("a", 64) + ".x", strings.Repeat("a.", 130) + "a", ".a", "a."} {
		if _, err := load(t, map[string]string{"KINGRES_CERTIFICATE_DNS_NAMES": bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, ok := range []string{"a", "kdb-client.db.svc.cluster.local", strings.Repeat("a", 63) + ".x"} {
		if _, err := load(t, map[string]string{"KINGRES_CERTIFICATE_DNS_NAMES": ok}); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	// the server's own id (any case) is refused where both are known
	if _, err := load(t, map[string]string{"KINGRES_CERTIFICATE_DNS_NAMES": "Kdb-0.kingres-hl.db.svc", "KINGRES_SERVER_HOST": "kdb-0.kingres-hl.db.svc"}); err == nil {
		t.Error("the server's own id accepted")
	}
}
