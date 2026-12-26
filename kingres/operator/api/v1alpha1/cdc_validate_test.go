// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package v1alpha1

import (
	"strings"
	"testing"
)

const testDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

func cdcValid() *KingresCluster {
	kc := valid()
	kc.Spec.Resources.Memory = "8Gi"
	kc.Spec.Cdc = CdcSpec{Enabled: true, Runner: CdcRunnerSpec{Digest: testDigest}}
	kc.Spec.Update.Approve.RunnerImageDigest = testDigest
	return kc
}

func TestCdcValidSpec(t *testing.T) {
	if p := cdcValid().Validate(nil); len(p) != 0 {
		t.Fatalf("problems: %v", p)
	}
}

func TestCdcRefusals(t *testing.T) {
	sha := strings.Repeat("a", 64)
	drv := func(kind, url, auth string) CdcDriverSpec {
		return CdcDriverSpec{Kind: kind, URL: url, SHA256: sha, AuthSecret: auth}
	}
	cases := []struct {
		name string
		mut  func(*CdcSpec)
		want string
	}{
		{"a driver over http", func(c *CdcSpec) { c.Drivers = []CdcDriverSpec{drv("mysql", "http://m.example.com/a.jar", "")} }, "https"},
		{"a login in the url", func(c *CdcSpec) { c.Drivers = []CdcDriverSpec{drv("mysql", "https://u:p@m.example.com/a.jar", "")} }, "login"},
		{"not a jar", func(c *CdcSpec) { c.Drivers = []CdcDriverSpec{drv("mysql", "https://m.example.com/a.zip", "")} }, ".jar"},
		{"unknown kind", func(c *CdcSpec) { c.Drivers = []CdcDriverSpec{drv("sqlite", "https://m.example.com/a.jar", "")} }, "oracle, db2 or mysql"},
		{"a short sha", func(c *CdcSpec) {
			c.Drivers = []CdcDriverSpec{{Kind: "mysql", URL: "https://m.example.com/a.jar", SHA256: "abc"}}
		}, "sha256"},
		{"the same file twice", func(c *CdcSpec) {
			c.Drivers = []CdcDriverSpec{drv("mysql", "https://m.example.com/a.jar", ""), drv("mysql", "https://n.example.com/a.jar", "")}
		}, "more than one entry"},
		{"two logins for one kind", func(c *CdcSpec) {
			c.Drivers = []CdcDriverSpec{drv("mysql", "https://m.example.com/a.jar", "s1"), drv("mysql", "https://m.example.com/b.jar", "s2")}
		}, "two different authSecrets"},
		{"seven drivers", func(c *CdcSpec) {
			for i := 0; i < 7; i++ {
				c.Drivers = append(c.Drivers, drv("mysql", "https://m.example.com/"+string(rune('a'+i))+".jar", ""))
			}
		}, "more than 6"},
		{"egress too wide", func(c *CdcSpec) { c.Egress.Allow = []CdcEgressAllow{{CIDR: "10.0.0.0/7", Ports: []int32{5432}}} }, "wider than /8"},
		{"egress without ports", func(c *CdcSpec) { c.Egress.Allow = []CdcEgressAllow{{CIDR: "10.0.0.0/24"}} }, "ports"},
		{"state too small", func(c *CdcSpec) { c.Runner.StateSize = "100Mi" }, "below 256"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			kc := cdcValid()
			c.mut(&kc.Spec.Cdc)
			p := kc.Validate(nil)
			if len(p) == 0 || !strings.Contains(Summary(p), c.want) {
				t.Errorf("problems %v, want one mentioning %q", p, c.want)
			}
		})
	}
	// A finished approval without the runner digest does not make the resource invalid (review M5); only the pending update is blocked, by the operator.
	t.Run("an old approval without a runner digest", func(t *testing.T) {
		kc := cdcValid()
		kc.Spec.Update.Approve.Revision = 1
		kc.Spec.Update.Approve.ImageDigest = testDigest
		kc.Spec.Update.Approve.RunnerImageDigest = ""
		if p := kc.Validate(nil); len(p) != 0 {
			t.Errorf("problems %v", p)
		}
	})
}

// cdc.egress.restrict is part of the NetworkPolicy: without networkPolicy.enabled it would do nothing, so it is refused (review L1).
func TestEgressRestrictNeedsTheNetworkPolicy(t *testing.T) {
	kc := cdcValid()
	kc.Spec.Cdc.Egress.Restrict = true
	kc.Spec.NetworkPolicy.Enabled = false
	if p := kc.Validate(nil); len(p) == 0 || !strings.Contains(Summary(p), "networkPolicy.enabled") {
		t.Errorf("problems %v", p)
	}
	kc.Spec.NetworkPolicy.Enabled = true
	if p := kc.Validate(nil); len(p) != 0 {
		t.Errorf("problems %v", p)
	}
}
