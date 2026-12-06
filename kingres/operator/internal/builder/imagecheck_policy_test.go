// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package builder

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
)

// The admission policy of the image check (deploy/helm/kingres-operator/templates/imagecheckpolicy.yaml) is rendered by helm and every expression is evaluated with cel-go (as the policy of the
// StatefulSets is, admission_test.go) against the pod that ImageCheckPod makes, which it must accept, and against pods that each break one rule, which it must refuse.

func renderImageCheckPolicy(t *testing.T) policy {
	t.Helper()
	helm := os.Getenv("KINGRES_HELM")
	if helm == "" {
		p, err := exec.LookPath("helm")
		if err != nil {
			t.Skip("helm is not installed (set KINGRES_HELM)")
		}
		helm = p
	}
	var out, errb bytes.Buffer
	cmd := exec.Command(helm, "template", "kop", admissionChart, "-n", "kingres-system",
		"--set", "imageCheck.enabled=true", "--set", "imageCheck.imageRepositories[0]=registry.example/team/kingres", "--set", "imageCheck.pullSecrets[0]=regcred",
		"--set", "managedClusters[0].name=rel", "--set", "managedClusters[0].namespace=db")
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v %s", err, errb.String())
	}
	for _, doc := range strings.Split(out.String(), "\n---\n") {
		if strings.Contains(doc, "\nkind: ValidatingAdmissionPolicy\n") && strings.Contains(doc, "kingres-operator-image-check") {
			var p policy
			if err := yaml.Unmarshal([]byte(doc), &p); err != nil {
				t.Fatal(err)
			}
			return p
		}
	}
	t.Fatal("no image check policy rendered")
	return policy{}
}

const checkDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

func realCheckPod(t *testing.T) map[string]any {
	t.Helper()
	kc := cluster(func(kc *v1.KingresCluster) {
		kc.Name, kc.Namespace = "rel", "db"
		kc.Spec.Image.PullSecrets = []string{"regcred"}
	})
	kc.Spec.Version, kc.Spec.Image.Digest = "0.4.0", checkDigest
	return asMap(t, ImageCheckPod(kc, 3, "node-a", Image(kc)))
}

func specOf(o map[string]any) map[string]any { return o["spec"].(map[string]any) }
func ctr(o map[string]any) map[string]any {
	return specOf(o)["containers"].([]any)[0].(map[string]any)
}
func csc(o map[string]any) map[string]any { return ctr(o)["securityContext"].(map[string]any) }

func TestImageCheckPolicyAcceptsThePodThatTheBuilderMakes(t *testing.T) {
	p := renderImageCheckPolicy(t)
	if len(p.Spec.Validations) < 16 {
		t.Fatalf("only %d validations", len(p.Spec.Validations))
	}
	if applies, refused := p.decide(t, realCheckPod(t), opUser); !applies || len(refused) != 0 {
		t.Fatalf("applies %v, refused %v", applies, refused)
	}
	// as the API server leaves it after its own admission (default service account, the two tolerations, priority 0, defaulted fields)
	defaulted := realCheckPod(t)
	s := specOf(defaulted)
	s["serviceAccountName"], s["priority"], s["schedulerName"], s["dnsPolicy"] = "default", float64(0), "default-scheduler", "ClusterFirst"
	s["tolerations"] = []any{
		map[string]any{"key": "node.kubernetes.io/not-ready", "operator": "Exists", "effect": "NoExecute", "tolerationSeconds": float64(300)},
		map[string]any{"key": "node.kubernetes.io/unreachable", "operator": "Exists", "effect": "NoExecute", "tolerationSeconds": float64(300)},
	}
	if applies, refused := p.decide(t, defaulted, opUser); !applies || len(refused) != 0 {
		t.Fatalf("a pod with the defaults of the API server: applies %v, refused %v", applies, refused)
	}
	// another allowed repository, by the list
	other := realCheckPod(t)
	ctr(other)["image"] = "registry.example/team/kingres:0.4.0-pg19@" + checkDigest
	if _, refused := p.decide(t, other, opUser); len(refused) != 0 {
		t.Fatalf("an image of the listed repository: %v", refused)
	}
}

func TestImageCheckPolicyAppliesOnlyToTheOperator(t *testing.T) {
	p := renderImageCheckPolicy(t)
	bad := realCheckPod(t)
	specOf(bad)["hostNetwork"] = true
	if applies, _ := p.decide(t, bad, "system:serviceaccount:kingres-system:somebody-else"); applies {
		t.Error("the policy applies to another user")
	}
	if applies, refused := p.decide(t, bad, opUser); !applies || len(refused) == 0 {
		t.Errorf("not refused for the operator: %v", refused)
	}
}

