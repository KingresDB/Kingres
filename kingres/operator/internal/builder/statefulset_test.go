// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package builder

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
)

const goldenDir = "../../../deploy/test/chart/golden/"

func cluster(mut func(*v1.KingresCluster)) *v1.KingresCluster {
	kc := &v1.KingresCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "rel", Namespace: "db"},
		Spec: v1.KingresClusterSpec{
			Servers: 3, PostgresMajor: 18, Version: "0.6.1",
			Image:       v1.ImageSpec{Repository: "kingres/kingres", Variant: "plain", PullPolicy: "IfNotPresent"},
			Resources:   v1.ResourcesSpec{Memory: "8Gi", CPU: "1"},
			Storage:     v1.StorageSpec{Size: "100Gi", AccessModes: []string{"ReadWriteOnce"}},
			Replication: v1.ReplicationSpec{StandbysPerGroup: 1},
			Auth:        v1.AuthSpec{SecretPrefix: "kdb"},
			TLS:         v1.TLSSpec{Mode: "secret", SecretName: "kdb-rest-tls"},
			Scheduling:  v1.SchedulingSpec{AntiAffinity: "preferred", TopologySpread: true},
		},
	}
	if mut != nil {
		mut(kc)
	}
	return kc
}

// stsFromGolden reads the StatefulSet that the chart renders for a set of values.
func stsFromGolden(t *testing.T, file string) *appsv1.StatefulSet {
	t.Helper()
	raw, err := os.ReadFile(goldenDir + file)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		if !strings.Contains(doc, "\nkind: StatefulSet\n") {
			continue
		}
		var s appsv1.StatefulSet
		if err := yaml.UnmarshalStrict([]byte(doc), &s); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		return &s
	}
	t.Fatalf("%s has no StatefulSet", file)
	return nil
}

// generic turns an object into a map with the labels that name the manager and
// the chart removed (design K12).
func generic(t *testing.T, o any) map[string]any {
	t.Helper()
	b, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	var strip func(v any)
	strip = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if l, ok := x["labels"].(map[string]any); ok {
				delete(l, "app.kubernetes.io/managed-by")
				delete(l, "helm.sh/chart")
			}
			for _, e := range x {
				strip(e)
			}
		case []any:
			for _, e := range x {
				strip(e)
			}
		}
	}
	strip(m)
	// Not set by the chart nor by the builder; the API server fills them.
	delete(m, "status")
	if md, ok := m["metadata"].(map[string]any); ok {
		delete(md, "creationTimestamp")
	}
	return m
}

func diff(a, b any, path string, out *[]string) {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			*out = append(*out, fmt.Sprintf("%s: %v vs %v", path, a, b))
			return
		}
		keys := map[string]bool{}
		for k := range x {
			keys[k] = true
		}
		for k := range y {
			keys[k] = true
		}
		var ks []string
		for k := range keys {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			diff(x[k], y[k], path+"."+k, out)
		}
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			*out = append(*out, fmt.Sprintf("%s: %v vs %v", path, a, b))
			return
		}
		for i := range x {
			diff(x[i], y[i], fmt.Sprintf("%s[%d]", path, i), out)
		}
	default:
		if !reflect.DeepEqual(a, b) {
			*out = append(*out, fmt.Sprintf("%s: builder %v, chart %v", path, a, b))
		}
	}
}

