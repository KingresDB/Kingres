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
// StatefulSets is, admission_test.go) against the pod that ImageCheckPod makes (with the owner reference that the controller adds), which it must accept, and against pods that each break one
// rule, which it must refuse with the full message of that rule. The evaluation is on dynamic objects: the cost and the typing of the expressions against the Pod schema of a real API server are
// not covered here (owed on kind).

func renderImageCheckPolicy(t *testing.T, extra ...string) policy {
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
	cmd.Args = append(cmd.Args, extra...)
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
	return asMap(t, ImageCheckPod(kc, 3, "node-a", Image(kc), kc.Spec.Image.PullSecrets))
}

func specOf(o map[string]any) map[string]any { return o["spec"].(map[string]any) }
func ctr(o map[string]any) map[string]any {
	return specOf(o)["containers"].([]any)[0].(map[string]any)
}
func csc(o map[string]any) map[string]any    { return ctr(o)["securityContext"].(map[string]any) }
func sctx(o map[string]any) map[string]any   { return specOf(o)["securityContext"].(map[string]any) }
func metaOf(o map[string]any) map[string]any { return o["metadata"].(map[string]any) }
func labelsOf(o map[string]any) map[string]any {
	return metaOf(o)["labels"].(map[string]any)
}
func annotationsOf(o map[string]any) map[string]any {
	return metaOf(o)["annotations"].(map[string]any)
}

// withOwner is the pod as the controller leaves it: the owner reference that SetControllerReference adds.
func withOwner(o map[string]any) map[string]any {
	metaOf(o)["ownerReferences"] = []any{map[string]any{"apiVersion": "db.kingresdb.com/v1alpha1", "kind": "KingresCluster", "name": "rel", "uid": "u", "controller": true, "blockOwnerDeletion": true}}
	return o
}

// The messages of the policy, in full: a mutant must be refused with the message of the rule it breaks (a substring would let a rule go unnoticed behind another).
const (
	msgOneContainer = "the check pod has exactly one container"
	msgVolume       = "the check pod has no volume"
	msgToken        = "the check pod mounts no service account token"
	msgNode         = "the check pod is pinned to a node and never restarts"
	msgDeadline     = "the check pod ends within its deadline of at most 600 seconds"
	msgLabels       = "the check pod carries exactly the six labels of the operator's check pod"
	msgAnnotations  = "the check pod carries exactly the three annotations of the operator's check pod"
	msgOwner        = "the check pod is named <cluster>-imgchk-..., owned by that KingresCluster, and has no finalizer"
	msgImage        = "the check pod runs an image of a repository of imageCheck by digest, with no environment"
	msgHostNS       = "the check pod may not use the host namespaces"
	msgPrivileged   = "the check pod has no host port, is not privileged and adds no capability"
	msgCommand      = "the check pod runs exactly kingresd -version"
	msgCtrFields    = "the check container sets no probe, lifecycle, mount, device, working directory, stdin, tty, port, envFrom, resize policy or restart policy"
	msgPriority     = "the check pod has no priority class and no priority above 0, except a class of imageCheck.allowedPriorityClasses up to imageCheck.maxPriority (a cluster with a globalDefault PriorityClass needs both set)"
	msgPodSC        = "the check pod has the pod security context of the operator's check pod and no other"
	msgCtrSC        = "the check container has the container security context of the operator's check pod and no other"
	msgLimits       = "the check container has exactly the cpu and memory requests and limits of the operator's check pod"
	msgCtrDefaults  = "the check container keeps the default termination message path and policy and a standard pull policy"
	msgAccount      = "the check pod runs under the default service account and sets neither hostUsers nor shareProcessNamespace"
	msgPlacement    = "the check pod sets no placement or runtime field beyond its node name"
	msgTolerations  = "the check pod has no tolerations except the two that the API server adds"
	msgPullSecrets  = "the check pod uses only the pull secrets that imageCheck.pullSecrets lists"
)

