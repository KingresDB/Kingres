// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
)

func specIngress(o client.Object) any {
	i := o.(*networkingv1.Ingress)
	return struct {
		Spec networkingv1.IngressSpec
		Ann  map[string]string
	}{i.Spec, i.Annotations}
}

// ensureIngress makes the console Ingress (design 10.1) and, for the nginx preset with
// verifyBackend, the Secret with the public CA that the Ingress controller verifies the
// console Service against. It runs only after the formation is complete: until then the
// servers are uninitialized with remote setup allowed, and the token-guarded setup
// calls must not be reachable from outside. When the Ingress is switched off, an
// Ingress that the operator made is deleted; one that is not its own never is (K13).
func (r *Reconciler) ensureIngress(ctx context.Context, kc *v1.KingresCluster) error {
	err := r.consoleIngress(ctx, kc)
	if apierrors.IsForbidden(err) {
		// The chart was installed without ingress.enabled: the operator has no verb on Ingresses. The
		// console Ingress is the only thing that is missing, so say so and let the pass go on (found
		// on kind: the whole resource was Blocked with a message about Secrets).
		if !meta.IsStatusConditionTrue(kc.Status.Conditions, v1.ConditionConsoleBlocked) {
			r.event(kc, corev1.EventTypeWarning, v1.ConditionConsoleBlocked, "the operator may not manage Ingresses")
		}
		r.setCondition(kc, v1.ConditionConsoleBlocked, metav1.ConditionTrue, "NotAllowed", "the console Ingress is not made: the operator may not manage Ingresses; install or upgrade the operator chart with ingress.enabled=true ("+err.Error()+")")
		return nil
	}
	if meta.IsNoMatchError(err) {
		r.setCondition(kc, v1.ConditionConsoleBlocked, metav1.ConditionTrue, "TraefikAPIMissing", "the preset traefik restricts the source by a Middleware of the API traefik.io/v1alpha1, which this cluster does not serve: the console Ingress is not made (it would be open to every source); install Traefik with its CRDs or use another preset")
		return nil
	}
	return r.soft(kc, v1.ConditionConsoleBlocked, err)
}

func (r *Reconciler) consoleIngress(ctx context.Context, kc *v1.KingresCluster) error {
	ing := builder.Ingress(kc)
	if ing == nil {
		return r.dropIngress(ctx, kc)
	}
	if !kc.FormationComplete() {
		return nil
	}
	// The restriction of the source of the preset traefik is a Middleware: the Ingress is not made without it
	// (it would be open to every source).
	if mw := builder.Middleware(kc); mw != nil {
		if err := r.apply(ctx, mw, specCertificate, nil); err != nil {
			return err
		}
	} else if err := r.dropMiddleware(ctx, kc); err != nil {
		return err // a Middleware left by the preset traefik before a switch to another preset
	}
	if kc.Spec.Services.Console.Ingress.Preset == "nginx" && kc.Spec.Services.Console.Ingress.VerifyBackend {
		if err := r.putCABundle(ctx, kc); err != nil {
			return err
		}
	}
	return r.apply(ctx, ing, specIngress, nil)
}

// dropIngress deletes the Ingress of the operator; a Forbidden answer means the chart
// was installed without ingress.enabled and so the operator never made one.
// dropMiddleware deletes the Middleware of the preset traefik if the operator made it (the same label guard as
// every object): with the Ingress switched off, or after a switch to another preset, so that it does not stay
// behind. The API may be absent and the verb not given: neither is an error.
func (r *Reconciler) dropMiddleware(ctx context.Context, kc *v1.KingresCluster) error {
	mwc := builder.Middleware(&v1.KingresCluster{ObjectMeta: kc.ObjectMeta, Spec: v1.KingresClusterSpec{Services: v1.ServicesSpec{Console: v1.ConsoleServiceSpec{Ingress: v1.IngressSpec{Enabled: true, Preset: "traefik"}}}}})
	if err := r.deleteIfManaged(ctx, mwc); err != nil && !apierrors.IsForbidden(err) && !meta.IsNoMatchError(err) {
		return err
	}
	return nil
}

func (r *Reconciler) dropIngress(ctx context.Context, kc *v1.KingresCluster) error {
	// The Middleware of the preset traefik goes with the Ingress.
	if err := r.dropMiddleware(ctx, kc); err != nil {
		return err
	}
	for _, o := range []client.Object{
		&networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: kc.Name + "-console", Namespace: kc.Namespace}},
	} {
		if err := r.deleteIfManaged(ctx, o); err != nil && !apierrors.IsForbidden(err) {
			return err
		}
	}
	return nil
}

// putCABundle keeps the Secret <name>-ca-bundle: the public CA taken from the REST
// certificate Secret, and nothing else. The CA key is never copied.
func (r *Reconciler) putCABundle(ctx context.Context, kc *v1.KingresCluster) error {
	var src corev1.Secret
	if err := r.Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: builder.TLSSecret(kc)}, &src); err != nil {
		return err
	}
	ca := src.Data["ca.crt"]
	if len(ca) == 0 {
		r.progress(ctx, kc, "IngressWaiting", "the Secret "+src.Name+" has no ca.crt yet: the Ingress waits for the CA it verifies the backend against")
		return nil
	}
	name := builder.CABundleName(kc)
	var cur corev1.Secret
	err := r.Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: name}, &cur)
	if apierrors.IsNotFound(err) {
		return r.Create(ctx, &corev1.Secret{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: kc.Namespace, Labels: builder.Labels(kc.Name)},
			Data:       map[string][]byte{"ca.crt": ca},
		})
	}
	if err != nil {
		return err
	}
	if !managed(&cur) {
		return &ErrNotManaged{Kind: "Secret", Name: name}
	}
	if string(cur.Data["ca.crt"]) == string(ca) && len(cur.Data) == 1 {
		return nil
	}
	cur.Data = map[string][]byte{"ca.crt": ca}
	return r.Update(ctx, &cur)
}
