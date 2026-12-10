// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
)

// The image check of an update (update.imageCheck: Pod; design kubernetes-upgrade-image-run.md, section 14). Before the run is started the operator makes one short-lived pod per node that
// hosts a server of the cluster, pinned to the node, that runs `kingresd -version` of the image the template will get (the approved digest). A node that cannot pull or run it stops the
// update while nothing was touched: failure means no start. The result is kept in status.update.imageCheck.
const (
	// ImageCheckTimeout is how long the check pods may take; the same as the deadline of the pod, which the kubelet enforces.
	ImageCheckTimeout = time.Duration(builder.ImageCheckDeadlineSeconds) * time.Second
	// ImageCheckRetryAfter is the wait after a failed check before it is made again (the person may have fixed the registry or the pull secret).
	ImageCheckRetryAfter = 2 * time.Minute
	// ImageCheckValidity is how long a passed check counts for the staged revision and the digest.
	ImageCheckValidity = time.Hour
)

// placementReasons are the reasons that the kubelet gives a pod it refuses or removes for the state of the node (resources, labels, eviction), which says nothing about the image.
var placementReasons = map[string]bool{
	"OutOfcpu": true, "OutOfmemory": true, "OutOfpods": true, "OutOfephemeral-storage": true, "NodeAffinity": true, "NodeSelectorMismatching": true, "Evicted": true,
	"UnexpectedAdmissionError": true, "Preempting": true, "Shutdown": true, "Terminated": true, "NodeLost": true,
}

// imagePullFailures are the reasons of a waiting container that mean the node cannot get or start the image.
var imagePullFailures = map[string]bool{
	"ErrImagePull": true, "ImagePullBackOff": true, "InvalidImageName": true, "CreateContainerConfigError": true,
	"ErrImageNeverPull": true, "CreateContainerError": true, "RunContainerError": true,
}

