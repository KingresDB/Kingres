// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package builder

import (
	"os"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"sigs.k8s.io/yaml"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
)

// ingressFromGolden is the Ingress that the chart renders for a set of values, without
// the hook annotations (the operator makes it after the formation by its own order).
func ingressFromGolden(t *testing.T, file string) *networkingv1.Ingress {
	t.Helper()
	raw, err := os.ReadFile(goldenDir + file)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		if !strings.Contains(doc, "\nkind: Ingress\n") {
			continue
		}
		var ing networkingv1.Ingress
		if err := yaml.Unmarshal([]byte(doc), &ing); err != nil {
			t.Fatal(err)
		}
		for k := range ing.Annotations {
			if strings.HasPrefix(k, "helm.sh/") {
				delete(ing.Annotations, k)
			}
		}
		return &ing
	}
	t.Fatalf("no Ingress in %s", file)
	return nil
}

func ingressCluster(preset string, ann map[string]string) *v1.KingresCluster {
	return cluster(func(kc *v1.KingresCluster) {
		kc.Spec.Services.Console.Ingress = v1.IngressSpec{
			Enabled: true, ClassName: preset, Host: "kingres.example.com", TLSSecretName: "kingres-ingress-tls",
			Preset: preset, VerifyBackend: true, SourceRangesEnforcedExternally: true, AllowedSourceRanges: []string{"192.0.2.0/24"},
			TrustedProxyRanges: []string{"10.42.0.0/16"}, Annotations: ann,
			Paths: []v1.IngressPath{{Path: "/", PathType: "Prefix"}},
		}
	})
}

func TestIngressEqualsTheChartForNginx(t *testing.T) {
	kc := ingressCluster("nginx", nil)
	got := Ingress(kc)
	want := ingressFromGolden(t, "ingress-nginx.golden.yaml")
	// The chart is given the name of the CA Secret by its values; the operator names its own.
	want.Annotations["nginx.ingress.kubernetes.io/proxy-ssl-secret"] = "db/" + CABundleName(kc)
	if got.Name != want.Name || got.Namespace != want.Namespace {
		t.Errorf("name %s/%s, chart %s/%s", got.Namespace, got.Name, want.Namespace, want.Name)
	}
	if !reflect.DeepEqual(got.Annotations, want.Annotations) {
		t.Errorf("annotations\n got %v\nwant %v", got.Annotations, want.Annotations)
	}
	if !reflect.DeepEqual(got.Spec, want.Spec) {
		t.Errorf("spec\n got %+v\nwant %+v", got.Spec, want.Spec)
	}
}

func serviceFromGolden(t *testing.T, file, name string) *corev1.Service {
	t.Helper()
	raw, err := os.ReadFile(goldenDir + file)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		if !strings.Contains(doc, "\nkind: Service\n") || !strings.Contains(doc, "\n  name: "+name+"\n") {
			continue
		}
		var s corev1.Service
		if err := yaml.Unmarshal([]byte(doc), &s); err != nil {
			t.Fatal(err)
		}
		return &s
	}
	t.Fatalf("no Service %s in %s", name, file)
	return nil
}

