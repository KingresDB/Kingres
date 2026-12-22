// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package builder

import (
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
)

// ManagedBy is the value of the label that marks an object as the operator's.
// The operator touches no object that lacks it (design K13: a cluster made by the
// chart is never taken over by an operator installed later).
const ManagedBy = "kingres-operator"

func meta(kc *v1.KingresCluster, name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: kc.Namespace, Labels: Labels(kc.Name)}
}

// ServiceAccount is the account of the pods; no API token is mounted (K7).
func ServiceAccount(kc *v1.KingresCluster) *corev1.ServiceAccount {
	return &corev1.ServiceAccount{
		TypeMeta:                     metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
		ObjectMeta:                   meta(kc, kc.Name),
		AutomountServiceAccountToken: boolp(false),
	}
}

func port(name string, p int32) corev1.ServicePort {
	return corev1.ServicePort{Name: name, Port: p, TargetPort: intstr.FromString(name), Protocol: corev1.ProtocolTCP}
}

// HeadlessService gives every server its stable name; it publishes not-ready
// pods because a server whose /readyz is 503 must still be reachable.
func HeadlessService(kc *v1.KingresCluster) *corev1.Service {
	return &corev1.Service{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: meta(kc, HeadlessName),
		Spec: corev1.ServiceSpec{
			ClusterIP: corev1.ClusterIPNone, PublishNotReadyAddresses: true,
			Selector: SelectorLabels(kc.Name),
			Ports:    []corev1.ServicePort{port("rest", 8091), port("internal", 8092), port("pg", 5432)},
		},
	}
}

// ClientService is port 5432 of the ready pods.
func ClientService(kc *v1.KingresCluster) *corev1.Service {
	t := kc.Spec.Services.Client.Type
	if t == "" {
		t = "ClusterIP"
	}
	s := &corev1.Service{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: meta(kc, kc.Name+"-client"),
		Spec: corev1.ServiceSpec{
			Type: corev1.ServiceType(t), Selector: SelectorLabels(kc.Name),
			Ports: []corev1.ServicePort{port("pg", 5432)},
		},
	}
	if t == "LoadBalancer" {
		s.Spec.LoadBalancerSourceRanges = kc.Spec.Services.Client.LoadBalancerSourceRanges
	}
	return s
}

// ConsoleService is port 8091 (HTTPS) of the ready pods. A session lives on one
// server (F23), hence the affinity; externalTrafficPolicy is Local so that the
// client address of the sign-in limit is the client's and not a node's.
func ConsoleService(kc *v1.KingresCluster) *corev1.Service {
	c := kc.Spec.Services.Console
	t := c.Type
	if t == "" {
		t = "ClusterIP"
	}
	l := Labels(kc.Name)
	l["kingres.db/service"] = "console"
	s := &corev1.Service{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: metav1.ObjectMeta{Name: kc.Name + "-console", Namespace: kc.Namespace, Labels: l, Annotations: consoleServiceAnnotations(kc)},
		Spec: corev1.ServiceSpec{
			Type: corev1.ServiceType(t), SessionAffinity: corev1.ServiceAffinityClientIP,
			Selector: SelectorLabels(kc.Name), Ports: []corev1.ServicePort{port("rest", 8091)},
		},
	}
	if t == "LoadBalancer" || t == "NodePort" {
		s.Spec.ExternalTrafficPolicy = corev1.ServiceExternalTrafficPolicyLocal
	}
	if t == "LoadBalancer" {
		s.Spec.LoadBalancerSourceRanges = c.LoadBalancerSourceRanges
	}
	return s
}

// PodDisruptionBudget allows one pod down; maxUnavailable is passed in because
// the operator sets it to 0 while the cluster is not healthy (design R6).
func PodDisruptionBudget(kc *v1.KingresCluster, maxUnavailable int) *policyv1.PodDisruptionBudget {
	m := intstr.FromInt32(int32(maxUnavailable))
	pol := policyv1.IfHealthyBudget
	return &policyv1.PodDisruptionBudget{
		TypeMeta:   metav1.TypeMeta{APIVersion: "policy/v1", Kind: "PodDisruptionBudget"},
		ObjectMeta: meta(kc, kc.Name),
		Spec: policyv1.PodDisruptionBudgetSpec{
			MaxUnavailable:             &m,
			UnhealthyPodEvictionPolicy: &pol,
			Selector:                   &metav1.LabelSelector{MatchLabels: SelectorLabels(kc.Name)},
		},
	}
}