func TestImageCheckPolicyAcceptsThePodThatTheBuilderMakes(t *testing.T) {
	p := renderImageCheckPolicy(t)
	if len(p.Spec.Validations) != 22 {
		t.Fatalf("%d validations", len(p.Spec.Validations))
	}
	if applies, refused := p.decide(t, withOwner(realCheckPod(t)), opUser); !applies || len(refused) != 0 {
		t.Fatalf("applies %v, refused %v", applies, refused)
	}
	// as the API server leaves it after its own admission (default service account, the two tolerations, priority 0, defaulted fields)
	defaulted := withOwner(realCheckPod(t))
	s := specOf(defaulted)
	s["serviceAccountName"], s["serviceAccount"], s["priority"], s["schedulerName"], s["dnsPolicy"], s["preemptionPolicy"] = "default", "default", float64(0), "default-scheduler", "ClusterFirst", "PreemptLowerPriority"
	s["tolerations"] = []any{
		map[string]any{"key": "node.kubernetes.io/not-ready", "operator": "Exists", "effect": "NoExecute", "tolerationSeconds": float64(300)},
		map[string]any{"key": "node.kubernetes.io/unreachable", "operator": "Exists", "effect": "NoExecute", "tolerationSeconds": float64(300)},
	}
	ctr(defaulted)["terminationMessagePath"], ctr(defaulted)["terminationMessagePolicy"] = "/dev/termination-log", "File"
	if applies, refused := p.decide(t, defaulted, opUser); !applies || len(refused) != 0 {
		t.Fatalf("a pod with the defaults of the API server: applies %v, refused %v", applies, refused)
	}
	// another allowed repository, by the list
	other := withOwner(realCheckPod(t))
	ctr(other)["image"] = "registry.example/team/kingres:0.4.0-pg19@" + checkDigest
	if _, refused := p.decide(t, other, opUser); len(refused) != 0 {
		t.Fatalf("an image of the listed repository: %v", refused)
	}
}

func TestImageCheckPolicyAppliesOnlyToTheOperator(t *testing.T) {
	p := renderImageCheckPolicy(t)
	bad := withOwner(realCheckPod(t))
	specOf(bad)["hostNetwork"] = true
	if applies, _ := p.decide(t, bad, "system:serviceaccount:kingres-system:somebody-else"); applies {
		t.Error("the policy applies to another user")
	}
	if applies, refused := p.decide(t, bad, opUser); !applies || len(refused) == 0 {
		t.Errorf("not refused for the operator: %v", refused)
	}
}

