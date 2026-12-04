// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/KingresDB/Kingres/kingres/operator/internal/formation"
)

// KubeAdapter is formation.K8s over the client of the controller, so that the
// operator's formation reads the same things as the Job's. Secrets are read
// through Reader, which must not be the cache: the operator has no list or watch
// on Secrets (design 16.7).
type KubeAdapter struct {
	Client     client.Client
	Reader     client.Reader
	Namespace  string
	SetName    string
	RecordName string
	// Logs reads the log of the kingresd container of a pod (the client-go
	// clientset in production; the controller-runtime client cannot read logs).
	Logs func(ctx context.Context, namespace, pod string) (string, error)
}

func notFound(err error) error {
	if apierrors.IsNotFound(err) {
		return formation.ErrNotFound
	}
	return err
}

// StatefulSet reads the uid and the replicas.
func (a *KubeAdapter) StatefulSet(ctx context.Context) (formation.StatefulSetInfo, error) {
	var s appsv1.StatefulSet
	if err := a.Client.Get(ctx, client.ObjectKey{Namespace: a.Namespace, Name: a.SetName}, &s); err != nil {
		return formation.StatefulSetInfo{}, notFound(err)
	}
	n := 0
	if s.Spec.Replicas != nil {
		n = int(*s.Spec.Replicas)
	}
	return formation.StatefulSetInfo{UID: string(s.UID), Replicas: n}, nil
}

// Pod reads a pod and the uid of its StatefulSet controller.
func (a *KubeAdapter) Pod(ctx context.Context, name string) (formation.PodInfo, error) {
	var p corev1.Pod
	if err := a.Client.Get(ctx, client.ObjectKey{Namespace: a.Namespace, Name: name}, &p); err != nil {
		return formation.PodInfo{}, notFound(err)
	}
	info := formation.PodInfo{Name: name, UID: string(p.UID), Terminating: p.DeletionTimestamp != nil, Age: time.Since(p.CreationTimestamp.Time)}
	for _, o := range p.OwnerReferences {
		if o.Kind == "StatefulSet" && o.Controller != nil && *o.Controller {
			info.OwnerUID = string(o.UID)
		}
	}
	return info, nil
}

// PodLog reads the log of a pod.
func (a *KubeAdapter) PodLog(ctx context.Context, name string) (string, error) {
	if a.Logs == nil {
		return "", fmt.Errorf("no way to read the log of %s", name)
	}
	return a.Logs(ctx, a.Namespace, name)
}

// Secret reads a Secret by name, uncached.
func (a *KubeAdapter) Secret(ctx context.Context, name string) (map[string][]byte, error) {
	var s corev1.Secret
	if err := a.Reader.Get(ctx, client.ObjectKey{Namespace: a.Namespace, Name: name}, &s); err != nil {
		return nil, notFound(err)
	}
	return s.Data, nil
}

// Record reads the formation record (design 13.4); nil when there is none.
func (a *KubeAdapter) Record(ctx context.Context) (*formation.Record, error) {
	var cm corev1.ConfigMap
	err := a.Reader.Get(ctx, client.ObjectKey{Namespace: a.Namespace, Name: a.RecordName}, &cm)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r formation.Record
	if err := json.Unmarshal([]byte(cm.Data["record"]), &r); err != nil {
		return nil, fmt.Errorf("the formation record is not valid: %w", err)
	}
	return &r, nil
}

func (a *KubeAdapter) recordMap(r formation.Record) (*corev1.ConfigMap, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	// No owner reference: deleting the resource must not lose the record.
	return &corev1.ConfigMap{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Name: a.RecordName, Namespace: a.Namespace, Labels: map[string]string{"app.kubernetes.io/name": "kingres", "app.kubernetes.io/component": "formation-record"}},
		Data:       map[string]string{"record": string(raw)},
	}, nil
}

// CreateRecord creates the record; ErrExists when it exists.
func (a *KubeAdapter) CreateRecord(ctx context.Context, r formation.Record) error {
	cm, err := a.recordMap(r)
	if err != nil {
		return err
	}
	if err := a.Client.Create(ctx, cm); err != nil {
		if apierrors.IsAlreadyExists(err) {
			return formation.ErrExists
		}
		return err
	}
	return nil
}

// UpdateRecord replaces the record.
func (a *KubeAdapter) UpdateRecord(ctx context.Context, r formation.Record) error {
	var cur corev1.ConfigMap
	if err := a.Reader.Get(ctx, client.ObjectKey{Namespace: a.Namespace, Name: a.RecordName}, &cur); err != nil {
		return err
	}
	cm, err := a.recordMap(r)
	if err != nil {
		return err
	}
	cm.ResourceVersion = cur.ResourceVersion
	return a.Client.Update(ctx, cm)
}

var _ formation.K8s = (*KubeAdapter)(nil)

// RecordName is the name of the formation record of a cluster.
func RecordName(clusterName string) string { return clusterName + "-formation-record" }
