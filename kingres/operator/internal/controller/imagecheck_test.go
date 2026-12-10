// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
	"github.com/KingresDB/Kingres/kingres/operator/internal/kingres"
)

// The image check of update.imageCheck: Pod (design kubernetes-upgrade-image-run.md, section 14): a pod per node before the start, and a node that cannot run the image means no start.

func (u *upl) onNodes(nodes ...string) { // pod i runs on nodes[i % len(nodes)]
	u.t.Helper()
	for i := 0; i < 3; i++ {
		var p corev1.Pod
		u.mustGet("kdb-"+string(rune('0'+i)), &p)
		p.Spec.NodeName = nodes[i%len(nodes)]
		if err := u.c.Update(context.Background(), &p); err != nil {
			u.t.Fatal(err)
		}
	}
}

func (u *upl) checkPods() []corev1.Pod {
	u.t.Helper()
	var pl corev1.PodList
	if err := u.c.List(context.Background(), &pl, client.InNamespace("db"), client.MatchingLabels(builder.ImageCheckSelector("kdb"))); err != nil {
		u.t.Fatal(err)
	}
	return pl.Items
}

// finish ends a check pod as the kubelet would: Succeeded with the image that ran, or with a waiting container.
func (u *upl) finish(p corev1.Pod, phase corev1.PodPhase, cs corev1.ContainerStatus) {
	u.t.Helper()
	p.Status.Phase = phase
	p.Status.ContainerStatuses = []corev1.ContainerStatus{cs}
	if err := u.c.Status().Update(context.Background(), &p); err != nil {
		u.t.Fatal(err)
	}
}

func ran(digest string) corev1.ContainerStatus {
	return corev1.ContainerStatus{Name: "check", ImageID: "docker.io/kingres/kingres@" + digest, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}}}
}

func (u *upl) imageCheckOn() *upl {
	u.edit(func(kc *v1.KingresCluster) { kc.Spec.Update.ImageCheck = "Pod" })
	u.policy(admissionregistrationv1.Fail)
	u.binding(nil, admissionregistrationv1.Deny)
	return u
}

// binding makes the binding of the admission policy that the chart renders with imageCheck.enabled.
// policy makes the admission policy itself (failurePolicy given; nil is not set).
func (u *upl) policy(fp admissionregistrationv1.FailurePolicyType) {
	u.t.Helper()
	p := &admissionregistrationv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: builder.ImageCheckPolicyName},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicySpec{Validations: []admissionregistrationv1.Validation{{Expression: "true"}}}}
	if fp != "" {
		p.Spec.FailurePolicy = &fp
	}
	if err := u.c.Create(context.Background(), p); err != nil {
		u.t.Fatal(err)
	}
}

func (u *upl) binding(ns *metav1.LabelSelector, actions ...admissionregistrationv1.ValidationAction) {
	u.t.Helper()
	b := &admissionregistrationv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: builder.ImageCheckPolicyName},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec{PolicyName: builder.ImageCheckPolicyName, ValidationActions: actions}}
	if ns != nil {
		b.Spec.MatchResources = &admissionregistrationv1.MatchResources{NamespaceSelector: ns}
	}
	if err := u.c.Create(context.Background(), b); err != nil {
		u.t.Fatal(err)
	}
}

func (u *upl) clock(t time.Time) { u.r.Now = func() time.Time { return t } }

