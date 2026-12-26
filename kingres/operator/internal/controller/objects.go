// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
	"github.com/KingresDB/Kingres/kingres/operator/internal/tlsca"
)

// Finalizer removes the objects the operator owns when the resource is deleted;
// the volume claims, the Secrets, the CA ConfigMap and the formation record stay
// (design 16.7: they hold or protect the data, a person deletes them).
const Finalizer = "db.kingresdb.com/cleanup"

// HashAnnotation holds a hash of what the operator wanted when it last wrote an
// object, so that a pass that finds the object as it left it writes nothing and
// the defaults that the API server adds are not read as drift.
const HashAnnotation = "db.kingresdb.com/spec-hash"

// ErrOtherCluster is returned for an object of a fixed name that another cluster of
// the namespace made: a namespace holds one cluster.
type ErrOtherCluster struct{ Kind, Name, Cluster string }

func (e *ErrOtherCluster) Error() string {
	return fmt.Sprintf("%s %s was made for the cluster %s, and a namespace holds one cluster", e.Kind, e.Name, e.Cluster)
}

// ErrNotManaged is returned for an object that exists under a name the operator
// needs and does not carry the operator's label: it belongs to someone else (the
// Helm chart, a person), and the operator takes nothing over (K13).
type ErrNotManaged struct{ Kind, Name string }

func (e *ErrNotManaged) Error() string {
	return fmt.Sprintf("%s %s exists and is not managed by the operator (it lacks the label app.kubernetes.io/managed-by=%s): the operator does not take it over; remove it or use another name", e.Kind, e.Name, builder.ManagedBy)
}

