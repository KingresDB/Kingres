// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chart

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Change data capture on Kubernetes (design docs/design/cdc-kubernetes.md, ADR 0086): the trials K-T1 (the render), K-T5 (the security of the sidecar) and the refusals of section 7.

func namedContainer(spec any, name string) any {
	for _, c := range containers(spec) {
		if str(c, "name") == name {
			return c
		}
	}
	return nil
}

func volumeNames(spec any) map[string]bool {
	m := map[string]bool{}
	if vs, ok := at(spec, "volumes").([]any); ok {
		for _, v := range vs {
			m[str(v, "name")] = true
		}
	}
	return m
}

func mountNames(c any) map[string]bool {
	m := map[string]bool{}
	if vs, ok := at(c, "volumeMounts").([]any); ok {
		for _, v := range vs {
			m[str(v, "name")] = true
		}
	}
	return m
}

// K-T1: with cdc.enabled false the pod has nothing of the sidecar; the default values render exactly as in 0.5.x (the goldens of the older value sets did not change).
func TestCdcOffAddsNothing(t *testing.T) {
	spec := at(one(t, mustRender(t, "default.yaml"), "StatefulSet"), "spec", "template", "spec")
	if namedContainer(spec, "cdc-runner") != nil || namedContainer(spec, "fetch-cdc-drivers") != nil {
		t.Fatal("a sidecar with cdc.enabled false")
	}
	for v := range volumeNames(spec) {
		if strings.HasPrefix(v, "cdc-") || v == "secrets-key" {
			t.Errorf("the volume %s with cdc off", v)
		}
	}
	for _, e := range at(namedContainer(spec, "kingresd"), "env").([]any) {
		if n := str(e, "name"); n == "KINGRES_CDC_SOCKET" || n == "KINGRES_CDC_HEAP_MB" || n == "KINGRES_SECRETS_KEY_FILE" {
			t.Errorf("%s with cdc off", n)
		}
	}
}

// K-T5 on the render: the sidecar has its own user, no capability, a read-only root, a memory limit equal to its request at the floor, and it has no mount of the data or of a Secret.
func TestCdcSidecar(t *testing.T) {
	spec := at(one(t, mustRender(t, "cdc-minimal.yaml"), "StatefulSet"), "spec", "template", "spec")
	sc := namedContainer(spec, "cdc-runner")
	if sc == nil {
		t.Fatal("no sidecar")
	}
	s := at(sc, "securityContext")
	if at(s, "runAsUser") != 10002 || at(s, "runAsGroup") != 10002 || at(s, "readOnlyRootFilesystem") != true || at(s, "allowPrivilegeEscalation") != false {
		t.Errorf("the security context of the sidecar: %v", s)
	}
	if str(sc, "resources", "limits", "memory") != "2176Mi" || str(sc, "resources", "requests", "memory") != "2176Mi" {
		t.Errorf("the memory of the sidecar: %v", at(sc, "resources"))
	}
	if at(sc, "resources", "limits", "cpu") != nil {
		t.Error("a CPU limit on the sidecar: it throttles a JVM")
	}
	for m := range mountNames(sc) {
		switch m {
		case "cdc-run", "cdc-state":
		default:
			t.Errorf("the sidecar mounts %s", m)
		}
	}
	if at(spec, "shareProcessNamespace") != nil {
		t.Error("shareProcessNamespace is set")
	}
	if !strings.Contains(str(sc, "image"), "kingres/cdc-runner:0.5.6@sha256:") {
		t.Errorf("the runner image %q", str(sc, "image"))
	}
	if !mountNames(namedContainer(spec, "kingresd"))["cdc-run"] {
		t.Error("kingresd does not mount the socket volume")
	}
	if mountNames(namedContainer(spec, "kingresd"))["cdc-state"] {
		t.Error("kingresd mounts the cache of the runner")
	}
	if namedContainer(spec, "fetch-cdc-drivers") != nil {
		t.Error("an init container without drivers")
	}
	// a Secret in the sidecar's environment would be seen by the JVM
	for _, e := range at(sc, "env").([]any) {
		if at(e, "valueFrom") != nil {
			t.Errorf("%s of the sidecar comes from a source", str(e, "name"))
		}
	}
}