// T29 (K12): the pod of the operator and the pod of the chart are the same.
func TestStatefulSetEqualsTheChart(t *testing.T) {
	cases := []struct {
		golden string
		kc     *v1.KingresCluster
	}{
		{"default.golden.yaml", cluster(nil)},
		{"pg19-five.golden.yaml", cluster(func(c *v1.KingresCluster) {
			c.Spec.PostgresMajor, c.Spec.Servers = 19, 5
			c.Spec.Resources = v1.ResourcesSpec{Memory: "16Gi", CPU: "2"}
			c.Spec.Storage = v1.StorageSpec{Size: "500Gi", ClassName: "fast", AccessModes: []string{"ReadWriteOnce"}}
			c.Spec.Replication.StandbysPerGroup = 2
			c.Spec.Scheduling.AntiAffinity = "required"
			c.Spec.Auth.SecretPrefix, c.Spec.TLS.SecretName = "prod", "prod-rest-tls"
		})},
		{"one-server.golden.yaml", cluster(func(c *v1.KingresCluster) {
			c.Spec.Servers = 1
			c.Spec.Resources.Memory = "2Gi"
			c.Spec.Storage.Size = "10Gi"
			c.Spec.Replication.StandbysPerGroup = 0
			c.Spec.Scheduling.TopologySpread = true
		})},
		{"cdc-minimal.golden.yaml", cluster(func(c *v1.KingresCluster) {
			c.Spec.Cdc.Enabled = true
			c.Spec.Cdc.Runner.Digest = "sha256:" + strings.Repeat("1", 64)
		})},
		{"cdc-full.golden.yaml", cluster(func(c *v1.KingresCluster) {
			c.Spec.PostgresMajor = 19
			c.Spec.Resources = v1.ResourcesSpec{Memory: "16Gi", CPU: "1"}
			c.Spec.Storage.Size = "200Gi"
			c.Spec.Cdc = v1.CdcSpec{
				Enabled: true,
				Runner: v1.CdcRunnerSpec{
					Image: "registry.example/kingres/cdc-runner", Digest: "sha256:" + strings.Repeat("2", 64), HeapMB: 768, MaxRunners: 3, StateSize: "1Gi",
					Resources: v1.CdcResourcesSpec{Memory: "5Gi", CPU: "1"},
				},
				Drivers: []v1.CdcDriverSpec{
					{Kind: "oracle", URL: "https://mirror.example/drivers/ojdbc11-23.5.0.24.07.jar", SHA256: strings.Repeat("3", 64), AuthSecret: "mirror-login"},
					{Kind: "mysql", URL: "https://mirror.example/drivers/mysql-connector-j-9.1.0.jar", SHA256: strings.Repeat("4", 64)},
				},
			}
			c.Spec.Secrets.KeySecret = "kdb-store-key"
		})},
		{"ingress-traefik.golden.yaml", cluster(func(c *v1.KingresCluster) {
			c.Spec.PostgresMajor = 19
			c.Spec.Services.Console.Ingress = v1.IngressSpec{Enabled: true, TrustedProxyRanges: []string{"10.42.0.0/16"}}
		})},
	}
	for _, c := range cases {
		t.Run(c.golden, func(t *testing.T) {
			want := generic(t, stsFromGolden(t, c.golden))
			got, err := StatefulSet(c.kc)
			if err != nil {
				t.Fatal(err)
			}
			var d []string
			diff(generic(t, got), want, "", &d)
			if len(d) > 0 {
				t.Errorf("the builder and the chart differ:\n%s", strings.Join(d, "\n"))
			}
		})
	}
}

func TestBuilderDecisions(t *testing.T) {
	sts, err := StatefulSet(cluster(nil))
	if err != nil {
		t.Fatal(err)
	}
	if sts.Spec.UpdateStrategy.Type != appsv1.OnDeleteStatefulSetStrategyType || sts.Spec.PodManagementPolicy != appsv1.ParallelPodManagement {
		t.Errorf("the StatefulSet must be OnDelete and Parallel")
	}
	if p := sts.Spec.PersistentVolumeClaimRetentionPolicy; p == nil || p.WhenDeleted != appsv1.RetainPersistentVolumeClaimRetentionPolicyType || p.WhenScaled != appsv1.RetainPersistentVolumeClaimRetentionPolicyType {
		t.Errorf("claims must be retained")
	}
	if sts.Labels["app.kubernetes.io/managed-by"] != "kingres-operator" {
		t.Errorf("managed-by %q", sts.Labels["app.kubernetes.io/managed-by"])
	}
	if got := Image(cluster(func(c *v1.KingresCluster) {
		c.Spec.Image.Variant = "full"
		c.Spec.Image.Digest = "sha256:" + strings.Repeat("0", 64)
	})); got != "kingres/kingres:0.6.1-pg18-full@sha256:"+strings.Repeat("0", 64) {
		t.Errorf("image %s", got)
	}
	if _, err := StatefulSet(cluster(func(c *v1.KingresCluster) { c.Spec.Resources.Memory = "8G" })); err == nil {
		t.Errorf("a memory without a binary suffix was accepted")
	}
	if got := TLSSecret(cluster(func(c *v1.KingresCluster) { c.Spec.TLS = v1.TLSSpec{Mode: "operator"} })); got != "rel-rest-tls" {
		t.Errorf("tls secret %s", got)
	}
}

// docsOf returns the objects of a golden file of the chart by kind and name.
func docOf(t *testing.T, file, kind, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(goldenDir + file)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		var m map[string]any
		if err := yaml.Unmarshal([]byte(doc), &m); err != nil || m == nil {
			continue
		}
		md, _ := m["metadata"].(map[string]any)
		if m["kind"] == kind && md["name"] == name {
			return m
		}
	}
	t.Fatalf("%s has no %s %s", file, kind, name)
	return nil
}