func hashOf(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

func managed(o client.Object) bool {
	return o.GetLabels()["app.kubernetes.io/managed-by"] == builder.ManagedBy
}

func kindOf(o client.Object) string {
	switch o.(type) {
	case *appsv1.StatefulSet:
		return "StatefulSet"
	case *corev1.Service:
		return "Service"
	case *corev1.ServiceAccount:
		return "ServiceAccount"
	case *policyv1.PodDisruptionBudget:
		return "PodDisruptionBudget"
	case *networkingv1.Ingress:
		return "Ingress"
	case *unstructured.Unstructured:
		return o.(*unstructured.Unstructured).GetKind()
	case *networkingv1.NetworkPolicy:
		return "NetworkPolicy"
	case *corev1.Secret:
		return "Secret"
	case *corev1.ConfigMap:
		return "ConfigMap"
	}
	return fmt.Sprintf("%T", o)
}

// apply makes or updates one object. merge copies what must be kept from the
// existing object (allocated cluster IPs, the budget's current value) into the
// desired one before it is written.
func (r *Reconciler) apply(ctx context.Context, desired client.Object, specOf func(client.Object) any, merge func(existing, desired client.Object)) error {
	return r.applyForce(ctx, desired, specOf, merge, false)
}

// applyForce is apply with a drift that the hash cannot see (replicas changed by hand).
func (r *Reconciler) applyForce(ctx context.Context, desired client.Object, specOf func(client.Object) any, merge func(existing, desired client.Object), force bool) error {
	ann := desired.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	ann[HashAnnotation] = hashOf(specOf(desired))
	desired.SetAnnotations(ann)

	existing := desired.DeepCopyObject().(client.Object)
	err := r.Get(ctx, client.ObjectKeyFromObject(desired), existing)
	if apierrors.IsNotFound(err) {
		return r.Create(ctx, desired)
	}
	if err != nil {
		return err
	}
	if !managed(existing) {
		return &ErrNotManaged{Kind: kindOf(desired), Name: desired.GetName()}
	}
	if own := existing.GetAnnotations()[ClusterAnnotation]; own != "" && own != desired.GetAnnotations()[ClusterAnnotation] {
		return &ErrOtherCluster{Kind: kindOf(desired), Name: desired.GetName(), Cluster: own}
	}
	if !force && existing.GetAnnotations()[HashAnnotation] == ann[HashAnnotation] {
		return nil
	}
	if merge != nil {
		merge(existing, desired)
	}
	desired.SetResourceVersion(existing.GetResourceVersion())
	return r.Update(ctx, desired)
}

func specStatefulSet(o client.Object) any { return o.(*appsv1.StatefulSet).Spec.Template }

// specService hashes the spec and the cluster annotation, so that a headless Service made before
// the annotation existed is updated with it (it names the cluster that owns the Service).
func specService(o client.Object) any {
	return struct {
		Spec        corev1.ServiceSpec
		Annotations map[string]string
	}{o.(*corev1.Service).Spec, o.GetAnnotations()}
}
func specSA(o client.Object) any { return o.GetLabels() }
func specPDB(o client.Object) any {
	s := o.(*policyv1.PodDisruptionBudget).Spec
	s.MaxUnavailable = nil // the toggle is not part of what the operator wants here
	return s
}
func specNP(o client.Object) any { return o.(*networkingv1.NetworkPolicy).Spec }

// ownObjects makes the objects of design 16.3 step 2. It never touches a volume
// claim (K4) and never lowers replicas: a scale-down needs a drain, which is not
// built in this version, so replicas that are above the resource's stay and the
// status says so (R4: below it they are raised again).
func (r *Reconciler) ownObjects(ctx context.Context, kc *v1.KingresCluster) error {
	// The ServiceAccount first: if it exists and is not the operator's the resource is Blocked here and no Secret
	// has been made in the namespace of somebody else's cluster (review 3, L2).
	if err := r.apply(ctx, builder.ServiceAccount(kc), specSA, nil); err != nil {
		return err
	}
	if err := r.ensureAuthSecrets(ctx, kc); err != nil {
		return err
	}
	// The template is made from the resource, with one exception (K8): while a change of the
	// version is staged (the version that kingresd reports is not the version asked for) the
	// template keeps the version that this operator last wrote into it, kept in an annotation of
	// the StatefulSet, so that a pod that is recreated for another reason does not start on
	// the new libraries. It is the version the operator wrote and not the string kingresd
	// reports, which need not be an image tag.
	var live appsv1.StatefulSet
	getErr := r.reader().Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: kc.Name}, &live)
	if getErr != nil && !apierrors.IsNotFound(getErr) {
		return getErr
	}
	stsSource := kc.DeepCopy()
	switch {
	case updateReleased(kc):
		// the run awaits a server: the template takes the version and the digest that the person approved, whatever the resource says meanwhile (design 6.2 step 7)
		stsSource = updateTemplateSource(kc)
	case getErr == nil && kc.Status.Version != "" && kc.Status.Version != kc.Spec.Version:
		if held := live.Annotations[VersionAnnotation]; held != "" {
			stsSource.Spec.Version = held
			stsSource.Spec.Image.Digest = ""
			stsSource.Spec.Cdc.Runner.Digest = ""
		}
	}
	keepCdc := r.keepCdcSidecar(kc, &live, getErr == nil)
	sts, err := builder.StatefulSet(stsSource)
	if err != nil {
		return err
	}
	if keepCdc {
		// a refused disable keeps the sidecar exactly as the live template has it (review M4)
		builder.GraftCdc(sts, &live)
	}
	// The headless Service has a fixed name, so it records which cluster made it: a second
	// cluster in the namespace never adopts it (review H2).
	hl := builder.HeadlessService(kc)
	hl.Annotations = map[string]string{ClusterAnnotation: kc.Name}
	for _, s := range []*corev1.Service{hl, builder.ClientService(kc), builder.ConsoleService(kc)} {
		if err := r.apply(ctx, s, specService, mergeService); err != nil {
			return err
		}
	}
	// The budget starts at 1 and the operator keeps the value it finds: the toggle
	// of design R6 is made by the observation (togglePDB).
	if err := r.apply(ctx, builder.PodDisruptionBudget(kc, 1), specPDB, func(existing, desired client.Object) {
		desired.(*policyv1.PodDisruptionBudget).Spec.MaxUnavailable = existing.(*policyv1.PodDisruptionBudget).Spec.MaxUnavailable
	}); err != nil {
		return err
	}
	if np := builder.NetworkPolicy(kc, r.OperatorNamespace); np != nil {
		if err := r.apply(ctx, np, specNP, nil); err != nil {
			return err
		}
	} else if err := r.deleteIfManaged(ctx, &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: kc.Name, Namespace: kc.Namespace}}); err != nil {
		return err
	}

	// The StatefulSet: the template is staged (OnDelete restarts nothing, K8); the
	// count is only raised.
	sts.Annotations = map[string]string{VersionAnnotation: stsSource.Spec.Version}
	switch {
	case apierrors.IsNotFound(getErr):
	case getErr != nil:
		return getErr
	case live.Spec.Replicas != nil && updateRunning(kc):
		// An update runs: server.add is refused then, so no server is added or removed.
		keep := *live.Spec.Replicas
		sts.Spec.Replicas = &keep
	case live.Spec.Replicas != nil && *live.Spec.Replicas > *sts.Spec.Replicas && managed(&live):
		// The scale-down itself (a drain, then the replicas) is the work of observe.go; this pass does
		// not lower them.
		r.progress(ctx, kc, "ScaleDownPending", fmt.Sprintf("the StatefulSet has %d replicas and the resource asks for %d: the highest server is drained first and the replicas are lowered after, one at a time", *live.Spec.Replicas, *sts.Spec.Replicas))
		keep := *live.Spec.Replicas
		sts.Spec.Replicas = &keep
	}
	drift := live.Spec.Replicas != nil && *live.Spec.Replicas != *sts.Spec.Replicas
	return r.applyForce(ctx, sts, specStatefulSet, func(existing, desired client.Object) {
		// Fields that Kubernetes does not let a StatefulSet change are not sent.
		e, d := existing.(*appsv1.StatefulSet), desired.(*appsv1.StatefulSet)
		d.Spec.Selector, d.Spec.ServiceName, d.Spec.PodManagementPolicy = e.Spec.Selector, e.Spec.ServiceName, e.Spec.PodManagementPolicy
		d.Spec.VolumeClaimTemplates = e.Spec.VolumeClaimTemplates
	}, drift)
}

