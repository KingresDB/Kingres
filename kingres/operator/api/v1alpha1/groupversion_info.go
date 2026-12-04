// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package v1alpha1 holds the API of the KingresCluster custom resource, group
// db.kingresdb.com (decision K-j; the resource has no short name, R-P21-2).
// Design: kingres/docs/design/kubernetes-phase21.md, section 16.2.
//
// +kubebuilder:object:generate=true
// +groupName=db.kingresdb.com
package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/scheme"
)

var (
	// GroupVersion is the group and version of the resource.
	GroupVersion = schema.GroupVersion{Group: "db.kingresdb.com", Version: "v1alpha1"}

	// SchemeBuilder registers the types.
	SchemeBuilder = &scheme.Builder{GroupVersion: GroupVersion}

	// AddToScheme adds the types to a scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)
