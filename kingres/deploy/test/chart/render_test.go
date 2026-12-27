// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package chart tests the Helm chart kingres-cluster without a cluster: it
// renders the chart with `helm template` for several sets of values and checks
// the manifests, and it checks that the chart refuses what the design says it
// must refuse. The cluster tests (kind, k3d) are a later step.
//
// Run it with run.sh, which finds helm and the schemas; the tests need `helm`
// (the pinned one of TOOLS.md) on KINGRES_HELM or on the PATH, and `sh` and
// `sha256sum` for the test of the setup token script.
package chart

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

var update = flag.Bool("update", false, "rewrite the golden files")

const (
	chartDir  = "../../helm/kingres-cluster"
	valuesDir = "values"
	goldenDir = "golden"
	namespace = "db"
	release   = "rel"
)

// A Doc is one rendered Kubernetes object.
type Doc = map[string]any

func helmBin(t testing.TB) string {
	t.Helper()
	if p := os.Getenv("KINGRES_HELM"); p != "" {
		return p
	}
	p, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not installed (set KINGRES_HELM to the pinned helm of TOOLS.md)")
	}
	return p
}

// render runs helm template and returns the raw output and a refusal.
func render(t testing.TB, valuesFile string, extra ...string) (string, error) {
	t.Helper()
	args := []string{"template", release, chartDir, "-n", namespace, "--api-versions", "traefik.io/v1alpha1"}
	if valuesFile != "" {
		args = append(args, "-f", filepath.Join(valuesDir, valuesFile))
	}
	args = append(args, extra...)
	cmd := exec.Command(helmBin(t), args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%v: %s", err, errb.String())
	}
	return out.String(), nil
}

func mustRender(t testing.TB, valuesFile string, extra ...string) []Doc {
	t.Helper()
	out, err := render(t, valuesFile, extra...)
	if err != nil {
		t.Fatalf("helm template %s %v: %v", valuesFile, extra, err)
	}
	return parse(t, out)
}

func parse(t testing.TB, out string) []Doc {
	t.Helper()
	dec := yaml.NewDecoder(strings.NewReader(out))
	var docs []Doc
	for {
		var d Doc
		err := dec.Decode(&d)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("parsing helm output: %v", err)
		}
		if d != nil {
			docs = append(docs, d)
		}
	}
	return docs
}

// at walks a path of map keys and slice indexes; it returns nil when missing.
func at(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok {
				return nil
			}
			v = m[k]
		case int:
			s, ok := v.([]any)
			if !ok || k >= len(s) {
				return nil
			}
			v = s[k]
		}
	}
	return v
}

func str(v any, path ...any) string {
	s, _ := at(v, path...).(string)
	return s
}

func kind(d Doc) string { return str(d, "kind") }

func find(docs []Doc, k string) []Doc {
	var r []Doc
	for _, d := range docs {
		if kind(d) == k {
			r = append(r, d)
		}
	}
	return r
}

func one(t testing.TB, docs []Doc, k string) Doc {
	t.Helper()
	r := find(docs, k)
	if len(r) != 1 {
		t.Fatalf("want one %s, have %d", k, len(r))
	}
	return r[0]
}

// valueSets lists the value files of the tests.
func valueSets(t testing.TB) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(valuesDir, "*.yaml"))
	if err != nil || len(m) == 0 {
		t.Fatalf("no value sets: %v", err)
	}
	var names []string
	for _, f := range m {
		names = append(names, filepath.Base(f))
	}
	return names
}

// podSpecs returns the pod specs of the StatefulSet and of the Job.
func podSpecs(docs []Doc) map[string]any {
	r := map[string]any{}
	for _, d := range docs {
		switch kind(d) {
		case "StatefulSet", "Job":
			r[kind(d)] = at(d, "spec", "template", "spec")
		}
	}
	return r
}

func containers(spec any) []any {
	var all []any
	for _, key := range []string{"initContainers", "containers"} {
		if s, ok := at(spec, key).([]any); ok {
			all = append(all, s...)
		}
	}
	return all
}

// ---------------------------------------------------------------------------

// The chart renders for every set of values, and the goldens are up to date.
func TestGolden(t *testing.T) {
	for _, name := range valueSets(t) {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, name)
			if err != nil {
				t.Fatal(err)
			}
			g := filepath.Join(goldenDir, strings.TrimSuffix(name, ".yaml")+".golden.yaml")
			if *update {
				if err := os.MkdirAll(goldenDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(g, []byte(out), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(g)
			if err != nil {
				t.Fatalf("%v (run with -update to make it)", err)
			}
			if string(want) != out {
				t.Errorf("the rendering of %s differs from %s; run the tests with -update, then read the diff", name, g)
			}
		})
	}
}