func mergeService(existing, desired client.Object) {
	e, d := existing.(*corev1.Service), desired.(*corev1.Service)
	d.Spec.ClusterIP, d.Spec.ClusterIPs, d.Spec.IPFamilies, d.Spec.IPFamilyPolicy = e.Spec.ClusterIP, e.Spec.ClusterIPs, e.Spec.IPFamilies, e.Spec.IPFamilyPolicy
	for i := range d.Spec.Ports {
		for _, ep := range e.Spec.Ports {
			if ep.Name == d.Spec.Ports[i].Name {
				d.Spec.Ports[i].NodePort = ep.NodePort
			}
		}
	}
}

func (r *Reconciler) deleteIfManaged(ctx context.Context, o client.Object) error {
	err := r.Get(ctx, client.ObjectKeyFromObject(o), o)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !managed(o) {
		return nil // not ours: never deleted (K13)
	}
	return client.IgnoreNotFound(r.Delete(ctx, o))
}

// cleanup is the work of the finalizer: it deletes what the operator owns and
// nothing that holds data.
func (r *Reconciler) cleanup(ctx context.Context, kc *v1.KingresCluster) error {
	ns := kc.Namespace
	om := func(name string) metav1.ObjectMeta { return metav1.ObjectMeta{Name: name, Namespace: ns} }
	for _, o := range []client.Object{
		&appsv1.StatefulSet{ObjectMeta: om(kc.Name)},
		&corev1.Service{ObjectMeta: om(kc.Name + "-client")},
		&corev1.Service{ObjectMeta: om(kc.Name + "-console")},
		&policyv1.PodDisruptionBudget{ObjectMeta: om(kc.Name)},
		&networkingv1.NetworkPolicy{ObjectMeta: om(kc.Name)},
		&corev1.ServiceAccount{ObjectMeta: om(kc.Name)},
	} {
		if err := r.deleteIfManaged(ctx, o); err != nil {
			return fmt.Errorf("deleting %s %s: %w", kindOf(o), o.GetName(), err)
		}
	}
	if err := r.dropIngress(ctx, kc); err != nil {
		return fmt.Errorf("deleting the Ingress: %w", err)
	}
	if err := r.dropCertificate(ctx, kc); err != nil {
		return fmt.Errorf("deleting the Certificate: %w", err)
	}
	// The headless Service is shared by name: only the cluster that made it deletes it.
	var hl corev1.Service
	if err := r.Get(ctx, client.ObjectKey{Namespace: ns, Name: builder.HeadlessName}, &hl); err == nil {
		if managed(&hl) && (hl.Annotations[ClusterAnnotation] == "" || hl.Annotations[ClusterAnnotation] == kc.Name) {
			if err := client.IgnoreNotFound(r.Delete(ctx, &hl)); err != nil {
				return err
			}
		}
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

// ---------------------------------------------------------------------------
// TLS in operator mode (design 8.3).

// ensureTLS makes the CA, the leaf and the public CA of the REST port. The CA
// key is in its own Secret that no pod mounts.
func (r *Reconciler) ensureTLS(ctx context.Context, kc *v1.KingresCluster) error {
	switch kc.Spec.TLS.Mode {
	case "", "operator":
	case "secret":
		return r.checkTLSSecret(ctx, kc)
	case "certManager":
		return r.ensureCertManager(ctx, kc)
	default:
		r.setBlocked(kc, v1.ReasonInvalidSpec, "tls.mode "+kc.Spec.TLS.Mode+" is not a mode of this operator: use operator, certManager or secret")
		return nil
	}
	caName, leafName := kc.Name+"-rest-ca", kc.Name+"-rest-tls"
	var caSec, leafSec corev1.Secret
	cur := tlsca.State{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: caName}, &caSec); err == nil {
		if !managed(&caSec) {
			return &ErrNotManaged{Kind: "Secret", Name: caName}
		}
		cur.CACertPEM, cur.CAKeyPEM = caSec.Data["ca.crt"], caSec.Data["ca.key"]
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	if err := r.Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: leafName}, &leafSec); err == nil {
		if !managed(&leafSec) {
			return &ErrNotManaged{Kind: "Secret", Name: leafName}
		}
		cur.CertPEM, cur.KeyPEM = leafSec.Data["tls.crt"], leafSec.Data["tls.key"]
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	names := tlsca.Names(kc.Name, kc.Namespace, builder.HeadlessName, kc.Spec.TLS.ExtraDNSNames)
	res, err := tlsca.Ensure(kc.Name, names, cur, r.now().Time)
	if err != nil {
		return err
	}
	if res.CAChanged || caSec.Name == "" {
		if err := r.putSecret(ctx, kc, caName, map[string][]byte{"ca.crt": res.State.CACertPEM, "ca.key": res.State.CAKeyPEM}, corev1.SecretTypeOpaque); err != nil {
			return err
		}
	}
	if res.LeafChanged || leafSec.Name == "" {
		if err := r.putSecret(ctx, kc, leafName, map[string][]byte{"tls.crt": res.State.CertPEM, "tls.key": res.State.KeyPEM, "ca.crt": res.State.CACertPEM}, corev1.SecretTypeTLS); err != nil {
			return err
		}
	}
	if err := r.putCAConfigMap(ctx, kc, res.State.CACertPEM); err != nil {
		return err
	}
	exp := metav1.NewTime(res.NotAfter)
	kc.Status.CertificateExpiresAt = &exp
	if res.NotAfter.Sub(r.now().Time) < 30*24*time.Hour {
		r.setCondition(kc, v1.ConditionCertExpiring, metav1.ConditionTrue, "ExpiresSoon", "the REST certificate expires within 30 days")
	} else {
		meta.RemoveStatusCondition(&kc.Status.Conditions, v1.ConditionCertExpiring)
	}
	return nil
}

func (r *Reconciler) putSecret(ctx context.Context, kc *v1.KingresCluster, name string, data map[string][]byte, typ corev1.SecretType) error {
	s := &corev1.Secret{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: kc.Namespace, Labels: builder.Labels(kc.Name)},
		Type:       typ, Data: data,
	}
	var cur corev1.Secret
	err := r.Get(ctx, client.ObjectKeyFromObject(s), &cur)
	if apierrors.IsNotFound(err) {
		return r.Create(ctx, s)
	}
	if err != nil {
		return err
	}
	cur.Data = data
	return r.Update(ctx, &cur)
}

