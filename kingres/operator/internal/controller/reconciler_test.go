// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/upgrade"
)

var fixedNow = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func newScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func cluster(name string, mut func(*v1.KingresCluster)) *v1.KingresCluster {
	kc := &v1.KingresCluster{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "db", Generation: 1},
		Spec: v1.KingresClusterSpec{
			Servers: 3, PostgresMajor: 18, Version: "0.3.0",
			Resources:     v1.ResourcesSpec{Memory: "8Gi"},
			Storage:       v1.StorageSpec{Size: "100Gi"},
			Replication:   v1.ReplicationSpec{StandbysPerGroup: 1},
			Initial:       v1.InitialSpec{Durability: "sync", Sharding: true, Ledger: true, CAKeyEscrow: true},
			NetworkPolicy: v1.NetworkPolicySpec{Enabled: true},
		},
	}
	if mut != nil {
		mut(kc)
	}
	return kc
}

type harness struct {
	t   *testing.T
	c   client.Client
	r   *Reconciler
	key types.NamespacedName
}

func newHarness(t *testing.T, drv upgrade.Driver, kc *v1.KingresCluster) *harness {
	t.Helper()
	s := newScheme(t)
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(kc).WithStatusSubresource(&v1.KingresCluster{}).Build()
	return &harness{
		t: t, c: c,
		r:   &Reconciler{Client: c, Scheme: s, Upgrade: drv, Now: func() time.Time { return fixedNow }},
		key: types.NamespacedName{Namespace: kc.Namespace, Name: kc.Name},
	}
}

func (h *harness) reconcile() ctrl.Result {
	h.t.Helper()
	res, err := h.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: h.key})
	if err != nil {
		h.t.Fatalf("Reconcile: %v", err)
	}
	return res
}

func (h *harness) get() *v1.KingresCluster {
	h.t.Helper()
	var kc v1.KingresCluster
	if err := h.c.Get(context.Background(), h.key, &kc); err != nil {
		h.t.Fatal(err)
	}
	return &kc
}

// setStatus simulates what later increments will write (the formation, the
// version read from kingresd).
func (h *harness) setStatus(mut func(*v1.KingresClusterStatus)) {
	h.t.Helper()
	kc := h.get()
	mut(&kc.Status)
	if err := h.c.Status().Update(context.Background(), kc); err != nil {
		h.t.Fatal(err)
	}
}

func cond(kc *v1.KingresCluster, t string) *metav1.Condition {
	return meta.FindStatusCondition(kc.Status.Conditions, t)
}

func TestMissingResourceIsNotAnError(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", nil))
	h.key.Name = "gone"
	if res := h.reconcile(); res.RequeueAfter != 0 {
		t.Errorf("requeue %v for a missing resource", res.RequeueAfter)
	}
}

func TestValidResourceIsFormingAndOffMeansOff(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", nil))
	res := h.reconcile()
	if res.RequeueAfter != PollInterval {
		t.Errorf("requeue %v, want %v", res.RequeueAfter, PollInterval)
	}
	kc := h.get()
	if kc.Status.Phase != v1.PhaseForming || kc.Status.ObservedGeneration != 1 {
		t.Errorf("phase %q, observed generation %d", kc.Status.Phase, kc.Status.ObservedGeneration)
	}
	if c := cond(kc, v1.ConditionBlocked); c == nil || c.Status != metav1.ConditionFalse {
		t.Errorf("Blocked: %+v", c)
	}
	// Automatic failover is off (K-i) and says so; the escrow is on, so no warning.
	if c := cond(kc, v1.ConditionAutoFailoverOff); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("AutoFailoverOff: %+v", c)
	}
	if cond(kc, v1.ConditionCaKeyNotEscrowed) != nil {
		t.Errorf("CaKeyNotEscrowed with the escrow on")
	}
	if kc.Status.AutoFailover.Enabled {
		t.Errorf("auto failover reported on")
	}
	// The accepted spec is remembered.
	if kc.Annotations[AcceptedSpecAnnotation] == "" {
		t.Errorf("the accepted spec is not remembered")
	}
}

func TestEscrowOffIsAWarning(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", func(kc *v1.KingresCluster) { kc.Spec.Initial.CAKeyEscrow = false }))
	h.reconcile()
	if c := cond(h.get(), v1.ConditionCaKeyNotEscrowed); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("CaKeyNotEscrowed: %+v", c)
	}
}

