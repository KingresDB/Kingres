// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package formation

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// KubeClient is a small hand-written client of the Kubernetes API, standard
// library only, so that the one-shot Job does not carry the controller
// libraries (design 16.1). It implements K8s with the verbs the role of the
// Job grants and no others.
type KubeClient struct {
	Base  string // https://host:port
	HTTP  *http.Client
	Token func() (string, error)
	Cfg   Config
}

const saDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// NewInCluster builds the client from the service account of the pod.
func NewInCluster(cfg Config) (*KubeClient, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("not running in a cluster: KUBERNETES_SERVICE_HOST is not set")
	}
	ca, err := os.ReadFile(saDir + "/ca.crt")
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("the cluster CA is not valid")
	}
	return &KubeClient{
		Base: "https://" + net.JoinHostPort(host, port),
		HTTP: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}},
		Token: func() (string, error) {
			b, err := os.ReadFile(saDir + "/token")
			return strings.TrimSpace(string(b)), err
		},
		Cfg: cfg,
	}, nil
}

type statusError struct {
	code int
	body string
}

func (e *statusError) Error() string { return fmt.Sprintf("kubernetes API: %d %s", e.code, e.body) }

func (k *KubeClient) do(ctx context.Context, method, path string, body any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, k.Base+path, rd)
	if err != nil {
		return nil, err
	}
	tok, err := k.Token()
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := k.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, ErrNotFound
	case resp.StatusCode == http.StatusConflict:
		return b, &statusError{resp.StatusCode, "conflict"}
	case resp.StatusCode >= 300:
		// The body of an error is a Status object: no secret is in it.
		return nil, &statusError{resp.StatusCode, truncate(string(b), 300)}
	}
	return b, nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (k *KubeClient) ns(parts ...string) string {
	p := "/api/v1/namespaces/" + url.PathEscape(k.Cfg.Namespace)
	for _, s := range parts {
		p += "/" + url.PathEscape(s)
	}
	return p
}

// StatefulSet reads the StatefulSet.
func (k *KubeClient) StatefulSet(ctx context.Context) (StatefulSetInfo, error) {
	b, err := k.do(ctx, http.MethodGet, "/apis/apps/v1/namespaces/"+url.PathEscape(k.Cfg.Namespace)+"/statefulsets/"+url.PathEscape(k.Cfg.StatefulSet), nil)
	if err != nil {
		return StatefulSetInfo{}, err
	}
	var o struct {
		Metadata struct{ UID string }   `json:"metadata"`
		Spec     struct{ Replicas int } `json:"spec"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return StatefulSetInfo{}, err
	}
	return StatefulSetInfo{UID: o.Metadata.UID, Replicas: o.Spec.Replicas}, nil
}

// Pod reads a pod and the uid of its StatefulSet owner.
func (k *KubeClient) Pod(ctx context.Context, name string) (PodInfo, error) {
	b, err := k.do(ctx, http.MethodGet, k.ns("pods", name), nil)
	if err != nil {
		return PodInfo{}, err
	}
	var o struct {
		Metadata struct {
			UID       string `json:"uid"`
			OwnerRefs []struct {
				Kind       string `json:"kind"`
				UID        string `json:"uid"`
				Controller bool   `json:"controller"`
			} `json:"ownerReferences"`
			DeletionTimestamp *string   `json:"deletionTimestamp"`
			CreationTimestamp time.Time `json:"creationTimestamp"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return PodInfo{}, err
	}
	p := PodInfo{Name: name, UID: o.Metadata.UID, Terminating: o.Metadata.DeletionTimestamp != nil, Age: time.Since(o.Metadata.CreationTimestamp)}
	for _, r := range o.Metadata.OwnerRefs {
		if r.Kind == "StatefulSet" && r.Controller {
			p.OwnerUID = r.UID
		}
	}
	return p, nil
}

// PodLog reads the log of the kingresd container (at most 2 MiB).
func (k *KubeClient) PodLog(ctx context.Context, name string) (string, error) {
	b, err := k.do(ctx, http.MethodGet, k.ns("pods", name, "log")+"?container=kingresd&limitBytes=2097152", nil)
	return string(b), err
}

// Secret reads a Secret by name.
func (k *KubeClient) Secret(ctx context.Context, name string) (map[string][]byte, error) {
	b, err := k.do(ctx, http.MethodGet, k.ns("secrets", name), nil)
	if err != nil {
		return nil, err
	}
	var o struct {
		Data map[string][]byte `json:"data"` // base64 in the JSON, decoded by encoding/json
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return nil, err
	}
	return o.Data, nil
}

type configMap struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   cmMeta            `json:"metadata"`
	Data       map[string]string `json:"data,omitempty"`
}

type cmMeta struct {
	Name            string            `json:"name"`
	Namespace       string            `json:"namespace,omitempty"`
	ResourceVersion string            `json:"resourceVersion,omitempty"`
	Labels          map[string]string `json:"labels,omitempty"`
}