// Required values and the other refusals: each fails with its message.
func TestRefusals(t *testing.T) {
	cases := []struct {
		name  string
		file  string
		extra []string
		want  string
	}{
		{"no major", "default.yaml", []string{"--set", "postgresMajor=null"}, "postgresMajor"},
		{"major 17", "default.yaml", []string{"--set", "postgresMajor=17"}, "postgresMajor"},
		{"major as a string", "default.yaml", []string{"--set-string", "postgresMajor=18"}, "postgresMajor"},
		{"no memory", "default.yaml", []string{"--set", "resources.memory=null"}, "memory"},
		{"memory without a binary suffix", "default.yaml", []string{"--set-string", "resources.memory=8G"}, "memory"},
		{"memory below the minimum", "default.yaml", []string{"--set", "resources.memory=1Gi"}, "below the minimum"},
		{"minimum grows with the standbys", "default.yaml", []string{"--set", "resources.memory=2Gi,replication.standbysPerGroup=2"}, "below the minimum"},
		{"no storage size", "default.yaml", []string{"--set", "storage.size=null"}, "storage"},
		{"no secrets", "default.yaml", []string{"--set", "auth.existingSecret="}, "auth.existingSecret"},
		{"secrets both ways", "default.yaml", []string{"--set", "auth.generate=true"}, "exclusive"},
		{"generate needs a cluster", "default.yaml", []string{"--set", "auth.existingSecret=,auth.generate=true"}, "live cluster"},
		{"admin name reserved", "default.yaml", []string{"--set", "auth.adminUsername=kingres_x"}, "adminUsername"},
		{"no TLS", "default.yaml", []string{"--set", "tls.existingSecret="}, "TLS"},
		{"TLS both ways", "default.yaml", []string{"--set", "tls.certManager.enabled=true,tls.certManager.issuerRef.name=x"}, "exclusive"},
		{"cert-manager without an issuer", "certmanager.yaml", []string{"--set", "tls.certManager.issuerRef.name="}, "issuerRef"},
		{"two servers", "default.yaml", []string{"--set", "servers=2"}, "acceptTwoServers"},
		{"server id too long", "default.yaml", nil, "63"},
		{"image tag without the major", "default.yaml", []string{"--set", "image.tag=0.3.0"}, "does not carry the major"},
		{"image tag of the other major", "default.yaml", []string{"--set", "image.tag=0.3.0-pg19"}, "does not carry the major"},
		{"image tag that moves", "default.yaml", []string{"--set", "image.tag=latest-pg18"}, "moves"},
		{"grace period too short", "default.yaml", []string{"--set", "terminationGracePeriodSeconds=60"}, "terminationGracePeriodSeconds"},
		{"extraEnv owned by the chart", "default.yaml", []string{"--set-json", `extraEnv=[{"name":"KINGRES_LISTEN","value":"0.0.0.0:1"}]`}, "set by the chart"},
		{"extraEnv trusted proxies", "default.yaml", []string{"--set-json", `extraEnv=[{"name":"KINGRES_TRUSTED_PROXIES","value":"10.0.0.0/8"}]`}, "set by the chart"},
		{"extraEnv outside KINGRES_", "default.yaml", []string{"--set-json", `extraEnv=[{"name":"PGPASSWORD","value":"x"}]`}, "extraEnv"},
		{"a security value that does not exist", "default.yaml", []string{"--set", "podSecurity.runAsUser=0"}, "podSecurity"},
		{"seccomp unconfined", "default.yaml", []string{"--set", "podSecurity.seccompProfile=Unconfined"}, "seccompProfile"},
		{"ingress without a class", "ingress-nginx.yaml", []string{"--set", "ingress.console.className="}, "className"},
		{"ingress without a host", "ingress-nginx.yaml", []string{"--set", "ingress.console.host="}, "host"},
		{"ingress without TLS", "ingress-nginx.yaml", []string{"--set", "ingress.console.tls.secretName="}, "tls.secretName"},
		{"ingress without source ranges", "ingress-nginx.yaml", []string{"--set", "ingress.console.allowedSourceRanges=null"}, "allowedSourceRanges"},
		{"ingress without trusted proxies", "ingress-nginx.yaml", []string{"--set", "ingress.console.trustedProxyRanges=null"}, "trustedProxyRanges"},
		{"ingress with every proxy trusted", "ingress-nginx.yaml", []string{"--set", "ingress.console.trustedProxyRanges={0.0.0.0/0}"}, "0.0.0.0/0"},
		{"generic preset without the acknowledgement", "ingress-generic.yaml", []string{"--set", "ingress.console.sourceRangesEnforcedExternally=false"}, "enforces no source range"},
		{"ingress annotation: the redirect", "ingress-nginx.yaml", []string{"--set-json", `ingress.console.annotations={"nginx.ingress.kubernetes.io/ssl-redirect":"false"}`}, "plain HTTP"},
		{"ingress annotation: the entry points", "ingress-traefik.yaml", []string{"--set-json", `ingress.console.annotations={"traefik.ingress.kubernetes.io/router.entrypoints":"web"}`}, "plain HTTP"},
		{"ingress annotation: the router tls options", "ingress-traefik.yaml", []string{"--set-json", `ingress.console.annotations={"traefik.ingress.kubernetes.io/router.tls.options":"x"}`}, "plain HTTP"},
		{"a trusted proxy that is no CIDR", "ingress-nginx.yaml", []string{"--set", "ingress.console.trustedProxyRanges={10.0.0.1}"}, "CIDR"},
		{"a trusted proxy that is a name", "ingress-nginx.yaml", []string{"--set", "ingress.console.trustedProxyRanges={ingress.example.com/16}"}, "CIDR"},
		{"ingress annotation: a snippet", "ingress-nginx.yaml", []string{"--set-json", `ingress.console.annotations={"nginx.ingress.kubernetes.io/configuration-snippet":"x"}`}, "snippet"},
		{"ingress annotation: server snippet of another controller", "ingress-nginx.yaml", []string{"--set-json", `ingress.console.annotations={"example.com/my-Server-Snippet":"x"}`}, "snippet"},
		{"ingress annotation: the check of the backend off", "ingress-nginx.yaml", []string{"--set-json", `ingress.console.annotations={"nginx.ingress.kubernetes.io/proxy-ssl-verify":"off"}`}, "preset"},
		{"ingress annotation: the source restriction", "ingress-nginx.yaml", []string{"--set-json", `ingress.console.annotations={"nginx.ingress.kubernetes.io/whitelist-source-range":"0.0.0.0/0"}`}, "allowedSourceRanges"},
		{"ingress annotation: the traefik middlewares", "ingress-traefik.yaml", []string{"--set-json", `ingress.console.annotations={"traefik.ingress.kubernetes.io/router.middlewares":"x@kubernetescrd"}`}, "middlewares"},
		{"ingress annotation: a preset key of the affinity", "ingress-nginx.yaml", []string{"--set-json", `ingress.console.annotations={"nginx.ingress.kubernetes.io/affinity":"none"}`}, "affinity"},
		{"ingress with a proxy range wider than /8", "ingress-nginx.yaml", []string{"--set", "ingress.console.trustedProxyRanges={10.0.0.0/7}"}, "wider than /8"},
		{"ingress with an IPv6 proxy range wider than /32", "ingress-nginx.yaml", []string{"--set", "ingress.console.trustedProxyRanges={fd00::/16}"}, "wider than /32"},
		{"ingress without the controller selector", "ingress-nginx.yaml", []string{"--set", "ingress.console.controllerSelector=null"}, "controllerSelector"},
		{"trusted proxies without the policy", "ingress-nginx.yaml", []string{"--set", "networkPolicy.enabled=false"}, "network policy"},
		{"nginx backend check without a Secret", "ingress-nginx.yaml", []string{"--set", "ingress.console.verifyBackendCaSecret="}, "verifyBackendCaSecret"},
		{"traefik backend check without a transport", "ingress-traefik.yaml", []string{"--set", "ingress.console.traefik.serversTransport="}, "serversTransport"},
		{"initial.networkRules for the whole internet", "default.yaml", []string{"--set-json", `initial.networkRules=[{"source":"0.0.0.0/0"}]`}, "networkRules"},
		{"initial.networkRules for every address", "default.yaml", []string{"--set-json", `initial.networkRules=[{"source":"all"}]`}, "networkRules"},
		{"initial.networkRules wider than /8", "default.yaml", []string{"--set-json", `initial.networkRules=[{"source":"10.0.0.0/7"}]`}, "at least /8"},
		{"initial.networkRules IPv6 wider than /32", "default.yaml", []string{"--set-json", `initial.networkRules=[{"source":"fd00::/16"}]`}, "networkRules"},
		{"initial.networkRules an unknown key", "default.yaml", []string{"--set-json", `initial.networkRules=[{"source":"10.0.0.0/8","method":"trust"}]`}, "networkRules"},
		{"initial.networkRules octet above 255", "default.yaml", []string{"--set-json", `initial.networkRules=[{"source":"999.1.1.1/16"}]`}, "networkRules"},
		{"initial.networkRules IPv6 loopback", "default.yaml", []string{"--set-json", `initial.networkRules=[{"source":"::1/128"}]`}, "overlaps ::/8"},
		{"initial.networkRules IPv4-mapped", "default.yaml", []string{"--set-json", `initial.networkRules=[{"source":"::ffff:0:0/96"}]`}, "overlaps ::/8"},
		{"initial.networkRules host bits v4", "default.yaml", []string{"--set-json", `initial.networkRules=[{"source":"10.1.2.3/16"}]`}, "initial.networkRules[0].source \"10.1.2.3/16\" has host bits set: write the network 10.1.0.0/16"},
		{"initial.networkRules host bits v4 odd length", "default.yaml", []string{"--set-json", `initial.networkRules=[{"source":"10.1.130.7/17"}]`}, "write the network 10.1.128.0/17"},
		{"initial.networkRules host bits in the second rule", "default.yaml", []string{"--set-json", `initial.networkRules=[{"source":"10.1.0.0/16"},{"source":"10.2.0.1/24"}]`}, "initial.networkRules[1].source"},
		{"initial.networkRules host bits v6", "default.yaml", []string{"--set-json", `initial.networkRules=[{"source":"fd00:1::1/48"}]`}, "write the network fd00:1::/48"},
		{"initial.networkRules host bits v6 upper case", "default.yaml", []string{"--set-json", `initial.networkRules=[{"source":"FD00:1::1/48"}]`}, "write the network fd00:1::/48"},
		{"initial.networkRules host bits v6 inside a group", "default.yaml", []string{"--set-json", `initial.networkRules=[{"source":"2001:db8:ffff::/33"}]`}, "write the network 2001:db8:8000::/33"},
	}
	long := strings.Repeat("n", 50) // a namespace that makes the id exceed 63 characters
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			extra := c.extra
			if c.name == "server id too long" {
				extra = []string{"-n", long}
			}
			args := append([]string{"template", release, chartDir, "-n", namespace, "--api-versions", "traefik.io/v1alpha1", "-f", filepath.Join(valuesDir, c.file)}, extra...)
			cmd := exec.Command(helmBin(t), args...)
			var errb bytes.Buffer
			cmd.Stderr = &errb
			if cmd.Run() == nil {
				t.Fatalf("the chart rendered; it must refuse (%s)", c.want)
			}
			if !strings.Contains(errb.String(), c.want) {
				t.Errorf("the refusal does not say %q:\n%s", c.want, errb.String())
			}
		})
	}
}

