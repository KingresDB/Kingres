// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package builder

import (
	"strings"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
)

// CABundleName is the Secret that holds the public CA only (key ca.crt): the Ingress
// controller reads it to verify the console Service. It never holds a key.
func CABundleName(kc *v1.KingresCluster) string { return kc.Name + "-ca-bundle" }

// Ingress is the optional console Ingress (K-e, design 10.1), or nil when it is off.
// The operator makes it only after the formation is complete: until then the servers
// are uninitialized with remote setup allowed, and the token-guarded setup calls must
// not be reachable through it. Annotations of a preset are the ones the chart writes;
// the person's own annotations come last and win.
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
		ann["nginx.ingress.kubernetes.io/whitelist-source-range"] = strings.Join(ing.AllowedSourceRanges, ",")
		if ing.VerifyBackend {
			ann["nginx.ingress.kubernetes.io/proxy-ssl-verify"] = "on"
			ann["nginx.ingress.kubernetes.io/proxy-ssl-secret"] = kc.Namespace + "/" + CABundleName(kc)
			ann["nginx.ingress.kubernetes.io/proxy-ssl-name"] = svc + "." + kc.Namespace + ".svc"
		}
	case "traefik":
		// The ServersTransport that verifies the backend is a Traefik object; its name goes
		// into the annotations of the resource.
		ann["traefik.ingress.kubernetes.io/service.serversscheme"] = "https"
		ann["traefik.ingress.kubernetes.io/service.sticky.cookie"] = "true"
		ann["traefik.ingress.kubernetes.io/service.sticky.cookie.secure"] = "true"
	}
	for k, v := range ing.Annotations {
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
