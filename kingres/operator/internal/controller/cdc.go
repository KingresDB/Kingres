// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
	"github.com/KingresDB/Kingres/kingres/operator/internal/kingres"
)

// Change data capture on Kubernetes (design docs/design/cdc-kubernetes.md, sections 6 and 7). The operator reads the report of each
// sidecar and the count of active mirrors; it runs no mirror and holds no source credential.

// hasCdcSidecar says whether the template of a StatefulSet has the runner sidecar.
func hasCdcSidecar(s *appsv1.StatefulSet) bool {
	for _, c := range s.Spec.Template.Spec.Containers {
		if c.Name == builder.CdcRunnerContainer {
			return true
		}
	}
	return false
}

// keepCdcSidecar is the refusal to switch the sidecar off while mirrors are active (design section 6, K10): a mirror needs a runner
// in the pod of its leader, and a staged template that has no sidecar would remove it at the next restart of the pod. The template keeps
// the sidecar and the condition CdcDisableRefused says so; the next pass that sees no active mirror lets the change through.
// Active is the count that the previous observation wrote, so a pass that cannot read it keeps the last value (the safe side).
func (r *Reconciler) keepCdcSidecar(kc *v1.KingresCluster, live *appsv1.StatefulSet, found bool) bool {
	if kc.Spec.Cdc.Enabled || !found || !hasCdcSidecar(live) {
		meta.RemoveStatusCondition(&kc.Status.Conditions, v1.ConditionCdcDisableRefused)
		return false
	}
	if kc.Status.Cdc.Mirrors.Active == 0 {
		meta.RemoveStatusCondition(&kc.Status.Conditions, v1.ConditionCdcDisableRefused)
		return false
	}
	msg := fmt.Sprintf("cdc.enabled is false in the resource but %d mirrors are active: the sidecar stays in the template until they are stopped or finished", kc.Status.Cdc.Mirrors.Active)
	if cur := meta.FindStatusCondition(kc.Status.Conditions, v1.ConditionCdcDisableRefused); cur == nil || cur.Message != msg {
		r.event(kc, "Warning", "CdcDisableRefused", msg)
	}
	r.setCondition(kc, v1.ConditionCdcDisableRefused, metav1.ConditionTrue, "MirrorsActive", msg)
	return true
}