func TestInvalidResourceIsBlockedAndNothingElseChanges(t *testing.T) {
	cases := []struct {
		name   string
		mut    func(*v1.KingresCluster)
		reason string
		want   string
	}{
		{"two servers", func(kc *v1.KingresCluster) { kc.Spec.Servers = 2 }, v1.ReasonInvalidSpec, "acceptTwoServers"},
		{"memory too small", func(kc *v1.KingresCluster) { kc.Spec.Resources.Memory = "1Gi" }, v1.ReasonInvalidSpec, "below"},
		{"memory without a suffix", func(kc *v1.KingresCluster) { kc.Spec.Resources.Memory = "8G" }, v1.ReasonInvalidSpec, "suffix"},
		{"name too long", func(kc *v1.KingresCluster) { kc.Name = strings.Repeat("n", 50) }, v1.ReasonNameTooLong, "63"},
		{"ingress without ranges", func(kc *v1.KingresCluster) {
			kc.Spec.Services.Console.Ingress = v1.IngressSpec{Enabled: true, ClassName: "x", Host: "h", TLSSecretName: "s"}
		}, v1.ReasonInvalidSpec, "allowedSourceRanges"},
		{"tls secret mode without a name", func(kc *v1.KingresCluster) { kc.Spec.TLS.Mode = "secret" }, v1.ReasonInvalidSpec, "tls.secretName"},
		{"major 17", func(kc *v1.KingresCluster) { kc.Spec.PostgresMajor = 17 }, v1.ReasonInvalidSpec, "18 or 19"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			kc := cluster("kdb", c.mut)
			h := newHarness(t, upgrade.Unsupported{}, kc)
			h.key.Name = kc.Name
			res := h.reconcile()
			got := h.get()
			bc := cond(got, v1.ConditionBlocked)
			if bc == nil || bc.Status != metav1.ConditionTrue || bc.Reason != c.reason || !strings.Contains(bc.Message, c.want) {
				t.Errorf("Blocked: %+v, want reason %s mentioning %q", bc, c.reason, c.want)
			}
			if got.Status.Phase != v1.PhaseBlocked {
				t.Errorf("phase %q", got.Status.Phase)
			}
			if res.RequeueAfter != 0 {
				t.Errorf("a blocked resource is polled again")
			}
			if got.Annotations[AcceptedSpecAnnotation] != "" {
				t.Errorf("a spec that failed validation is remembered as accepted")
			}
		})
	}
}

func TestImmutableValuesAfterTheFirstAcceptedSpec(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", nil))
	h.reconcile() // accepts the spec
	kc := h.get()
	kc.Spec.PostgresMajor = 19
	if err := h.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	got := h.get()
	if c := cond(got, v1.ConditionBlocked); c == nil || c.Status != metav1.ConditionTrue || !strings.Contains(c.Message, "immutable") {
		t.Fatalf("a change of the major is not refused: %+v", c)
	}
	// Back to the accepted value: the block is lifted by the next pass.
	got.Spec.PostgresMajor = 18
	if err := h.c.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	if c := cond(h.get(), v1.ConditionBlocked); c == nil || c.Status != metav1.ConditionFalse {
		t.Errorf("Blocked after the fix: %+v", c)
	}
}

func TestInitialIsFrozenAfterTheFormation(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", nil))
	h.reconcile()
	h.setStatus(func(s *v1.KingresClusterStatus) { s.Formation.Phase = "Complete" })
	kc := h.get()
	kc.Spec.Initial.AutoFailover = true
	if err := h.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	if c := cond(h.get(), v1.ConditionBlocked); c == nil || c.Status != metav1.ConditionTrue || !strings.Contains(c.Message, "initial") {
		t.Errorf("a change of initial after the formation is not refused: %+v", c)
	}
}

func TestScaleDownByMoreThanOneIsBlocked(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", func(kc *v1.KingresCluster) { kc.Spec.Servers = 5 }))
	h.reconcile()
	kc := h.get()
	kc.Spec.Servers = 3
	if err := h.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	if c := cond(h.get(), v1.ConditionBlocked); c == nil || c.Status != metav1.ConditionTrue || !strings.Contains(c.Message, "more than one") {
		t.Errorf("%+v", c)
	}
}

func TestFormedClusterIsNotClaimedReady(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", nil))
	h.reconcile()
	h.setStatus(func(s *v1.KingresClusterStatus) { s.Formation.Phase = "Complete"; s.Version = "0.3.0" })
	h.reconcile()
	if p := h.get().Status.Phase; p != v1.PhaseDegraded {
		t.Errorf("phase %q: the operator does not say Ready before it has read the servers", p)
	}
}

// Stage an update: nothing restarts, a revision is counted, and the operator
// says plainly that it does not upgrade when phase 19's variant is absent.
func TestUpdateIsStagedAndUnsupportedSaysSo(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", nil))
	h.reconcile()
	h.setStatus(func(s *v1.KingresClusterStatus) { s.Formation.Phase = "Complete"; s.Version = "0.3.0" })
	kc := h.get()
	kc.Spec.Version = "0.3.1"
	if err := h.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	got := h.get()
	if got.Status.Update.Target != "0.3.1" || got.Status.Update.Revision != 1 || got.Status.Update.Phase != "Staged" {
		t.Errorf("update status: %+v", got.Status.Update)
	}
	if c := cond(got, v1.ConditionUpdatePending); c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("UpdatePending: %+v", c)
	}
	if c := cond(got, v1.ConditionUpgradeUnsupported); c == nil || c.Status != metav1.ConditionTrue || !strings.Contains(c.Message, "manual procedure") {
		t.Errorf("UpgradeUnsupported: %+v", c)
	}
	// A second pass counts no new revision.
	h.reconcile()
	if r := h.get().Status.Update.Revision; r != 1 {
		t.Errorf("revision %d after a second pass", r)
	}
	// A new target is a new revision.
	kc = h.get()
	kc.Spec.Version = "0.3.2"
	if err := h.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	if u := h.get().Status.Update; u.Target != "0.3.2" || u.Revision != 2 {
		t.Errorf("update status: %+v", u)
	}
	// Back to the running version: the stage is cleared.
	kc = h.get()
	kc.Spec.Version = "0.3.0"
	if err := h.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	got = h.get()
	if got.Status.Update.Target != "" || cond(got, v1.ConditionUpdatePending) != nil || cond(got, v1.ConditionUpgradeUnsupported) != nil {
		t.Errorf("the stage is not cleared: %+v", got.Status.Update)
	}
}