func (r *Reconciler) putCAConfigMap(ctx context.Context, kc *v1.KingresCluster, ca []byte) error {
	name := kc.Name + "-ca"
	var cur corev1.ConfigMap
	err := r.Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: name}, &cur)
	if apierrors.IsNotFound(err) {
		return r.Create(ctx, &corev1.ConfigMap{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: kc.Namespace, Labels: builder.Labels(kc.Name)},
			Data:       map[string]string{"ca.crt": string(ca)},
		})
	}
	if err != nil {
		return err
	}
	if !managed(&cur) {
		return &ErrNotManaged{Kind: "ConfigMap", Name: name}
	}
	if cur.Data["ca.crt"] == string(ca) {
		return nil
	}
	cur.Data = map[string]string{"ca.crt": string(ca)}
	return r.Update(ctx, &cur)
}

// checkTLSSecret checks the Secret of mode "secret": it must exist and hold the
// certificate, the key and the CA. The operator does not renew it.
func (r *Reconciler) checkTLSSecret(ctx context.Context, kc *v1.KingresCluster) error {
	var s corev1.Secret
	err := r.Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: builder.TLSSecret(kc)}, &s)
	if apierrors.IsNotFound(err) {
		r.setBlocked(kc, v1.ReasonInvalidSpec, fmt.Sprintf("the Secret %s of tls.mode secret does not exist", builder.TLSSecret(kc)))
		return nil
	}
	if err != nil {
		return err
	}
	for _, k := range []string{"tls.crt", "tls.key", "ca.crt"} {
		if len(s.Data[k]) == 0 {
			r.setBlocked(kc, v1.ReasonInvalidSpec, fmt.Sprintf("the Secret %s has no %s", s.Name, k))
			return nil
		}
	}
	return nil
}

