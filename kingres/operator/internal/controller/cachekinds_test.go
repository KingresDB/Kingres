// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
)

const (
	operatorChartDir  = "../../../deploy/helm/kingres-operator"
	operatorValuesDir = "../../../deploy/test/chart/values-operator"
)

// resourceOf maps a kind that the controller reads to its group and resource.
var resourceOf = map[string][2]string{
	"KingresCluster":        {"db.kingresdb.com", "kingresclusters"},
	"StatefulSet":           {"apps", "statefulsets"},
	"Service":               {"", "services"},
	"ServiceAccount":        {"", "serviceaccounts"},
	"PodDisruptionBudget":   {"policy", "poddisruptionbudgets"},
	"NetworkPolicy":         {"networking.k8s.io", "networkpolicies"},
	"ConfigMap":             {"", "configmaps"},
	"Pod":                   {"", "pods"},
	"PersistentVolumeClaim": {"", "persistentvolumeclaims"},
	"Ingress":               {"networking.k8s.io", "ingresses"},
	"Secret":                {"", "secrets"},
}

// recorder notes the kind of every object that the controller reads through its (cached)
// client; reads of the uncached reader do not pass here.
type recorder struct {
	mu    sync.Mutex
	kinds map[string]bool
}

func (rc *recorder) funcs(l *live) interceptor.Funcs {
	add := func(obj runtime.Object) {
		k := ""
		if u, ok := obj.(*unstructured.Unstructured); ok {
			k = "unstructured:" + u.GetKind()
		} else if gvk, err := apiutil.GVKForObject(obj, l.r.Scheme); err == nil {
			k = strings.TrimSuffix(gvk.Kind, "List")
		}
		rc.mu.Lock()
		rc.kinds[k] = true
		rc.mu.Unlock()
	}
	return interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			add(obj)
			return c.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			add(list)
			return c.List(ctx, list, opts...)
		},
	}
}

func uncachedNames() map[string]bool {
	out := map[string]bool{}
	for _, o := range UncachedKinds() {
		out[reflect.TypeOf(o).Elem().Name()] = true
	}
	return out
}

// TestEveryCachedKindHasListAndWatchInEveryValuesSet runs the controller through the
// paths that read objects (formation, the Ingress, cert-manager, the drain, deletion),
// notes each kind it reads through the cached client, and requires that the Role that the
// operator chart renders for EVERY set of values grants list and watch on that kind in
// every namespace that holds a cluster. A kind that the cache would need and the chart
// does not always grant would make an informer that never syncs.
func TestEveryCachedKindHasListAndWatchInEveryValuesSet(t *testing.T) {
	helm := os.Getenv("KINGRES_HELM")
	if helm == "" {
		p, err := exec.LookPath("helm")
		if err != nil {
			t.Skip("helm is not installed (set KINGRES_HELM)")
		}
		helm = p
	}
	rec := &recorder{kinds: map[string]bool{}}
	for _, mut := range []func(*v1.KingresCluster){
		func(kc *v1.KingresCluster) { withIngress("nginx")(kc) },
		certManagerMode,
	} {
		l := newLive(t, 3, 5, mut)
		l.wrap(rec.funcs(l))
		l.pods(3, true)
		for i := 0; i < 6; i++ {
			l.reconcile()
		}
		// deletion runs the finalizer
		kc := l.get()
		if err := l.c.Delete(context.Background(), kc); err != nil {
			t.Fatal(err)
		}
		l.reconcile()
	}
	if len(rec.kinds) < 6 {
		t.Fatalf("only %v were read: the scenario does not reach the code", rec.kinds)
	}
	unc := uncachedNames()
	sets, _ := filepath.Glob(filepath.Join(operatorValuesDir, "*.yaml"))
	if len(sets) < 3 {
		t.Fatalf("value sets: %v", sets)
	}
	for _, set := range sets {
		var out, errb bytes.Buffer
		cmd := exec.Command(helm, "template", "kop", operatorChartDir, "-n", "kingres-system", "-f", set)
		cmd.Stdout, cmd.Stderr = &out, &errb
		if err := cmd.Run(); err != nil {
			t.Fatalf("%s: %v %s", set, err, errb.String())
		}
		for _, doc := range strings.Split(out.String(), "\n---\n") {
			if !strings.Contains(doc, "\nkind: Role\n") {
				continue
			}
			var role struct {
				Metadata struct{ Namespace string }
				Rules    []struct {
					APIGroups     []string `json:"apiGroups"`
					Resources     []string
					ResourceNames []string `json:"resourceNames"`
					Verbs         []string
				}
			}
			if err := yaml.Unmarshal([]byte(doc), &role); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(doc, "kingresclusters") {
				continue // a Role of a namespace without a cluster has no cache to feed
			}
			can := func(group, res, verb string) bool {
				for _, r := range role.Rules {
					if len(r.ResourceNames) != 0 {
						continue
					}
					if contains(r.APIGroups, group) && contains(r.Resources, res) && contains(r.Verbs, verb) {
						return true
					}
				}
				return false
			}
			var kinds []string
			for k := range rec.kinds {
				kinds = append(kinds, k)
			}
			sort.Strings(kinds)
			for _, k := range kinds {
				if unc[k] || strings.HasPrefix(k, "unstructured:") {
					continue // read straight from the API server
				}
				gr, ok := resourceOf[k]
				if !ok {
					t.Errorf("the controller reads %s through the cache and this test does not know its resource", k)
					continue
				}
				for _, verb := range []string{"list", "watch"} {
					if !can(gr[0], gr[1], verb) {
						t.Errorf("%s, namespace %s: the controller reads %s through the cache but the Role has no %s on it", filepath.Base(set), role.Metadata.Namespace, k, verb)
					}
				}
			}
		}
	}
	// The two kinds that must not be cached are the ones the default chart cannot list.
	if !unc["Secret"] || !unc["Ingress"] {
		t.Errorf("uncached kinds: %v", unc)
	}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
