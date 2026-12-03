// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package builder

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types/traits"
	"sigs.k8s.io/yaml"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
)

// The admission policy of the operator chart is evaluated here with cel-go (the CEL of the
// API server, no cluster): the matchCondition, the variables and every validation, against the
// real StatefulSet of the builder and against objects that each break one rule.

const (
	admissionChart = "../../../deploy/helm/kingres-operator"
	opUser         = "system:serviceaccount:kingres-system:kingres-operator"
)

type policy struct {
	Spec struct {
		MatchConditions []struct{ Name, Expression string }
		Variables       []struct{ Name, Expression string }
		Validations     []struct{ Expression, Message string }
	}
}

func renderPolicy(t *testing.T) policy {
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
		"--set", "admissionPolicy.enabled=true",
		"--set", "managedClusters[0].name=rel", "--set", "managedClusters[0].namespace=db",
		"--set", "managedClusters[0].secretPrefix=kdb", "--set", "managedClusters[0].tlsSecretName=mine")
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v %s", err, errb.String())
	}
	for _, doc := range strings.Split(out.String(), "\n---\n") {
		if strings.Contains(doc, "\nkind: ValidatingAdmissionPolicy\n") {
			var p policy
			if err := yaml.Unmarshal([]byte(doc), &p); err != nil {
				t.Fatal(err)
			}
			return p
		}
	}
	t.Fatal("no policy rendered")
	return policy{}
}

func evalBool(t *testing.T, expr string, vars map[string]any) bool {
	t.Helper()
	env, err := cel.NewEnv(cel.Variable("object", cel.DynType), cel.Variable("request", cel.DynType), cel.Variable("variables", cel.DynType))
	if err != nil {
		t.Fatal(err)
	}
	ast, iss := env.Compile(expr)
	if iss.Err() != nil {
		t.Fatalf("%s: %v", expr, iss.Err())
	}
	prg, err := env.Program(ast)
	if err != nil {
		t.Fatal(err)
	}
	val, _, err := prg.Eval(vars)
	if err != nil {
		t.Fatalf("%s: %v", expr, err)
	}
	b, ok := val.Value().(bool)
	if !ok {
		t.Fatalf("%s: not a bool: %v", expr, val)
	}
	return b
}