// The permitted cases that sit next to the refusals.
func TestAccepted(t *testing.T) {
	for _, extra := range [][]string{
		{"--set", "servers=2,acceptTwoServers=true"},
		{"--set", "servers=1,replication.standbysPerGroup=0,resources.memory=1Gi"},
		{"--set", "image.tag=latest-pg18,image.allowMutableTag=true"},
		{"--set", "terminationGracePeriodSeconds=240"},
		{"--set", "ingress.console.enabled=false"},
		{"--set-json", `initial.networkRules=[{"source":"10.1.0.0/16"},{"source":"10.1.128.0/17"},{"source":"10.0.0.0/8"},{"source":"fd00:1::/48"},{"source":"2001:db8:8000::/33"}]`},
	} {
		if _, err := render(t, "default.yaml", extra...); err != nil {
			t.Errorf("%v: %v", extra, err)
		}
	}
}

// Every pod of the chart has the security context of the design (8.4) and the
// StatefulSet has the behaviour that keeps kingresd the only authority.
func TestPodSecurityAndBehaviour(t *testing.T) {
	for _, name := range valueSets(t) {
		t.Run(name, func(t *testing.T) {
			docs := mustRender(t, name)
			for k, spec := range podSpecs(docs) {
				ps := at(spec, "securityContext")
				if at(ps, "runAsNonRoot") != true || at(ps, "runAsUser") != 10001 || at(ps, "runAsGroup") != 10001 {
					t.Errorf("%s: pod security context is not non-root 10001: %v", k, ps)
				}
				if str(ps, "seccompProfile", "type") != "RuntimeDefault" {
					t.Errorf("%s: seccomp profile is %q", k, str(ps, "seccompProfile", "type"))
				}
				if at(spec, "hostNetwork") == true || at(spec, "hostPID") == true || at(spec, "hostIPC") == true {
					t.Errorf("%s: host namespaces", k)
				}
				if at(spec, "enableServiceLinks") != false {
					t.Errorf("%s: service links are not off", k)
				}
				if k == "StatefulSet" {
					if at(ps, "fsGroup") != 10001 || str(ps, "fsGroupChangePolicy") != "OnRootMismatch" {
						t.Errorf("fsGroup: %v", ps)
					}
					if at(spec, "automountServiceAccountToken") != false {
						t.Errorf("the server pods mount an API token")
					}
				}
				for _, c := range containers(spec) {
					n := str(c, "name")
					sc := at(c, "securityContext")
					if at(sc, "allowPrivilegeEscalation") != false {
						t.Errorf("%s/%s: privilege escalation is not refused", k, n)
					}
					if at(sc, "readOnlyRootFilesystem") != true {
						t.Errorf("%s/%s: the root file system is writable", k, n)
					}
					if at(sc, "privileged") != false {
						t.Errorf("%s/%s: privileged", k, n)
					}
					wantUser := 10001 // the runner sidecar and its init container have their own user (design cdc-kubernetes.md, section 3)
					if n == "cdc-runner" || n == "fetch-cdc-drivers" {
						wantUser = 10002
					}
					if at(sc, "runAsNonRoot") != true || at(sc, "runAsUser") != wantUser || at(sc, "runAsGroup") != wantUser {
						t.Errorf("%s/%s: not non-root %d", k, n, wantUser)
					}
					drop, _ := at(sc, "capabilities", "drop").([]any)
					if len(drop) != 1 || drop[0] != "ALL" {
						t.Errorf("%s/%s: capabilities are not dropped: %v", k, n, drop)
					}
					if at(sc, "capabilities", "add") != nil {
						t.Errorf("%s/%s: capabilities are added", k, n)
					}
				}
			}
			sts := one(t, docs, "StatefulSet")
			if str(sts, "spec", "podManagementPolicy") != "Parallel" || str(sts, "spec", "updateStrategy", "type") != "OnDelete" {
				t.Errorf("the StatefulSet must be Parallel and OnDelete")
			}
			if str(sts, "spec", "persistentVolumeClaimRetentionPolicy", "whenDeleted") != "Retain" || str(sts, "spec", "persistentVolumeClaimRetentionPolicy", "whenScaled") != "Retain" {
				t.Errorf("volume claims must be retained")
			}
			if str(sts, "spec", "serviceName") != "kingres-hl" {
				t.Errorf("serviceName is %q", str(sts, "spec", "serviceName"))
			}
			spec := at(sts, "spec", "template", "spec")
			if g := at(spec, "terminationGracePeriodSeconds"); g == nil || g.(int) < 150 {
				t.Errorf("terminationGracePeriodSeconds is %v", g)
			}
			// /tmp is an emptyDir, the data volume is a claim, and the shm is in memory.
			mounts := map[string]string{}
			main := at(spec, "containers", 0)
			for _, m := range at(main, "volumeMounts").([]any) {
				mounts[str(m, "mountPath")] = str(m, "name")
			}
			for _, p := range []string{"/tmp", "/dev/shm", "/var/lib/kingres", "/etc/kingres/rest-tls"} {
				if mounts[p] == "" {
					t.Errorf("nothing is mounted at %s", p)
				}
			}
			if at(main, "volumeMounts") != nil {
				for _, m := range at(main, "volumeMounts").([]any) {
					if str(m, "mountPath") == "/etc/kingres/rest-tls" && at(m, "readOnly") != true {
						t.Errorf("the REST certificate is writable")
					}
				}
			}
			for _, v := range at(spec, "volumes").([]any) {
				switch str(v, "name") {
				case "tmp":
					if at(v, "emptyDir") == nil {
						t.Errorf("/tmp is not an emptyDir")
					}
				case "dshm":
					if str(v, "emptyDir", "medium") != "Memory" {
						t.Errorf("/dev/shm is not in memory")
					}
				}
			}
			// The formation key is in the init container and not in kingresd.
			for _, m := range at(main, "volumeMounts").([]any) {
				if str(m, "name") == "formation" {
					t.Errorf("kingresd mounts the formation key")
				}
			}
			// The pod is pinned to the architecture of the image.
			if str(spec, "nodeSelector", "kubernetes.io/arch") != "amd64" {
				t.Errorf("the pods are not pinned to amd64")
			}
		})
	}
}