// imageCheck says whether the update may go on to its start. It returns true when the check is not asked for or has passed; otherwise the delay of the next pass (the condition says
// why) and false. An error is for the caller to return.
func (r *Reconciler) imageCheck(ctx context.Context, kc *v1.KingresCluster) (bool, time.Duration, error) {
	u := &kc.Status.Update
	if kc.Spec.Update.ImageCheck != "Pod" {
		if u.ImageCheck != nil {
			u.ImageCheck = nil
			return true, 0, r.deleteCheckPods(ctx, kc)
		}
		return true, 0, nil
	}
	digest := kc.Spec.Update.Approve.ImageDigest
	now := r.now().Time
	ic := u.ImageCheck
	if ic != nil && (ic.Revision != u.Revision || ic.ImageDigest != digest) {
		ic = nil
	}
	if ic != nil && ic.FinishedAt != nil {
		age := now.Sub(ic.FinishedAt.Time)
		switch {
		case ic.Phase == v1.ImageCheckPassed && age < ImageCheckValidity:
			return true, 0, nil
		case ic.Phase == v1.ImageCheckFailed && age < ImageCheckRetryAfter:
			return false, r.updateBlocked(kc, v1.ReasonImageCheckFailed, ic.Message+". Nothing was started; the check is made again in a few minutes"), nil
		}
		ic = nil
	}

	pods, err := r.clusterNodes(ctx, kc)
	if err != nil {
		return false, 0, err
	}
	if len(pods.unscheduled) > 0 {
		return false, r.updateWait(kc, "the image check waits for the pods that are not scheduled yet: "+strings.Join(pods.unscheduled, ", ")), nil
	}
	if len(pods.nodes) == 0 {
		return false, r.updateWait(kc, "the image check finds no pod of the cluster on a node"), nil
	}
	if ic == nil {
		// whatever an earlier attempt or another revision left
		if err := r.deleteCheckPods(ctx, kc); err != nil {
			return false, 0, err
		}
		started := metav1.NewTime(now)
		ic = &v1.ImageCheckStatus{Phase: v1.ImageCheckRunning, Revision: u.Revision, ImageDigest: digest, StartedAt: &started}
		u.ImageCheck = ic
	}
	src := kc.DeepCopy()
	src.Spec.Version, src.Spec.Image.Digest = u.Target, digest
	image := builder.Image(src)

	// the pods are made only while the admission policy that narrows them is in force
	if ok, why, err := r.imageCheckPolicyInForce(ctx, kc); err != nil {
		return false, 0, err
	} else if !ok {
		u.ImageCheck = nil
		return false, r.updateBlocked(kc, v1.ReasonImageCheckPolicyMissing, why+". Nothing was started"), nil
	}

	secrets, why, err := r.checkPullSecrets(ctx, kc)
	if err != nil {
		return false, 0, err
	}
	if why != "" {
		u.ImageCheck = nil
		return false, r.updateBlocked(kc, v1.ReasonImageCheckNotAllowed, why+". Nothing was started"), nil
	}
	// make the pods that do not exist (a pass that is repeated finds what it made)
	for _, node := range pods.nodes {
		pod := builder.ImageCheckPod(kc, u.Revision, node, image, secrets)
		if err := controllerutil.SetControllerReference(kc, pod, r.Scheme); err != nil {
			return false, 0, err
		}
		if err := r.Create(ctx, pod); err != nil && !apierrors.IsAlreadyExists(err) {
			// a refusal of the admission policy comes as 422 Invalid (a validation without a reason) or as 403 Forbidden (one with the reason Forbidden); a 403 without the
			// policy's name is a missing right of the Role
			if (apierrors.IsForbidden(err) || apierrors.IsInvalid(err)) && isPolicyDenial(err) {
				u.ImageCheck = nil
				return false, r.updateBlocked(kc, v1.ReasonImageCheckRefusedByPolicy, "the admission policy of the operator chart refused the check pod: "+err.Error()+". Check imageCheck.imageRepository, imageRepositories and pullSecrets of the operator chart against spec.image of the cluster. Nothing was started"), nil
			}
			if apierrors.IsForbidden(err) {
				u.ImageCheck = nil
				return false, r.updateBlocked(kc, v1.ReasonImageCheckNotAllowed, "update.imageCheck is Pod but the operator may not create pods ("+err.Error()+"): install the operator chart with imageCheck.enabled=true (or set update.imageCheck to Manual and check the image by hand, as the guide says). Nothing was started"), nil
			}
			return false, 0, err
		}
	}

	results := map[string]string{} // node -> "" passed, else why not
	pending := []string{}
	var failed []string
	for _, node := range pods.nodes {
		var pod corev1.Pod
		if err := r.reader().Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: builder.ImageCheckPodName(kc.Name, u.Revision, node)}, &pod); err != nil {
			if apierrors.IsNotFound(err) {
				pending = append(pending, node)
				continue
			}
			return false, 0, err
		}
		verdict, why := imageCheckVerdict(&pod, digest)
		results[node] = why
		switch verdict {
		case checkPassed:
		case checkFailed:
			failed = append(failed, fmt.Sprintf("node %s: %s", node, why))
		default:
			pending = append(pending, node)
		}
	}
	sort.Strings(failed)
	timedOut := ic.StartedAt != nil && now.Sub(ic.StartedAt.Time) > ImageCheckTimeout+30*time.Second
	if len(failed) == 0 && len(pending) > 0 && timedOut {
		for _, n := range pending {
			failed = append(failed, fmt.Sprintf("node %s: the check did not finish within %s", n, ImageCheckTimeout))
		}
	}
	if len(failed) > 0 {
		fin := metav1.NewTime(now)
		ic.Phase, ic.FinishedAt = v1.ImageCheckFailed, &fin
		ic.Message = "the image " + image + " cannot be run on every node that hosts a server: " + strings.Join(failed, "; ")
		r.event(kc, corev1.EventTypeWarning, "ImageCheckFailed", ic.Message)
		return false, r.updateBlocked(kc, v1.ReasonImageCheckFailed, ic.Message+". Nothing was started; the check is made again in a few minutes"), r.deleteCheckPods(ctx, kc)
	}
	if len(pending) > 0 {
		sort.Strings(pending)
		return false, r.updateWait(kc, fmt.Sprintf("the image check runs on %d node(s) and waits for: %s", len(pods.nodes), strings.Join(pending, ", "))), nil
	}
	fin := metav1.NewTime(now)
	ic.Phase, ic.FinishedAt = v1.ImageCheckPassed, &fin
	ic.Message = fmt.Sprintf("the image runs on %d node(s): %s", len(pods.nodes), strings.Join(pods.nodes, ", "))
	r.event(kc, corev1.EventTypeNormal, "ImageCheckPassed", ic.Message)
	meta.RemoveStatusCondition(&kc.Status.Conditions, v1.ConditionUpdateBlocked)
	return true, 0, r.deleteCheckPods(ctx, kc)
}

type checkVerdict int

const (
	checkPending checkVerdict = iota
	checkPassed
	checkFailed
)

