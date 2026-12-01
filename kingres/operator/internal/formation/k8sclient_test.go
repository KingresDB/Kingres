// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package formation

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newKube(t *testing.T, h http.Handler) *KubeClient {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := FakeConfig(3)
	return &KubeClient{Base: srv.URL, HTTP: srv.Client(), Token: func() (string, error) { return "sa-token", nil }, Cfg: c}
}

func TestKubeClientReads(t *testing.T) {
	var paths []string
	k := newKube(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		if r.Header.Get("Authorization") != "Bearer sa-token" {
			http.Error(w, "no", 401)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/statefulsets/kdb"):
			io.WriteString(w, `{"metadata":{"uid":"sts-uid"},"spec":{"replicas":3}}`)
		case strings.HasSuffix(r.URL.Path, "/pods/kdb-1"):
			io.WriteString(w, `{"metadata":{"uid":"p1","ownerReferences":[{"kind":"Job","uid":"x","controller":true},{"kind":"StatefulSet","uid":"sts-uid","controller":true}]}}`)
		case strings.HasSuffix(r.URL.Path, "/pods/kdb-1/log"):
			io.WriteString(w, "line\n")
		case strings.HasSuffix(r.URL.Path, "/secrets/kdb-operator"):
			io.WriteString(w, `{"data":{"password":"b3AtcHc="}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	ctx := context.Background()
	sts, err := k.StatefulSet(ctx)
	if err != nil || sts.UID != "sts-uid" || sts.Replicas != 3 {
		t.Fatalf("%+v %v", sts, err)
	}
	p, err := k.Pod(ctx, "kdb-1")
	if err != nil || p.OwnerUID != "sts-uid" || p.UID != "p1" {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := k.Pod(ctx, "kdb-9"); !errors.Is(err, ErrNotFound) {
		t.Errorf("%v", err)
	}
	if l, err := k.PodLog(ctx, "kdb-1"); err != nil || l != "line\n" {
		t.Fatalf("%q %v", l, err)
	}
	s, err := k.Secret(ctx, "kdb-operator")
	if err != nil || string(s["password"]) != "op-pw" {
		t.Fatalf("%v %v", s, err)
	}
	joined := strings.Join(paths, "\n")
	for _, want := range []string{"/apis/apps/v1/namespaces/db/statefulsets/kdb", "/api/v1/namespaces/db/pods/kdb-1/log?container=kingresd&limitBytes=2097152"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no request for %s in\n%s", want, joined)
		}
	}
	// Only reads so far.
	for _, p := range paths {
		if !strings.HasPrefix(p, "GET ") {
			t.Errorf("a read made %s", p)
		}
	}
}

func TestKubeClientRecord(t *testing.T) {
	var stored *configMap
	rv := 0
	k := newKube(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/configmaps") {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			if stored == nil {
				http.NotFound(w, r)
				return
			}
			json.NewEncoder(w).Encode(stored)
		case http.MethodPost:
			if stored != nil {
				w.WriteHeader(409)
				io.WriteString(w, `{"kind":"Status"}`)
				return
			}
			var cm configMap
			json.NewDecoder(r.Body).Decode(&cm)
			rv++
			cm.Metadata.ResourceVersion = "1"
			stored = &cm
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(cm)
		case http.MethodPut:
			var cm configMap
			json.NewDecoder(r.Body).Decode(&cm)
			if cm.Metadata.ResourceVersion != stored.Metadata.ResourceVersion {
				w.WriteHeader(409)
				return
			}
			cm.Metadata.ResourceVersion = "2"
			stored = &cm
			json.NewEncoder(w).Encode(cm)
		}
	}))
	ctx := context.Background()
	if r, err := k.Record(ctx); r != nil || err != nil {
		t.Fatalf("an absent record: %v %v", r, err)
	}
	rec := Record{Phase: PhaseInitiating, Initiator: "kdb-0.kingres-hl.db.svc"}
	if err := k.CreateRecord(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if err := k.CreateRecord(ctx, rec); !errors.Is(err, ErrExists) {
		t.Fatalf("a second create: %v", err)
	}
	rec.Phase, rec.ClusterID, rec.Applied = PhaseComplete, "c1", []string{"caKeyEscrow"}
	if err := k.UpdateRecord(ctx, rec); err != nil {
		t.Fatal(err)
	}
	got, err := k.Record(ctx)
	if err != nil || got.Phase != PhaseComplete || got.ClusterID != "c1" || len(got.Applied) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	if len(stored.Metadata.Name) == 0 || stored.Metadata.Name != "kdb-formation-record" {
		t.Errorf("name %q", stored.Metadata.Name)
	}
}

func TestKubeClientErrorsAreNotSecrets(t *testing.T) {
	k := newKube(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		io.WriteString(w, strings.Repeat("x", 1000))
	}))
	_, err := k.Secret(context.Background(), "kdb-operator")
	if err == nil || len(err.Error()) > 400 {
		t.Fatalf("%v", err)
	}
}

// The Job removes the console Ingress and the Middleware that a hook of this release made, by name, and
// never an object that somebody else made under the same name (review 3, M3).
func TestRemoveConsoleIngressOnlyWhatTheReleaseMade(t *testing.T) {
	type obj struct{ labels, annotations map[string]string }
	mine := map[string]string{"app.kubernetes.io/instance": "rel", "app.kubernetes.io/managed-by": "Helm"}
	hook := map[string]string{"helm.sh/hook": "post-install,post-upgrade"}
	store := map[string]obj{
		"/apis/networking.k8s.io/v1/namespaces/db/ingresses/rel-console":        {mine, hook},
		"/apis/traefik.io/v1alpha1/namespaces/db/middlewares/rel-console-allow": {mine, hook},
	}
	var deleted []string
	k := newKube(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o, ok := store[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"labels": o.labels, "annotations": o.annotations}})
		case http.MethodDelete:
			deleted = append(deleted, r.URL.Path)
			delete(store, r.URL.Path)
			io.WriteString(w, `{}`)
		}
	}))
	k.Cfg.Namespace = "db"
	if k.Cfg.RemoveConsoleIngress != nil {
		t.Fatal("setup")
	}
	if got, err := k.RemoveConsoleIngress(context.Background()); err != nil || got != nil {
		t.Fatalf("with nothing to remove: %v %v", got, err)
	}
	k.Cfg.RemoveConsoleIngress = &RemoveConsoleIngress{Ingress: "rel-console", Middleware: "rel-console-allow", Release: "rel"}
	got, err := k.RemoveConsoleIngress(context.Background())
	if err != nil || len(got) != 2 || len(deleted) != 2 {
		t.Fatalf("removed %v deleted %v err %v", got, deleted, err)
	}
	// Again: nothing is left, nothing fails.
	if got, err := k.RemoveConsoleIngress(context.Background()); err != nil || len(got) != 0 {
		t.Errorf("a second run: %v %v", got, err)
	}
	// An Ingress of the same name that another release or a person made is left alone.
	for name, o := range map[string]obj{
		"another release": {map[string]string{"app.kubernetes.io/instance": "other", "app.kubernetes.io/managed-by": "Helm"}, hook},
		"not a hook":      {mine, nil},
		"not Helm":        {map[string]string{"app.kubernetes.io/instance": "rel"}, hook},
		"by hand":         {nil, nil},
	} {
		deleted = nil
		store["/apis/networking.k8s.io/v1/namespaces/db/ingresses/rel-console"] = o
		if got, err := k.RemoveConsoleIngress(context.Background()); err != nil || len(got) != 0 || len(deleted) != 0 {
			t.Errorf("%s: removed %v deleted %v err %v", name, got, deleted, err)
		}
	}
}

// A release that left the preset traefik asks for the Middleware alone: the Ingress, named empty, is not touched.
func TestRemoveConsoleIngressWithoutAnIngressNameRemovesOnlyTheMiddleware(t *testing.T) {
	mine := map[string]string{"app.kubernetes.io/instance": "rel", "app.kubernetes.io/managed-by": "Helm"}
	hook := map[string]string{"helm.sh/hook": "post-install,post-upgrade"}
	var deleted []string
	k := newKube(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"labels": mine, "annotations": hook}})
		case http.MethodDelete:
			deleted = append(deleted, r.URL.Path)
			io.WriteString(w, `{}`)
		}
	}))
	k.Cfg.Namespace = "db"
	k.Cfg.RemoveConsoleIngress = &RemoveConsoleIngress{Middleware: "rel-console-allow", Release: "rel"}
	got, err := k.RemoveConsoleIngress(context.Background())
	if err != nil || len(got) != 1 || len(deleted) != 1 || !strings.Contains(deleted[0], "/middlewares/rel-console-allow") {
		t.Errorf("removed %v deleted %v err %v", got, deleted, err)
	}
}