// The drivers: the init container carries the SHA-256s, the login of a private mirror is mounted into it only, and the key Secret into kingresd only.
func TestCdcDriversAndKeySecret(t *testing.T) {
	spec := at(one(t, mustRender(t, "cdc-full.yaml"), "StatefulSet"), "spec", "template", "spec")
	init := namedContainer(spec, "fetch-cdc-drivers")
	if init == nil {
		t.Fatal("no init container for the drivers")
	}
	var list string
	for _, e := range at(init, "env").([]any) {
		if str(e, "name") == "KINGRES_CDC_DRIVERS" {
			list = str(e, "value")
		}
	}
	for _, want := range []string{strings.Repeat("3", 64), strings.Repeat("4", 64), `"authDir":"/run/cdc-driver-auth/oracle"`, "ojdbc11-23.5.0.24.07.jar", "mysql-connector-j-9.1.0.jar"} {
		if !strings.Contains(list, want) {
			t.Errorf("the list of drivers lacks %s: %s", want, list)
		}
	}
	if strings.Contains(list, "mirror-login") {
		t.Error("the name of the Secret is in the list")
	}
	for name, c := range map[string]any{"sidecar": namedContainer(spec, "cdc-runner"), "kingresd": namedContainer(spec, "kingresd")} {
		if mountNames(c)["cdc-auth-oracle"] {
			t.Errorf("the login of the mirror is mounted into %s", name)
		}
	}
	if !mountNames(init)["cdc-auth-oracle"] || !mountNames(init)["cdc-drivers"] {
		t.Errorf("the init container mounts %v", mountNames(init))
	}
	ro := false
	for _, m := range at(namedContainer(spec, "cdc-runner"), "volumeMounts").([]any) {
		if str(m, "name") == "cdc-drivers" {
			ro = at(m, "readOnly") == true
		}
	}
	if !ro {
		t.Error("the sidecar mounts the drivers read-write")
	}
	if !mountNames(namedContainer(spec, "kingresd"))["secrets-key"] || mountNames(namedContainer(spec, "cdc-runner"))["secrets-key"] || mountNames(init)["secrets-key"] {
		t.Error("the key Secret must be mounted into kingresd only")
	}
	for _, v := range at(spec, "volumes").([]any) {
		if str(v, "name") == "secrets-key" {
			if at(v, "secret", "defaultMode") != 256 {
				t.Errorf("the mode of the key file is %v, want 0400 (256)", at(v, "secret", "defaultMode"))
			}
		}
	}
}

// The egress section appears only with cdc.egress.restrict, and carries the allowed destinations.
func TestCdcEgress(t *testing.T) {
	np := one(t, mustRender(t, "default.yaml"), "NetworkPolicy")
	if at(np, "spec", "egress") != nil {
		t.Error("an egress section by default")
	}
	np = one(t, mustRender(t, "cdc-full.yaml"), "NetworkPolicy")
	types := at(np, "spec", "policyTypes").([]any)
	if len(types) != 2 || types[1] != "Egress" {
		t.Fatalf("policyTypes %v", types)
	}
	eg := at(np, "spec", "egress").([]any)
	if len(eg) != 3 {
		t.Fatalf("%d egress rules, want servers, DNS and the one allowed network", len(eg))
	}
	if str(eg[2], "to", 0, "ipBlock", "cidr") != "10.20.0.0/24" {
		t.Errorf("the allowed network: %v", eg[2])
	}
	if p, _ := at(eg[2], "ports").([]any); len(p) != 2 {
		t.Errorf("the allowed ports: %v", p)
	}
}

