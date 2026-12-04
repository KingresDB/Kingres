// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// UncachedKinds are the kinds that the operator reads straight from the API server and
// never through the informer cache of the manager. A kind goes through the cache only
// when the operator chart always grants list and watch on it; for these two it does
// not: Secrets are read by name (design 16.7), and Ingresses only exist in the grant
// when ingress.enabled is set, so an informer for them would never sync and every pass
// would wait for it. A direct read answers Forbidden at once, which the code tolerates.
// The test TestEveryCachedKindHasListAndWatchInEveryValuesSet checks the rest.
func UncachedKinds() []client.Object {
	return []client.Object{&corev1.Secret{}, &networkingv1.Ingress{}}
}
