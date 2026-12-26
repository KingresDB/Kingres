// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package builder

import (
	"reflect"
	"strings"
	"testing"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
)

// A refused disable keeps the sidecar as the live template has it (review M4): the template built without a cdc block takes the runner, the init container, the cdc volumes and
// kingresd's cdc env and mount from the live one, whatever the resource says now.
func TestGraftCdcKeepsTheLiveSidecarWhateverTheResourceSays(t *testing.T) {
	on := cluster(func(c *v1.KingresCluster) {
		c.Spec.Cdc = v1.CdcSpec{
			Enabled: true,
			Runner: v1.CdcRunnerSpec{
				Image: "registry.example/kingres/cdc-runner", Digest: "sha256:" + strings.Repeat("2", 64), HeapMB: 768, MaxRunners: 3, StateSize: "1Gi",
				Resources: v1.CdcResourcesSpec{Memory: "5Gi", CPU: "1"},
			},
			Drivers: []v1.CdcDriverSpec{{Kind: "oracle", URL: "https://mirror.example/o.jar", SHA256: strings.Repeat("3", 64), AuthSecret: "mirror-login"}},
		}
		c.Spec.Secrets.KeySecret = "kdb-store-key"
	})
	live, err := StatefulSet(on)
	if err != nil {
		t.Fatal(err)
	}
	off := on.DeepCopy()
	off.Spec.Cdc = v1.CdcSpec{} // the user removed the whole cdc block
	got, err := StatefulSet(off)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Spec.Template.Spec.Containers) != 1 {
		t.Fatalf("a template without cdc has %d containers", len(got.Spec.Template.Spec.Containers))
	}
	GraftCdc(got, live)
	// the whole template is the live one, with the credential store key too (review R2-4: the order of the entries, so no new revision)
	if !reflect.DeepEqual(got.Spec.Template, live.Spec.Template) {
		t.Errorf("the template of a refused disable differs from the live one:\n got %+v\nlive %+v", got.Spec.Template, live.Spec.Template)
	}
	gp, lp := got.Spec.Template.Spec, live.Spec.Template.Spec
	var gr, lr interface{}
	for _, c := range gp.Containers {
		if c.Name == CdcRunnerContainer {
			gr = c
		}
	}
	for _, c := range lp.Containers {
		if c.Name == CdcRunnerContainer {
			lr = c
		}
	}
	if gr == nil || !reflect.DeepEqual(gr, lr) {
		t.Errorf("the runner container differs:\n got %+v\nlive %+v", gr, lr)
	}
	if !reflect.DeepEqual(gp.InitContainers, lp.InitContainers) {
		t.Errorf("the init containers differ:\n got %+v\nlive %+v", gp.InitContainers, lp.InitContainers)
	}
	names := func(vs []string) string { return strings.Join(vs, ",") }
	var gv, lv []string
	for _, v := range gp.Volumes {
		if strings.HasPrefix(v.Name, "cdc-") {
			gv = append(gv, v.Name)
		}
	}
	for _, v := range lp.Volumes {
		if strings.HasPrefix(v.Name, "cdc-") {
			lv = append(lv, v.Name)
		}
	}
	if len(lv) < 4 || names(gv) != names(lv) {
		t.Errorf("cdc volumes: got %v live %v", gv, lv)
	}
	env := map[string]string{}
	for _, e := range gp.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env["KINGRES_CDC_HEAP_MB"] != "768" || env["KINGRES_CDC_SOCKET"] != CdcSocket {
		t.Errorf("kingresd env %v", env)
	}
	mounted := false
	for _, m := range gp.Containers[0].VolumeMounts {
		mounted = mounted || m.Name == "cdc-run"
	}
	if !mounted {
		t.Error("kingresd does not mount cdc-run")
	}
}
