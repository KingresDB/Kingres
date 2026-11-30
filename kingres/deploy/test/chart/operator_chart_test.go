// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chart

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Render tests of the chart kingres-operator, in the style of the cluster chart's.

const (
	operatorChartDir  = "../../helm/kingres-operator"
	operatorValuesDir = "values-operator"
	generatedCRD      = "../../../operator/config/crd/bases/db.kingresdb.com_kingresclusters.yaml"
)

func renderOp(t testing.TB, valuesFile string, extra ...string) (string, error) {
	t.Helper()
	args := []string{"template", "kop", operatorChartDir, "-n", "kingres-system"}
	if valuesFile != "" {
		args = append(args, "-f", filepath.Join(operatorValuesDir, valuesFile))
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

func mustRenderOp(t testing.TB, valuesFile string, extra ...string) []Doc {
	t.Helper()
	out, err := renderOp(t, valuesFile, extra...)
	if err != nil {
		t.Fatal(err)
	}
	return parse(t, out)
}

func opValueSets(t testing.TB) []string {
	m, err := filepath.Glob(filepath.Join(operatorValuesDir, "*.yaml"))
	if err != nil || len(m) == 0 {
		t.Fatalf("no operator value sets: %v", err)
	}
	var n []string
	for _, f := range m {
		n = append(n, filepath.Base(f))
	}
	return n
}

func TestOperatorChartGolden(t *testing.T) {
	for _, name := range opValueSets(t) {
		t.Run(name, func(t *testing.T) {
			out, err := renderOp(t, name)
			if err != nil {
				t.Fatal(err)
			}
			g := filepath.Join(goldenDir, "operator-"+strings.TrimSuffix(name, ".yaml")+".golden.yaml")
			if *update {
				if err := os.WriteFile(g, []byte(out), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(g)
			if err != nil {
				t.Fatalf("%v (run with -update)", err)
			}
			if string(want) != out {
				t.Errorf("the rendering of %s differs from %s; run with -update and read the diff", name, g)
			}
		})
	}
}

func TestOperatorChartRefusals(t *testing.T) {
	cases := []struct {
		name  string
		extra []string
		want  string
	}{
		{"no managed clusters", []string{"--set", "managedClusters=null"}, "managedClusters"},
		{"an entry without a name", []string{"--set-json", `managedClusters=[{"namespace":"db"}]`}, "name"},
		{"a name that is not a DNS label", []string{"--set-json", `managedClusters=[{"name":"Bad_Name"}]`}, "managedClusters"},
		{"a name that makes the id too long", []string{"--set-json", `managedClusters=[{"name":"` + strings.Repeat("a", 44) + `"}]`}, "managedClusters"},
		{"an unknown field of an entry", []string{"--set-json", `managedClusters=[{"name":"a","all":true}]`}, "managedClusters"},
		{"a bad digest", []string{"--set", "image.digest=latest"}, "digest"},
		{"a bad pull policy", []string{"--set", "image.pullPolicy=Sometimes"}, "pullPolicy"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := renderOp(t, "default.yaml", c.extra...)
			if err == nil {
				t.Fatalf("rendered; want a refusal about %s", c.want)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("the refusal does not say %q:\n%v", c.want, err)
			}
		})
	}
	if _, err := renderOp(t, "default.yaml", "--set", "crds.install=false"); err != nil {
		t.Errorf("crds.install=false: %v", err)
	}
}

type rule struct {
	groups, resources, verbs, names []string
}

func rulesOf(role Doc) []rule {
	var rs []rule
	list := func(v any) []string {
		var s []string
		for _, e := range v.([]any) {
			s = append(s, e.(string))
		}
		return s
	}
	for _, r := range at(role, "rules").([]any) {
		x := rule{groups: list(at(r, "apiGroups")), resources: list(at(r, "resources")), verbs: list(at(r, "verbs"))}
		if n := at(r, "resourceNames"); n != nil {
			x.names = list(n)
		}
		rs = append(rs, x)
	}
	return rs
}

func (r rule) has(res string) bool {
	for _, x := range r.resources {
		if x == res {
			return true
		}
	}
	return false
}

func (r rule) can(verb string) bool {
	for _, v := range r.verbs {
		if v == verb || v == "*" {
			return true
		}
	}
	return false
}

// T18, as far as the chart goes: what the Role grants and what it does not.
func TestOperatorRoleIsLeastPrivilege(t *testing.T) {
	for _, name := range opValueSets(t) {
		t.Run(name, func(t *testing.T) {
			docs := mustRenderOp(t, name)
			if len(find(docs, "ClusterRole")) != 0 || len(find(docs, "ClusterRoleBinding")) != 0 {
				t.Errorf("a cluster-wide role was rendered")
			}
			roles := find(docs, "Role")
			if len(roles) == 0 {
				t.Fatal("no Role")
			}
			ingressOn := name == "multi-namespace.yaml"
			leases := 0
			for _, role := range roles {
				ns := str(role, "metadata", "namespace")
				for _, r := range rulesOf(role) {
					for _, v := range append(append([]string{}, r.verbs...), r.resources...) {
						if v == "*" {
							t.Errorf("%s: a wildcard", ns)
						}
					}
					if r.has("pods/exec") || r.has("pods/attach") || r.has("pods/portforward") || r.has("nodes") {
						t.Errorf("%s: reaches %v", ns, r.resources)
					}
					if r.has("pods") && (r.can("create") || r.can("patch") || r.can("update")) {
						t.Errorf("%s: the operator may create or change pods (default: no pods/create, K4)", ns)
					}
					if r.has("persistentvolumeclaims") && (r.can("create") || r.can("delete") || r.can("patch") || r.can("update") || r.can("deletecollection")) {
						t.Errorf("%s: the operator may change a volume claim (K4)", ns)
					}
					if r.has("statefulsets") && (r.can("delete") || r.can("deletecollection")) {
						t.Errorf("%s: the operator may delete a StatefulSet", ns)
					}
					if r.has("kingresclusters") && r.can("delete") {
						t.Errorf("%s: the operator may delete a KingresCluster", ns)
					}
					if r.has("secrets") {
						if r.can("list") || r.can("watch") || r.can("deletecollection") || r.can("patch") {
							t.Errorf("%s: secrets %v", ns, r.verbs)
						}
						if (r.can("get") || r.can("update") || r.can("delete")) && len(r.names) == 0 {
							t.Errorf("%s: secrets are read without names", ns)
						}
						if r.can("create") && (len(r.names) != 0 || len(r.verbs) != 1) {
							t.Errorf("%s: create is not alone", ns)
						}
					}
					if r.has("ingresses") && !ingressOn {
						t.Errorf("%s: ingress verbs without ingress.enabled", ns)
					}
					if r.has("leases") {
						leases++
						if ns != "kingres-system" {
							t.Errorf("leases in %s", ns)
						}
					}
				}
			}
			if leases != 1 {
				t.Errorf("leases rule appears %d times, want once (the operator's own namespace)", leases)
			}
			if ingressOn {
				found := false
				for _, role := range roles {
					for _, r := range rulesOf(role) {
						found = found || r.has("ingresses")
					}
				}
				if !found {
					t.Errorf("ingress.enabled but no ingress verbs")
				}
			}
			// Every binding names the operator's service account in its own namespace.
			for _, b := range find(docs, "RoleBinding") {
				sub := at(b, "subjects", 0)
				if str(sub, "name") != "kingres-operator" || str(sub, "namespace") != "kingres-system" {
					t.Errorf("subject %v", sub)
				}
			}
			if len(find(docs, "RoleBinding")) != len(roles) {
				t.Errorf("%d bindings for %d roles", len(find(docs, "RoleBinding")), len(roles))
			}
		})
	}
}

func TestOperatorSecretsByNameOfTheListedClusters(t *testing.T) {
	docs := mustRenderOp(t, "multi-namespace.yaml")
	byNs := map[string][]string{}
	for _, role := range find(docs, "Role") {
		for _, r := range rulesOf(role) {
			if r.has("secrets") && r.can("get") {
				byNs[str(role, "metadata", "namespace")] = r.names
			}
		}
	}
	want := map[string][]string{
		"db":            {"prodsecrets-admin-bootstrap", "prodsecrets-operator", "prodsecrets-formation", "prodsecrets-metrics", "prod-rest-tls", "prod-rest-ca", "prod-ca-bundle"},
		"dbtest":        {"test-admin-bootstrap", "test-operator", "test-formation", "test-metrics", "test-rest-tls", "test-rest-ca", "test-ca-bundle"},
		"kingres-system": nil,
	}
	for ns, names := range want {
		if !reflect.DeepEqual(byNs[ns], names) && !(len(names) == 0 && len(byNs[ns]) == 0) {
			t.Errorf("%s: secrets %v, want %v", ns, byNs[ns], names)
		}
	}
	// The operator's own namespace has no cluster listed, so it reads no Secret.
	if len(byNs["kingres-system"]) != 0 {
		t.Errorf("the operator's namespace may read %v", byNs["kingres-system"])
	}
}

func TestOperatorDeployment(t *testing.T) {
	for _, name := range opValueSets(t) {
		t.Run(name, func(t *testing.T) {
			docs := mustRenderOp(t, name)
			d := one(t, docs, "Deployment")
			spec := at(d, "spec", "template", "spec")
			ps := at(spec, "securityContext")
			if at(ps, "runAsNonRoot") != true || at(ps, "runAsUser") != 10001 || str(ps, "seccompProfile", "type") != "RuntimeDefault" {
				t.Errorf("pod security: %v", ps)
			}
			if at(spec, "hostNetwork") != false || at(spec, "hostPID") != false || at(spec, "hostIPC") != false {
				t.Errorf("host namespaces")
			}
			c := at(spec, "containers", 0)
			sc := at(c, "securityContext")
			if at(sc, "readOnlyRootFilesystem") != true || at(sc, "allowPrivilegeEscalation") != false || at(sc, "privileged") != false {
				t.Errorf("container security: %v", sc)
			}
			if drop, _ := at(sc, "capabilities", "drop").([]any); len(drop) != 1 || drop[0] != "ALL" {
				t.Errorf("capabilities: %v", drop)
			}
			args := fmt.Sprint(at(c, "args"))
			for _, want := range []string{"manager", "--leader-elect=true", "--leader-election-namespace=kingres-system", "--watch-namespaces="} {
				if !strings.Contains(args, want) {
					t.Errorf("args %s lack %s", args, want)
				}
			}
			if str(c, "livenessProbe", "httpGet", "path") != "/healthz" || str(c, "readinessProbe", "httpGet", "path") != "/readyz" {
				t.Errorf("probes")
			}
			img := str(c, "image")
			switch name {
			case "default.yaml":
				if img != "kingres/operator:0.3.0" {
					t.Errorf("image %s", img)
				}
			case "multi-namespace.yaml":
				if img != "kingres/operator:0.3.1@sha256:"+strings.Repeat("0", 64) {
					t.Errorf("image %s", img)
				}
			}
			if at(d, "spec", "replicas") == nil {
				t.Errorf("no replicas")
			}
			// The watched namespaces are those of the listed clusters and the operator's own.
			if name == "multi-namespace.yaml" && !strings.Contains(args, "--watch-namespaces=db,dbtest,kingres-system") {
				t.Errorf("watch: %s", args)
			}
		})
	}
}

// The CRD of the chart is the generated CRD (no drift between the two), and it
// is not rendered with crds.install=false.
func TestOperatorChartCarriesTheGeneratedCRD(t *testing.T) {
	raw, err := os.ReadFile(generatedCRD)
	if err != nil {
		t.Fatal(err)
	}
	var want Doc
	if err := yaml.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	crd := one(t, mustRenderOp(t, "default.yaml"), "CustomResourceDefinition")
	if !reflect.DeepEqual(crd, want) {
		t.Errorf("the CRD of the chart differs from operator/config/crd/bases: run kingres/operator/scripts/generate.sh")
	}
	if str(crd, "spec", "group") != "db.kingresdb.com" {
		t.Errorf("group %s", str(crd, "spec", "group"))
	}
	off := mustRenderOp(t, "default.yaml", "--set", "crds.install=false")
	if len(find(off, "CustomResourceDefinition")) != 0 {
		t.Errorf("the CRD is rendered with crds.install=false")
	}
}

func TestOperatorChartHasNoSecretAndNoClusterObjects(t *testing.T) {
	for _, name := range opValueSets(t) {
		docs := mustRenderOp(t, name)
		for _, k := range []string{"Secret", "StatefulSet", "PersistentVolumeClaim", "ValidatingWebhookConfiguration", "MutatingWebhookConfiguration"} {
			if len(find(docs, k)) != 0 {
				t.Errorf("%s: the chart renders a %s", name, k)
			}
		}
	}
}