// Probes use the endpoints that kingresd has, and liveness never asks readiness.
func TestProbes(t *testing.T) {
	for _, name := range valueSets(t) {
		t.Run(name, func(t *testing.T) {
			c := at(one(t, mustRender(t, name), "StatefulSet"), "spec", "template", "spec", "containers", 0)
			want := map[string]string{
				"startupProbe":   "/api/v1/healthz",
				"livenessProbe":  "/api/v1/healthz",
				"readinessProbe": "/api/v1/readyz",
			}
			for probe, path := range want {
				if got := str(c, probe, "httpGet", "path"); got != path {
					t.Errorf("%s asks %q, want %q", probe, got, path)
				}
				if str(c, probe, "httpGet", "scheme") != "HTTPS" {
					t.Errorf("%s does not use HTTPS", probe)
				}
			}
			// The window of a slow start: at least 2 minutes of Resume plus the start.
			s := at(c, "startupProbe")
			if at(s, "periodSeconds").(int)*at(s, "failureThreshold").(int) < 240 {
				t.Errorf("the startup probe gives less than 240 s")
			}
			if at(c, "livenessProbe", "terminationGracePeriodSeconds") == nil {
				t.Errorf("the liveness probe has no grace period of its own")
			}
		})
	}
}

// The environment of kingresd: identity, ports, TLS, no plain HTTP, no secret.
func TestEnvironment(t *testing.T) {
	secretish := regexp.MustCompile(`(?i)(password|token|secret|key)`)
	for _, name := range valueSets(t) {
		t.Run(name, func(t *testing.T) {
			docs := mustRender(t, name)
			spec := at(one(t, docs, "StatefulSet"), "spec", "template", "spec")
			c := at(spec, "containers", 0)
			env := map[string]string{}
			for _, e := range at(c, "env").([]any) {
				n := str(e, "name")
				env[n] = str(e, "value")
				if at(e, "valueFrom", "secretKeyRef") != nil && n != "KINGRES_METRICS_TOKEN" {
					t.Errorf("%s comes from a Secret: only the metrics token may", n)
				}
				if secretish.MatchString(n) && at(e, "value") != nil && n != "KINGRES_TLS_KEY_FILE" && n != "KINGRES_SECRETS_KEY_FILE" { // the last is a path, not a secret
					t.Errorf("%s holds a value in plain text", n)
				}
			}
			for k, v := range map[string]string{
				"KINGRES_SERVER_HOST":       "$(POD_NAME).kingres-hl.$(POD_NAMESPACE).svc",
				"KINGRES_LISTEN":            "0.0.0.0:8091",
				"KINGRES_INTERNAL_LISTEN":   "0.0.0.0:8092",
				"KINGRES_ORCHESTRATOR":      "kubernetes",
				"KINGRES_STANDBY_PORT_BASE": "6432",
				"KINGRES_STANDBY_PORT_END":  "6531",
				"KINGRES_TLS_CERT_FILE":     "/etc/kingres/rest-tls/tls.crt",
				"KINGRES_TLS_KEY_FILE":      "/etc/kingres/rest-tls/tls.key",
			} {
				if env[k] != v {
					t.Errorf("%s is %q, want %q", k, env[k], v)
				}
			}
			// The internal port is the REST port plus one (kingresd requires it).
			if env["KINGRES_INTERNAL_LISTEN"][len("0.0.0.0:"):] != "8092" {
				t.Errorf("the internal port is not the REST port plus one")
			}
			// The server id of the last pod fits in 63 characters.
			sts := one(t, docs, "StatefulSet")
			n := at(sts, "spec", "replicas").(int)
			id := fmt.Sprintf("%s-%d.kingres-hl.%s.svc", release, n-1, namespace)
			if len(id) > 63 {
				t.Errorf("the id %s has %d characters", id, len(id))
			}
		})
	}
}

// The tag of every image of the server pod carries the major, and every
// reference to the major in the output says the same number.
func TestMajorIsTheSameEverywhere(t *testing.T) {
	for _, name := range valueSets(t) {
		t.Run(name, func(t *testing.T) {
			docs := mustRender(t, name)
			raw, _ := os.ReadFile(filepath.Join(valuesDir, name))
			var v struct {
				PostgresMajor int `yaml:"postgresMajor"`
			}
			if err := yaml.Unmarshal(raw, &v); err != nil || v.PostgresMajor == 0 {
				t.Fatalf("the values file has no postgresMajor: %v", err)
			}
			major := fmt.Sprint(v.PostgresMajor)
			sts := one(t, docs, "StatefulSet")
			if got := str(sts, "spec", "template", "metadata", "labels", "kingres.db/postgres-major"); got != major {
				t.Errorf("the pod label says %q, want %q", got, major)
			}
			spec := at(sts, "spec", "template", "spec")
			images := map[string]bool{}
			for _, c := range containers(spec) {
				img := str(c, "image")
				if n := str(c, "name"); n == "cdc-runner" || n == "fetch-cdc-drivers" {
					if !strings.Contains(img, "/kingres/cdc-runner:0.5.6") && !strings.Contains(img, "kingres/cdc-runner:0.5.6") {
						t.Errorf("the runner image %q is not of the version of the chart", img)
					}
					continue
				}
				images[img] = true
				if !regexp.MustCompile(`:[^:@]*-pg` + major + `(-full)?(@sha256:[0-9a-f]{64})?$`).MatchString(img) {
					t.Errorf("the image %q does not carry -pg%s", img, major)
				}
			}
			if len(images) != 1 {
				t.Errorf("the init container and the server use different images: %v", images)
			}
			cm := configMap(t, docs, "rel-formation-config")
			var cfg map[string]any
			if err := json.Unmarshal([]byte(cm), &cfg); err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(cfg["postgresMajor"]) != major {
				t.Errorf("the formation says major %v", cfg["postgresMajor"])
			}
			// No manifest mentions the other major in a tag.
			other := map[string]string{"18": "19", "19": "18"}[major]
			raw2, _ := render(t, name)
			if strings.Contains(raw2, "-pg"+other) {
				t.Errorf("the output mentions -pg%s", other)
			}
			// The default tag is the app version with the major.
			if !strings.Contains(raw2, "kingres/kingres:0.5.6-pg"+major) && !strings.Contains(name, "variant") {
				t.Errorf("the default image tag is not 0.5.6-pg%s", major)
			}
		})
	}
}

