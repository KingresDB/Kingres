// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package v1alpha1

import (
	"context"
	"os"
	"strings"
	"testing"

	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextensionsvalidation "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/validation"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	celschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	structuraldefaulting "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	apiservervalidation "k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	"k8s.io/apimachinery/pkg/util/validation/field"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"sigs.k8s.io/yaml"
)

// These tests run the generated CRD through the machinery of the API server
// without a cluster: the CEL rules are compiled and costed as the API server
// does when a CRD is created, and sample objects are defaulted, checked against
// the schema and against the CEL rules, including the rules that compare with
// the old object. They stand in for envtest, which needs binaries of a real API
// server; the same rules are written again in Go (Validate) and tested there.

const crdFile = "../../config/crd/bases/db.kingresdb.com_kingresclusters.yaml"

type crdFixture struct {
	internal   *apiextensions.JSONSchemaProps
	structural *structuralschema.Structural
	schemaVal  apiservervalidation.SchemaValidator
	celVal     *celschema.Validator
}

func loadCRD(t *testing.T) (*apiextensions.CustomResourceDefinition, crdFixture) {
	t.Helper()
	raw, err := os.ReadFile(crdFile)
	if err != nil {
		t.Fatal(err)
	}
	var v1crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.UnmarshalStrict(raw, &v1crd); err != nil {
		t.Fatal(err)
	}
	apiextensionsv1.SetObjectDefaults_CustomResourceDefinition(&v1crd)
	var crd apiextensions.CustomResourceDefinition
	if err := apiextensionsv1.Convert_v1_CustomResourceDefinition_To_apiextensions_CustomResourceDefinition(&v1crd, &crd, nil); err != nil {
		t.Fatal(err)
	}
	if len(crd.Spec.Versions) != 1 {
		t.Fatalf("want one version")
	}
	// The conversion to the internal type moves a schema that is the same for
	// every version to spec.validation.
	schema := crd.Spec.Validation
	if schema == nil {
		schema = crd.Spec.Versions[0].Schema
	}
	if schema == nil || schema.OpenAPIV3Schema == nil {
		t.Fatalf("the CRD has no schema")
	}
	props := schema.OpenAPIV3Schema
	s, err := structuralschema.NewStructural(props)
	if err != nil {
		t.Fatal(err)
	}
	sv, _, err := apiservervalidation.NewSchemaValidator(props)
	if err != nil {
		t.Fatal(err)
	}
	return &crd, crdFixture{
		internal: props, structural: s, schemaVal: sv,
		celVal: celschema.NewValidator(s, true, celconfig.PerCallLimit),
	}
}

func (f crdFixture) check(t *testing.T, obj, old map[string]any) field.ErrorList {
	t.Helper()
	structuraldefaulting.Default(obj, f.structural)
	var errs field.ErrorList
	errs = append(errs, apiservervalidation.ValidateCustomResource(nil, obj, f.schemaVal)...)
	var oldAny any
	if old != nil {
		structuraldefaulting.Default(old, f.structural)
		oldAny = old
	}
	celErrs, _ := f.celVal.Validate(context.Background(), nil, f.structural, obj, oldAny, celconfig.RuntimeCELCostBudget)
	return append(errs, celErrs...)
}