// Record reads the formation record; nil when there is none.
func (k *KubeClient) Record(ctx context.Context) (*Record, error) {
	b, err := k.do(ctx, http.MethodGet, k.ns("configmaps", k.Cfg.FormationRecord), nil)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cm configMap
	if err := json.Unmarshal(b, &cm); err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal([]byte(cm.Data["record"]), &r); err != nil {
		return nil, fmt.Errorf("the formation record is not valid: %w", err)
	}
	return &r, nil
}

func (k *KubeClient) recordMap(r Record, rv string) (configMap, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return configMap{}, err
	}
	return configMap{
		APIVersion: "v1", Kind: "ConfigMap",
		// No owner reference, so that deleting the resource or the release does not
		// lose it (design 13.4).
		Metadata: cmMeta{Name: k.Cfg.FormationRecord, Namespace: k.Cfg.Namespace, ResourceVersion: rv,
			Labels: map[string]string{"app.kubernetes.io/name": "kingres", "app.kubernetes.io/component": "formation-record"}},
		Data: map[string]string{"record": string(raw)},
	}, nil
}

// CreateRecord creates the record; it fails with ErrExists when it exists, so
// that two controllers cannot both pass this point (K5).
func (k *KubeClient) CreateRecord(ctx context.Context, r Record) error {
	cm, err := k.recordMap(r, "")
	if err != nil {
		return err
	}
	_, err = k.do(ctx, http.MethodPost, k.ns("configmaps"), cm)
	var se *statusError
	if errors.As(err, &se) && se.code == http.StatusConflict {
		return ErrExists
	}
	return err
}

// UpdateRecord replaces the record, with the resourceVersion that was read.
func (k *KubeClient) UpdateRecord(ctx context.Context, r Record) error {
	b, err := k.do(ctx, http.MethodGet, k.ns("configmaps", k.Cfg.FormationRecord), nil)
	if err != nil {
		return err
	}
	var cur configMap
	if err := json.Unmarshal(b, &cur); err != nil {
		return err
	}
	cm, err := k.recordMap(r, cur.Metadata.ResourceVersion)
	if err != nil {
		return err
	}
	_, err = k.do(ctx, http.MethodPut, k.ns("configmaps", k.Cfg.FormationRecord), cm)
	return err
}

var _ K8s = (*KubeClient)(nil)

// RemoveHookObject deletes the object that an earlier install or upgrade of the release made as a Helm
// hook, by name, and only when it carries the labels of this release (app.kubernetes.io/instance and
// managed-by Helm) and the annotation of a hook: an object of the same name that somebody else made is
// never deleted. A missing object, or an API that the cluster does not serve, is done. The role of the Job
// grants get and delete of these two names and nothing else. It reports whether something was deleted.
func (k *KubeClient) RemoveHookObject(ctx context.Context, collection, name, release string) (bool, error) {
	path := collection + "/" + url.PathEscape(name)
	b, err := k.do(ctx, http.MethodGet, path, nil)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var o struct {
		Metadata struct {
			Labels      map[string]string `json:"labels"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return false, err
	}
	if o.Metadata.Labels["app.kubernetes.io/instance"] != release || o.Metadata.Labels["app.kubernetes.io/managed-by"] != "Helm" || o.Metadata.Annotations["helm.sh/hook"] == "" {
		return false, nil
	}
	if _, err := k.do(ctx, http.MethodDelete, path, nil); err != nil && !errors.Is(err, ErrNotFound) {
		return false, err
	}
	return true, nil
}

// RemoveConsoleIngress removes the console Ingress and the Middleware of the preset traefik that the
// chart made as hooks (see RemoveHookObject): both for a release whose ingress.console.enabled is false, the Middleware
// alone (the name of the Ingress is empty) for a release that left the preset traefik.
func (k *KubeClient) RemoveConsoleIngress(ctx context.Context) (removed []string, err error) {
	r := k.Cfg.RemoveConsoleIngress
	if r == nil {
		return nil, nil
	}
	ns := url.PathEscape(k.Cfg.Namespace)
	for _, o := range []struct{ kind, collection, name string }{
		{"Ingress", "/apis/networking.k8s.io/v1/namespaces/" + ns + "/ingresses", r.Ingress},
		{"Middleware", "/apis/traefik.io/v1alpha1/namespaces/" + ns + "/middlewares", r.Middleware},
	} {
		if o.name == "" {
			continue // not asked for
		}
		done, err := k.RemoveHookObject(ctx, o.collection, o.name, r.Release)
		if err != nil {
			return removed, fmt.Errorf("removing the %s %s: %w", o.kind, o.name, err)
		}
		if done {
			removed = append(removed, o.kind+" "+o.name)
		}
	}
	return removed, nil
}