// Traefik reads the scheme of the backend, the sticky cookie and the servers transport from the
// SERVICE and the middlewares from the Ingress (found on k3d: with the first three on the Ingress
// Traefik spoke plain HTTP to the pods). Both equal the chart.
func TestIngressAndServiceEqualTheChartForTraefik(t *testing.T) {
	kc := ingressCluster("traefik", map[string]string{
		"traefik.ingress.kubernetes.io/service.serverstransport": "kingres-kingres@kubernetescrd",
	})
	got := Ingress(kc)
	want := ingressFromGolden(t, "ingress-traefik.golden.yaml")
	if !reflect.DeepEqual(got.Annotations, want.Annotations) {
		t.Errorf("ingress annotations\n got %v\nwant %v", got.Annotations, want.Annotations)
	}
	if !reflect.DeepEqual(got.Spec, want.Spec) {
		t.Errorf("ingress spec\n got %+v\nwant %+v", got.Spec, want.Spec)
	}
	svc := ConsoleService(kc)
	ws := serviceFromGolden(t, "ingress-traefik.golden.yaml", "rel-console")
	if !reflect.DeepEqual(svc.Annotations, ws.Annotations) {
		t.Errorf("service annotations\n got %v\nwant %v", svc.Annotations, ws.Annotations)
	}
	for k := range got.Annotations {
		if strings.HasPrefix(k, TraefikServicePrefix) {
			t.Errorf("the Ingress carries %s, which Traefik reads from the Service", k)
		}
	}
	// The Middleware (ipAllowList) equals the chart's.
	mw := Middleware(kc)
	raw, err := os.ReadFile(goldenDir + "ingress-traefik.golden.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var wantMW map[string]any
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		if strings.Contains(doc, "\nkind: Middleware\n") {
			if err := yaml.Unmarshal([]byte(doc), &wantMW); err != nil {
				t.Fatal(err)
			}
		}
	}
	if mw == nil || wantMW == nil || !reflect.DeepEqual(mw.Object["spec"], wantMW["spec"]) || mw.GetName() != "rel-console-allow" {
		t.Errorf("middleware %v, chart %v", mw, wantMW)
	}
	if Middleware(ingressCluster("nginx", nil)) != nil {
		t.Errorf("a Middleware for the nginx preset")
	}
	if len(ConsoleService(ingressCluster("nginx", nil)).Annotations) != 0 {
		t.Errorf("the nginx preset puts annotations on the Service")
	}
}

func TestIngressOffAndGenericAndOverride(t *testing.T) {
	if Ingress(cluster(nil)) != nil {
		t.Errorf("an Ingress without ingress.enabled")
	}
	g := Ingress(ingressCluster("generic", nil))
	if len(g.Annotations) != 0 {
		t.Errorf("the generic preset adds %v", g.Annotations)
	}
	o := Ingress(ingressCluster("nginx", map[string]string{"nginx.ingress.kubernetes.io/affinity": "none"}))
	if o.Annotations["nginx.ingress.kubernetes.io/affinity"] != "cookie" {
		t.Errorf("a person's annotation overrode the preset")
	}
	kc := ingressCluster("generic", nil)
	kc.Spec.Services.Console.Ingress.Paths = nil
	p := Ingress(kc).Spec.Rules[0].HTTP.Paths
	if len(p) != 1 || p[0].Path != "/" || *p[0].PathType != networkingv1.PathTypePrefix {
		t.Errorf("paths %+v", p)
	}
}

// A range with host bits set is passed on as its network (kingresd and nginx mask it anyway; the chart does the same).
func TestIngressPassesOnTheMaskedNetworks(t *testing.T) {
	kc := ingressCluster("nginx", nil)
	kc.Spec.Services.Console.Ingress.AllowedSourceRanges = []string{"192.0.2.7/24", "198.51.100.7"}
	if got := Ingress(kc).Annotations["nginx.ingress.kubernetes.io/whitelist-source-range"]; got != "192.0.2.0/24,198.51.100.7" {
		t.Errorf("whitelist-source-range %q", got)
	}
	kc = ingressCluster("traefik", nil)
	kc.Spec.Services.Console.Ingress.AllowedSourceRanges = []string{"192.0.2.7/24"}
	mw := Middleware(kc)
	if mw == nil || !strings.Contains(strings.TrimSpace(toYAML(t, mw.Object)), "192.0.2.0/24") || strings.Contains(toYAML(t, mw.Object), "192.0.2.7") {
		t.Errorf("the Middleware does not carry the masked network: %v", mw)
	}
	if got := v1.MaskedRangeList([]string{"10.42.7.9/16", "fd00:1::9/48", "FD00:1::9/48", "10.0.0.0/8", "x"}); strings.Join(got, ",") != "10.42.0.0/16,fd00:1::/48,fd00:1::/48,10.0.0.0/8,x" {
		t.Errorf("%v", got)
	}
}

func toYAML(t *testing.T, o any) string {
	t.Helper()
	b, err := yaml.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