// PDBMaxUnavailable is the rule of design R6: 0 while the cluster is not
// healthy or a scale or an update runs, 1 otherwise. A person's override (the
// operator holds 0 only for a bounded time) is the controller's, not this
// function's.
func PDBMaxUnavailable(healthy, busy bool) int {
	if !healthy || busy {
		return 0
	}
	return 1
}

func peer(p v1.NetworkPeer) networkingv1.NetworkPolicyPeer {
	return networkingv1.NetworkPolicyPeer{NamespaceSelector: p.NamespaceSelector, PodSelector: p.PodSelector}
}

// NetworkPolicy is the ingress policy of the pods: the servers among themselves
// (8091, 8092, 5432 and the standby range, F20), the console from the operator's
// pods (in operatorNamespace, or in the namespace of the cluster when it is empty) and
// the listed selectors, the clients from the listed selectors. There is no egress
// rule unless spec.cdc.egress.restrict is on (cdcEgress). It returns nil when the policy is off.
func NetworkPolicy(kc *v1.KingresCluster, operatorNamespace string) *networkingv1.NetworkPolicy {
	np := kc.Spec.NetworkPolicy
	if !np.Enabled {
		return nil
	}
	tcp := corev1.ProtocolTCP
	p := func(n int32) networkingv1.NetworkPolicyPort {
		x := intstr.FromInt32(n)
		return networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &x}
	}
	end := int32(6531)
	base := intstr.FromInt32(6432)
	rng := networkingv1.NetworkPolicyPort{Protocol: &tcp, Port: &base, EndPort: &end}

	operator := v1.NetworkPeer{PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": "kingres-operator"}}}
	if operatorNamespace != "" {
		// The operator may run in another namespace than the cluster (review M6): its pods are
		// matched in its own namespace.
		operator.NamespaceSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": operatorNamespace}}
	}
	if np.OperatorSelector != nil {
		operator = *np.OperatorSelector
	}
	console := []networkingv1.NetworkPolicyPeer{peer(operator)}
	for _, c := range np.ConsoleSelectors {
		console = append(console, peer(c))
	}
	rules := []networkingv1.NetworkPolicyIngressRule{
		{
			From:  []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{MatchLabels: SelectorLabels(kc.Name)}}},
			Ports: []networkingv1.NetworkPolicyPort{p(8091), p(8092), p(5432), rng},
		},
		{From: console, Ports: []networkingv1.NetworkPolicyPort{p(8091)}},
	}
	if len(np.ClientSelectors) > 0 {
		var from []networkingv1.NetworkPolicyPeer
		for _, c := range np.ClientSelectors {
			from = append(from, peer(c))
		}
		rules = append(rules, networkingv1.NetworkPolicyIngressRule{From: from, Ports: []networkingv1.NetworkPolicyPort{p(5432)}})
	}
	pol := &networkingv1.NetworkPolicy{
		TypeMeta:   metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy"},
		ObjectMeta: meta(kc, kc.Name),
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: SelectorLabels(kc.Name)},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress:     rules,
		},
	}
	if eg := cdcEgress(kc); len(eg) > 0 {
		pol.Spec.PolicyTypes = append(pol.Spec.PolicyTypes, networkingv1.PolicyTypeEgress)
		pol.Spec.Egress = eg
	}
	return pol
}

// Owned lists the objects the operator makes and owns for a resource, in the
// order of design 16.3 step 2, without the StatefulSet (which has its own
// update rules). pdbMax is the value of maxUnavailable for a new budget.
func Owned(kc *v1.KingresCluster, pdbMax int) []client.Object {
	objs := []client.Object{
		ServiceAccount(kc), HeadlessService(kc), ClientService(kc), ConsoleService(kc), PodDisruptionBudget(kc, pdbMax),
	}
	if np := NetworkPolicy(kc, ""); np != nil {
		objs = append(objs, np)
	}
	return objs
}