func TestImageCheckPodMakesOnePodPerNodeAndStartsNothingYet(t *testing.T) {
	u := newUpl(t).imageCheckOn()
	u.onNodes("node-a", "node-b") // three servers on two nodes
	u.clock(waitAt)
	u.stage()
	u.approve()
	u.reconcile()
	pods := u.checkPods()
	if len(pods) != 2 {
		t.Fatalf("%d check pods for two nodes", len(pods))
	}
	if len(u.d.Started) != 0 {
		t.Fatal("the run was started before the check ended")
	}
	for _, p := range pods {
		c := p.Spec.Containers[0]
		if !strings.Contains(c.Image, ":0.3.1-pg18@"+digest1) || p.Spec.NodeName == "" || p.Spec.RestartPolicy != corev1.RestartPolicyNever {
			t.Errorf("%s: %s on %q, %s", p.Name, c.Image, p.Spec.NodeName, p.Spec.RestartPolicy)
		}
		if len(p.Spec.Volumes) != 0 || *p.Spec.AutomountServiceAccountToken || len(p.Spec.Containers) != 1 || p.Spec.HostNetwork {
			t.Errorf("%s: the pod is not the narrow one: %+v", p.Name, p.Spec)
		}
		if got := strings.Join(c.Command, " "); got != "/opt/kingres/bin/kingresd -version" {
			t.Errorf("command %q", got)
		}
		if len(p.OwnerReferences) != 1 || p.OwnerReferences[0].Kind != "KingresCluster" || p.Labels[builder.LabelUpdateRevision] != "1" {
			t.Errorf("%s: owner %+v labels %v", p.Name, p.OwnerReferences, p.Labels)
		}
	}
	if c := cond(u.get(), v1.ConditionUpdatePending); c == nil || !strings.Contains(c.Message, "image check") {
		t.Errorf("%+v", c)
	}
	if ic := u.get().Status.Update.ImageCheck; ic == nil || ic.Phase != v1.ImageCheckRunning {
		t.Errorf("%+v", ic)
	}
	// a pass that is repeated finds the pods it made and makes no other
	u.reconcile()
	if n := len(u.checkPods()); n != 2 {
		t.Errorf("%d check pods after a repeated pass", n)
	}
}

func TestImageCheckPassedStartsTheRunAndRemovesThePods(t *testing.T) {
	u := newUpl(t).imageCheckOn()
	u.onNodes("node-a", "node-b")
	u.clock(waitAt)
	u.stage()
	u.approve()
	u.reconcile()
	for _, p := range u.checkPods() {
		u.finish(p, corev1.PodSucceeded, ran(digest1))
	}
	u.reconcile()
	if len(u.d.Started) != 1 || u.get().Status.Update.Phase != UpdateStarting {
		t.Fatalf("started %d, phase %s, %+v", len(u.d.Started), u.get().Status.Update.Phase, cond(u.get(), v1.ConditionUpdateBlocked))
	}
	if n := len(u.checkPods()); n != 0 {
		t.Errorf("%d check pods left after the pass", n)
	}
	if ic := u.get().Status.Update.ImageCheck; ic == nil || ic.Phase != v1.ImageCheckPassed || !strings.Contains(ic.Message, "node-a, node-b") {
		t.Errorf("%+v", ic)
	}
}

func TestImageCheckFailureMeansNoStartAndIsRepeatedLater(t *testing.T) {
	u := newUpl(t).imageCheckOn()
	u.onNodes("node-a", "node-b")
	u.clock(waitAt)
	u.stage()
	u.approve()
	u.reconcile()
	for _, p := range u.checkPods() {
		if p.Spec.NodeName == "node-b" {
			u.finish(p, corev1.PodPending, corev1.ContainerStatus{Name: "check", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "pull access denied for kingres/kingres"}}})
		} else {
			u.finish(p, corev1.PodSucceeded, ran(digest1))
		}
	}
	u.reconcile()
	bl := cond(u.get(), v1.ConditionUpdateBlocked)
	if bl == nil || bl.Reason != v1.ReasonImageCheckFailed || !strings.Contains(bl.Message, "node node-b: ImagePullBackOff: pull access denied") || strings.Contains(bl.Message, "node-a:") {
		t.Fatalf("%+v", bl)
	}
	if len(u.d.Started) != 0 || u.get().Status.Update.Phase != UpdateStaged {
		t.Fatalf("started %d, phase %s", len(u.d.Started), u.get().Status.Update.Phase)
	}
	if n := len(u.checkPods()); n != 0 {
		t.Errorf("%d check pods left after the failure", n)
	}
	// within two minutes the failure stands and no pod is made
	u.clock(waitAt.Add(time.Minute))
	u.reconcile()
	if n := len(u.checkPods()); n != 0 || len(u.d.Started) != 0 {
		t.Errorf("a check was repeated too early: %d pods, %d starts", n, len(u.d.Started))
	}
	// later the check is made again, and passes once the registry is fixed
	u.clock(waitAt.Add(3 * time.Minute))
	u.reconcile()
	pods := u.checkPods()
	if len(pods) != 2 {
		t.Fatalf("%d check pods in the second attempt", len(pods))
	}
	for _, p := range pods {
		u.finish(p, corev1.PodSucceeded, ran(digest1))
	}
	u.reconcile()
	if len(u.d.Started) != 1 {
		t.Fatalf("the run was not started after the second check: %+v", cond(u.get(), v1.ConditionUpdateBlocked))
	}
}

