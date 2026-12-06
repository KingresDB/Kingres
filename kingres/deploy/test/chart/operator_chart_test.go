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
	"sort"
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
					if r.has("statefulsets") && (r.can("delete") && len(r.names) == 0 || r.can("deletecollection")) {
						t.Errorf("%s: the operator may delete a StatefulSet without a name (the finalizer needs delete by name, found on kind)", ns)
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
					if (r.has("ingresses") || r.has("middlewares")) && !ingressOn {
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
			if leases != 2 {
				t.Errorf("leases rules appear %d times, want 2 (create, and get and update by name) in the operator namespace only", leases)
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
		"db":             {"prod-ca-bundle", "prod-rest-ca", "prod-rest-tls", "prodsecrets-admin-bootstrap", "prodsecrets-formation", "prodsecrets-metrics", "prodsecrets-operator", "mine"},
		"dbtest":         {"test-admin-bootstrap", "test-ca-bundle", "test-formation", "test-metrics", "test-operator", "test-rest-ca", "test-rest-tls"},
		"kingres-system": nil,
	}
	for ns, names := range want {
		sort.Strings(names)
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
			// The watched namespaces are those of the listed clusters and no other: the cache needs list and watch there.
			if name == "multi-namespace.yaml" && !strings.Contains(args, "--watch-namespaces=db,dbtest") {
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

// The exact verbs of the Role of a cluster namespace (review M9): nothing the code does
// not do. A verb that changes an object is limited to names; get, list and watch of
// objects and create are not; a Secret is never listed or watched.
func TestOperatorRoleIsExactlyWhatTheCodeDoes(t *testing.T) {
	want := map[string][]string{ // resource -> the verbs, over all rules
		"kingresclusters":            {"get", "list", "patch", "update", "watch"},
		"kingresclusters/status":     {"get", "patch", "update"},
		"kingresclusters/finalizers": {"update"},
		"statefulsets":               {"create", "delete", "get", "list", "patch", "update", "watch"},
		"pods":                       {"delete", "get", "list", "watch"},
		"persistentvolumeclaims":     {"get", "list", "watch"},
		"pods/log":                   {"get"},
		"services":                   {"create", "delete", "get", "list", "patch", "update", "watch"},
		"configmaps":                 {"create", "get", "list", "update", "watch"},
		"serviceaccounts":            {"create", "delete", "get", "list", "patch", "update", "watch"},
		"poddisruptionbudgets":       {"create", "delete", "get", "list", "patch", "update", "watch"},
		"networkpolicies":            {"create", "delete", "get", "list", "patch", "update", "watch"},
		"secrets":                    {"create", "delete", "get", "update"},
		"events":                     {"create", "patch"},
	}
	for _, name := range opValueSets(t) {
		t.Run(name, func(t *testing.T) {
			docs := mustRenderOp(t, name)
			ingress := name == "multi-namespace.yaml"
			for _, role := range find(docs, "Role") {
				ns := str(role, "metadata", "namespace")
				got := map[string]map[string]bool{}
				for _, r := range rulesOf(role) {
					for _, res := range r.resources {
						if got[res] == nil {
							got[res] = map[string]bool{}
						}
						for _, v := range r.verbs {
							got[res][v] = true
							// The one exception is delete on pods: a Role cannot name a pod by a pattern, and the operator deletes only the pod that the image run awaits (UID precondition).
							// A verb that changes an object has names; so has every verb on a Secret except create.
							changes := v == "update" || v == "patch" || v == "delete" || v == "deletecollection"
							if (changes || res == "secrets" && v != "create") && len(r.names) == 0 && res != "events" && !(res == "pods" && v == "delete") {
								t.Errorf("%s: %s %s without resourceNames", ns, v, res)
							}
						}
					}
				}
				if ns == "kingres-system" && len(got) > 0 {
					// The operator namespace has a cluster only in default.yaml.
					if name == "multi-namespace.yaml" {
						if len(got) != 2 || !got["events"]["create"] || !got["leases"]["create"] {
							t.Errorf("%s: a namespace without a listed cluster holds %v", ns, got)
						}
						continue
					}
				}
				for res, verbs := range want {
					var have []string
					for v := range got[res] {
						have = append(have, v)
					}
					sort.Strings(have)
					if !reflect.DeepEqual(have, verbs) {
						t.Errorf("%s %s: verbs %v, want %v", ns, res, have, verbs)
					}
				}
				for res := range got {
					if _, ok := want[res]; !ok && res != "leases" && !((res == "ingresses" || res == "middlewares") && ingress) && !(res == "certificates" && name == "policies.yaml") {
						t.Errorf("%s: the Role reaches %s, which the code does not use", ns, res)
					}
				}
			}
		})
	}
}

// The CRD is kept when the operator is uninstalled: its removal deletes every cluster.
func TestOperatorCRDIsKeptOnUninstall(t *testing.T) {
	crd := one(t, mustRenderOp(t, "default.yaml"), "CustomResourceDefinition")
	if str(crd, "metadata", "annotations", "helm.sh/resource-policy") != "keep" {
		t.Errorf("annotations %v", at(crd, "metadata", "annotations"))
	}
}

// The network policy admits the operator from its own namespace.
func TestOperatorIsToldItsNamespace(t *testing.T) {
	d := one(t, mustRenderOp(t, "default.yaml"), "Deployment")
	args := fmt.Sprint(at(d, "spec", "template", "spec", "containers", 0, "args"))
	if !strings.Contains(args, "--operator-namespace=kingres-system") {
		t.Errorf("args %s", args)
	}
}

// The admission policy is off by default and, when on, lists the Secrets of the listed
// clusters only and the namespaces they live in.
func TestOperatorAdmissionPolicy(t *testing.T) {
	for _, d := range mustRenderOp(t, "default.yaml") {
		if k := str(d, "kind"); k == "ValidatingAdmissionPolicy" || k == "ValidatingAdmissionPolicyBinding" {
			t.Fatalf("%s rendered by default", k)
		}
	}
	docs := mustRenderOp(t, "multi-namespace.yaml", "--set", "admissionPolicy.enabled=true")
	p := one(t, docs, "ValidatingAdmissionPolicy")
	b := one(t, docs, "ValidatingAdmissionPolicyBinding")
	if str(b, "spec", "policyName") != str(p, "metadata", "name") || fmt.Sprint(at(b, "spec", "validationActions")) != "[Deny]" {
		t.Errorf("binding %v", at(b, "spec"))
	}
	text := fmt.Sprint(at(p, "spec"))
	for _, want := range []string{"system:serviceaccount:kingres-system:kingres-operator", "prodsecrets-formation", "mine", "test-rest-tls", "prod-rest-tls", "host path", "hostNetwork", "privileged", "secretKeyRef", "serviceAccountName", "projected"} {
		if !strings.Contains(text, want) {
			t.Errorf("the policy does not mention %q", want)
		}
	}
	if strings.Contains(text, "prodsecrets-operator") {
		t.Errorf("the policy lets a pod mount the operator's own Secret")
	}
	ns := fmt.Sprint(at(b, "spec", "matchResources", "namespaceSelector", "matchExpressions", 0, "values"))
	if ns != "[db dbtest kingres-system]" {
		t.Errorf("namespaces %s", ns)
	}
	if str(p, "spec", "failurePolicy") != "Fail" {
		t.Errorf("failure policy %v", at(p, "spec", "failurePolicy"))
	}
}

// The verbs on Certificates exist only with certManager.enabled, and then by name.
func TestOperatorCertificateVerbsOnlyWhenAsked(t *testing.T) {
	has := func(docs []Doc) (rule, bool) {
		for _, role := range find(docs, "Role") {
			for _, r := range rulesOf(role) {
				if r.has("certificates") {
					return r, true
				}
			}
		}
		return rule{}, false
	}
	if _, ok := has(mustRenderOp(t, "multi-namespace.yaml")); ok {
		t.Fatalf("certificate verbs without certManager.enabled")
	}
	docs := mustRenderOp(t, "multi-namespace.yaml", "--set", "certManager.enabled=true")
	got := map[string]bool{}
	for _, role := range find(docs, "Role") {
		for _, r := range rulesOf(role) {
			if !r.has("certificates") {
				continue
			}
			for _, v := range r.verbs {
				if (v == "update" || v == "patch" || v == "delete") && len(r.names) == 0 {
					t.Errorf("%s certificates without resourceNames", v)
				}
				got[v] = true
			}
			for _, n := range r.names {
				if n != "prod-rest" && n != "test-rest" {
					t.Errorf("certificate name %q", n)
				}
			}
		}
	}
	for _, v := range []string{"get", "list", "watch", "create", "update", "patch", "delete"} {
		if !got[v] {
			t.Errorf("verb %s missing", v)
		}
	}
}

// The Ingress verbs that change an object are limited to the console Ingress of each listed cluster.
func TestOperatorIngressVerbsAreOnlyForTheConsoleIngress(t *testing.T) {
	docs := mustRenderOp(t, "multi-namespace.yaml")
	want := map[string][]string{"db": {"prod-console"}, "dbtest": {"test-console"}}
	seen := 0
	for _, role := range find(docs, "Role") {
		ns := str(role, "metadata", "namespace")
		for _, r := range rulesOf(role) {
			if !r.has("ingresses") || !r.can("update") {
				continue
			}
			seen++
			got := append([]string{}, r.names...)
			sort.Strings(got)
			if !reflect.DeepEqual(got, want[ns]) {
				t.Errorf("%s: ingress names %v, want %v", ns, got, want[ns])
			}
		}
	}
	if seen != 2 {
		t.Errorf("%d namespaces with ingress update verbs, want 2", seen)
	}
}

// Every namespace that the operator watches has a Role that lists and watches KingresClusters: a
// watched namespace without it makes an informer that never syncs (found on a cluster).
func TestOperatorWatchesOnlyNamespacesWhereItMayListClusters(t *testing.T) {
	for _, name := range opValueSets(t) {
		t.Run(name, func(t *testing.T) {
			docs := mustRenderOp(t, name)
			d := one(t, docs, "Deployment")
			var watch []string
			for _, a := range at(d, "spec", "template", "spec", "containers", 0, "args").([]any) {
				if s, ok := a.(string); ok && strings.HasPrefix(s, "--watch-namespaces=") {
					watch = strings.Split(strings.TrimPrefix(s, "--watch-namespaces="), ",")
				}
			}
			if len(watch) == 0 || watch[0] == "" {
				t.Fatalf("no watched namespace")
			}
			for _, ns := range watch {
				ok := false
				for _, role := range find(docs, "Role") {
					if str(role, "metadata", "namespace") != ns {
						continue
					}
					for _, r := range rulesOf(role) {
						if r.has("kingresclusters") && r.can("list") && r.can("watch") && len(r.names) == 0 {
							ok = true
						}
					}
				}
				if !ok {
					t.Errorf("namespace %s is watched but no Role there lists and watches kingresclusters", ns)
				}
			}
		})
	}
}

// The verb create on pods is given only with imageCheck.enabled, and then together with the admission policy that narrows what the operator's account may create to the check pod.
func TestOperatorMayCreatePodsOnlyWithTheImageCheckPolicy(t *testing.T) {
	canCreate := func(docs []Doc) bool {
		for _, role := range find(docs, "Role") {
			for _, r := range rulesOf(role) {
				if r.has("pods") && r.can("create") {
					return true
				}
			}
		}
		return false
	}
	for _, name := range opValueSets(t) {
		docs := mustRenderOp(t, name)
		if canCreate(docs) {
			t.Errorf("%s: pods/create without imageCheck.enabled", name)
		}
		for _, d := range docs {
			if str(d, "kind") == "ValidatingAdmissionPolicy" && str(d, "metadata", "name") == "kingres-operator-image-check" {
				t.Errorf("%s: the image check policy without imageCheck.enabled", name)
			}
		}
	}
	docs := mustRenderOp(t, "multi-namespace.yaml", "--set", "imageCheck.enabled=true", "--set", "imageCheck.imageRepository=registry.example/kingres")
	for _, role := range find(docs, "Role") {
		ns := str(role, "metadata", "namespace")
		for _, r := range rulesOf(role) {
			if r.has("pods") && r.can("create") && (len(r.names) != 0 || len(r.verbs) != 1) {
				t.Errorf("%s: pods create is not a rule of its own: %v %v", ns, r.verbs, r.names)
			}
		}
	}
	if !canCreate(docs) {
		t.Fatal("imageCheck.enabled gives no pods/create")
	}
	var p, b Doc
	for _, d := range docs {
		switch {
		case str(d, "kind") == "ValidatingAdmissionPolicy" && str(d, "metadata", "name") == "kingres-operator-image-check":
			p = d
		case str(d, "kind") == "ValidatingAdmissionPolicyBinding" && str(d, "metadata", "name") == "kingres-operator-image-check":
			b = d
		}
	}
	if p == nil || b == nil {
		t.Fatal("the image check policy or its binding is not rendered")
	}
	if str(b, "spec", "policyName") != "kingres-operator-image-check" || fmt.Sprint(at(b, "spec", "validationActions")) != "[Deny]" || str(p, "spec", "failurePolicy") != "Fail" {
		t.Errorf("binding %v policy %v", at(b, "spec"), at(p, "spec", "failurePolicy"))
	}
	text := fmt.Sprint(at(p, "spec"))
	for _, want := range []string{"system:serviceaccount:kingres-system:kingres-operator", "registry.example/kingres", "@sha256:", "image-check", "nodeName", "volumes", "automountServiceAccountToken", "hostNetwork", "privileged", "'Never'"} {
		if !strings.Contains(text, want) {
			t.Errorf("the policy does not mention %q", want)
		}
	}
	if ns := fmt.Sprint(at(b, "spec", "matchResources", "namespaceSelector", "matchExpressions", 0, "values")); ns != "[db dbtest kingres-system]" {
		t.Errorf("namespaces %s", ns)
	}
	// the one cluster-scoped grant: get of the binding of the policy, by name
	cr := one(t, docs, "ClusterRole")
	if str(cr, "metadata", "name") != "kingres-operator-image-check" {
		t.Errorf("cluster role %v", at(cr, "metadata"))
	}
	rs := rulesOf(cr)
	if len(rs) != 1 || !rs[0].has("validatingadmissionpolicybindings") || !rs[0].has("validatingadmissionpolicies") || len(rs[0].verbs) != 1 || rs[0].verbs[0] != "get" || len(rs[0].names) != 1 || rs[0].names[0] != "kingres-operator-image-check" {
		t.Errorf("the cluster role is not get of the one binding: %+v", rs)
	}
	one(t, docs, "ClusterRoleBinding")
	// a list of repositories and the single value both work
	docs = mustRenderOp(t, "multi-namespace.yaml", "--set", "imageCheck.enabled=true", "--set", "imageCheck.imageRepository=", "--set", "imageCheck.imageRepositories[0]=a.example/x", "--set", "imageCheck.imageRepositories[1]=b.example/y")
	if text := fmt.Sprint(at(one(t, docs, "ValidatingAdmissionPolicy"), "spec", "variables")); !strings.Contains(text, "a.example/x") || !strings.Contains(text, "b.example/y") || strings.Contains(text, "kingres/kingres") {
		t.Errorf("repositories: %s", text)
	}}