// imageCheckVerdict reads a check pod: passed when it ended Succeeded, its container exited 0 and the image that ran is the approved digest (a runtime that reports no digest is taken at its
// word: the image was asked for by digest); failed for a pull failure, a failed pod or another image; otherwise pending.
func imageCheckVerdict(pod *corev1.Pod, digest string) (checkVerdict, string) {
	var cs *corev1.ContainerStatus
	if len(pod.Status.ContainerStatuses) > 0 {
		cs = &pod.Status.ContainerStatuses[0]
	}
	switch pod.Status.Phase {
	case corev1.PodSucceeded:
		if cs != nil && cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 {
			return checkFailed, fmt.Sprintf("kingresd -version exited with %d", cs.State.Terminated.ExitCode)
		}
		if cs != nil && strings.Contains(cs.ImageID, "@sha256:") && !strings.Contains(cs.ImageID, digest) {
			return checkFailed, "the node ran another image than the approved digest (" + cs.ImageID + ")"
		}
		return checkPassed, ""
	case corev1.PodFailed:
		if placementReasons[pod.Status.Reason] {
			return checkFailed, fmt.Sprintf("the node could not place the check pod (%s %s): a problem of the node, not of the image", pod.Status.Reason, strings.TrimSpace(pod.Status.Message))
		}
		why := pod.Status.Reason
		if pod.Status.Message != "" {
			why += " " + pod.Status.Message
		}
		if cs != nil && cs.State.Terminated != nil {
			why = fmt.Sprintf("%s (exit %d %s)", strings.TrimSpace(why), cs.State.Terminated.ExitCode, cs.State.Terminated.Reason)
		}
		if strings.TrimSpace(why) == "" {
			why = "the check pod failed"
		}
		return checkFailed, strings.TrimSpace(why)
	}
	if cs != nil && cs.State.Waiting != nil && imagePullFailures[cs.State.Waiting.Reason] {
		why := cs.State.Waiting.Reason
		if m := cs.State.Waiting.Message; m != "" {
			why += ": " + m
		}
		return checkFailed, why
	}
	return checkPending, "not finished"
}

type clusterNodes struct {
	nodes       []string // distinct, sorted
	unscheduled []string // pods without a node yet
}

// clusterNodes lists the nodes that host a pod of the cluster.
func (r *Reconciler) clusterNodes(ctx context.Context, kc *v1.KingresCluster) (clusterNodes, error) {
	var pl corev1.PodList
	if err := r.reader().List(ctx, &pl, client.InNamespace(kc.Namespace), client.MatchingLabels(builder.SelectorLabels(kc.Name))); err != nil {
		return clusterNodes{}, err
	}
	seen := map[string]bool{}
	var out clusterNodes
	for i := range pl.Items {
		p := &pl.Items[i]
		if !p.DeletionTimestamp.IsZero() {
			continue
		}
		if p.Spec.NodeName == "" {
			out.unscheduled = append(out.unscheduled, p.Name)
			continue
		}
		if !seen[p.Spec.NodeName] {
			seen[p.Spec.NodeName] = true
			out.nodes = append(out.nodes, p.Spec.NodeName)
		}
	}
	sort.Strings(out.nodes)
	sort.Strings(out.unscheduled)
	return out, nil
}

