// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"fmt"

	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
	"github.com/KingresDB/Kingres/kingres/operator/internal/formation"
	"github.com/KingresDB/Kingres/kingres/operator/internal/kingres"
	"github.com/KingresDB/Kingres/kingres/operator/internal/upgrade"
)

// connected joins the two halves of a Cluster.
type connected struct {
	formation.Remote
	formation.K8s
}

// NewCluster joins kingresd's side and Kubernetes' side.
func NewCluster(r formation.Remote, k formation.K8s) Cluster { return connected{r, k} }

// UpgradeAPI is the REST client of the image run, when the remote of kingresd has one (the real client has; a test double has not).
func (c connected) UpgradeAPI() upgrade.API {
	if u, ok := c.Remote.(interface{ UpgradeAPI() upgrade.API }); ok {
		return u.UpgradeAPI()
	}
	return nil
}

// LogFunc reads the log of the kingresd container of a pod.
type LogFunc func(ctx context.Context, namespace, pod string) (string, error)

// NewConnector returns the function that the Reconciler uses to reach the
// cluster of a resource: the REST client verifies the servers against the CA of
// the REST certificate (the ca.crt of the Secret that the pods mount), and the
// Kubernetes side reads Secrets through reader, which must not be the cache.
func NewConnector(c client.Client, reader client.Reader, logs LogFunc) func(context.Context, *v1.KingresCluster) (Cluster, error) {
	return func(ctx context.Context, kc *v1.KingresCluster) (Cluster, error) {
		ad := &KubeAdapter{Client: c, Reader: reader, Namespace: kc.Namespace, SetName: kc.Name, RecordName: RecordName(kc.Name), Logs: logs}
		sec, err := ad.Secret(ctx, builder.TLSSecret(kc))
		if err != nil {
			return nil, fmt.Errorf("reading the REST certificate Secret %s: %w", builder.TLSSecret(kc), err)
		}
		rest, err := kingres.New(sec["ca.crt"], 8091)
		if err != nil {
			return nil, fmt.Errorf("the Secret %s has no valid ca.crt: %w", builder.TLSSecret(kc), err)
		}
		return NewCluster(rest, ad), nil
	}
}

// CdcAPI is what the operator reads of change data capture (design cdc-kubernetes.md, section 7), when the remote of kingresd has it (the real client has; a test double has not).
type CdcAPI interface {
	CdcServers(ctx context.Context, id, bearer string) ([]kingres.CdcServer, error)
	CdcMirrorCounts(ctx context.Context, id, bearer string) (kingres.CdcMirrors, error)
}

// CdcAPI returns the reader of change data capture, or nil.
func (c connected) CdcAPI() CdcAPI {
	if u, ok := c.Remote.(CdcAPI); ok {
		return u
	}
	return nil
}
