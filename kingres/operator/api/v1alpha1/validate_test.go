// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package v1alpha1

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func valid() *KingresCluster {
	return &KingresCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "kdb", Namespace: "db"},
		Spec: KingresClusterSpec{
			Servers: 3, PostgresMajor: 18, Version: "0.3.0",
			Resources:     ResourcesSpec{Memory: "8Gi"},
			Storage:       StorageSpec{Size: "100Gi"},
			Replication:   ReplicationSpec{StandbysPerGroup: 1},
			NetworkPolicy: NetworkPolicySpec{Enabled: true},
		},
	}
}

func TestValidSpecHasNoProblem(t *testing.T) {
	if p := valid().Validate(nil); len(p) != 0 {
		t.Fatalf("problems: %v", p)
	}
}

func TestValidateRefusals(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*KingresCluster)
		want string
	}{
		{"no servers", func(c *KingresCluster) { c.Spec.Servers = 0 }, "servers must be"},
		{"too many servers", func(c *KingresCluster) { c.Spec.Servers = 100 }, "servers must be"},
		{"two servers", func(c *KingresCluster) { c.Spec.Servers = 2 }, "acceptTwoServers"},
		{"major 0 (forgotten)", func(c *KingresCluster) { c.Spec.PostgresMajor = 0 }, "18 or 19"},
		{"major 20", func(c *KingresCluster) { c.Spec.PostgresMajor = 20 }, "18 or 19"},
		{"version latest", func(c *KingresCluster) { c.Spec.Version = "latest" }, "not a KingresDB version"},
		{"name too long", func(c *KingresCluster) { c.Name = strings.Repeat("a", 46) }, "63"},
		{"namespace too long", func(c *KingresCluster) { c.Namespace = strings.Repeat("a", 46) }, "63"},
		{"standbys 9", func(c *KingresCluster) { c.Spec.Replication.StandbysPerGroup = 9 }, "standbysPerGroup"},
		{"memory below 1 GiB per instance", func(c *KingresCluster) { c.Spec.Resources.Memory = "1Gi" }, "below"},
		{"memory grows with standbys", func(c *KingresCluster) { c.Spec.Replication.StandbysPerGroup = 3; c.Spec.Resources.Memory = "3Gi" }, "below"},
		{"memory suffix", func(c *KingresCluster) { c.Spec.Resources.Memory = "8GB" }, "suffix"},
		{"storage size", func(c *KingresCluster) { c.Spec.Storage.Size = "" }, "storage.size"},
		{"digest as a tag", func(c *KingresCluster) { c.Spec.Image.Digest = "0.3.0-pg18" }, "digest"},
		{"tls secret without a name", func(c *KingresCluster) { c.Spec.TLS.Mode = "secret" }, "tls.secretName"},
		{"tls cert-manager without an issuer", func(c *KingresCluster) { c.Spec.TLS.Mode = "certManager" }, "issuerRef"},
		{"tls unknown mode", func(c *KingresCluster) { c.Spec.TLS.Mode = "plain" }, "tls.mode"},
		{"ingress incomplete", func(c *KingresCluster) { c.Spec.Services.Console.Ingress.Enabled = true }, "className"},
		{"approval without a digest", func(c *KingresCluster) { c.Spec.Update.Approve.Revision = 1 }, "imageDigest"},
		{"initial.networkRules not a network", func(c *KingresCluster) { c.Spec.Initial.NetworkRules = []NetworkRule{{Source: "all"}} }, "CIDR"},
		{"initial.networkRules the whole internet", func(c *KingresCluster) { c.Spec.Initial.NetworkRules = []NetworkRule{{Source: "0.0.0.0/0"}} }, "too wide"},
		{"initial.networkRules slash 7", func(c *KingresCluster) { c.Spec.Initial.NetworkRules = []NetworkRule{{Source: "10.0.0.0/7"}} }, "at least /8"},
		{"initial.networkRules IPv6 whole", func(c *KingresCluster) { c.Spec.Initial.NetworkRules = []NetworkRule{{Source: "::/0"}} }, "overlaps ::/8"},
		{"initial.networkRules mapped", func(c *KingresCluster) { c.Spec.Initial.NetworkRules = []NetworkRule{{Source: "::ffff:10.0.0.0/104"}} }, "overlaps ::/8"},
		{"initial.networkRules loopback v6", func(c *KingresCluster) { c.Spec.Initial.NetworkRules = []NetworkRule{{Source: "::1/128"}} }, "overlaps ::/8"},
		{"initial.networkRules host bits", func(c *KingresCluster) { c.Spec.Initial.NetworkRules = []NetworkRule{{Source: "10.1.2.3/16"}} }, "host bits"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			kc := valid()
			c.mut(kc)
			p := kc.Validate(nil)
			if len(p) == 0 || !strings.Contains(Summary(p), c.want) {
				t.Errorf("problems %v, want one mentioning %q", p, c.want)
			}
		})
	}
}