// deleteCheckPods deletes every check pod of the cluster (the result is recorded, or the update ended).
func (r *Reconciler) deleteCheckPods(ctx context.Context, kc *v1.KingresCluster) error {
	var pl corev1.PodList
	if err := r.reader().List(ctx, &pl, client.InNamespace(kc.Namespace), client.MatchingLabels(builder.ImageCheckSelector(kc.Name))); err != nil {
		return err
	}
	for i := range pl.Items {
		if err := r.Delete(ctx, &pl.Items[i]); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// isPolicyDenial says that a refused create is the refusal of a ValidatingAdmissionPolicy (the message names the policy), not a missing right of the Role or a pod that the API
// server finds invalid on its own.
func isPolicyDenial(err error) bool {
	return strings.Contains(err.Error(), "ValidatingAdmissionPolicy")
}

// imageCheckPolicyInForce reads the admission policy of the operator chart and its binding before a check pod is made: the verb create on pods is given only together with the policy, so a
// missing policy or binding (or one that does not deny, does not fail closed, has no validation, or does not cover the namespace of the cluster) means the chart was changed or the policy
// removed, and nothing is made. Both are cluster-scoped; the chart grants get on them by name. An API that the cluster does not serve (Kubernetes without ValidatingAdmissionPolicy) is the same
// answer, not an error.
func (r *Reconciler) imageCheckPolicyInForce(ctx context.Context, kc *v1.KingresCluster) (bool, string, error) {
	const hint = ": install the operator chart with imageCheck.enabled=true (the operator makes no pod without the policy that narrows it)"
	name := builder.ImageCheckPolicyName
	var pol admissionregistrationv1.ValidatingAdmissionPolicy
	err := r.reader().Get(ctx, client.ObjectKey{Name: name}, &pol)
	switch {
	case apierrors.IsNotFound(err):
		return false, "update.imageCheck is Pod but the ValidatingAdmissionPolicy " + name + " does not exist" + hint, nil
	case apierrors.IsForbidden(err):
		return false, "update.imageCheck is Pod but the operator may not read the ValidatingAdmissionPolicy " + name + " (" + err.Error() + ")" + hint, nil
	case meta.IsNoMatchError(err) || runtime.IsNotRegisteredError(err):
		return false, "update.imageCheck is Pod but this cluster does not serve the API admissionregistration.k8s.io/v1 ValidatingAdmissionPolicy (" + err.Error() + "): the check needs Kubernetes 1.30 or newer; use update.imageCheck: Manual", nil
	case err != nil:
		return false, "", err
	}
	if pol.Spec.FailurePolicy == nil || *pol.Spec.FailurePolicy != admissionregistrationv1.Fail {
		return false, "the ValidatingAdmissionPolicy " + name + " does not have failurePolicy Fail: a policy that lets a pod through when it cannot be evaluated is no confinement" + hint, nil
	}
	if len(pol.Spec.Validations) == 0 {
		return false, "the ValidatingAdmissionPolicy " + name + " has no validation" + hint, nil
	}
	var b admissionregistrationv1.ValidatingAdmissionPolicyBinding
	err = r.reader().Get(ctx, client.ObjectKey{Name: name}, &b)
	switch {
	case apierrors.IsNotFound(err):
		return false, "update.imageCheck is Pod but the ValidatingAdmissionPolicyBinding " + name + " does not exist" + hint, nil
	case apierrors.IsForbidden(err):
		return false, "update.imageCheck is Pod but the operator may not read the ValidatingAdmissionPolicyBinding " + name + " (" + err.Error() + ")" + hint, nil
	case meta.IsNoMatchError(err) || runtime.IsNotRegisteredError(err):
		return false, "update.imageCheck is Pod but this cluster does not serve the API admissionregistration.k8s.io/v1 ValidatingAdmissionPolicyBinding (" + err.Error() + ")", nil
	case err != nil:
		return false, "", err
	}
	deny := false
	for _, a := range b.Spec.ValidationActions {
		if a == admissionregistrationv1.Deny {
			deny = true
		}
	}
	if b.Spec.PolicyName != name || !deny {
		return false, "the ValidatingAdmissionPolicyBinding " + name + " does not bind the policy " + name + " with the action Deny: the operator makes no pod without it", nil
	}
	// the binding covers the namespace of the cluster: its namespace selector, if there is one, is evaluated against the label that every namespace has
	if mr := b.Spec.MatchResources; mr != nil && mr.NamespaceSelector != nil {
		if key := foreignSelectorKey(mr.NamespaceSelector); key != "" {
			return false, "the namespace selector of the ValidatingAdmissionPolicyBinding " + name + " uses the label " + key + ", which the operator cannot read from the namespace: only kubernetes.io/metadata.name is understood (list the namespace of the cluster in managedClusters of the operator chart)", nil
		}
		sel, serr := metav1.LabelSelectorAsSelector(mr.NamespaceSelector)
		if serr != nil || !sel.Matches(labels.Set{"kubernetes.io/metadata.name": kc.Namespace}) {
			return false, "the namespace selector of the ValidatingAdmissionPolicyBinding " + name + " does not select the namespace " + kc.Namespace + " (only the label kubernetes.io/metadata.name is considered): list the namespace of the cluster in managedClusters of the operator chart", nil
		}
	}
	return true, "", nil
}

// checkPullSecrets are the pull secrets of the check pod: the cluster's own spec.image.pullSecrets, or else those of the default ServiceAccount of the namespace. They are set explicitly on the
// pod, because the ServiceAccount admission plugin copies the secrets of the default ServiceAccount into a pod that has none: the pod must show them to the admission policy, which allows only
// the names of imageCheck.pullSecrets (a secret that is not listed makes the policy refuse the pod, and the refusal names the rule). The second result is a reason when they cannot be read.
func (r *Reconciler) checkPullSecrets(ctx context.Context, kc *v1.KingresCluster) ([]string, string, error) {
	if len(kc.Spec.Image.PullSecrets) > 0 {
		return kc.Spec.Image.PullSecrets, "", nil
	}
	var sa corev1.ServiceAccount
	err := r.reader().Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: "default"}, &sa)
	switch {
	case apierrors.IsNotFound(err):
		return nil, "", nil
	case apierrors.IsForbidden(err):
		return nil, "update.imageCheck is Pod but the operator may not read the default ServiceAccount of the namespace, whose pull secrets the check pod must name (" + err.Error() + ")", nil
	case err != nil:
		return nil, "", err
	}
	var out []string
	for _, s := range sa.ImagePullSecrets {
		out = append(out, s.Name)
	}
	return out, "", nil
}

// foreignSelectorKey is the first key of a namespace selector that is not kubernetes.io/metadata.name ("" when there is none): the operator evaluates the selector against that label only.
func foreignSelectorKey(s *metav1.LabelSelector) string {
	const own = "kubernetes.io/metadata.name"
	for k := range s.MatchLabels {
		if k != own {
			return k
		}
	}
	for _, e := range s.MatchExpressions {
		if e.Key != own {
			return e.Key
		}
	}
	return ""
}