func configMap(t testing.TB, docs []Doc, name string) string {
	t.Helper()
	for _, d := range find(docs, "ConfigMap") {
		if str(d, "metadata", "name") == name {
			return str(d, "data", "formation.json")
		}
	}
	t.Fatalf("no ConfigMap %s", name)
	return ""
}

// No secret value is in a ConfigMap or anywhere in the output, and the chart
// makes no Secret unless auth.generate (which cannot render offline).
func TestNoSecretInTheOutput(t *testing.T) {
	forbidden := regexp.MustCompile(`(?i)(-----BEGIN [A-Z ]*PRIVATE KEY|(?:^|[^a-z-])"?(password|passwd|token|secret|key)"?\s*:\s*"[^"$]{8,})`)
	allowedData := map[string]bool{"ca.crt": true, "formation.json": true}
	for _, name := range valueSets(t) {
		t.Run(name, func(t *testing.T) {
			out, err := render(t, name)
			if err != nil {
				t.Fatal(err)
			}
			docs := parse(t, out)
			if len(find(docs, "Secret")) != 0 {
				t.Errorf("the chart rendered a Secret without auth.generate")
			}
			for _, d := range find(docs, "ConfigMap") {
				m, _ := at(d, "data").(map[string]any)
				for k, v := range m {
					if !allowedData[k] {
						t.Errorf("ConfigMap %s has the key %s", str(d, "metadata", "name"), k)
					}
					if k == "formation.json" {
						var cfg map[string]any
						if err := json.Unmarshal([]byte(v.(string)), &cfg); err != nil {
							t.Fatal(err)
						}
						scan(t, "", cfg)
					}
				}
				if at(d, "binaryData") != nil {
					t.Errorf("a ConfigMap has binaryData")
				}
			}
			if m := forbidden.FindString(strings.ReplaceAll(out, "MIIBtest", "")); m != "" {
				t.Errorf("the output holds what looks like a secret: %q", m)
			}
			// kingres-cli and the Job get names of Secrets, never values.
			cfgText := configMap(t, docs, "rel-formation-config")
			for _, bad := range []string{"password\":", "token\":", "\"key\":"} {
				if strings.Contains(cfgText, bad) {
					t.Errorf("the formation config has a %s field", bad)
				}
			}
		})
	}
}

func scan(t testing.TB, path string, v any) {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if regexp.MustCompile(`(?i)^(password|token|key|secret)$`).MatchString(k) {
				t.Errorf("formation config field %s%s may hold a secret", path, k)
			}
			scan(t, path+k+".", e)
		}
	case []any:
		for _, e := range x {
			scan(t, path, e)
		}
	}
}

// The quota given to the cluster follows the container limit (design 12).
func TestMemoryQuota(t *testing.T) {
	cases := []struct {
		values string
		extra  []string
		want   int
	}{
		{"default.yaml", nil, 2048},                                         // 8 GiB, one standby: 8192/2/2
		{"pg19-five.yaml", nil, 2730},                                       // 16 GiB, two standbys: 16384/2/3
		{"one-server.yaml", nil, 1024},                                      // 2 GiB, no standby: 2048/2
		{"default.yaml", []string{"--set", "resources.memory=2Gi"}, 512},    // the floor
		{"default.yaml", []string{"--set", "resources.memory=1Ti"}, 262144}, // Ti
		{"default.yaml", []string{"--set", "resources.memory=3000Mi"}, 750}, // Mi
	}
	for _, c := range cases {
		docs := mustRender(t, c.values, c.extra...)
		var cfg struct {
			Quota int `json:"memoryQuotaMiB"`
		}
		if err := json.Unmarshal([]byte(configMap(t, docs, "rel-formation-config")), &cfg); err != nil {
			t.Fatal(err)
		}
		if cfg.Quota != c.want {
			t.Errorf("%s %v: quota %d, want %d", c.values, c.extra, cfg.Quota, c.want)
		}
	}
	// The shared memory is the smaller of 1 GiB and one eighth of the limit.
	for _, c := range []struct {
		extra []string
		want  string
	}{
		{[]string{"--set", "resources.memory=4Gi"}, "512Mi"},
		{[]string{"--set", "resources.memory=64Gi"}, "1024Mi"},
		{[]string{"--set", "shm.sizeLimit=2Gi"}, "2048Mi"},
	} {
		docs := mustRender(t, "default.yaml", c.extra...)
		for _, v := range at(one(t, docs, "StatefulSet"), "spec", "template", "spec", "volumes").([]any) {
			if str(v, "name") == "dshm" && str(v, "emptyDir", "sizeLimit") != c.want {
				t.Errorf("%v: shm %s, want %s", c.extra, str(v, "emptyDir", "sizeLimit"), c.want)
			}
		}
	}
	// Requests equal limits for memory.
	c := at(one(t, mustRender(t, "default.yaml"), "StatefulSet"), "spec", "template", "spec", "containers", 0)
	if str(c, "resources", "requests", "memory") != str(c, "resources", "limits", "memory") {
		t.Errorf("the memory request and limit differ")
	}
	if at(c, "resources", "limits", "cpu") != nil {
		t.Errorf("there is a CPU limit by default")
	}
}

