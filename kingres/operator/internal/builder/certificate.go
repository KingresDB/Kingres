// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package builder

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/tlsca"
)

// CertificateName is the name of the cert-manager Certificate of the REST port.
func CertificateName(kc *v1.KingresCluster) string { return kc.Name + "-rest" }

// Certificate is the cert-manager Certificate of tls.mode certManager (design 8.3):
// one certificate for the cluster, not one per pod, written into the Secret that the
// pods mount. The operator does not need cert-manager's Go types: it writes an
// unstructured object, so that the module depends on nothing of cert-manager. The
// values are the chart's.
func Certificate(kc *v1.KingresCluster) *unstructured.Unstructured {
	ref := kc.Spec.TLS.IssuerRef
	if ref == nil {
		return nil
	}
	kind, group := ref.Kind, ref.Group
	if kind == "" {
		kind = "Issuer"
	}
	if group == "" {
		group = "cert-manager.io"
	}
	names := make([]any, 0, 8)
	for _, n := range tlsca.Names(kc.Name, kc.Namespace, HeadlessName, kc.Spec.TLS.ExtraDNSNames) {
		names = append(names, n)
	}
	l := map[string]any{}
	for k, v := range Labels(kc.Name) {
		l[k] = v
	}
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cert-manager.io/v1",
		"kind":       "Certificate",
		"metadata":   map[string]any{"name": CertificateName(kc), "namespace": kc.Namespace, "labels": l},
		"spec": map[string]any{
			"secretName":  kc.Name + "-rest-tls",
			"duration":    "17520h",
			"renewBefore": "5840h",
			"privateKey":  map[string]any{"algorithm": "ECDSA", "size": int64(256), "rotationPolicy": "Always"},
			"usages":      []any{"server auth"},
			"dnsNames":    names,
			"issuerRef":   map[string]any{"group": group, "kind": kind, "name": ref.Name},
		},
	}}
	return u
}
