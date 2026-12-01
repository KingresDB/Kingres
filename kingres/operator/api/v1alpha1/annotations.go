// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package v1alpha1

import "strings"

// ForbiddenIngressAnnotation says why a user annotation may not be put on the console Ingress, or
// returns "". The preset is the security of the Ingress (HTTPS to the pod, the check of the backend, the
// affinity, the restriction of the source): what the preset sets is never overridden, a snippet of
// configuration of a controller is never accepted (it runs in the controller with its rights), and
// nothing may weaken the check of the backend or touch the restriction of the source. Used by Validate
// and, in the same words, by the CEL rule of the CRD and by the chart.
func ForbiddenIngressAnnotation(key string) string {
	k := strings.ToLower(key)
	if strings.Contains(k, "snippet") {
		return "a snippet of configuration of the controller is not accepted"
	}
	const nginx = "nginx.ingress.kubernetes.io/"
	if rest, ok := strings.CutPrefix(k, nginx); ok {
		switch {
		case strings.HasPrefix(rest, "proxy-ssl-"):
			return "the check of the backend is the preset's (proxy-ssl-*)"
		case rest == "backend-protocol", rest == "ssl-passthrough":
			return "the HTTPS to the pods is the preset's"
		case rest == "affinity", strings.HasPrefix(rest, "session-cookie-"), strings.HasPrefix(rest, "affinity-"):
			return "the affinity is the preset's"
		case rest == "whitelist-source-range", rest == "allowlist-source-range":
			return "the restriction of the source is allowedSourceRanges"
		case rest == "ssl-redirect", rest == "force-ssl-redirect":
			return "the redirect to HTTPS is the preset's: the console is never served over plain HTTP"
		}
	}
	const traefik = "traefik.ingress.kubernetes.io/"
	if rest, ok := strings.CutPrefix(k, traefik); ok {
		switch {
		case rest == "router.middlewares":
			return "the middlewares (the restriction of the source) are the preset's"
		case rest == "router.entrypoints", rest == "router.tls", strings.HasPrefix(rest, "router.tls."):
			return "the entry points and the TLS of the router are the preset's: the console is never served over plain HTTP"
		case strings.HasPrefix(rest, "service.") && rest != "service.serverstransport":
			return "the scheme and the cookie of the backend are the preset's (only service.serverstransport may be given)"
		}
	}
	return ""
}