// The Services, the budget and the policy.
func TestNetworkObjects(t *testing.T) {
	for _, name := range valueSets(t) {
		t.Run(name, func(t *testing.T) {
			docs := mustRender(t, name)
			var hl, console Doc
			for _, s := range find(docs, "Service") {
				switch str(s, "metadata", "name") {
				case "kingres-hl":
					hl = s
				case "rel-console":
					console = s
				}
			}
			if hl == nil || console == nil {
				t.Fatalf("a Service is missing")
			}
			if str(hl, "spec", "clusterIP") != "None" || at(hl, "spec", "publishNotReadyAddresses") != true {
				t.Errorf("the headless Service is not headless or does not publish not-ready pods")
			}
			if str(console, "spec", "sessionAffinity") != "ClientIP" {
				t.Errorf("the console Service has no session affinity")
			}
			for _, s := range find(docs, "Service") {
				for _, p := range at(s, "spec", "ports").([]any) {
					if at(p, "port") == 80 || at(p, "port") == 8080 {
						t.Errorf("a plain HTTP port is published")
					}
				}
			}
			pdb := one(t, docs, "PodDisruptionBudget")
			if at(pdb, "spec", "maxUnavailable") != 1 {
				t.Errorf("the budget allows more than one pod down")
			}
			np := one(t, docs, "NetworkPolicy")
			rules, _ := at(np, "spec", "ingress").([]any)
			if len(rules) < 2 {
				t.Fatalf("too few network rules")
			}
			for i, r := range rules {
				from, _ := at(r, "from").([]any)
				if len(from) == 0 {
					t.Errorf("rule %d has no peers, which would admit everyone", i)
				}
			}
			// The standby range is named, with an end port.
			found := false
			for _, p := range at(rules[0], "ports").([]any) {
				if at(p, "port") == 6432 && at(p, "endPort") == 6531 {
					found = true
				}
			}
			if !found {
				t.Errorf("the standby port range 6432-6531 is not in the policy")
			}
		})
	}
	// With the policy off there is none.
	if len(find(mustRender(t, "default.yaml", "--set", "networkPolicy.enabled=false"), "NetworkPolicy")) != 0 {
		t.Errorf("a policy was rendered with networkPolicy.enabled=false")
	}
}

// The Role of the formation Job: Secrets by name, read only, no exec.
func TestFormationRBAC(t *testing.T) {
	for _, name := range valueSets(t) {
		t.Run(name, func(t *testing.T) {
			docs := mustRender(t, name)
			role := one(t, docs, "Role")
			for _, r := range at(role, "rules").([]any) {
				res := fmt.Sprint(at(r, "resources"))
				verbs := fmt.Sprint(at(r, "verbs"))
				if strings.Contains(res, "exec") || strings.Contains(res, "persistentvolumeclaims") {
					t.Errorf("the role reaches %s", res)
				}
				for _, bad := range []string{"delete", "list", "watch", "patch", "*"} {
					if strings.Contains(res, "secrets") && strings.Contains(verbs, bad) {
						t.Errorf("the role may %s Secrets", bad)
					}
				}
				if strings.Contains(res, "secrets") && at(r, "resourceNames") == nil {
					t.Errorf("the role reads Secrets without names")
				}
			}
			// The service account, role, binding, config and Job are hooks that go with the Job.
			for _, k := range []string{"ServiceAccount", "Role", "RoleBinding", "Job"} {
				for _, d := range find(docs, k) {
					if k == "ServiceAccount" && str(d, "metadata", "name") == release {
						continue
					}
					if str(d, "metadata", "annotations", "helm.sh/hook") == "" {
						t.Errorf("%s %s is not a hook", k, str(d, "metadata", "name"))
					}
					if !strings.Contains(str(d, "metadata", "annotations", "helm.sh/hook-delete-policy"), "hook-succeeded") {
						t.Errorf("%s %s stays after the Job", k, str(d, "metadata", "name"))
					}
				}
			}
		})
	}
}

// The Ingress exists only when asked for, is a hook after the Job and the
// trusted proxies reach the pods.
func TestIngress(t *testing.T) {
	for _, name := range valueSets(t) {
		docs := mustRender(t, name)
		ing := find(docs, "Ingress")
		sts := one(t, docs, "StatefulSet")
		env := map[string]string{}
		for _, e := range at(sts, "spec", "template", "spec", "containers", 0, "env").([]any) {
			env[str(e, "name")] = str(e, "value")
		}
		if !strings.HasPrefix(name, "ingress-") {
			if len(ing) != 0 {
				t.Errorf("%s: an Ingress without being asked", name)
			}
			if _, ok := env["KINGRES_TRUSTED_PROXIES"]; ok {
				t.Errorf("%s: trusted proxies without an Ingress", name)
			}
			continue
		}
		if len(ing) != 1 {
			t.Fatalf("%s: want one Ingress", name)
		}
		if str(ing[0], "metadata", "annotations", "helm.sh/hook") != "post-install,post-upgrade" || str(ing[0], "metadata", "annotations", "helm.sh/hook-weight") != "10" {
			t.Errorf("%s: the Ingress is not a hook after the Job", name)
		}
		if str(ing[0], "spec", "tls", 0, "secretName") == "" {
			t.Errorf("%s: the Ingress has no TLS", name)
		}
		if env["KINGRES_TRUSTED_PROXIES"] != "10.42.0.0/16" {
			t.Errorf("%s: KINGRES_TRUSTED_PROXIES is %q", name, env["KINGRES_TRUSTED_PROXIES"])
		}
		if str(ing[0], "spec", "rules", 0, "http", "paths", 0, "backend", "service", "name") != "rel-console" {
			t.Errorf("%s: the Ingress backend is not the console Service", name)
		}
		// The network policy admits the controller on 8091 only.
		np := one(t, docs, "NetworkPolicy")
		rule := at(np, "spec", "ingress", 1)
		if len(at(rule, "ports").([]any)) != 1 || at(rule, "ports", 0, "port") != 8091 {
			t.Errorf("%s: the console rule is not 8091 only", name)
		}
		if len(at(rule, "from").([]any)) < 3 {
			t.Errorf("%s: the controller is not among the peers of the console", name)
		}
	}
}