// Each mutant breaks one rule; the policy must refuse it with the full message of that rule.
func TestImageCheckPolicyRefusesWhatItSays(t *testing.T) {
	p := renderImageCheckPolicy(t)
	put := func(get func(map[string]any) map[string]any, k string, v any) func(map[string]any) {
		return func(o map[string]any) { get(o)[k] = v }
	}
	del := func(get func(map[string]any) map[string]any, k string) func(map[string]any) {
		return func(o map[string]any) { delete(get(o), k) }
	}
	spec := func(k string, v any) func(map[string]any) { return put(specOf, k, v) }
	cf := func(k string, v any) func(map[string]any) { return put(ctr, k, v) }
	cs := func(k string, v any) func(map[string]any) { return put(csc, k, v) }
	ps := func(k string, v any) func(map[string]any) { return put(sctx, k, v) }
	md := func(k string, v any) func(map[string]any) { return put(metaOf, k, v) }
	label := func(k, v string) func(map[string]any) { return func(o map[string]any) { labelsOf(o)[k] = v } }
	owner := func(k string, v any) func(map[string]any) {
		return func(o map[string]any) { metaOf(o)["ownerReferences"].([]any)[0].(map[string]any)[k] = v }
	}
	obj := map[string]any{"x": "y"}
	probe := func() map[string]any {
		return map[string]any{"exec": map[string]any{"command": []any{"/bin/sh"}}}
	}
	cases := []struct {
		name   string
		mutate func(o map[string]any)
		want   string
	}{
		// containers
		{"init container", func(o map[string]any) { specOf(o)["initContainers"] = []any{ctr(o)} }, msgOneContainer},
		{"ephemeral container", func(o map[string]any) { specOf(o)["ephemeralContainers"] = []any{ctr(o)} }, msgOneContainer},
		{"a second container", func(o map[string]any) { specOf(o)["containers"] = append(specOf(o)["containers"].([]any), ctr(o)) }, msgOneContainer},
		{"command changed", cf("command", []any{"/bin/sh", "-c", "id"}), msgCommand},
		{"command without the flag", cf("command", []any{"/opt/kingres/bin/kingresd"}), msgCommand},
		{"no command", del(ctr, "command"), msgCommand},
		{"args", cf("args", []any{"-listen", "0.0.0.0:1"}), msgCommand},
		{"environment", cf("env", []any{map[string]any{"name": "A", "value": "b"}}), msgImage},
		{"envFrom", cf("envFrom", []any{map[string]any{"secretRef": map[string]any{"name": "s"}}}), msgCtrFields},
		{"envFrom is also an environment", cf("envFrom", []any{map[string]any{"secretRef": map[string]any{"name": "s"}}}), msgImage},
		{"liveness probe", cf("livenessProbe", probe()), msgCtrFields},
		{"readiness probe", cf("readinessProbe", probe()), msgCtrFields},
		{"startup probe", cf("startupProbe", probe()), msgCtrFields},
		{"lifecycle", cf("lifecycle", map[string]any{"postStart": probe()}), msgCtrFields},
		{"volume mounts", cf("volumeMounts", []any{map[string]any{"name": "v", "mountPath": "/x"}}), msgCtrFields},
		{"volume devices", cf("volumeDevices", []any{map[string]any{"name": "v", "devicePath": "/dev/x"}}), msgCtrFields},
		{"working directory", cf("workingDir", "/"), msgCtrFields},
		{"stdin", cf("stdin", true), msgCtrFields},
		{"stdinOnce", cf("stdinOnce", true), msgCtrFields},
		{"tty", cf("tty", true), msgCtrFields},
		{"a port", cf("ports", []any{map[string]any{"containerPort": float64(80)}}), msgCtrFields},
		{"a host port", cf("ports", []any{map[string]any{"containerPort": float64(80), "hostPort": float64(80)}}), msgPrivileged},
		{"resize policy", cf("resizePolicy", []any{map[string]any{"resourceName": "cpu", "restartPolicy": "NotRequired"}}), msgCtrFields},
		{"container restart policy", cf("restartPolicy", "Always"), msgCtrFields},
		{"another repository", cf("image", "evil.example/kingres:1@"+checkDigest), msgImage},
		{"a repository that only starts the same", cf("image", "kingres/kingres-evil:1@"+checkDigest), msgImage},
		{"a tag without a digest", cf("image", "kingres/kingres:0.4.0-pg18"), msgImage},
		{"no limits", del(ctr, "resources"), msgLimits},
		{"no cpu limit", cf("resources", map[string]any{"limits": map[string]any{"memory": "64Mi"}}), msgLimits},
		{"no memory limit", cf("resources", map[string]any{"limits": map[string]any{"cpu": "100m"}}), msgLimits},
		{"an extra limit", cf("resources", map[string]any{"limits": map[string]any{"cpu": "100m", "memory": "64Mi", "ephemeral-storage": "1Ti"}, "requests": map[string]any{"cpu": "10m", "memory": "16Mi"}}), msgLimits},
		{"a larger cpu limit", cf("resources", map[string]any{"limits": map[string]any{"cpu": "64", "memory": "64Mi"}, "requests": map[string]any{"cpu": "10m", "memory": "16Mi"}}), msgLimits},
		{"a larger memory limit", cf("resources", map[string]any{"limits": map[string]any{"cpu": "100m", "memory": "512Gi"}, "requests": map[string]any{"cpu": "10m", "memory": "16Mi"}}), msgLimits},
		{"no requests", func(o map[string]any) { delete(ctr(o)["resources"].(map[string]any), "requests") }, msgLimits},
		{"larger requests", cf("resources", map[string]any{"limits": map[string]any{"cpu": "100m", "memory": "64Mi"}, "requests": map[string]any{"cpu": "10m", "memory": "64Mi"}}), msgLimits},
		{"another termination message path", cf("terminationMessagePath", "/etc/passwd"), msgCtrDefaults},
		{"another termination message policy", cf("terminationMessagePolicy", "FallbackToLogsOnError"), msgCtrDefaults},
		{"a pull policy that does not exist", cf("imagePullPolicy", "Sometimes"), msgCtrDefaults},
		// container security context
		{"privileged", cs("privileged", true), msgPrivileged},
		{"added capability", cs("capabilities", map[string]any{"drop": []any{"ALL"}, "add": []any{"NET_ADMIN"}}), msgPrivileged},
		{"privilege escalation", cs("allowPrivilegeEscalation", true), msgCtrSC},
		{"capabilities not dropped", cs("capabilities", map[string]any{"drop": []any{"NET_RAW"}}), msgCtrSC},
		{"no container security context", del(ctr, "securityContext"), msgCtrSC},
		{"container may run as root", cs("runAsNonRoot", false), msgCtrSC},
		{"container user 0", cs("runAsUser", float64(0)), msgCtrSC},
		{"container group 0", cs("runAsGroup", float64(0)), msgCtrSC},
		{"writable root file system", cs("readOnlyRootFilesystem", false), msgCtrSC},
		{"container seccomp unconfined", cs("seccompProfile", map[string]any{"type": "Unconfined"}), msgCtrSC},
		{"no container seccomp", del(csc, "seccompProfile"), msgCtrSC},
		{"procMount Unmasked", cs("procMount", "Unmasked"), msgCtrSC},
		{"container AppArmor", cs("appArmorProfile", map[string]any{"type": "Unconfined"}), msgCtrSC},
		{"container SELinux", cs("seLinuxOptions", map[string]any{"type": "spc_t"}), msgCtrSC},
		{"container Windows options", cs("windowsOptions", map[string]any{"runAsUserName": "x"}), msgCtrSC},
		// pod security context
		{"pod may run as root", ps("runAsNonRoot", false), msgPodSC},
		{"no pod security context", del(specOf, "securityContext"), msgPodSC},
		{"pod user 0", ps("runAsUser", float64(0)), msgPodSC},
		{"pod group 0", ps("runAsGroup", float64(0)), msgPodSC},
		{"pod seccomp unconfined", ps("seccompProfile", map[string]any{"type": "Unconfined"}), msgPodSC},
		{"no pod seccomp", del(sctx, "seccompProfile"), msgPodSC},
		{"pod AppArmor", ps("appArmorProfile", map[string]any{"type": "Unconfined"}), msgPodSC},
		{"fsGroup", ps("fsGroup", float64(0)), msgPodSC},
		{"fsGroupChangePolicy", ps("fsGroupChangePolicy", "Always"), msgPodSC},
		{"pod SELinux", ps("seLinuxOptions", map[string]any{"type": "spc_t"}), msgPodSC},
		{"seLinuxChangePolicy", ps("seLinuxChangePolicy", "Recursive"), msgPodSC},
		{"supplementalGroups", ps("supplementalGroups", []any{float64(0)}), msgPodSC},
		{"supplementalGroupsPolicy", ps("supplementalGroupsPolicy", "Merge"), msgPodSC},
		{"sysctls", ps("sysctls", []any{map[string]any{"name": "net.ipv4.ip_forward", "value": "1"}}), msgPodSC},
		{"pod Windows options", ps("windowsOptions", map[string]any{"hostProcess": true}), msgPodSC},
		// the pod
		{"volume", spec("volumes", []any{map[string]any{"name": "h", "hostPath": map[string]any{"path": "/"}}}), msgVolume},
		{"service account token", spec("automountServiceAccountToken", true), msgToken},
		{"restart policy Always", spec("restartPolicy", "Always"), msgNode},
		{"no node", del(specOf, "nodeName"), msgNode},
		{"no deadline", del(specOf, "activeDeadlineSeconds"), msgDeadline},
		{"a long deadline", spec("activeDeadlineSeconds", float64(86400)), msgDeadline},
		{"hostNetwork", spec("hostNetwork", true), msgHostNS},
		{"hostPID", spec("hostPID", true), msgHostNS},
		{"hostIPC", spec("hostIPC", true), msgHostNS},
		{"priorityClassName", spec("priorityClassName", "system-node-critical"), msgPriority},
		{"priority", spec("priority", float64(2000000000)), msgPriority},
		{"another service account", spec("serviceAccountName", "rel"), msgAccount},
		{"another deprecated service account", spec("serviceAccount", "rel"), msgAccount},
		{"hostUsers", spec("hostUsers", false), msgAccount},
		{"shareProcessNamespace", spec("shareProcessNamespace", true), msgAccount},
		{"node selector", spec("nodeSelector", map[string]any{"a": "b"}), msgPlacement},
		{"affinity", spec("affinity", obj), msgPlacement},
		{"runtime class", spec("runtimeClassName", "gvisor"), msgPlacement},
		{"host aliases", spec("hostAliases", []any{map[string]any{"ip": "1.2.3.4", "hostnames": []any{"x"}}}), msgPlacement},
		{"DNS config", spec("dnsConfig", obj), msgPlacement},
		{"readiness gates", spec("readinessGates", []any{map[string]any{"conditionType": "x"}}), msgPlacement},
		{"overhead", spec("overhead", map[string]any{"cpu": "1"}), msgPlacement},
		{"topology spread", spec("topologySpreadConstraints", []any{obj}), msgPlacement},
		{"setHostnameAsFQDN", spec("setHostnameAsFQDN", true), msgPlacement},
		{"scheduling gates", spec("schedulingGates", []any{map[string]any{"name": "x"}}), msgPlacement},
		{"resource claims", spec("resourceClaims", []any{map[string]any{"name": "x"}}), msgPlacement},
		{"hostname", spec("hostname", "x"), msgPlacement},
		{"subdomain", spec("subdomain", "x"), msgPlacement},
		{"pod-level resources", spec("resources", map[string]any{"limits": map[string]any{"cpu": "1"}}), msgPlacement},
		{"a Windows pod", spec("os", map[string]any{"name": "windows"}), msgPlacement},
		{"DNS policy None", spec("dnsPolicy", "None"), msgPlacement},
		{"another scheduler", spec("schedulerName", "evil-scheduler"), msgPlacement},
		{"a toleration", spec("tolerations", []any{map[string]any{"operator": "Exists"}}), msgTolerations},
		{"a toleration of a taint", spec("tolerations", []any{map[string]any{"key": "node-role.kubernetes.io/control-plane", "effect": "NoSchedule"}}), msgTolerations},
		{"another pull secret", spec("imagePullSecrets", []any{map[string]any{"name": "kdb-admin-bootstrap"}}), msgPullSecrets},
		// metadata
		{"an extra label", label("x", "y"), msgLabels},
		{"a missing label", func(o map[string]any) { delete(labelsOf(o), "db.kingresdb.com/update-revision") }, msgLabels},
		{"another component", label("app.kubernetes.io/component", "server"), msgLabels},
		{"no labels", md("labels", map[string]any{}), msgLabels},
		{"an extra annotation", func(o map[string]any) { annotationsOf(o)["x"] = "y" }, msgAnnotations},
		{"a missing annotation", func(o map[string]any) { delete(annotationsOf(o), "linkerd.io/inject") }, msgAnnotations},
		{"the node annotation does not name the node", func(o map[string]any) { annotationsOf(o)["db.kingresdb.com/image-check-node"] = "node-b" }, msgAnnotations},
		{"no owner", del(metaOf, "ownerReferences"), msgOwner},
		{"another kind of owner", owner("kind", "ConfigMap"), msgOwner},
		{"an owner that does not control", owner("controller", false), msgOwner},
		{"two owners", func(o map[string]any) {
			metaOf(o)["ownerReferences"] = append(metaOf(o)["ownerReferences"].([]any), metaOf(o)["ownerReferences"].([]any)[0])
		}, msgOwner},
		{"a finalizer", md("finalizers", []any{"x"}), msgOwner},
		{"a generated name", md("generateName", "x-"), msgOwner},
		{"a name of another cluster", md("name", "other-imgchk-1-abcd"), msgOwner},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := withOwner(realCheckPod(t))
			c.mutate(o)
			applies, refused := p.decide(t, o, opUser)
			if !applies {
				t.Fatal("the policy does not apply")
			}
			for _, m := range refused {
				if m == c.want {
					return
				}
			}
			t.Errorf("not refused with %q: %v", c.want, refused)
		})
	}
	// every rule of the policy is the message of at least one mutant, so none is dead
	used := map[string]bool{}
	for _, c := range cases {
		used[c.want] = true
	}
	for _, v := range p.Spec.Validations {
		if !used[v.Message] {
			t.Errorf("no mutant is refused by the rule %q", v.Message)
		}
	}
	t.Logf("%d mutants, %d rules", len(cases), len(p.Spec.Validations))
}

