// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package builder

import (
	"strings"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
)

// CABundleName is the Secret that holds the public CA only (key ca.crt): the Ingress
// controller reads it to verify the console Service. It never holds a key.
func CABundleName(kc *v1.KingresCluster) string { return kc.Name + "-ca-bundle" }

// Ingress is the optional console Ingress (K-e, design 10.1), or nil when it is off.
// The operator makes it only after the formation is complete: until then the servers
// are uninitialized with remote setup allowed, and the token-guarded setup calls must
// not be reachable through it. Annotations of a preset are the ones the chart writes;
// the person's own annotations are added and never override the preset (Validate refuses a key of the preset first).
func Ingress(kc *v1.KingresCluster) *networkingv1.Ingress {
	ing := kc.Spec.Services.Console.Ingress
	if !ing.Enabled {
		return nil
	}
	ann := map[string]string{}
	svc := kc.Name + "-console"
	switch ing.Preset {
	case "nginx":
		ann["nginx.ingress.kubernetes.io/backend-protocol"] = "HTTPS"
		ann["nginx.ingress.kubernetes.io/affinity"] = "cookie"
		ann["nginx.ingress.kubernetes.io/session-cookie-secure"] = "true"
		ann["nginx.ingress.kubernetes.io/session-cookie-samesite"] = "Strict"
		ann["nginx.ingress.kubernetes.io/whitelist-source-range"] = strings.Join(v1.MaskedRangeList(ing.AllowedSourceRanges), ",")
		if ing.VerifyBackend {
			ann["nginx.ingress.kubernetes.io/proxy-ssl-verify"] = "on"
			ann["nginx.ingress.kubernetes.io/proxy-ssl-secret"] = kc.Namespace + "/" + CABundleName(kc)
			ann["nginx.ingress.kubernetes.io/proxy-ssl-name"] = svc + "." + kc.Namespace + ".svc"
		}
	case "traefik":
		// The restriction of the source is a Middleware that the operator makes (Middleware).
		ann["traefik.ingress.kubernetes.io/router.middlewares"] = kc.Namespace + "-" + MiddlewareName(kc) + "@kubernetescrd"
		// Nothing else here: Traefik reads the scheme of the backend, the sticky cookie and the servers
		// transport from the SERVICE (ConsoleService), not from the Ingress (found on k3d).
	}
	for k, v := range ing.Annotations {
		if strings.HasPrefix(k, TraefikServicePrefix) {
			continue // the annotations of the Service go to the Service
		}
		if _, preset := ann[k]; preset {
			continue // the preset wins (Validate refuses such a key; this is the second line)
		}
		ann[k] = v
	}
	paths := ing.Paths
	if len(paths) == 0 {
		paths = []v1.IngressPath{{Path: "/", PathType: "Prefix"}}
	}
	var rules []networkingv1.HTTPIngressPath
	for _, p := range paths {
		pt := networkingv1.PathType(p.PathType)
		if p.PathType == "" {
			pt = networkingv1.PathTypePrefix
		}
		rules = append(rules, networkingv1.HTTPIngressPath{
			Path: p.Path, PathType: &pt,
			Backend: networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{
				Name: svc, Port: networkingv1.ServiceBackendPort{Name: "rest"},
			}},
		})
	}
	out := &networkingv1.Ingress{
		TypeMeta:   metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "Ingress"},
		ObjectMeta: metav1.ObjectMeta{Name: svc, Namespace: kc.Namespace, Labels: Labels(kc.Name), Annotations: ann},
		Spec: networkingv1.IngressSpec{
			TLS:   []networkingv1.IngressTLS{{Hosts: []string{ing.Host}, SecretName: ing.TLSSecretName}},
			Rules: []networkingv1.IngressRule{{Host: ing.Host, IngressRuleValue: networkingv1.IngressRuleValue{HTTP: &networkingv1.HTTPIngressRuleValue{Paths: rules}}}},
		},
	}
	if ing.ClassName != "" {
		c := ing.ClassName
		out.Spec.IngressClassName = &c
	}
	return out
}

// TraefikServicePrefix is the prefix of the annotations that Traefik reads from a Service.
const TraefikServicePrefix = "traefik.ingress.kubernetes.io/service."

// consoleServiceAnnotations are the annotations of the console Service that an Ingress controller
// needs: for Traefik the scheme of the backend (HTTPS), the sticky cookie and, from the annotations of
// the resource that start with TraefikServicePrefix, the servers transport. Nil for any other preset.
func consoleServiceAnnotations(kc *v1.KingresCluster) map[string]string {
	ing := kc.Spec.Services.Console.Ingress
	if !ing.Enabled || ing.Preset != "traefik" {
		return nil
	}
	ann := map[string]string{
		TraefikServicePrefix + "serversscheme":        "https",
		TraefikServicePrefix + "sticky.cookie":        "true",
		TraefikServicePrefix + "sticky.cookie.secure": "true",
	}
	for k, v := range ing.Annotations {
		if strings.HasPrefix(k, TraefikServicePrefix) {
			ann[k] = v
		}
	}
	return ann
}

// MiddlewareName is the name of the Traefik Middleware that restricts the source of the console Ingress.
func MiddlewareName(kc *v1.KingresCluster) string { return kc.Name + "-console-allow" }

// Middleware is the ipAllowList of the preset traefik, made from allowedSourceRanges (Traefik has no
// annotation for a source range), or nil for any other preset. It is unstructured so that the module has
// no dependency on Traefik. The Ingress is not made while it cannot be (see ensureIngress).
func Middleware(kc *v1.KingresCluster) *unstructured.Unstructured {
	ing := kc.Spec.Services.Console.Ingress
	if !ing.Enabled || ing.Preset != "traefik" {
		return nil
	}
	ranges := make([]any, 0, len(ing.AllowedSourceRanges))
	for _, r := range v1.MaskedRangeList(ing.AllowedSourceRanges) {
		ranges = append(ranges, r)
	}
	l := map[string]any{}
	for k, v := range Labels(kc.Name) {
		l[k] = v
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "traefik.io/v1alpha1",
		"kind":       "Middleware",
		"metadata":   map[string]any{"name": MiddlewareName(kc), "namespace": kc.Namespace, "labels": l},
		"spec":       map[string]any{"ipAllowList": map[string]any{"sourceRange": ranges}},
	}}
}