func object(t *testing.T, y string) map[string]any {
	t.Helper()
	j, err := yaml.YAMLToJSON([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := utiljson.Unmarshal(j, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

const minimal = `
apiVersion: db.kingresdb.com/v1alpha1
kind: KingresCluster
metadata: {name: kdb, namespace: db}
spec:
  postgresMajor: 18
  version: 0.3.0
  resources: {memory: 8Gi}
  storage: {size: 100Gi}
`

func with(t *testing.T, y string) map[string]any { return object(t, y) }

func TestCRDDefinitionIsValid(t *testing.T) {
	crd, _ := loadCRD(t)
	if errs := apiextensionsvalidation.ValidateCustomResourceDefinition(context.Background(), crd); len(errs) != 0 {
		t.Fatalf("the CRD is refused by the API server's own validation (CEL rules that do not compile or cost too much):\n%v", errs)
	}
	if crd.Spec.Group != "db.kingresdb.com" || crd.Spec.Names.Kind != "KingresCluster" || crd.Spec.Names.Plural != "kingresclusters" {
		t.Errorf("names: %+v %+v", crd.Spec.Group, crd.Spec.Names)
	}
	if len(crd.Spec.Names.ShortNames) != 0 {
		t.Errorf("the resource has a short name %v (R-P21-2: none)", crd.Spec.Names.ShortNames)
	}
	if crd.Spec.Scope != apiextensions.NamespaceScoped {
		t.Errorf("scope %v", crd.Spec.Scope)
	}
	if !crd.Spec.Versions[0].Served || !crd.Spec.Versions[0].Storage || crd.Spec.Versions[0].Name != "v1alpha1" {
		t.Errorf("version: %+v", crd.Spec.Versions[0])
	}
	// The internal type hoists what is the same for every version.
	sub := crd.Spec.Subresources
	if sub == nil {
		sub = crd.Spec.Versions[0].Subresources
	}
	if sub == nil || sub.Status == nil {
		t.Errorf("no status subresource")
	}
	cols := crd.Spec.AdditionalPrinterColumns
	if len(cols) == 0 {
		cols = crd.Spec.Versions[0].AdditionalPrinterColumns
	}
	if len(cols) != 4 {
		t.Errorf("printer columns: %d, want servers, version, phase, age", len(cols))
	}
}

func TestCRDMinimalObjectIsValidAndDefaulted(t *testing.T) {
	_, f := loadCRD(t)
	obj := with(t, minimal)
	if errs := f.check(t, obj, nil); len(errs) != 0 {
		t.Fatalf("the minimal object is refused: %v", errs)
	}
	spec := obj["spec"].(map[string]any)
	if spec["servers"] != int64(3) {
		t.Errorf("servers defaults to %v, want 3", spec["servers"])
	}
	init := spec["initial"].(map[string]any)
	if init["autoFailover"] != false || init["caKeyEscrow"] != true || init["durability"] != "sync" {
		t.Errorf("initial defaults: %v (automatic failover off, escrow on, K-i, K-n)", init)
	}
	if spec["networkPolicy"].(map[string]any)["enabled"] != true {
		t.Errorf("the network policy is not on by default")
	}
	if ing := spec["services"].(map[string]any)["console"].(map[string]any)["ingress"].(map[string]any); ing["enabled"] != false {
		t.Errorf("the Ingress is not off by default: %v", ing)
	}
	if spec["update"].(map[string]any)["imageCheck"] != "Manual" {
		t.Errorf("imageCheck default: %v", spec["update"])
	}
}

func TestCRDRules(t *testing.T) {
	_, f := loadCRD(t)
	cases := []struct {
		name string
		yaml string // the object; "" means the minimal object with the patch applied
		mut  func(map[string]any)
		want string // a fragment of the error, "" for accepted
	}{
		{"minimal", minimal, nil, ""},
		{"two servers refused", minimal, func(m map[string]any) { spec(m)["servers"] = int64(2) }, "servers: 2"},
		{"two servers accepted with the flag", minimal, func(m map[string]any) { spec(m)["servers"] = int64(2); spec(m)["acceptTwoServers"] = true }, ""},
		{"no major", minimal, func(m map[string]any) { delete(spec(m), "postgresMajor") }, "postgresMajor"},
		{"major 17", minimal, func(m map[string]any) { spec(m)["postgresMajor"] = int64(17) }, "postgresMajor"},
		{"initial.networkRules accepted", minimal, func(m map[string]any) {
			spec(m)["initial"] = map[string]any{"networkRules": []any{map[string]any{"source": "10.0.0.0/8", "description": "pods"}}}
		}, ""},
		{"initial.networkRules source not a network", minimal, func(m map[string]any) {
			spec(m)["initial"] = map[string]any{"networkRules": []any{map[string]any{"source": "all"}}}
		}, "source"},
		{"initial.networkRules 17 rules", minimal, func(m map[string]any) {
			rs := make([]any, 17)
			for i := range rs {
				rs[i] = map[string]any{"source": "10.0.0.0/8"}
			}
			spec(m)["initial"] = map[string]any{"networkRules": rs}
		}, "networkRules"},
		{"cert-manager without an issuer", minimal, func(m map[string]any) { spec(m)["tls"] = map[string]any{"mode": "certManager"} }, "issuerRef"},
		{"cert-manager with an issuer", minimal, func(m map[string]any) {
			spec(m)["tls"] = map[string]any{"mode": "certManager", "issuerRef": map[string]any{"name": "ca"}}
		}, ""},
		{"no version", minimal, func(m map[string]any) { delete(spec(m), "version") }, "version"},
		{"version latest", minimal, func(m map[string]any) { spec(m)["version"] = "latest" }, "version"},
		{"no memory", minimal, func(m map[string]any) { delete(spec(m)["resources"].(map[string]any), "memory") }, "memory"},
		{"memory without a binary suffix", minimal, func(m map[string]any) { spec(m)["resources"].(map[string]any)["memory"] = "8G" }, "memory"},
		{"memory below the minimum", minimal, func(m map[string]any) { spec(m)["resources"].(map[string]any)["memory"] = "1Gi" }, "below 1 GiB"},
		{"minimum grows with standbys", minimal, func(m map[string]any) {
			spec(m)["resources"].(map[string]any)["memory"] = "3Gi"
			spec(m)["replication"] = map[string]any{"standbysPerGroup": int64(3)}
		}, "below 1 GiB"},
		{"exactly the minimum", minimal, func(m map[string]any) { spec(m)["resources"].(map[string]any)["memory"] = "2Gi" }, ""},
		{"no storage size", minimal, func(m map[string]any) { delete(spec(m)["storage"].(map[string]any), "size") }, "size"},
		{"digest that is a tag", minimal, func(m map[string]any) { spec(m)["image"] = map[string]any{"digest": "0.3.0-pg18"} }, "digest"},
		{"unknown tls mode", minimal, func(m map[string]any) { spec(m)["tls"] = map[string]any{"mode": "plain"} }, "mode"},
		{"name too long", minimal, func(m map[string]any) { m["metadata"].(map[string]any)["name"] = strings.Repeat("n", 50) }, "name is too long"},
		{"name at the limit", minimal, func(m map[string]any) { m["metadata"].(map[string]any)["name"] = strings.Repeat("n", 43) }, ""},
		{"ingress without ranges", minimal, func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true}}}
		}, "allowedSourceRanges"},
		{"ingress without proxies", minimal, func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true, "allowedSourceRanges": []any{"192.0.2.0/24"}}}}
		}, "trustedProxyRanges"},
		{"ingress with every proxy trusted", minimal, func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true, "allowedSourceRanges": []any{"192.0.2.0/24"}, "trustedProxyRanges": []any{"0.0.0.0/0"}}}}
		}, "0.0.0.0/0"},
		{"ingress with a proxy range wider than /8", minimal, func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true, "allowedSourceRanges": []any{"192.0.2.0/24"}, "trustedProxyRanges": []any{"10.0.0.0/7"}}}}
		}, "wider than /8"},
		{"ingress with a v6 proxy range wider than /32", minimal, func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true, "allowedSourceRanges": []any{"192.0.2.0/24"}, "trustedProxyRanges": []any{"fd00::/16"}}}}
		}, "wider than /8"},
		{"ingress annotation: a snippet", minimal, func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true, "allowedSourceRanges": []any{"192.0.2.0/24"}, "trustedProxyRanges": []any{"10.0.0.0/8"}, "annotations": map[string]any{"nginx.ingress.kubernetes.io/configuration-snippet": "x"}}}}
		}, "snippet"},
		{"ingress annotation: the check of the backend off", minimal, func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true, "allowedSourceRanges": []any{"192.0.2.0/24"}, "trustedProxyRanges": []any{"10.0.0.0/8"}, "annotations": map[string]any{"nginx.ingress.kubernetes.io/proxy-ssl-verify": "off"}}}}
		}, "snippet"},
		{"ingress annotation: the source restriction", minimal, func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true, "allowedSourceRanges": []any{"192.0.2.0/24"}, "trustedProxyRanges": []any{"10.0.0.0/8"}, "annotations": map[string]any{"traefik.ingress.kubernetes.io/router.middlewares": "x@kubernetescrd"}}}}
		}, "snippet"},
		{"ingress annotation: the redirect", minimal, func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true, "preset": "nginx", "allowedSourceRanges": []any{"192.0.2.0/24"}, "trustedProxyRanges": []any{"10.0.0.0/8"}, "annotations": map[string]any{"nginx.ingress.kubernetes.io/ssl-redirect": "false"}}}}
		}, "snippet"},
		{"ingress annotation: the entry points", minimal, func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true, "preset": "traefik", "allowedSourceRanges": []any{"192.0.2.0/24"}, "trustedProxyRanges": []any{"10.0.0.0/8"}, "annotations": map[string]any{"traefik.ingress.kubernetes.io/router.entrypoints": "web"}}}}
		}, "snippet"},
		{"ingress annotation: the router tls options", minimal, func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true, "preset": "traefik", "allowedSourceRanges": []any{"192.0.2.0/24"}, "trustedProxyRanges": []any{"10.0.0.0/8"}, "annotations": map[string]any{"traefik.ingress.kubernetes.io/router.tls.options": "x"}}}}
		}, "snippet"},
		{"ingress with a proxy range that is no CIDR", minimal, func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true, "preset": "nginx", "allowedSourceRanges": []any{"192.0.2.0/24"}, "trustedProxyRanges": []any{"10.0.0.1"}}}}
		}, "CIDR"},
		{"ingress annotation: an ordinary one", minimal, func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true, "allowedSourceRanges": []any{"192.0.2.0/24"}, "trustedProxyRanges": []any{"10.0.0.0/8"}, "preset": "nginx", "annotations": map[string]any{"cert-manager.io/cluster-issuer": "x", "traefik.ingress.kubernetes.io/service.serverstransport": "t@kubernetescrd"}}}}
		}, ""},
		{"ingress complete", minimal, func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true, "preset": "nginx", "allowedSourceRanges": []any{"192.0.2.0/24"}, "trustedProxyRanges": []any{"10.0.0.0/8"}}}}
		}, ""},
		{"ingress with the preset generic and no acknowledgement", minimal, func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true, "preset": "generic", "allowedSourceRanges": []any{"192.0.2.0/24"}, "trustedProxyRanges": []any{"10.0.0.0/8"}}}}
		}, "enforces no source range"},
		{"ingress with the preset generic and the acknowledgement", minimal, func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true, "preset": "generic", "sourceRangesEnforcedExternally": true, "allowedSourceRanges": []any{"192.0.2.0/24"}, "trustedProxyRanges": []any{"10.0.0.0/8"}}}}
		}, ""},
		{"approval with a bad digest", minimal, func(m map[string]any) {
			spec(m)["update"] = map[string]any{"approve": map[string]any{"revision": int64(1), "backupConfirmed": true, "imageDigest": "latest"}}
		}, "imageDigest"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			obj := with(t, c.yaml)
			if c.mut != nil {
				c.mut(obj)
			}
			errs := f.check(t, obj, nil)
			switch {
			case c.want == "" && len(errs) != 0:
				t.Errorf("refused: %v", errs)
			case c.want != "" && !strings.Contains(errs.ToAggregate().Error(), c.want) && len(errs) > 0:
				t.Errorf("refused for another reason: %v (want %q)", errs, c.want)
			case c.want != "" && len(errs) == 0:
				t.Errorf("accepted; want an error about %q", c.want)
			}
		})
	}
}