// The init container derives the setup token as the design says and writes it
// only while the server is uninitialized. The script of the rendered manifest
// is run in a temporary directory.
func TestSetupTokenScript(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("no sha256sum")
	}
	docs := mustRender(t, "default.yaml")
	init := at(one(t, docs, "StatefulSet"), "spec", "template", "spec", "initContainers", 0)
	script := str(init, "args", 0)
	if script == "" {
		t.Fatal("no script")
	}
	key := strings.Repeat("k", 48)
	serverID := "rel-1.kingres-hl.db.svc"
	h := sha256.New()
	h.Write([]byte("kingres-setup-token/1\x00" + key + "\x00" + serverID))
	want := hex.EncodeToString(h.Sum(nil))
	// The same vector as TestSetupTokenVector of kingres/operator/internal/formation:
	// the init container, this test and the operator derive one token.
	if want != "f16eb6f3d0e3a88f22fa0a7312f535e996a067d4308f6c108075d77cdd7f919d" {
		t.Fatalf("the derivation changed: %s", want)
	}

	run := func(t *testing.T, state string) (token string, failed bool) {
		dir := t.TempDir()
		data, form := filepath.Join(dir, "data"), filepath.Join(dir, "formation")
		for _, d := range []string{data, form} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(form, "key"), []byte(key+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if state != "" {
			if err := os.WriteFile(filepath.Join(data, "node-state.json"), []byte(state), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		s := strings.ReplaceAll(script, "/var/lib/kingres", data)
		s = strings.ReplaceAll(s, "/run/formation", form)
		cmd := exec.Command("sh", "-c", s)
		cmd.Env = append(os.Environ(), "KINGRES_SERVER_HOST="+serverID)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Logf("script: %v %s", err, out)
			failed = true
		}
		b, _ := os.ReadFile(filepath.Join(data, "setup-token"))
		if fi, err := os.Stat(filepath.Join(data, "setup-token")); err == nil && fi.Mode().Perm() != 0o600 {
			t.Errorf("the token file has mode %v", fi.Mode().Perm())
		}
		if _, err := os.Stat(filepath.Join(data, "setup-token.new")); err == nil {
			t.Errorf("the temporary file is left")
		}
		return strings.TrimSpace(string(b)), failed
	}
	t.Run("a new volume gets the derived token", func(t *testing.T) {
		if got, failed := run(t, ""); failed || got != want {
			t.Errorf("token %q (failed %v), want %q", got, failed, want)
		}
	})
	t.Run("an uninitialized server gets it", func(t *testing.T) {
		if got, failed := run(t, "{\n  \"state\": \"uninitialized\"\n}\n"); failed || got != want {
			t.Errorf("token %q (failed %v), want %q", got, failed, want)
		}
	})
	t.Run("a clustered server keeps no token", func(t *testing.T) {
		if got, failed := run(t, `{"state":"clustered","clusterId":"x"}`); failed || got != "" {
			t.Errorf("token %q (failed %v), want none", got, failed)
		}
	})
	t.Run("a short key is refused", func(t *testing.T) {
		short := strings.ReplaceAll(script, "/run/formation", t.TempDir())
		short = strings.ReplaceAll(short, "/var/lib/kingres", t.TempDir())
		cmd := exec.Command("sh", "-c", short)
		if cmd.Run() == nil {
			t.Errorf("the script ran without a key")
		}
	})
}

// A cluster name is also what the formation Job sees; the config is valid JSON
// with the fields the operator's form command will read.
func TestFormationConfigFields(t *testing.T) {
	docs := mustRender(t, "default.yaml")
	var cfg map[string]any
	if err := json.Unmarshal([]byte(configMap(t, docs, "rel-formation-config")), &cfg); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"namespace", "statefulSet", "headlessService", "servers", "postgresMajor", "restPort", "clusterName", "standbysPerGroup", "memoryQuotaMiB", "initial", "adminUsername", "secrets", "formationRecord"} {
		if _, ok := cfg[k]; !ok {
			t.Errorf("the formation config has no %s", k)
		}
	}
	if cfg["headlessService"] != "kingres-hl" || cfg["statefulSet"] != "rel" || cfg["namespace"] != "db" {
		t.Errorf("names: %v", cfg)
	}
	in := cfg["initial"].(map[string]any)
	if in["autoFailover"] != false || in["caKeyEscrow"] != true {
		t.Errorf("initial: %v (automatic failover is off, the escrow is on)", in)
	}
}

// Traefik restricts the source by a Middleware of the Traefik API: a cluster that does not serve the API
// is refused with a message, and with it the Middleware is made and attached (review 3, M2).
func TestTraefikPresetNeedsItsAPIAndMakesTheMiddleware(t *testing.T) {
	cmd := exec.Command(helmBin(t), "template", release, chartDir, "-n", namespace, "-f", filepath.Join(valuesDir, "ingress-traefik.yaml"))
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if cmd.Run() == nil || !strings.Contains(errb.String(), "traefik.io/v1alpha1") {
		t.Fatalf("a cluster without the Traefik API was not refused with a message: %s", errb.String())
	}
	docs := mustRender(t, "ingress-traefik.yaml")
	m := one(t, docs, "Middleware")
	if got := fmt.Sprint(at(m, "spec", "ipAllowList", "sourceRange")); got != "[192.0.2.0/24]" {
		t.Errorf("sourceRange %s", got)
	}
	ing := one(t, docs, "Ingress")
	if str(ing, "metadata", "annotations", "traefik.ingress.kubernetes.io/router.middlewares") != "db-rel-console-allow@kubernetescrd" || str(m, "metadata", "name") != "rel-console-allow" {
		t.Errorf("the Middleware is not attached: %v", at(ing, "metadata", "annotations"))
	}
}

// A release that does not publish the console removes an Ingress that an earlier upgrade made (a Helm hook is not
// tracked): the Job is told the names and its role may get and delete exactly those two objects, and only then
// (review 3, M3).
func TestFormationJobRemovesTheConsoleIngressOnlyWhenItIsOff(t *testing.T) {
	rules := func(docs []Doc) (ing, mw []any) {
		role := one(t, docs, "Role")
		for _, r := range at(role, "rules").([]any) {
			m := r.(map[string]any)
			res := fmt.Sprint(m["resources"])
			if res == "[ingresses]" {
				ing = append(ing, m)
			}
			if res == "[middlewares]" {
				mw = append(mw, m)
			}
		}
		return
	}
	off := mustRender(t, "default.yaml")
	ing, mw := rules(off)
	if len(ing) != 1 || len(mw) != 1 {
		t.Fatalf("rules for the Ingress and the Middleware: %v %v", ing, mw)
	}
	for _, r := range [][]any{ing, mw} {
		m := r[0].(map[string]any)
		if len(m["resourceNames"].([]any)) != 1 || fmt.Sprint(m["verbs"]) != "[get delete]" {
			t.Errorf("rule %v", m)
		}
	}
	if fmt.Sprint(at(ing[0].(map[string]any), "resourceNames")) != "[rel-console]" || fmt.Sprint(at(mw[0].(map[string]any), "resourceNames")) != "[rel-console-allow]" {
		t.Errorf("names %v %v", ing[0], mw[0])
	}
	var fj string
	for _, d := range find(off, "ConfigMap") {
		if s := str(d, "data", "formation.json"); s != "" {
			fj = s
		}
	}
	if !strings.Contains(fj, `"removeConsoleIngress"`) || !strings.Contains(fj, `"release": "rel"`) {
		t.Errorf("formation.json does not say what to remove: %s", fj)
	}
	on := mustRender(t, "ingress-nginx.yaml")
	ing, mw = rules(on)
	if len(ing) != 0 {
		t.Errorf("the Job may delete an Ingress while the Ingress is on: %v", ing)
	}
	// A release that left the preset traefik: only the Middleware may go (review 4, N-L5).
	if len(mw) != 1 || fmt.Sprint(at(mw[0].(map[string]any), "resourceNames")) != "[rel-console-allow]" {
		t.Errorf("the rule for a stale Middleware with the preset nginx: %v", mw)
	}
	tr := mustRender(t, "ingress-traefik.yaml")
	if ing, mw = rules(tr); len(ing) != 0 || len(mw) != 0 {
		t.Errorf("the Job may delete something while the preset is traefik: %v %v", ing, mw)
	}
	for _, d := range find(on, "ConfigMap") {
		if s := str(d, "data", "formation.json"); strings.Contains(s, "removeConsoleIngress") && (strings.Contains(s, `"ingress"`) || !strings.Contains(s, `"middleware": "rel-console-allow"`)) {
			t.Errorf("with the preset nginx only the stale Middleware may be asked for: %s", s)
		}
	}
	for _, d := range find(tr, "ConfigMap") {
		if strings.Contains(str(d, "data", "formation.json"), "removeConsoleIngress") {
			t.Errorf("removeConsoleIngress while the preset is traefik")
		}
	}
}