// ownAndSecure runs steps 2 and 3 of a pass. It returns blocked when the pass
// must stop with the Blocked condition (an object that is not the operator's, a
// Secret that is not valid): nothing more is done then.
func (r *Reconciler) ownAndSecure(ctx context.Context, kc *v1.KingresCluster) (blocked bool, err error) {
	for _, step := range []func(context.Context, *v1.KingresCluster) error{r.ownObjects, r.ensureTLS, r.ensureIngress} {
		if err := step(ctx, kc); err != nil {
			var nm *ErrNotManaged
			var oc *ErrOtherCluster
			var sm *ErrSecretMissing
			switch {
			case errors.As(err, &nm):
				r.setBlocked(kc, v1.ReasonObjectNotManaged, nm.Error())
				return true, nil
			case errors.As(err, &oc):
				r.setBlocked(kc, v1.ReasonNamespaceInUse, oc.Error())
				return true, nil
			case errors.As(err, &sm):
				r.setBlocked(kc, v1.ReasonSecretMissing, sm.Error())
				return true, nil
			case apierrors.IsForbidden(err):
				r.setBlocked(kc, v1.ReasonSecretNotReadable, "the operator may not read or write an object it needs ("+err.Error()+"): for a Secret of tls.mode secret or a custom auth.secretPrefix, name it in the operator chart (managedClusters[].tlsSecretName, secretPrefix)")
				return true, nil
			}
			return false, err
		}
	}
	return meta.IsStatusConditionTrue(kc.Status.Conditions, v1.ConditionBlocked), nil
}