// Each mutant breaks one rule; the policy must refuse it, with the message of that rule.
func TestImageCheckPolicyRefusesWhatItSays(t *testing.T) {
	p := renderImageCheckPolicy(t)
	cases := []struct {
		name   string
		mutate func(o map[string]any)
		want   string
	}{
		{"privileged", func(o map[string]any) { csc(o)["privileged"] = true }, "not privileged"},
		{"added capability", func(o map[string]any) {
			csc(o)["capabilities"] = map[string]any{"drop": []any{"ALL"}, "add": []any{"NET_ADMIN"}}
		}, "adds no capability"},
		{"privilege escalation", func(o map[string]any) { csc(o)["allowPrivilegeEscalation"] = true }, "no privilege escalation"},
		{"capabilities not dropped", func(o map[string]any) { csc(o)["capabilities"] = map[string]any{"drop": []any{"NET_RAW"}} }, "drops all capabilities"},
		{"no container security context", func(o map[string]any) { delete(ctr(o), "securityContext") }, "drops all capabilities"},
		{"container may run as root", func(o map[string]any) { csc(o)["runAsNonRoot"] = false }, "non-root"},
		{"pod may run as root", func(o map[string]any) { specOf(o)["securityContext"] = map[string]any{"runAsNonRoot": false} }, "runs as non-root"},
		{"no pod security context", func(o map[string]any) { delete(specOf(o), "securityContext") }, "runs as non-root"},
		{"command changed", func(o map[string]any) { ctr(o)["command"] = []any{"/bin/sh", "-c", "id"} }, "exactly kingresd -version"},
		{"command without the flag", func(o map[string]any) { ctr(o)["command"] = []any{"/opt/kingres/bin/kingresd"} }, "exactly kingresd -version"},
		{"no command", func(o map[string]any) { delete(ctr(o), "command") }, "exactly kingresd -version"},
		{"args", func(o map[string]any) { ctr(o)["args"] = []any{"-listen", "0.0.0.0:1"} }, "exactly kingresd -version"},
		{"priorityClassName", func(o map[string]any) { specOf(o)["priorityClassName"] = "system-node-critical" }, "priority"},
		{"priority", func(o map[string]any) { specOf(o)["priority"] = float64(2000000000) }, "priority"},
		{"volume", func(o map[string]any) {
			specOf(o)["volumes"] = []any{map[string]any{"name": "h", "hostPath": map[string]any{"path": "/"}}}
		}, "no volume"},
		{"hostNetwork", func(o map[string]any) { specOf(o)["hostNetwork"] = true }, "host namespaces"},
		{"hostPID", func(o map[string]any) { specOf(o)["hostPID"] = true }, "host namespaces"},
		{"hostPort", func(o map[string]any) {
			ctr(o)["ports"] = []any{map[string]any{"containerPort": float64(80), "hostPort": float64(80)}}
		}, "no host port"},
		{"hostUsers", func(o map[string]any) { specOf(o)["hostUsers"] = false }, "hostUsers"},
		{"shareProcessNamespace", func(o map[string]any) { specOf(o)["shareProcessNamespace"] = true }, "shareProcessNamespace"},
		{"another repository", func(o map[string]any) { ctr(o)["image"] = "evil.example/kingres:1@" + checkDigest }, "repository"},
		{"a repository that only starts the same", func(o map[string]any) { ctr(o)["image"] = "kingres/kingres-evil:1@" + checkDigest }, "repository"},
		{"a tag without a digest", func(o map[string]any) { ctr(o)["image"] = "kingres/kingres:0.4.0-pg18" }, "repository"},
		{"no limits", func(o map[string]any) { delete(ctr(o), "resources") }, "cpu and a memory limit"},
		{"no cpu limit", func(o map[string]any) {
			ctr(o)["resources"] = map[string]any{"limits": map[string]any{"memory": "64Mi"}}
		}, "cpu and a memory limit"},
		{"no memory limit", func(o map[string]any) { ctr(o)["resources"] = map[string]any{"limits": map[string]any{"cpu": "100m"}} }, "cpu and a memory limit"},
		{"a toleration", func(o map[string]any) { specOf(o)["tolerations"] = []any{map[string]any{"operator": "Exists"}} }, "tolerations"},
		{"a toleration of a taint", func(o map[string]any) {
			specOf(o)["tolerations"] = []any{map[string]any{"key": "node-role.kubernetes.io/control-plane", "effect": "NoSchedule"}}
		}, "tolerations"},
		{"init container", func(o map[string]any) { specOf(o)["initContainers"] = []any{ctr(o)} }, "exactly one container"},
		{"a second container", func(o map[string]any) { specOf(o)["containers"] = append(specOf(o)["containers"].([]any), ctr(o)) }, "exactly one container"},
		{"environment", func(o map[string]any) { ctr(o)["env"] = []any{map[string]any{"name": "A", "value": "b"}} }, "no environment"},
		{"service account token", func(o map[string]any) { specOf(o)["automountServiceAccountToken"] = true }, "no service account token"},
		{"another service account", func(o map[string]any) { specOf(o)["serviceAccountName"] = "rel" }, "default service account"},
		{"another pull secret", func(o map[string]any) {
			specOf(o)["imagePullSecrets"] = []any{map[string]any{"name": "kdb-admin-bootstrap"}}
		}, "pull secrets"},
		{"restart policy Always", func(o map[string]any) { specOf(o)["restartPolicy"] = "Always" }, "never restarts"},
		{"no node", func(o map[string]any) { delete(specOf(o), "nodeName") }, "pinned to a node"},
		{"no label", func(o map[string]any) { o["metadata"].(map[string]any)["labels"] = map[string]any{} }, "carries the label"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := realCheckPod(t)
			c.mutate(o)
			applies, refused := p.decide(t, o, opUser)
			if !applies {
				t.Fatal("the policy does not apply")
			}
			found := false
			for _, m := range refused {
				if strings.Contains(m, c.want) {
					found = true
				}
			}
			if !found {
				t.Errorf("not refused with %q: %v", c.want, refused)
			}
		})
	}
}