func spec(m map[string]any) map[string]any { return m["spec"].(map[string]any) }

// The rules that compare with the old object (transition rules).
func TestCRDTransitionRules(t *testing.T) {
	_, f := loadCRD(t)
	cases := []struct {
		name string
		mut  func(map[string]any)
		want string
	}{
		{"nothing changes", func(m map[string]any) {}, ""},
		{"the major changes", func(m map[string]any) { spec(m)["postgresMajor"] = int64(19) }, "immutable"},
		{"the variant changes", func(m map[string]any) { spec(m)["image"] = map[string]any{"variant": "full"} }, "image.variant is immutable"},
		{"the claim shrinks", func(m map[string]any) { spec(m)["storage"].(map[string]any)["size"] = "50Gi" }, "cannot be lowered"},
		{"the claim shrinks in another unit", func(m map[string]any) { spec(m)["storage"].(map[string]any)["size"] = "1Ti" }, ""},
		{"the claim grows", func(m map[string]any) { spec(m)["storage"].(map[string]any)["size"] = "200Gi" }, ""},
		{"the version changes", func(m map[string]any) { spec(m)["version"] = "0.3.1" }, ""},
		{"the servers change", func(m map[string]any) { spec(m)["servers"] = int64(5) }, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			old := with(t, minimal)
			obj := with(t, minimal)
			c.mut(obj)
			errs := f.check(t, obj, old)
			switch {
			case c.want == "" && len(errs) != 0:
				t.Errorf("refused: %v", errs)
			case c.want != "" && len(errs) == 0:
				t.Errorf("accepted; want an error about %q", c.want)
			case c.want != "" && !strings.Contains(errs.ToAggregate().Error(), c.want):
				t.Errorf("refused for another reason: %v (want %q)", errs, c.want)
			}
		})
	}
}