func evalAny(t *testing.T, expr string, vars map[string]any) any {
	t.Helper()
	env, _ := cel.NewEnv(cel.Variable("object", cel.DynType), cel.Variable("request", cel.DynType), cel.Variable("variables", cel.DynType))
	ast, iss := env.Compile(expr)
	if iss.Err() != nil {
		t.Fatalf("%s: %v", expr, iss.Err())
	}
	prg, err := env.Program(ast)
	if err != nil {
		t.Fatal(err)
	}
	val, _, err := prg.Eval(vars)
	if err != nil {
		t.Fatalf("%s: %v", expr, err)
	}
	if _, isList := val.(traits.Lister); isList {
		out, err := val.ConvertToNative(reflect.TypeOf([]any{}))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	return val.Value()
}

// decide returns the messages of the validations that refuse the object, and whether the
// policy applies to the user at all.
func (p policy) decide(t *testing.T, object map[string]any, user string) (applies bool, refused []string) {
	t.Helper()
	req := map[string]any{"userInfo": map[string]any{"username": user}}
	for _, m := range p.Spec.MatchConditions {
		if !evalBool(t, m.Expression, map[string]any{"object": object, "request": req, "variables": map[string]any{}}) {
			return false, nil
		}
	}
	vars := map[string]any{}
	for _, v := range p.Spec.Variables {
		vars[v.Name] = evalAny(t, v.Expression, map[string]any{"object": object, "request": req, "variables": vars})
	}
	for _, v := range p.Spec.Validations {
		if !evalBool(t, v.Expression, map[string]any{"object": object, "request": req, "variables": vars}) {
			refused = append(refused, v.Message)
		}
	}
	return true, refused
}

func asMap(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func realStatefulSet(t *testing.T) map[string]any {
	t.Helper()
	kc := cluster(func(kc *v1.KingresCluster) {
		kc.Name = "rel"
		kc.Spec.Auth.SecretPrefix = "kdb"
		kc.Spec.TLS = v1.TLSSpec{Mode: "secret", SecretName: "mine"}
		kc.Spec.Services.Console.Ingress = v1.IngressSpec{Enabled: true, TrustedProxyRanges: []string{"10.0.0.0/8"}}
	})
	sts, err := StatefulSet(kc)
	if err != nil {
		t.Fatal(err)
	}
	return asMap(t, sts)
}

func podOf(o map[string]any) map[string]any {
	return o["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
}

func TestAdmissionPolicyAcceptsTheOperatorsOwnStatefulSet(t *testing.T) {
	p := renderPolicy(t)
	if len(p.Spec.Validations) < 9 {
		t.Fatalf("only %d validations", len(p.Spec.Validations))
	}
	applies, refused := p.decide(t, realStatefulSet(t), opUser)
	if !applies || len(refused) != 0 {
		t.Fatalf("applies %v, refused %v", applies, refused)
	}
}

func TestAdmissionPolicyAppliesOnlyToTheOperator(t *testing.T) {
	p := renderPolicy(t)
	bad := realStatefulSet(t)
	podOf(bad)["hostNetwork"] = true
	if applies, _ := p.decide(t, bad, "system:serviceaccount:kingres-system:somebody-else"); applies {
		t.Errorf("the policy applies to another user")
	}
	if applies, refused := p.decide(t, bad, opUser); !applies || len(refused) == 0 {
		t.Errorf("not refused for the operator: %v", refused)
	}
}

// Each case breaks exactly one rule; the rule's message must be the one that refuses.
func TestAdmissionPolicyRefusesWhatItSays(t *testing.T) {
	p := renderPolicy(t)
	cases := []struct {
		name   string
		mutate func(pod map[string]any)
		want   string // a part of the message that must be among the refusals
	}{
		{"hostPath volume", func(pod map[string]any) {
			pod["volumes"] = append(pod["volumes"].([]any), map[string]any{"name": "h", "hostPath": map[string]any{"path": "/"}})
		}, "no host path"},
		{"csi volume", func(pod map[string]any) {
			pod["volumes"] = append(pod["volumes"].([]any), map[string]any{"name": "c", "csi": map[string]any{"driver": "x"}})
		}, "no host path"},
		{"another Secret by a volume", func(pod map[string]any) {
			pod["volumes"] = append(pod["volumes"].([]any), map[string]any{"name": "s", "secret": map[string]any{"secretName": "kdb-admin-bootstrap"}})
		}, "only the Secrets of the clusters"},
		{"another Secret by a projected volume", func(pod map[string]any) {
			pod["volumes"] = append(pod["volumes"].([]any), map[string]any{"name": "pr", "projected": map[string]any{"sources": []any{
				map[string]any{"secret": map[string]any{"name": "other"}}}}})
		}, "projected volume"},
		{"a service account token projected", func(pod map[string]any) {
			pod["volumes"] = append(pod["volumes"].([]any), map[string]any{"name": "pr", "projected": map[string]any{"sources": []any{
				map[string]any{"serviceAccountToken": map[string]any{"path": "t", "audience": "x"}}}}})
		}, "projected volume"},
		{"secretKeyRef in a container", func(pod map[string]any) {
			c := pod["containers"].([]any)[0].(map[string]any)
			c["env"] = append(c["env"].([]any), map[string]any{"name": "X", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "kdb-admin-bootstrap", "key": "k"}}})
		}, "environment variable"},
		{"secretKeyRef in an init container", func(pod map[string]any) {
			c := pod["initContainers"].([]any)[0].(map[string]any)
			c["env"] = []any{map[string]any{"name": "X", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "s", "key": "k"}}}}
		}, "environment variable"},
		{"envFrom a Secret", func(pod map[string]any) {
			c := pod["containers"].([]any)[0].(map[string]any)
			c["envFrom"] = []any{map[string]any{"secretRef": map[string]any{"name": "s"}}}
		}, "envFrom"},
		{"another service account", func(pod map[string]any) { pod["serviceAccountName"] = "default" }, "service account"},
		{"no service account", func(pod map[string]any) { delete(pod, "serviceAccountName") }, "service account"},
		{"hostNetwork", func(pod map[string]any) { pod["hostNetwork"] = true }, "host namespaces"},
		{"hostPID", func(pod map[string]any) { pod["hostPID"] = true }, "host namespaces"},
		{"hostIPC", func(pod map[string]any) { pod["hostIPC"] = true }, "host namespaces"},
		{"a host port", func(pod map[string]any) {
			c := pod["containers"].([]any)[0].(map[string]any)
			c["ports"] = append(c["ports"].([]any), map[string]any{"containerPort": 80, "hostPort": 80})
		}, "host port"},
		{"a privileged container", func(pod map[string]any) {
			c := pod["containers"].([]any)[0].(map[string]any)
			sc := c["securityContext"].(map[string]any)
			sc["privileged"] = true
		}, "privileged"},
		{"a privileged init container", func(pod map[string]any) {
			c := pod["initContainers"].([]any)[0].(map[string]any)
			c["securityContext"] = map[string]any{"privileged": true}
		}, "privileged"},
		{"a privileged ephemeral container", func(pod map[string]any) {
			pod["ephemeralContainers"] = []any{map[string]any{"name": "dbg", "securityContext": map[string]any{"privileged": true}}}
		}, "privileged"},
		{"an added capability", func(pod map[string]any) {
			c := pod["containers"].([]any)[0].(map[string]any)
			sc := c["securityContext"].(map[string]any)
			sc["capabilities"] = map[string]any{"drop": []any{"ALL"}, "add": []any{"SYS_ADMIN"}}
		}, "capabilities"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := realStatefulSet(t)
			tc.mutate(podOf(o))
			applies, refused := p.decide(t, o, opUser)
			if !applies {
				t.Fatal("the policy does not apply")
			}
			found := false
			for _, m := range refused {
				found = found || strings.Contains(m, tc.want)
			}
			if !found {
				t.Errorf("refusals %q do not hold %q", refused, tc.want)
			}
		})
	}
}

// An object without volumes, containers or the optional fields does not make an error
// (an error would be a denial by failurePolicy: Fail, hiding the reason).
func TestAdmissionPolicyHandlesAMinimalObject(t *testing.T) {
	p := renderPolicy(t)
	o := map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"serviceAccountName": "rel"}}}}
	applies, refused := p.decide(t, o, opUser)
	if !applies || len(refused) != 0 {
		t.Errorf("applies %v refused %v", applies, refused)
	}
}
