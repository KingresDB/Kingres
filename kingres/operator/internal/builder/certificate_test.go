// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package builder

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
)

// The Certificate of the operator has the chart's values (certmanager.golden.yaml), with
// the same names as a set.
func TestCertificateEqualsTheChart(t *testing.T) {
	raw, err := os.ReadFile(goldenDir + "certmanager.golden.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		if strings.Contains(doc, "\nkind: Certificate\n") {
			if err := yaml.Unmarshal([]byte(doc), &want); err != nil {
				t.Fatal(err)
			}
		}
	}
	if want == nil {
		t.Fatal("no Certificate in the golden")
	}
	kc := cluster(func(kc *v1.KingresCluster) {
		kc.Spec.TLS = v1.TLSSpec{Mode: "certManager", ExtraDNSNames: []string{"db.example.com"},
			IssuerRef: &v1.IssuerRef{Name: "ca-issuer", Kind: "ClusterIssuer", Group: "cert-manager.io"}}
	})
	got := Certificate(kc).Object
	ws, gs := want["spec"].(map[string]any), got["spec"].(map[string]any)
	gn, wn := toStrings(gs["dnsNames"]), toStrings(ws["dnsNames"])
	if !reflect.DeepEqual(gn, wn) {
		t.Errorf("dnsNames\n got %v\nwant %v", gn, wn)
	}
	for _, k := range []string{"secretName", "duration", "renewBefore", "usages", "issuerRef"} {
		if !reflect.DeepEqual(gs[k], ws[k]) {
			t.Errorf("%s: got %v want %v", k, gs[k], ws[k])
		}
	}
	gp, wp := gs["privateKey"].(map[string]any), ws["privateKey"].(map[string]any)
	if gp["algorithm"] != wp["algorithm"] || gp["rotationPolicy"] != wp["rotationPolicy"] || int64(gp["size"].(int64)) != int64(wp["size"].(float64)) {
		t.Errorf("privateKey got %v want %v", gp, wp)
	}
	if got["metadata"].(map[string]any)["name"] != "rel-rest" {
		t.Errorf("name %v", got["metadata"])
	}
}

func toStrings(v any) []string {
	var out []string
	for _, s := range v.([]any) {
		out = append(out, s.(string))
	}
	sortStrings(out)
	return out
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func TestCertificateDefaultsAndNone(t *testing.T) {
	if Certificate(cluster(nil)) != nil {
		t.Errorf("a Certificate without an issuer")
	}
	kc := cluster(func(kc *v1.KingresCluster) {
		kc.Spec.TLS = v1.TLSSpec{Mode: "certManager", IssuerRef: &v1.IssuerRef{Name: "i"}}
	})
	ref := Certificate(kc).Object["spec"].(map[string]any)["issuerRef"].(map[string]any)
	if ref["kind"] != "Issuer" || ref["group"] != "cert-manager.io" {
		t.Errorf("issuerRef %v", ref)
	}
}