// A cluster with a globalDefault PriorityClass gets that class and its value written into every pod by the API server: with the class and the value allowed in the chart the check pod passes, and
// nothing else does.
func TestImageCheckPolicyAllowsTheClassesOfTheChartOnly(t *testing.T) {
	p := renderImageCheckPolicy(t, "--set", "imageCheck.allowedPriorityClasses[0]=cluster-default", "--set", "imageCheck.maxPriority=1000")
	with := func(class string, prio float64) map[string]any {
		o := withOwner(realCheckPod(t))
		specOf(o)["priorityClassName"], specOf(o)["priority"] = class, prio
		return o
	}
	if _, refused := p.decide(t, with("cluster-default", 1000), opUser); len(refused) != 0 {
		t.Errorf("the default class of the cluster: %v", refused)
	}
	if _, refused := p.decide(t, with("cluster-default", 0), opUser); len(refused) != 0 {
		t.Errorf("the default class with priority 0: %v", refused)
	}
	for name, o := range map[string]map[string]any{
		"a class that is not listed":      with("system-node-critical", 1000),
		"a priority above the maximum":    with("cluster-default", 1001),
		"a priority without a class":      with("", 5000),
		"a listed class, a huge priority": with("cluster-default", 2000000000),
	} {
		if name == "a priority without a class" {
			delete(specOf(o), "priorityClassName")
		}
		found := false
		_, refused := p.decide(t, o, opUser)
		for _, m := range refused {
			found = found || m == msgPriority
		}
		if !found {
			t.Errorf("%s: %v", name, refused)
		}
	}
}