func TestImageCheckRefusesAnotherImageThanTheApprovedDigest(t *testing.T) {
	u := newUpl(t).imageCheckOn()
	u.onNodes("node-a")
	u.clock(waitAt)
	u.stage()
	u.approve()
	u.reconcile()
	for _, p := range u.checkPods() {
		u.finish(p, corev1.PodSucceeded, ran("sha256:"+strings.Repeat("9", 64)))
	}
	u.reconcile()
	if bl := cond(u.get(), v1.ConditionUpdateBlocked); bl == nil || !strings.Contains(bl.Message, "another image") || len(u.d.Started) != 0 {
		t.Fatalf("%+v started %d", bl, len(u.d.Started))
	}
}

func TestImageCheckFailsWhenTheContainerExitsNonZeroOrTheTimeoutPasses(t *testing.T) {
	u := newUpl(t).imageCheckOn()
	u.onNodes("node-a", "node-b")
	u.clock(waitAt)
	u.stage()
	u.approve()
	u.reconcile()
	pods := u.checkPods()
	bad := ran(digest1)
	bad.State.Terminated.ExitCode = 3
	u.finish(pods[0], corev1.PodSucceeded, bad)
	u.reconcile()
	if bl := cond(u.get(), v1.ConditionUpdateBlocked); bl == nil || !strings.Contains(bl.Message, "exited with 3") {
		t.Fatalf("%+v", bl)
	}
	// a pod that never finishes: the timeout
	u2 := newUpl(t).imageCheckOn()
	u2.onNodes("node-a")
	u2.clock(waitAt)
	u2.stage()
	u2.approve()
	u2.reconcile()
	u2.clock(waitAt.Add(ImageCheckTimeout + time.Minute))
	u2.reconcile()
	if bl := cond(u2.get(), v1.ConditionUpdateBlocked); bl == nil || !strings.Contains(bl.Message, "did not finish within") || len(u2.d.Started) != 0 {
		t.Fatalf("%+v", bl)
	}
}

func TestImageCheckNeedsTheRightToCreatePods(t *testing.T) {
	u := newUpl(t).imageCheckOn()
	u.onNodes("node-a")
	u.clock(waitAt)
	u.wrap(interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		if _, ok := obj.(*corev1.Pod); ok {
			return apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, obj.GetName(), nil)
		}
		return c.Create(ctx, obj, opts...)
	}})
	u.stage()
	u.approve()
	u.reconcile()
	bl := cond(u.get(), v1.ConditionUpdateBlocked)
	if bl == nil || bl.Reason != v1.ReasonImageCheckNotAllowed || !strings.Contains(bl.Message, "imageCheck.enabled=true") || len(u.d.Started) != 0 {
		t.Fatalf("%+v started %d", bl, len(u.d.Started))
	}
}

func TestImageCheckWaitsForPodsThatAreNotScheduled(t *testing.T) {
	u := newUpl(t).imageCheckOn()
	u.onNodes("node-a")
	var p corev1.Pod
	u.mustGet("kdb-2", &p)
	p.Spec.NodeName = ""
	if err := u.c.Update(context.Background(), &p); err != nil {
		t.Fatal(err)
	}
	u.clock(waitAt)
	u.stage()
	u.approve()
	u.reconcile()
	if c := cond(u.get(), v1.ConditionUpdatePending); c == nil || !strings.Contains(c.Message, "not scheduled") || len(u.checkPods()) != 0 {
		t.Fatalf("%+v", c)
	}
}

// Manual is the default: no pod is made and the run starts as before; a record of an earlier check is cleared when the setting is back to Manual.
func TestWithoutImageCheckPodNoCheckPodIsMade(t *testing.T) {
	u := newUpl(t)
	u.onNodes("node-a")
	u.stage()
	u.approve()
	u.reconcile()
	if n := len(u.checkPods()); n != 0 || len(u.d.Started) != 1 {
		t.Fatalf("%d check pods, %d starts", n, len(u.d.Started))
	}
}