// initial.networkRules reach the formation Job as part of formation.json (the Job sends them with initCluster); without
// them the list is empty and nothing is sent.
func TestInitialNetworkRulesReachTheJob(t *testing.T) {
	cfgOf := func(extra ...string) map[string]any {
		t.Helper()
		for _, d := range find(mustRender(t, "default.yaml", extra...), "ConfigMap") {
			if s := str(d, "data", "formation.json"); s != "" {
				var m map[string]any
				if err := json.Unmarshal([]byte(s), &m); err != nil {
					t.Fatal(err)
				}
				return m
			}
		}
		t.Fatal("no formation.json")
		return nil
	}
	rules := func(m map[string]any) []any {
		r, _ := m["initial"].(map[string]any)["networkRules"].([]any)
		return r
	}
	if got := rules(cfgOf()); len(got) != 0 {
		t.Errorf("rules by default: %v", got)
	}
	got := rules(cfgOf("--set-json", `initial.networkRules=[{"source":"10.244.0.0/16","description":"pods"},{"source":"fd00:10::/48"}]`))
	if len(got) != 2 || str(got[0], "source") != "10.244.0.0/16" || str(got[0], "description") != "pods" || str(got[1], "source") != "fd00:10::/48" {
		t.Errorf("rules in formation.json: %v", got)
	}
}

// A range of the console Ingress with host bits set keeps working, as it always has (kingresd masks the trusted proxies and nginx masks
// its source ranges): the chart renders the network and NOTES.txt names the value and the network that it used. Only initial.networkRules
// is refused, because kingresd refuses it in the formation Job. An address with an IPv4 tail and a bare address are not judged.
func TestRangesWithHostBitsAreMasked(t *testing.T) {
	for _, c := range [][2]string{
		{"10.1.2.3/0", "0.0.0.0/0"}, {"10.1.2.3/1", "0.0.0.0/1"}, {"10.1.2.3/31", "10.1.2.2/31"}, {"10.1.2.3/32", "10.1.2.3/32"},
		{"10.1.0.0/16", "10.1.0.0/16"}, {"10.42.7.9/16", "10.42.0.0/16"}, {"192.0.2.7/24", "192.0.2.0/24"},
		{"fd00::5/127", "fd00::4/127"}, {"FD00:1::1/48", "fd00:1::/48"}, {"febf::/10", "fe80::/10"},
		{"::1:0:0:5/96", "::1:0:0:0/96"}, {"::/0", "::/0"}, {"198.51.100.7", "198.51.100.7"}, {"::ffff:1.2.3.4/112", "::ffff:1.2.3.4/112"},
	} {
		t.Run(c[0], func(t *testing.T) {
			out, err := render(t, "ingress-nginx.yaml", "--set-json", `ingress.console.allowedSourceRanges=["`+c[0]+`"]`)
			if err != nil {
				t.Fatal(err)
			}
			if want := `whitelist-source-range: "` + c[1] + `"`; !strings.Contains(out, want) {
				t.Errorf("no %s in the Ingress", want)
			}
			notes, err := renderNotes(t, "ingress-nginx.yaml", "--set-json", `ingress.console.allowedSourceRanges=["`+c[0]+`"]`)
			if err != nil {
				t.Fatal(err)
			}
			warned := strings.Contains(notes, "ingress.console.allowedSourceRanges has "+c[0]+", a network with host bits set: the chart used the network "+c[1])
			if (c[0] != c[1]) != warned {
				t.Errorf("warning is %v for %s -> %s: %s", warned, c[0], c[1], notes)
			}
		})
	}
	out, err := render(t, "ingress-nginx.yaml", "--set", "ingress.console.trustedProxyRanges={10.42.7.9/16,fd00:1::9/48}")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `value: "10.42.0.0/16,fd00:1::/48"`) {
		t.Errorf("KINGRES_TRUSTED_PROXIES is not the masked list")
	}
	notes, err := renderNotes(t, "ingress-nginx.yaml", "--set", "ingress.console.trustedProxyRanges={10.42.7.9/16}")
	if err != nil || !strings.Contains(notes, "WARNING: ingress.console.trustedProxyRanges has 10.42.7.9/16, a network with host bits set: the chart used the network 10.42.0.0/16") {
		t.Errorf("no warning in NOTES.txt (%v): %s", err, notes)
	}
	// a Traefik Middleware carries the masked network too
	out, err = render(t, "ingress-traefik.yaml", "--set", "ingress.console.allowedSourceRanges={192.0.2.7/24}")
	if err != nil || !strings.Contains(out, `- "192.0.2.0/24"`) {
		t.Errorf("the Middleware does not carry the masked network (%v)", err)
	}
}

// renderNotes renders NOTES.txt. helm template does not print it, so it is rendered from a copy of the chart in which the notes are carried by a ConfigMap (the text comes back as one quoted string).
func renderNotes(t testing.TB, valuesFile string, extra ...string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(chartDir)); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "templates", "NOTES.txt"))
	if err != nil {
		return "", err
	}
	if err := os.Remove(filepath.Join(dir, "templates", "NOTES.txt")); err != nil {
		return "", err
	}
	// the notes become a define, and a ConfigMap carries them as one quoted string
	if err := os.WriteFile(filepath.Join(dir, "templates", "_notes-copy.tpl"), []byte("{{- define \"notes.copy\" -}}"+string(raw)+"{{- end -}}"), 0o600); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "templates", "notes-copy.yaml"), []byte(`apiVersion: v1
kind: ConfigMap
metadata:
  name: notes
data:
  notes: {{ include "notes.copy" . | quote }}
`), 0o600); err != nil {
		return "", err
	}
	args := append([]string{"template", release, dir, "-n", namespace, "--api-versions", "traefik.io/v1alpha1", "-f", filepath.Join(valuesDir, valuesFile), "--show-only", "templates/notes-copy.yaml"}, extra...)
	var out, errb bytes.Buffer
	cmd := exec.Command(helmBin(t), args...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%v: %s", err, errb.String())
	}
	return out.String(), nil
}