// observeCdc reads the sidecars and the mirrors into the status and the conditions. A cluster that has no sidecar in its resource and
// no mirror shows nothing of it.
func (r *Reconciler) observeCdc(ctx context.Context, kc *v1.KingresCluster, cl Cluster, o *observation) {
	st := &kc.Status.Cdc
	on := kc.Spec.Cdc.Enabled
	api, _ := cl.(interface{ CdcAPI() CdcAPI })
	var rd CdcAPI
	if api != nil {
		rd = api.CdcAPI()
	}
	st.Enabled = on
	st.RunnerImageDigest = ""
	if on {
		st.RunnerImageDigest = kc.Spec.Cdc.Runner.Digest
	}
	if rd == nil || o.bearer == "" {
		if !on {
			r.clearCdcConditions(kc)
			st.Servers, st.Mirrors = nil, v1.CdcMirrorsStatus{}
		}
		return
	}
	// The mirrors first: they matter when the sidecar is off too (K10).
	if m, err := rd.CdcMirrorCounts(ctx, o.leader, o.bearer); err == nil {
		st.Mirrors = v1.CdcMirrorsStatus{Active: int32(m.Active), Paused: int32(m.Paused)} //nolint:gosec // small counts
	}
	if !on {
		st.Servers = nil
		r.clearCdcConditions(kc)
		refused := meta.IsStatusConditionTrue(kc.Status.Conditions, v1.ConditionCdcDisableRefused)
		if st.Mirrors.Active > 0 && !refused { // a refused disable keeps the sidecar in the template: it is not missing
			r.setCondition(kc, v1.ConditionCdcSidecarMissing, metav1.ConditionTrue, "NoSidecar",
				fmt.Sprintf("%d mirrors are active and the resource has no cdc sidecar: a mirror needs a leader that has one", st.Mirrors.Active))
		}
		return
	}
	meta.RemoveStatusCondition(&kc.Status.Conditions, v1.ConditionCdcSidecarMissing)
	servers, err := rd.CdcServers(ctx, o.leader, o.bearer)
	if errors.Is(err, kingres.ErrCdcDisabled) {
		// The product's own switch (cdc.enabled in the settings) is off: the sidecar can be up and no mirror can exist.
		r.setCondition(kc, v1.ConditionCdcRunnerReady, metav1.ConditionFalse, "ProductSwitchOff", "change data capture is switched off in the cluster's settings (cdc.enabled)")
		return
	}
	if err != nil {
		r.setCondition(kc, v1.ConditionCdcRunnerReady, metav1.ConditionUnknown, "NotRead", "the report of the sidecars could not be read: "+err.Error())
		return
	}
	byID := map[string]kingres.CdcServer{}
	for _, s := range servers {
		byID[s.ServerID] = s
	}
	st.Servers = nil
	var notReady []string
	var failing []string
	var mismatch []string
	digests := map[string]map[string]bool{} // kind -> digests seen
	for _, ss := range kc.Status.Servers {
		cs := v1.CdcServerStatus{Name: ss.Name, Runner: v1.CdcRunnerUnreachable}
		if s, ok := byID[ss.ServerID]; ok {
			switch {
			case !s.Reported:
				cs.Runner = v1.CdcRunnerUnreachable
			case !s.HasSocket || s.PackageVersion == "":
				cs.Runner = v1.CdcRunnerAbsent
			case ss.Version != "" && s.PackageVersion != ss.Version:
				cs.Runner = v1.CdcRunnerIncompatible
				mismatch = append(mismatch, fmt.Sprintf("%s runs %s, its sidecar %s", ss.Name, ss.Version, s.PackageVersion))
			default:
				cs.Runner = v1.CdcRunnerReady
			}
			cs.Version, cs.Runners = s.PackageVersion, int32(s.Runners) //nolint:gosec // small counts
			for _, d := range s.Drivers {
				cs.Drivers = append(cs.Drivers, v1.CdcDriverStatus{Kind: d.Kind, File: d.File, Digest: d.Digest})
				if digests[d.Kind] == nil {
					digests[d.Kind] = map[string]bool{}
				}
				digests[d.Kind][d.Digest] = true
			}
		}
		if s, ok := byID[ss.ServerID]; ok && cs.Runner == v1.CdcRunnerReady && s.RunnerFailing {
			failing = append(failing, ss.Name+" runners keep failing"+lastExit(s.LastRunnerExit))
		}
		if cs.Runner != v1.CdcRunnerReady {
			notReady = append(notReady, ss.Name+" "+strings.ToLower(cs.Runner))
		}
		st.Servers = append(st.Servers, cs)
	}
	if len(failing) > 0 {
		// A sidecar that is up while its runners keep dying is not ready (review M1); the message says which server and how the last runner ended.
		r.setCondition(kc, v1.ConditionCdcRunnerReady, metav1.ConditionFalse, "RunnersFailing", strings.Join(append(notReady, failing...), ", "))
	} else if len(notReady) == 0 && len(st.Servers) > 0 {
		r.setCondition(kc, v1.ConditionCdcRunnerReady, metav1.ConditionTrue, "Ready", "every server's sidecar reports a ready runner")
	} else {
		r.setCondition(kc, v1.ConditionCdcRunnerReady, metav1.ConditionFalse, "NotReady", strings.Join(notReady, ", "))
	}
	// During an image run the versions differ on purpose; the condition says it and the update flow ignores it.
	if len(mismatch) > 0 {
		r.setCondition(kc, v1.ConditionCdcImageMismatch, metav1.ConditionTrue, "VersionDiffers", strings.Join(mismatch, "; "))
	} else {
		meta.RemoveStatusCondition(&kc.Status.Conditions, v1.ConditionCdcImageMismatch)
	}
	var differ []string
	for k, d := range digests {
		if len(d) > 1 {
			differ = append(differ, k)
		}
	}
	sort.Strings(differ)
	if len(differ) > 0 {
		r.setCondition(kc, v1.ConditionCdcDriversDiffer, metav1.ConditionTrue, "DigestsDiffer",
			"the servers hold different drivers for: "+strings.Join(differ, ", ")+" (a mirror that fails over would meet another driver)")
	} else {
		meta.RemoveStatusCondition(&kc.Status.Conditions, v1.ConditionCdcDriversDiffer)
	}
}

func (r *Reconciler) clearCdcConditions(kc *v1.KingresCluster) {
	for _, t := range []string{v1.ConditionCdcRunnerReady, v1.ConditionCdcDriversDiffer, v1.ConditionCdcImageMismatch, v1.ConditionCdcSidecarMissing} {
		meta.RemoveStatusCondition(&kc.Status.Conditions, t)
	}
}

var _ CdcAPI = (*kingres.Client)(nil)

// lastExit is the text that follows a server name in the condition message: how the last failed runner ended, clipped.
func lastExit(s string) string {
	if s == "" {
		return ""
	}
	if len(s) > 120 {
		s = s[:120] + "..."
	}
	return " (last: " + s + ")"
}