// A passed check counts for the staged revision and the digest for an hour; a start that kingresd refuses meanwhile does not make the pods again.
func TestImageCheckPassCountsForAnHourThenIsRepeated(t *testing.T) {
	u := newUpl(t).imageCheckOn()
	u.onNodes("node-a")
	u.clock(waitAt)
	u.stage()
	u.approve()
	u.d.StartError = &kingres.APIError{Op: "startUpgrade", Status: 409, Code: "upgrade_blocked", Detail: "P6: a critical alert is open"}
	u.reconcile()
	for _, p := range u.checkPods() {
		u.finish(p, corev1.PodSucceeded, ran(digest1))
	}
	u.reconcile() // the check passes and is recorded; kingresd refuses the start
	u.clock(waitAt.Add(30 * time.Minute))
	u.reconcile()
	if n := len(u.checkPods()); n != 0 {
		t.Fatalf("a passed check was made again within the hour: %d pods", n)
	}
	u.clock(waitAt.Add(2 * time.Hour))
	u.reconcile()
	if n := len(u.checkPods()); n != 1 {
		t.Fatalf("the check was not repeated after the hour: %d pods", n)
	}
}

func TestImageCheckDistinguishesAPolicyDenialFromAMissingRight(t *testing.T) {
	// the API server answers the denial of a validation without a reason with 422 Invalid but keeps the text "is forbidden: ValidatingAdmissionPolicy ..." (seen on kind,
	// Kubernetes 1.37)
	for _, c := range []struct {
		name, msg, reason, want string
		invalid                 bool
	}{
		{"policy", `pods "kdb-imgchk-1-x" is forbidden: ValidatingAdmissionPolicy 'kingres-operator-image-check' with binding 'kingres-operator-image-check' denied request: the check pod runs an image of a repository of imageCheck by digest`, v1.ReasonImageCheckRefusedByPolicy, "denied request: the check pod runs an image", false},
		{"policy-422", `pods "kdb-imgchk-1-x" is forbidden: ValidatingAdmissionPolicy 'kingres-operator-image-check' with binding 'kingres-operator-image-check' denied request: the check pod has no priority class or one of imageCheck.allowedPriorityClasses`, v1.ReasonImageCheckRefusedByPolicy, "denied request: the check pod has no priority class", true},
		{"rbac", `pods is forbidden: User "system:serviceaccount:kingres-system:kingres-operator" cannot create resource "pods" in API group "" in the namespace "db"`, v1.ReasonImageCheckNotAllowed, "cannot create resource", false},
	} {
		u := newUpl(t).imageCheckOn()
		u.onNodes("node-a")
		u.clock(waitAt)
		msg, invalid := c.msg, c.invalid
		u.wrap(interceptor.Funcs{Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*corev1.Pod); ok {
				if invalid {
					return &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: 422, Reason: metav1.StatusReasonInvalid, Message: msg}}
				}
				return apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, obj.GetName(), errors.New(msg))
			}
			return cl.Create(ctx, obj, opts...)
		}})
		u.stage()
		u.approve()
		u.reconcile()
		bl := cond(u.get(), v1.ConditionUpdateBlocked)
		if bl == nil || bl.Reason != c.reason || !strings.Contains(bl.Message, c.want) || len(u.d.Started) != 0 {
			t.Errorf("%s: %+v started %d", c.name, bl, len(u.d.Started))
		}
	}
}

func TestImageCheckMakesNoPodWithoutTheBindingOfThePolicy(t *testing.T) {
	// no binding at all
	u := newUpl(t)
	u.edit(func(kc *v1.KingresCluster) { kc.Spec.Update.ImageCheck = "Pod" })
	u.onNodes("node-a")
	u.clock(waitAt)
	u.stage()
	u.approve()
	u.reconcile()
	bl := cond(u.get(), v1.ConditionUpdateBlocked)
	if bl == nil || bl.Reason != v1.ReasonImageCheckPolicyMissing || len(u.checkPods()) != 0 || len(u.d.Started) != 0 {
		t.Fatalf("%+v pods %d", bl, len(u.checkPods()))
	}
	// a binding that only warns is no policy
	u2 := newUpl(t)
	u2.edit(func(kc *v1.KingresCluster) { kc.Spec.Update.ImageCheck = "Pod" })
	u2.policy(admissionregistrationv1.Fail)
	u2.binding(nil, admissionregistrationv1.Warn)
	u2.onNodes("node-a")
	u2.clock(waitAt)
	u2.stage()
	u2.approve()
	u2.reconcile()
	if bl := cond(u2.get(), v1.ConditionUpdateBlocked); bl == nil || bl.Reason != v1.ReasonImageCheckPolicyMissing || len(u2.checkPods()) != 0 {
		t.Fatalf("%+v", bl)
	}
}