// The CEL rules and the Go rules agree on the same set of objects: what the CRD
// refuses, Validate refuses too (the CRD in a cluster can be older, the Go rules
// are the second line, so Go must never accept what the CRD refuses).
func TestGoRulesAreNotLooserThanTheCRD(t *testing.T) {
	_, f := loadCRD(t)
	muts := map[string]func(map[string]any){
		"two servers":  func(m map[string]any) { spec(m)["servers"] = int64(2) },
		"memory small": func(m map[string]any) { spec(m)["resources"].(map[string]any)["memory"] = "1Gi" },
		"name long":    func(m map[string]any) { m["metadata"].(map[string]any)["name"] = strings.Repeat("n", 50) },
		"ingress no range": func(m map[string]any) {
			spec(m)["services"] = map[string]any{"console": map[string]any{"ingress": map[string]any{"enabled": true}}}
		},
		"approval no digest": func(m map[string]any) {
			spec(m)["update"] = map[string]any{"approve": map[string]any{"revision": int64(1), "backupConfirmed": true}}
		},
	}
	for name, mut := range muts {
		obj := with(t, minimal)
		mut(obj)
		crdErrs := f.check(t, obj, nil)
		var kc KingresCluster
		raw, _ := utiljson.Marshal(obj)
		if err := yaml.Unmarshal(raw, &kc); err != nil {
			t.Fatal(err)
		}
		goProblems := kc.Validate(nil)
		if len(crdErrs) > 0 && len(goProblems) == 0 {
			t.Errorf("%s: the CRD refuses (%v) and Validate accepts", name, crdErrs)
		}
	}
}
