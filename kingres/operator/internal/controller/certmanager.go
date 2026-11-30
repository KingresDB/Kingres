// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
)

func specCertificate(o client.Object) any {
	return o.(*unstructured.Unstructured).Object["spec"]
}

// ensureCertManager is tls.mode certManager (design 8.3): the operator makes the
// Certificate and cert-manager makes the Secret that the pods mount. The operator
// holds no key in this mode. A Secret that is not there yet is waited for (the pods
// wait for it too), it does not block the resource; a cluster without cert-manager,
// or an operator that is not allowed to make Certificates, does.
func (r *Reconciler) ensureCertManager(ctx context.Context, kc *v1.KingresCluster) error {
	c := builder.Certificate(kc)
	if c == nil {
		r.setBlocked(kc, v1.ReasonInvalidSpec, "tls.issuerRef is required with tls.mode certManager")
		return nil
	}
	if err := r.apply(ctx, c, specCertificate, nil); err != nil {
		var nm *ErrNotManaged
		if errors.As(err, &nm) {
			return r.soft(kc, v1.ConditionCertificateBlocked, err)
		}
		switch {
		case meta.IsNoMatchError(err):
			r.setBlocked(kc, v1.ReasonInvalidSpec, "tls.mode certManager needs cert-manager: the Certificate API is not served by this cluster")
			return nil
		case apierrors.IsForbidden(err):
			r.setBlocked(kc, v1.ReasonInvalidSpec, "the operator may not manage Certificates: install the operator chart with certManager.enabled=true ("+err.Error()+")")
			return nil
		}
		return err
	}
	meta.RemoveStatusCondition(&kc.Status.Conditions, v1.ConditionCertificateBlocked)
	name := builder.TLSSecret(kc)
	var s corev1.Secret
	err := r.reader().Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: name}, &s)
	switch {
	case apierrors.IsNotFound(err):
		r.progress(ctx, kc, "CertificateNotReady", fmt.Sprintf("cert-manager has not made the Secret %s yet: the pods wait for it", name))
		return nil
	case err != nil:
		return err
	}
	for _, k := range []string{"tls.crt", "tls.key", "ca.crt"} {
		if len(s.Data[k]) == 0 {
			r.progress(ctx, kc, "CertificateNotReady", fmt.Sprintf("the Secret %s has no %s: the issuer of the Certificate must give a ca.crt (the servers verify each other with it)", name, k))
			return nil
		}
	}
	return nil
}

// dropCertificate deletes the Certificate of the operator, if it made one. Forbidden and
// a missing API mean there is none.
func (r *Reconciler) dropCertificate(ctx context.Context, kc *v1.KingresCluster) error {
	c := builder.Certificate(&v1.KingresCluster{ObjectMeta: kc.ObjectMeta, Spec: v1.KingresClusterSpec{TLS: v1.TLSSpec{IssuerRef: &v1.IssuerRef{Name: "x"}}}})
	err := r.deleteIfManaged(ctx, c)
	if err != nil && !apierrors.IsForbidden(err) && !meta.IsNoMatchError(err) {
		return err
	}
	return nil
}