func TestImageCheckVerdictReadsTheImageIDOnlyWhenItNamesADigest(t *testing.T) {
	pod := func(id string) *corev1.Pod {
		p := &corev1.Pod{}
		p.Status.Phase = corev1.PodSucceeded
		cs := ran(digest1)
		cs.ImageID = id
		p.Status.ContainerStatuses = []corev1.ContainerStatus{cs}
		return p
	}
	// the runtime reports the digest of the image configuration (no repository digest): taken at its word
	if v, why := imageCheckVerdict(pod("sha256:"+strings.Repeat("7", 64)), digest1); v != checkPassed {
		t.Errorf("a config-digest image id: %v %s", v, why)
	}
	if v, _ := imageCheckVerdict(pod(""), digest1); v != checkPassed {
		t.Error("no image id")
	}
	if v, _ := imageCheckVerdict(pod("docker.io/kingres/kingres@"+digest1), digest1); v != checkPassed {
		t.Error("the approved digest")
	}
	if v, why := imageCheckVerdict(pod("docker.io/kingres/kingres@sha256:"+strings.Repeat("9", 64)), digest1); v != checkFailed || !strings.Contains(why, "another image") {
		t.Errorf("another digest: %v %s", v, why)
	}
}

func TestImageCheckReportsAPlacementFailureAsOne(t *testing.T) {
	p := &corev1.Pod{}
	p.Status.Phase, p.Status.Reason, p.Status.Message = corev1.PodFailed, "OutOfcpu", "Node didn't have enough resource: cpu"
	v, why := imageCheckVerdict(p, digest1)
	if v != checkFailed || !strings.Contains(why, "could not place") || !strings.Contains(why, "not of the image") {
		t.Errorf("%v %s", v, why)
	}
	p.Status.Reason = "Error"
	if _, why := imageCheckVerdict(p, digest1); strings.Contains(why, "could not place") {
		t.Errorf("another failure called a placement failure: %s", why)
	}
}

// The policy itself and the namespace that the binding covers are read as well; an API that the cluster does not serve is an answer, not an error.
func TestImageCheckReadsThePolicyAndTheNamespaceOfTheBinding(t *testing.T) {
	cases := []struct {
		name  string
		setup func(u *upl)
		want  string
	}{
		{"a policy that fails open", func(u *upl) { u.policy(admissionregistrationv1.Ignore); u.binding(nil, admissionregistrationv1.Deny) }, "failurePolicy Fail"},
		{"a policy without failurePolicy", func(u *upl) { u.policy(""); u.binding(nil, admissionregistrationv1.Deny) }, "failurePolicy Fail"},
		{"no policy", func(u *upl) { u.binding(nil, admissionregistrationv1.Deny) }, "ValidatingAdmissionPolicy kingres-operator-image-check does not exist"},
		{"a binding for other namespaces", func(u *upl) {
			u.policy(admissionregistrationv1.Fail)
			u.binding(&metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "kubernetes.io/metadata.name", Operator: metav1.LabelSelectorOpIn, Values: []string{"other"}}}}, admissionregistrationv1.Deny)
		}, "does not select the namespace db"},
		{"a binding by a label that is not the namespace name", func(u *upl) {
			u.policy(admissionregistrationv1.Fail)
			u.binding(&metav1.LabelSelector{MatchLabels: map[string]string{"team": "a"}}, admissionregistrationv1.Deny)
		}, "uses the label team"},
	}
	for _, c := range cases {
		u := newUpl(t)
		u.edit(func(kc *v1.KingresCluster) { kc.Spec.Update.ImageCheck = "Pod" })
		c.setup(u)
		u.onNodes("node-a")
		u.clock(waitAt)
		u.stage()
		u.approve()
		u.reconcile()
		bl := cond(u.get(), v1.ConditionUpdateBlocked)
		if bl == nil || bl.Reason != v1.ReasonImageCheckPolicyMissing || !strings.Contains(bl.Message, c.want) || len(u.checkPods()) != 0 || len(u.d.Started) != 0 {
			t.Errorf("%s: %+v", c.name, bl)
		}
	}
	// a selector that selects the namespace is fine
	u := newUpl(t)
	u.edit(func(kc *v1.KingresCluster) { kc.Spec.Update.ImageCheck = "Pod" })
	u.policy(admissionregistrationv1.Fail)
	u.binding(&metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "kubernetes.io/metadata.name", Operator: metav1.LabelSelectorOpIn, Values: []string{"db", "x"}}}}, admissionregistrationv1.Deny)
	u.onNodes("node-a")
	u.clock(waitAt)
	u.stage()
	u.approve()
	u.reconcile()
	if len(u.checkPods()) != 1 {
		t.Errorf("a binding that selects the namespace: %+v", cond(u.get(), v1.ConditionUpdateBlocked))
	}
}