func TestSupportedDriverClearsTheUnsupportedCondition(t *testing.T) {
	fake := &upgrade.Fake{CapabilityAnswer: upgrade.Capability{Offered: true}}
	h := newHarness(t, fake, cluster("kdb", nil))
	h.reconcile()
	h.setStatus(func(s *v1.KingresClusterStatus) { s.Formation.Phase = "Complete"; s.Version = "0.3.0" })
	kc := h.get()
	kc.Spec.Version = "0.3.1"
	if err := h.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	got := h.get()
	if cond(got, v1.ConditionUpgradeUnsupported) != nil {
		t.Errorf("UpgradeUnsupported with a driver that supports it")
	}
	// The skeleton never starts a run, with or without an approval (K8).
	if len(fake.Started) != 0 {
		t.Errorf("a run was started: %+v", fake.Started)
	}
	got.Spec.Update.Approve = v1.ApproveSpec{Revision: 1, BackupConfirmed: true, ImageDigest: "sha256:" + strings.Repeat("0", 64)}
	if err := h.c.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	if len(fake.Started) != 0 {
		t.Errorf("the skeleton started a run: %+v", fake.Started)
	}
}

func TestNoDowngrade(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", nil))
	h.reconcile()
	h.setStatus(func(s *v1.KingresClusterStatus) { s.Formation.Phase = "Complete"; s.Version = "0.3.1" })
	kc := h.get()
	kc.Spec.Version = "0.3.0"
	if err := h.c.Update(context.Background(), kc); err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	got := h.get()
	if c := cond(got, v1.ConditionBlocked); c == nil || c.Status != metav1.ConditionTrue || c.Reason != v1.ReasonUnsupportedVersion {
		t.Errorf("Blocked: %+v", c)
	}
	if got.Status.Phase != v1.PhaseBlocked || got.Status.Update.Target != "" {
		t.Errorf("phase %q, update %+v", got.Status.Phase, got.Status.Update)
	}
}

// The second pass changes nothing: no new condition time, no write.
func TestReconcileIsIdempotent(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", nil))
	h.reconcile()
	a := h.get()
	h.r.Now = func() time.Time { return fixedNow.Add(time.Hour) }
	h.reconcile()
	b := h.get()
	if a.ResourceVersion != b.ResourceVersion {
		t.Errorf("the second pass wrote to the resource (%s to %s)", a.ResourceVersion, b.ResourceVersion)
	}
}

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"0.3.0", "0.3.0", 0}, {"0.3.1", "0.3.0", 1}, {"0.3.0", "0.3.1", -1},
		{"0.10.0", "0.9.9", 1}, {"1.0.0", "0.99.99", 1}, {"0.3.0-rc1", "0.3.0", 0},
	} {
		got, err := compareVersions(c.a, c.b)
		if err != nil || got != c.want {
			t.Errorf("compareVersions(%s, %s) = %d, %v; want %d", c.a, c.b, got, err, c.want)
		}
	}
	if _, err := compareVersions("latest", "0.3.0"); err == nil {
		t.Errorf("a non-version is accepted")
	}
}

func TestRangesWithHostBitsGetTheConditionAndItGoesAway(t *testing.T) {
	h := newHarness(t, upgrade.Unsupported{}, cluster("kdb", func(kc *v1.KingresCluster) {
		kc.Spec.Services.Console.Ingress = v1.IngressSpec{
			Enabled: true, ClassName: "nginx", Preset: "nginx", Host: "h.example.com", TLSSecretName: "t",
			AllowedSourceRanges: []string{"192.0.2.7/24"}, TrustedProxyRanges: []string{"10.42.0.0/16"},
		}
	}))
	h.reconcile()
	c := cond(h.get(), v1.ConditionRangesMasked)
	if c == nil || c.Status != metav1.ConditionTrue || c.Reason != "HostBitsMasked" || !strings.Contains(c.Message, "192.0.2.7/24: 192.0.2.0/24") {
		t.Fatalf("RangesMasked: %+v", c)
	}
	if b := cond(h.get(), v1.ConditionBlocked); b == nil || b.Status != metav1.ConditionFalse {
		t.Errorf("the resource was marked invalid: %+v", b)
	}
}