func TestCdcRefusals(t *testing.T) {
	digest := "cdc.runner.digest=sha256:" + strings.Repeat("a", 64)
	cases := []struct {
		name, file string
		extra      []string
		want       string
	}{
		{"enabled without a digest", "cdc-minimal.yaml", []string{"--set", "cdc.runner.digest="}, "cdc.runner.digest is required"},
		{"a tag as the digest", "cdc-minimal.yaml", []string{"--set", "cdc.runner.digest=0.5.6"}, "/cdc/runner/digest"},
		{"memory below the floor", "cdc-minimal.yaml", []string{"--set", "cdc.runner.resources.memory=2Gi"}, "below the floor"},
		{"the floor grows with the runners", "cdc-minimal.yaml", []string{"--set", "cdc.runner.maxRunners=4,cdc.runner.resources.memory=4Gi"}, "below the floor"},
		{"a heap of 2048", "cdc-minimal.yaml", []string{"--set", "cdc.runner.heapMB=2048"}, "heapMB"},
		{"no runners", "cdc-minimal.yaml", []string{"--set", "cdc.runner.maxRunners=0"}, "maxRunners"},
		{"a cache below 256Mi", "cdc-minimal.yaml", []string{"--set", "cdc.runner.stateSize=128Mi"}, "stateSize"},
		{"a runner tag of another version", "cdc-minimal.yaml", []string{"--set", "image.tag=0.5.5-pg18"}, "version of the server image"},
		{"a runner tag of another version with no image tag", "cdc-minimal.yaml", []string{"--set", "cdc.runner.tag=0.0.1"}, "version of the server image"},
		{"egress restriction without a NetworkPolicy", "cdc-full.yaml", []string{"--set", "cdc.egress.restrict=true,networkPolicy.enabled=false"}, "needs networkPolicy.enabled"},
		{"a driver over http", "cdc-minimal.yaml", []string{"--set-json", `cdc.drivers=[{"kind":"oracle","url":"http://x.example/a.jar","sha256":"` + strings.Repeat("a", 64) + `"}]`}, "/cdc/drivers/0/url"},
		{"a driver with a login in the URL", "cdc-minimal.yaml", []string{"--set-json", `cdc.drivers=[{"kind":"oracle","url":"https://u:p@x.example/a.jar","sha256":"` + strings.Repeat("a", 64) + `"}]`}, "/cdc/drivers/0/url"},
		{"a driver without a digest", "cdc-minimal.yaml", []string{"--set-json", `cdc.drivers=[{"kind":"oracle","url":"https://x.example/a.jar"}]`}, "sha256"},
		{"a driver that is no jar", "cdc-minimal.yaml", []string{"--set-json", `cdc.drivers=[{"kind":"oracle","url":"https://x.example/a.zip","sha256":"` + strings.Repeat("a", 64) + `"}]`}, ".jar"},
		{"a driver of another kind", "cdc-minimal.yaml", []string{"--set-json", `cdc.drivers=[{"kind":"mssql","url":"https://x.example/a.jar","sha256":"` + strings.Repeat("a", 64) + `"}]`}, "kind"},
		{"a driver twice", "cdc-minimal.yaml", []string{"--set-json", `cdc.drivers=[{"kind":"oracle","url":"https://x.example/a.jar","sha256":"` + strings.Repeat("a", 64) + `"},{"kind":"oracle","url":"https://y.example/a.jar","sha256":"` + strings.Repeat("b", 64) + `"}]`}, "more than one entry"},
		{"seven drivers", "cdc-minimal.yaml", []string{"--set-json", `cdc.drivers=[` + strings.TrimSuffix(strings.Repeat(`{"kind":"oracle","url":"https://x.example/a.jar","sha256":"`+strings.Repeat("a", 64)+`"},`, 7), ",") + `]`}, "maxItems"},
		{"egress to every address", "cdc-full.yaml", []string{"--set-json", `cdc.egress.allow=[{"cidr":"0.0.0.0/0","ports":[3306]}]`}, "wider than /8"},
		{"egress wider than /8", "cdc-full.yaml", []string{"--set-json", `cdc.egress.allow=[{"cidr":"10.0.0.0/7","ports":[3306]}]`}, "wider than /8"},
		{"egress IPv6 wider than /32", "cdc-full.yaml", []string{"--set-json", `cdc.egress.allow=[{"cidr":"fd00::/16","ports":[3306]}]`}, "wider than /8"},
		{"egress that is no network", "cdc-full.yaml", []string{"--set-json", `cdc.egress.allow=[{"cidr":"db.example.com","ports":[3306]}]`}, "CIDR"},
		{"egress without a port", "cdc-full.yaml", []string{"--set-json", `cdc.egress.allow=[{"cidr":"10.20.0.0/24","ports":[]}]`}, "ports"},
		{"extraEnv owned by the sidecar wiring", "cdc-minimal.yaml", []string{"--set-json", `extraEnv=[{"name":"KINGRES_CDC_SOCKET","value":"/x"}]`}, "set by the chart"},
		{"extraEnv owned by the key wiring", "cdc-minimal.yaml", []string{"--set-json", `extraEnv=[{"name":"KINGRES_SECRETS_KEY_FILE","value":"/x"}]`}, "set by the chart"},
		{"a key Secret that is no name", "cdc-minimal.yaml", []string{"--set", "secrets.keySecret=Not_A_Name"}, "keySecret"},
	}
	_ = digest
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args := append([]string{"template", release, chartDir, "-n", namespace, "--api-versions", "traefik.io/v1alpha1", "-f", filepath.Join(valuesDir, c.file)}, c.extra...)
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

// What is allowed beside the refusals: the restriction without the sidecar (a native PostgreSQL mirror needs the egress rules and no runner), the sidecar with a bigger heap, and a key Secret alone.
func TestCdcAccepted(t *testing.T) {
	for _, extra := range [][]string{
		{"--set", "cdc.egress.restrict=true,cdc.egress.allow[0].cidr=10.20.0.0/24,cdc.egress.allow[0].ports[0]=5432"},
		{"--set", "cdc.runner.heapMB=1024,cdc.runner.resources.memory=4Gi"},
		{"--set", "secrets.keySecret=kdb-store-key"},
	} {
		if _, err := render(t, "cdc-minimal.yaml", extra...); err != nil {
			t.Errorf("%v: %v", extra, err)
		}
	}
	docs := mustRender(t, "default.yaml", "--set", "secrets.keySecret=kdb-store-key")
	spec := at(one(t, docs, "StatefulSet"), "spec", "template", "spec")
	if namedContainer(spec, "cdc-runner") != nil {
		t.Error("a sidecar for a key Secret alone")
	}
	if !mountNames(namedContainer(spec, "kingresd"))["secrets-key"] {
		t.Error("the key Secret is not mounted")
	}
}

// kingresd reads the heap of the runners from KINGRES_CDC_HEAP_MB; it must be the sidecar's own value, whatever it is.
func TestCdcHeapOfKingresdEqualsTheSidecars(t *testing.T) {
	for _, f := range []string{"cdc-minimal.yaml", "cdc-full.yaml"} {
		spec := at(one(t, mustRender(t, f), "StatefulSet"), "spec", "template", "spec")
		env := func(c string) string {
			for _, e := range at(namedContainer(spec, c), "env").([]any) {
				if str(e, "name") == "KINGRES_CDC_HEAP_MB" {
					return str(e, "value")
				}
			}
			return ""
		}
		if k, s := env("kingresd"), env("cdc-runner"); k == "" || k != s {
			t.Errorf("%s: kingresd has heap %q, the sidecar %q", f, k, s)
		}
	}
}