// K12 for the other objects: the Services, the account, the budget and the
// policy are the chart's, except that the operator has no formation Job.
func TestOwnedObjectsEqualTheChart(t *testing.T) {
	kc := cluster(func(c *v1.KingresCluster) { c.Spec.NetworkPolicy.Enabled = true })
	cases := []struct {
		kind, name string
		obj        any
	}{
		{"ServiceAccount", "rel", ServiceAccount(kc)},
		{"Service", "kingres-hl", HeadlessService(kc)},
		{"Service", "rel-client", ClientService(kc)},
		{"Service", "rel-console", ConsoleService(kc)},
		{"PodDisruptionBudget", "rel", PodDisruptionBudget(kc, 1)},
		{"NetworkPolicy", "rel", NetworkPolicy(kc, "")},
	}
	for _, c := range cases {
		t.Run(c.kind+"/"+c.name, func(t *testing.T) {
			want := docOf(t, "default.golden.yaml", c.kind, c.name)
			if c.kind == "NetworkPolicy" {
				// The chart admits its formation Job to the console port; the operator has none.
				rule := want["spec"].(map[string]any)["ingress"].([]any)[1].(map[string]any)
				from := rule["from"].([]any)
				rule["from"] = from[1:]
			}
			var d []string
			diff(generic(t, c.obj), generic(t, want), "", &d)
			if len(d) > 0 {
				t.Errorf("differs from the chart:\n%s", strings.Join(d, "\n"))
			}
		})
	}
}

func TestNetworkPolicyOffAndClients(t *testing.T) {
	if NetworkPolicy(cluster(nil), "") != nil {
		t.Errorf("a policy with enabled false")
	}
	kc := cluster(func(c *v1.KingresCluster) {
		c.Spec.NetworkPolicy.Enabled = true
		c.Spec.NetworkPolicy.ClientSelectors = []v1.NetworkPeer{{PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}}}
	})
	np := NetworkPolicy(kc, "")
	if len(np.Spec.Ingress) != 3 || np.Spec.Ingress[2].Ports[0].Port.IntValue() != 5432 {
		t.Errorf("%+v", np.Spec.Ingress)
	}
	for _, r := range np.Spec.Ingress {
		if len(r.From) == 0 {
			t.Errorf("a rule without peers admits everyone")
		}
	}
}

func TestPDBRule(t *testing.T) {
	for _, c := range []struct {
		healthy, busy bool
		want          int
	}{{true, false, 1}, {false, false, 0}, {true, true, 0}, {false, true, 0}} {
		if got := PDBMaxUnavailable(c.healthy, c.busy); got != c.want {
			t.Errorf("%+v: %d", c, got)
		}
	}
}

func TestConsoleServicePolicyForExternalTypes(t *testing.T) {
	kc := cluster(func(c *v1.KingresCluster) {
		c.Spec.Services.Console.Type = "LoadBalancer"
		c.Spec.Services.Console.LoadBalancerSourceRanges = []string{"10.0.0.0/8"}
	})
	s := ConsoleService(kc)
	if s.Spec.ExternalTrafficPolicy != "Local" || len(s.Spec.LoadBalancerSourceRanges) != 1 {
		t.Errorf("%+v", s.Spec)
	}
}

// M6: the operator may run in another namespace than the cluster; its pods are
// matched in its own namespace.
func TestNetworkPolicyAdmitsTheOperatorFromItsNamespace(t *testing.T) {
	kc := cluster(func(c *v1.KingresCluster) { c.Spec.NetworkPolicy.Enabled = true })
	np := NetworkPolicy(kc, "kingres-system")
	peer := np.Spec.Ingress[1].From[0]
	if peer.NamespaceSelector == nil || peer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "kingres-system" || peer.PodSelector == nil {
		t.Fatalf("%+v", peer)
	}
	// A selector that the user gave wins.
	kc.Spec.NetworkPolicy.OperatorSelector = &v1.NetworkPeer{PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"x": "y"}}}
	got := NetworkPolicy(kc, "kingres-system").Spec.Ingress[1].From[0]
	if got.PodSelector.MatchLabels["x"] != "y" || got.NamespaceSelector != nil && got.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] != "kingres-system" {
		t.Errorf("%+v", got)
	}
}

// The PostgreSQL certificate names the client Service in every form an application uses, so that sslmode=verify-full works through it.
func TestClientServiceNamesAreInTheEnvironment(t *testing.T) {
	kc := cluster(nil)
	kc.Name, kc.Namespace = "kdb", "shop"
	want := "kdb-client,kdb-client.shop,kdb-client.shop.svc,kdb-client.shop.svc.cluster.local"
	if got := ClientServiceDNSNames(kc); got != want {
		t.Fatalf("%q", got)
	}
	sts, err := StatefulSet(kc)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range sts.Spec.Template.Spec.Containers[0].Env {
		if e.Name == "KINGRES_CERTIFICATE_DNS_NAMES" {
			if e.Value != want {
				t.Errorf("%q", e.Value)
			}
			return
		}
	}
	t.Fatal("KINGRES_CERTIFICATE_DNS_NAMES is not set")
}