func TestImageCheckWithoutTheAdmissionAPIIsAnAnswerNotAnError(t *testing.T) {
	u := newUpl(t)
	u.edit(func(kc *v1.KingresCluster) { kc.Spec.Update.ImageCheck = "Pod" })
	u.onNodes("node-a")
	u.clock(waitAt)
	u.wrap(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if _, ok := obj.(*admissionregistrationv1.ValidatingAdmissionPolicy); ok {
			return &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: "admissionregistration.k8s.io", Kind: "ValidatingAdmissionPolicy"}}
		}
		return c.Get(ctx, key, obj, opts...)
	}})
	u.r.Reader = u.r.Client // the policy is read with the reader that does not use the cache
	u.stage()
	u.approve()
	u.reconcile()
	bl := cond(u.get(), v1.ConditionUpdateBlocked)
	if bl == nil || bl.Reason != v1.ReasonImageCheckPolicyMissing || !strings.Contains(bl.Message, "does not serve the API") || len(u.checkPods()) != 0 {
		t.Fatalf("%+v", bl)
	}
}

// The ServiceAccount admission plugin copies the pull secrets of the default ServiceAccount into a pod that has none; the operator names them on the pod itself, so that the policy sees them.
func TestImageCheckPodNamesThePullSecretsOfTheDefaultServiceAccount(t *testing.T) {
	u := newUpl(t).imageCheckOn()
	u.onNodes("node-a")
	u.clock(waitAt)
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: "db"}, ImagePullSecrets: []corev1.LocalObjectReference{{Name: "regcred"}, {Name: "other"}}}
	if err := u.c.Create(context.Background(), sa); err != nil {
		t.Fatal(err)
	}
	u.stage()
	u.approve()
	u.reconcile()
	pods := u.checkPods()
	if len(pods) != 1 || len(pods[0].Spec.ImagePullSecrets) != 2 || pods[0].Spec.ImagePullSecrets[0].Name != "regcred" || pods[0].Spec.ImagePullSecrets[1].Name != "other" {
		t.Fatalf("%d pods, secrets %+v", len(pods), pods)
	}
	// the cluster's own list wins and the default ServiceAccount is not read for it
	u2 := newUpl(t).imageCheckOn()
	u2.onNodes("node-a")
	u2.clock(waitAt)
	u2.edit(func(kc *v1.KingresCluster) { kc.Spec.Image.PullSecrets = []string{"mine"} })
	if err := u2.c.Create(context.Background(), &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: "db"}, ImagePullSecrets: []corev1.LocalObjectReference{{Name: "regcred"}}}); err != nil {
		t.Fatal(err)
	}
	u2.stage()
	u2.approve()
	u2.reconcile()
	if p := u2.checkPods(); len(p) != 1 || len(p[0].Spec.ImagePullSecrets) != 1 || p[0].Spec.ImagePullSecrets[0].Name != "mine" {
		t.Fatalf("%+v", p)
	}
}

func TestImageCheckRefusesANamespaceSelectorOnAnotherLabel(t *testing.T) {
	for name, sel := range map[string]*metav1.LabelSelector{
		"matchLabels":      {MatchLabels: map[string]string{"kubernetes.io/metadata.name": "db", "team": "a"}},
		"matchExpressions": {MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "env", Operator: metav1.LabelSelectorOpExists}}},
	} {
		u := newUpl(t)
		u.edit(func(kc *v1.KingresCluster) { kc.Spec.Update.ImageCheck = "Pod" })
		u.policy(admissionregistrationv1.Fail)
		u.binding(sel, admissionregistrationv1.Deny)
		u.onNodes("node-a")
		u.clock(waitAt)
		u.stage()
		u.approve()
		u.reconcile()
		bl := cond(u.get(), v1.ConditionUpdateBlocked)
		if bl == nil || bl.Reason != v1.ReasonImageCheckPolicyMissing || !strings.Contains(bl.Message, "only kubernetes.io/metadata.name is understood") || len(u.checkPods()) != 0 {
			t.Errorf("%s: %+v", name, bl)
		}
	}
}