func TestIngressRules(t *testing.T) {
	ok := func() *KingresCluster {
		kc := valid()
		kc.Spec.Services.Console.Ingress = IngressSpec{
			Enabled: true, ClassName: "nginx", Preset: "nginx", Host: "h.example.com", TLSSecretName: "t",
			AllowedSourceRanges: []string{"192.0.2.0/24"}, TrustedProxyRanges: []string{"10.0.0.0/8"},
		}
		return kc
	}
	if p := ok().Validate(nil); len(p) != 0 {
		t.Fatalf("a complete Ingress is refused: %v", p)
	}
	for name, mut := range map[string]func(*KingresCluster){
		"no source ranges":    func(c *KingresCluster) { c.Spec.Services.Console.Ingress.AllowedSourceRanges = nil },
		"no trusted proxies":  func(c *KingresCluster) { c.Spec.Services.Console.Ingress.TrustedProxyRanges = nil },
		"every proxy trusted": func(c *KingresCluster) { c.Spec.Services.Console.Ingress.TrustedProxyRanges = []string{"0.0.0.0/0"} },
		"every v6 proxy":      func(c *KingresCluster) { c.Spec.Services.Console.Ingress.TrustedProxyRanges = []string{"::/0"} },
		"a wide v4 proxy":     func(c *KingresCluster) { c.Spec.Services.Console.Ingress.TrustedProxyRanges = []string{"10.0.0.0/7"} },
		"not a CIDR":          func(c *KingresCluster) { c.Spec.Services.Console.Ingress.TrustedProxyRanges = []string{"10.0.0.1"} },
		"not an address": func(c *KingresCluster) {
			c.Spec.Services.Console.Ingress.TrustedProxyRanges = []string{"controller.example.com/16"}
		},
		"a wide v6 proxy":                     func(c *KingresCluster) { c.Spec.Services.Console.Ingress.TrustedProxyRanges = []string{"fd00::/16"} },
		"generic without the acknowledgement": func(c *KingresCluster) { c.Spec.Services.Console.Ingress.Preset = "generic" },
		"no policy":                           func(c *KingresCluster) { c.Spec.NetworkPolicy.Enabled = false },
		"17 proxies":                          func(c *KingresCluster) { c.Spec.Services.Console.Ingress.TrustedProxyRanges = make([]string, 17) },
	} {
		kc := ok()
		mut(kc)
		if p := kc.Validate(nil); len(p) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestImmutability(t *testing.T) {
	old := valid().Spec
	cases := []struct {
		name string
		mut  func(*KingresCluster)
		want string
	}{
		{"major", func(c *KingresCluster) { c.Spec.PostgresMajor = 19 }, "postgresMajor is immutable"},
		{"variant", func(c *KingresCluster) { c.Spec.Image.Variant = "full" }, "image.variant"},
		{"storage lowered", func(c *KingresCluster) { c.Spec.Storage.Size = "50Gi" }, "cannot be lowered"},
		{"two steps down", func(c *KingresCluster) { c.Spec.Servers = 1 }, "more than one"},
	}
	oldWithVariant := old
	oldWithVariant.Image.Variant = "plain"
	for _, c := range cases {
		kc := valid()
		o := old
		if c.name == "variant" {
			o = oldWithVariant
		}
		c.mut(kc)
		p := kc.Validate(&o)
		if len(p) == 0 || !strings.Contains(Summary(p), c.want) {
			t.Errorf("%s: %v, want %q", c.name, p, c.want)
		}
	}
	// A growth of the claim and a drop by one are fine.
	kc := valid()
	kc.Spec.Storage.Size = "200Gi"
	kc.Spec.Servers = 2
	kc.Spec.AcceptTwoServers = true
	o := old
	o.Servers = 3
	if p := kc.Validate(&o); len(p) != 0 {
		t.Errorf("a growth and a drop by one: %v", p)
	}
	// initial and replication are frozen only after the formation.
	kc = valid()
	kc.Spec.Replication.StandbysPerGroup = 2
	if p := kc.Validate(&old); len(p) != 0 {
		t.Errorf("a change before the formation is refused: %v", p)
	}
	kc.Status.Formation.Phase = "Complete"
	if p := kc.Validate(&old); len(p) == 0 || !strings.Contains(Summary(p), "replication") {
		t.Errorf("a change after the formation: %v", p)
	}
}

func TestQuotaMatchesTheChart(t *testing.T) {
	// The same cases as TestMemoryQuota of the chart's tests.
	for _, c := range []struct {
		limit    string
		standbys int32
		want     int64
	}{
		{"8Gi", 1, 2048}, {"16Gi", 2, 2730}, {"2Gi", 0, 1024}, {"2Gi", 1, 512}, {"1Ti", 1, 262144}, {"3000Mi", 1, 750},
	} {
		l, err := MemoryMiB(c.limit)
		if err != nil {
			t.Fatal(err)
		}
		if got := QuotaMiB(l, c.standbys); got != c.want {
			t.Errorf("QuotaMiB(%s, %d) = %d, want %d", c.limit, c.standbys, got, c.want)
		}
	}
}

func TestServerID(t *testing.T) {
	if got := ServerID("kdb", 2, "db"); got != "kdb-2.kingres-hl.db.svc" {
		t.Errorf("%s", got)
	}
}

func TestIngressAnnotationsMayNotWeakenThePreset(t *testing.T) {
	refused := map[string]string{
		"nginx.ingress.kubernetes.io/configuration-snippet":   "snippet",
		"nginx.ingress.kubernetes.io/server-snippet":          "snippet",
		"nginx.ingress.kubernetes.io/auth-snippet":            "snippet",
		"nginx.ingress.kubernetes.io/Some-Snippet-X":          "snippet",
		"example.com/my-snippet":                              "snippet",
		"nginx.ingress.kubernetes.io/proxy-ssl-verify":        "backend",
		"nginx.ingress.kubernetes.io/proxy-ssl-secret":        "backend",
		"nginx.ingress.kubernetes.io/backend-protocol":        "HTTPS",
		"nginx.ingress.kubernetes.io/ssl-passthrough":         "HTTPS",
		"nginx.ingress.kubernetes.io/whitelist-source-range":  "source",
		"nginx.ingress.kubernetes.io/allowlist-source-range":  "source",
		"nginx.ingress.kubernetes.io/affinity":                "affinity",
		"nginx.ingress.kubernetes.io/session-cookie-secure":   "affinity",
		"traefik.ingress.kubernetes.io/router.middlewares":    "middlewares",
		"traefik.ingress.kubernetes.io/service.serversscheme": "scheme",
		"traefik.ingress.kubernetes.io/service.sticky.cookie": "scheme",
	}
	for k := range refused {
		kc := valid()
		kc.Spec.Services.Console.Ingress = IngressSpec{Enabled: true, ClassName: "x", Host: "h", TLSSecretName: "s", AllowedSourceRanges: []string{"192.0.2.0/24"}, TrustedProxyRanges: []string{"10.0.0.0/8"}, Annotations: map[string]string{k: "x"}}
		kc.Spec.NetworkPolicy.Enabled = true
		if p := kc.Validate(nil); len(p) == 0 || !strings.Contains(Summary(p), "refused") {
			t.Errorf("%s: %v", k, p)
		}
	}
	for _, k := range []string{"traefik.ingress.kubernetes.io/service.serverstransport", "external-dns.alpha.kubernetes.io/hostname", "nginx.ingress.kubernetes.io/proxy-body-size", "cert-manager.io/cluster-issuer"} {
		if why := ForbiddenIngressAnnotation(k); why != "" {
			t.Errorf("%s refused: %s", k, why)
		}
	}
}

// initial.networkRules are accepted for a real network, in both address families.
func TestInitialNetworkRulesAccepted(t *testing.T) {
	kc := valid()
	kc.Spec.Initial.NetworkRules = []NetworkRule{{Source: "10.244.0.0/16", Description: "pods"}, {Source: "fd00:10::/48"}, {Source: "10.0.0.0/8"}}
	if p := kc.Validate(nil); len(p) != 0 {
		t.Fatalf("refused: %v", p)
	}
}

// A range of the Ingress with host bits set is not refused (kingresd and nginx mask it); the condition RangesMasked says so.
func TestIngressRangesWithHostBitsAreAcceptedAndReported(t *testing.T) {
	kc := valid()
	kc.Spec.Services.Console.Ingress = IngressSpec{
		Enabled: true, ClassName: "nginx", Preset: "nginx", Host: "h.example.com", TLSSecretName: "t",
		AllowedSourceRanges: []string{"192.0.2.7/24", "198.51.100.7"}, TrustedProxyRanges: []string{"10.42.7.9/16"},
	}
	if p := kc.Validate(nil); len(p) != 0 {
		t.Fatalf("refused: %v", p)
	}
	got := strings.Join(kc.MaskedRanges(), "; ")
	if got != "allowedSourceRanges 192.0.2.7/24: 192.0.2.0/24; trustedProxyRanges 10.42.7.9/16: 10.42.0.0/16" {
		t.Errorf("%q", got)
	}
}
