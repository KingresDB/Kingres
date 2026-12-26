// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The rules of the CRD are CEL rules (x-kubernetes-validations), checked by the
// API server without a webhook (design section 2 and 16.2). The same rules are
// written again in Go (Validate) because the CRD installed in a cluster can be
// older than the operator: the operator re-checks and reports Blocked.

// KingresClusterSpec is the desired state. Only what the design lists is here
// (K-g: no databases, roles or grants).
//
// +kubebuilder:validation:XValidation:rule="!has(self.tls) || !has(self.tls.mode) || self.tls.mode != 'certManager' || (has(self.tls.issuerRef) && has(self.tls.issuerRef.name) && size(self.tls.issuerRef.name) > 0)",message="tls.issuerRef.name is required with tls.mode certManager"
// +kubebuilder:validation:XValidation:rule="!has(self.services) || !has(self.services.console) || !has(self.services.console.ingress) || !self.services.console.ingress.enabled || (has(self.services.console.ingress.preset) && self.services.console.ingress.preset != 'generic') || (has(self.services.console.ingress.sourceRangesEnforcedExternally) && self.services.console.ingress.sourceRangesEnforcedExternally)",message="the preset generic enforces no source range: use nginx or traefik, or set sourceRangesEnforcedExternally to say that you enforce them outside the operator"
// +kubebuilder:validation:XValidation:rule="self.servers != 2 || (has(self.acceptTwoServers) && self.acceptTwoServers)",message="servers: 2 cannot survive the loss of one server; use 3, or set acceptTwoServers"
// +kubebuilder:validation:XValidation:rule="!has(self.services) || !has(self.services.console) || !has(self.services.console.ingress) || !self.services.console.ingress.enabled || (has(self.services.console.ingress.allowedSourceRanges) && size(self.services.console.ingress.allowedSourceRanges) > 0)",message="the console Ingress needs allowedSourceRanges"
// +kubebuilder:validation:XValidation:rule="!has(self.services) || !has(self.services.console) || !has(self.services.console.ingress) || !self.services.console.ingress.enabled || (has(self.services.console.ingress.trustedProxyRanges) && size(self.services.console.ingress.trustedProxyRanges) > 0)",message="the console Ingress needs trustedProxyRanges"
// +kubebuilder:validation:XValidation:rule="int(self.resources.memory.substring(0, size(self.resources.memory) - 2)) * (self.resources.memory.endsWith('Ti') ? 1048576 : (self.resources.memory.endsWith('Gi') ? 1024 : 1)) >= 1024 * (1 + (has(self.replication) && has(self.replication.standbysPerGroup) ? self.replication.standbysPerGroup : 1))",message="resources.memory is below 1 GiB x (1 + standbysPerGroup)"
type KingresClusterSpec struct {
	// Servers is the number of pods; a pod is one KingresDB server (K-c). 1 is
	// for a trial, 2 needs acceptTwoServers.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=99
	// +kubebuilder:default=3
	Servers int32 `json:"servers"`

	// AcceptTwoServers allows servers: 2.
	// +optional
	AcceptTwoServers bool `json:"acceptTwoServers,omitempty"`

	// PostgresMajor is the PostgreSQL major of the whole cluster. It is
	// required, has no default and cannot change (K10).
	// +kubebuilder:validation:Enum=18;19
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="postgresMajor is immutable: there is no move between majors"
	PostgresMajor int32 `json:"postgresMajor"`

	// Version is the KingresDB version; the image is
	// <repository>:<version>-pg<major>.
	// +kubebuilder:validation:Pattern=`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$`
	Version string `json:"version"`

	// +optional
	// +kubebuilder:default={}
	Image ImageSpec `json:"image,omitempty"`

	Resources ResourcesSpec `json:"resources"`
	Storage   StorageSpec   `json:"storage"`

	// Replication and Initial are applied once at the formation (13.1) and never
	// again; the operator refuses a change after the formation (Validate).
	// +optional
	// +kubebuilder:default={}
	Replication ReplicationSpec `json:"replication,omitempty"`
	// +optional
	// +kubebuilder:default={}
	Initial InitialSpec `json:"initial,omitempty"`

	// +optional
	// +kubebuilder:default={}
	Auth AuthSpec `json:"auth,omitempty"`
	// +optional
	// +kubebuilder:default={}
	TLS TLSSpec `json:"tls,omitempty"`
	// +optional
	// +kubebuilder:default={}
	Scheduling SchedulingSpec `json:"scheduling,omitempty"`
	// +optional
	// +kubebuilder:default={}
	Services ServicesSpec `json:"services,omitempty"`
	// +optional
	// +kubebuilder:default={}
	NetworkPolicy NetworkPolicySpec `json:"networkPolicy,omitempty"`
	// +optional
	// +kubebuilder:default={}
	Update UpdateSpec `json:"update,omitempty"`
	// Cdc is change data capture on Kubernetes (the runner sidecar). Off by default.
	// +optional
	Cdc CdcSpec `json:"cdc,omitempty"`
	// Secrets names the Secret of the root key of the credential store.
	// +optional
	Secrets SecretsSpec `json:"secrets,omitempty"`
}

// ImageSpec names the image of the servers.
type ImageSpec struct {
	// +kubebuilder:default="kingres/kingres"
	Repository string `json:"repository,omitempty"`
	// Variant is plain or full (phase 16); it cannot change and an update
	// never changes it.
	// +kubebuilder:validation:Enum=plain;full
	// +kubebuilder:default=plain
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="image.variant is immutable"
	Variant string `json:"variant,omitempty"`
	// Digest is required for an update (A3): a tag alone is refused.
	// +kubebuilder:validation:Pattern=`^(sha256:[0-9a-f]{64})?$`
	Digest string `json:"digest,omitempty"`
	// +kubebuilder:validation:Enum=Always;IfNotPresent;Never
	// +kubebuilder:default=IfNotPresent
	PullPolicy string `json:"pullPolicy,omitempty"`
	// PullSecrets names Secrets of the namespace.
	// +optional
	PullSecrets []string `json:"pullSecrets,omitempty"`
}

// ResourcesSpec is the container size; the memory quota is derived from the
// limit (design section 12).
type ResourcesSpec struct {
	// Memory is the container limit and request, with the suffix Mi, Gi or Ti.
	// +kubebuilder:validation:Pattern=`^[1-9][0-9]*(Mi|Gi|Ti)$`
	// +kubebuilder:validation:MaxLength=12
	Memory string `json:"memory"`
	// CPU is the request; there is no limit by default.
	// +kubebuilder:default="1"
	CPU string `json:"cpu,omitempty"`
	// +optional
	CPULimit string `json:"cpuLimit,omitempty"`
}

// StorageSpec is the claim of each server.
type StorageSpec struct {
	// Size has no default: a database that fills its volume stops. It cannot
	// be lowered; growing a claim is not done by the operator (K4).
	// +kubebuilder:validation:Pattern=`^[1-9][0-9]*(Mi|Gi|Ti)$`
	// +kubebuilder:validation:MaxLength=16
	// +kubebuilder:validation:XValidation:rule="quantity(self).compareTo(quantity(oldSelf)) >= 0",message="storage.size cannot be lowered"
	Size string `json:"size"`
	// +optional
	ClassName string `json:"className,omitempty"`
	// +kubebuilder:default={"ReadWriteOnce"}
	// +kubebuilder:validation:MinItems=1
	AccessModes []string `json:"accessModes,omitempty"`
}

// ReplicationSpec is the initial replication.
type ReplicationSpec struct {
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=8
	// +kubebuilder:default=1
	// +optional
	StandbysPerGroup int32 `json:"standbysPerGroup"`
}

// InitialSpec holds the settings applied once at the formation.
type InitialSpec struct {
	// ClusterName defaults to the name of the resource.
	// +optional
	ClusterName string `json:"clusterName,omitempty"`
	// +kubebuilder:validation:Enum=sync;async
	// +kubebuilder:default=sync
	Durability string `json:"durability,omitempty"`
	// +kubebuilder:default=true
	// +optional
	Sharding bool `json:"sharding"`
	// +kubebuilder:default=true
	// +optional
	Ledger bool `json:"ledger"`
	// AutoFailover is off, as in the product (K-i).
	// +kubebuilder:default=false
	// +optional
	AutoFailover bool `json:"autoFailover"`
	// CAKeyEscrow switches the escrow of the certificate authority key on at the
	// formation (K-n).
	// +kubebuilder:default=true
	// +optional
	CAKeyEscrow bool `json:"caKeyEscrow"`
	// NetworkRules admit clients to PostgreSQL when the cluster is made, in addition to the default rules (which
	// admit the local machine only). Each rule is 'hostssl, all databases, all users, this network, password'
	// (scram-sha-256): a TLS connection from the network Source. Applied once, when the cluster is created (the
	// setup request of the first server); a cluster that is already formed keeps its rules, and the network access
	// page of the console owns them afterwards. The network must be of at least /8 (IPv4) or /32 (IPv6). The
	// NetworkPolicy (networkPolicy.clientSelectors) is a second gate that must admit the same clients.
	// WARNING: a listed network can reach EVERY role over TLS with a password, the administrator accounts (root_admin,
	// k8s_operator) and the service role included: list only narrow networks of trusted pods, with no host bits, and use
	// strong passwords. Public ranges pass the limits and should be avoided.
	// +kubebuilder:validation:MaxItems=16
	// +optional
	NetworkRules []NetworkRule `json:"networkRules,omitempty"`
}

// NetworkRule is one rule of the network access page (applied once).
type NetworkRule struct {
	// Source is a network in CIDR form (at least /8 for IPv4, /32 for IPv6).
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^[0-9a-fA-F:.]+/[0-9]{1,3}$`
	Source string `json:"source"`
	// +kubebuilder:validation:MaxLength=200
	// +optional
	Description string `json:"description,omitempty"`
}

// AuthSpec names the Secrets of the cluster (design 13.3).
type AuthSpec struct {
	// SecretPrefix is the prefix of <prefix>-admin-bootstrap, -operator,
	// -formation and -metrics; the default is the name of the resource. The
	// operator makes the Secrets that are absent. The first-administrator Secret holds a kingres_admin password in
	// clear text (base64) in etcd, and the operator keeps it: delete it once the first sign-in works and the
	// password is changed.
	// +optional
	SecretPrefix string `json:"secretPrefix,omitempty"`
	// RotateOperatorPassword is a counter: raising it rotates the password of
	// the operator's own account.
	// +kubebuilder:validation:Minimum=0
	// +optional
	RotateOperatorPassword int64 `json:"rotateOperatorPassword,omitempty"`
}

// TLSSpec says where the REST certificate comes from (design 8.3).
type TLSSpec struct {
	// +kubebuilder:validation:Enum=operator;certManager;secret
	// +kubebuilder:default=operator
	Mode string `json:"mode,omitempty"`
	// SecretName names the Secret with the certificate (mode secret).
	// +optional
	SecretName string `json:"secretName,omitempty"`
	// IssuerRef names the cert-manager issuer (mode certManager).
	// +optional
	IssuerRef *IssuerRef `json:"issuerRef,omitempty"`
	// ExtraDNSNames are added to the certificate.
	// +optional
	ExtraDNSNames []string `json:"extraDnsNames,omitempty"`
}

// IssuerRef is a reference to a cert-manager issuer.
type IssuerRef struct {
	Name string `json:"name"`
	// +optional
	Kind string `json:"kind,omitempty"`
	// +optional
	Group string `json:"group,omitempty"`
}

// SchedulingSpec is the placement.
type SchedulingSpec struct {
	// +kubebuilder:validation:Enum=preferred;required
	// +kubebuilder:default=preferred
	AntiAffinity string `json:"antiAffinity,omitempty"`
	// +kubebuilder:default=true
	// +optional
	TopologySpread bool `json:"topologySpread"`
	// +optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`
	// +optional
	PriorityClassName string `json:"priorityClassName,omitempty"`
}

// ServicesSpec is the Services and the console Ingress (K-e).
type ServicesSpec struct {
	// +optional
	// +kubebuilder:default={}
	Client ServiceSpec `json:"client,omitempty"`
	// +optional
	// +kubebuilder:default={}
	Console ConsoleServiceSpec `json:"console,omitempty"`
}

// ServiceSpec is one Service.
type ServiceSpec struct {
	// +kubebuilder:validation:Enum=ClusterIP;NodePort;LoadBalancer
	// +kubebuilder:default=ClusterIP
	Type string `json:"type,omitempty"`
	// +optional
	LoadBalancerSourceRanges []string `json:"loadBalancerSourceRanges,omitempty"`
}

// ConsoleServiceSpec is the console Service and its optional Ingress.
type ConsoleServiceSpec struct {
	// +kubebuilder:validation:Enum=ClusterIP;NodePort;LoadBalancer
	// +kubebuilder:default=ClusterIP
	Type string `json:"type,omitempty"`
	// +optional
	LoadBalancerSourceRanges []string `json:"loadBalancerSourceRanges,omitempty"`
	// +optional
	// +kubebuilder:default={}
	Ingress IngressSpec `json:"ingress,omitempty"`
}

// IngressSpec is the optional console Ingress, off until switched on. The
// operator creates it only after the formation is complete (10.1).
type IngressSpec struct {
	// +kubebuilder:default=false
	// +optional
	Enabled bool `json:"enabled"`
	// +optional
	ClassName string `json:"className,omitempty"`
	// +optional
	Host string `json:"host,omitempty"`
	// +optional
	Paths []IngressPath `json:"paths,omitempty"`
	// +optional
	TLSSecretName string `json:"tlsSecretName,omitempty"`
	// +kubebuilder:validation:Enum=generic;nginx;traefik
	// +kubebuilder:default=generic
	Preset string `json:"preset,omitempty"`
	// +kubebuilder:default=true
	// +optional
	VerifyBackend bool `json:"verifyBackend"`
	// SourceRangesEnforcedExternally says that you enforce allowedSourceRanges outside the operator (a firewall,
	// a load balancer). The preset generic sets nothing and is refused without it; nginx and traefik enforce the
	// ranges themselves (traefik by an ipAllowList Middleware that the operator makes).
	// +optional
	SourceRangesEnforcedExternally bool `json:"sourceRangesEnforcedExternally,omitempty"`
	// AllowedSourceRanges are required with the Ingress.
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=64
	// +optional
	AllowedSourceRanges []string `json:"allowedSourceRanges,omitempty"`
	// TrustedProxyRanges becomes KINGRES_TRUSTED_PROXIES; 0.0.0.0/0 and ::/0
	// are refused.
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=64
	// +kubebuilder:validation:items:XValidation:rule="isCIDR(self)",message="trustedProxyRanges must be networks in CIDR form, for example 10.42.0.0/16"
	// +kubebuilder:validation:items:XValidation:rule="size(self.split('/')) != 2 || int(self.split('/')[1]) >= (self.contains(':') ? 32 : 8)",message="trustedProxyRanges may not be wider than /8 (IPv4) or /32 (IPv6), and never 0.0.0.0/0 or ::/0: name the network of the controller pods"
	// +optional
	TrustedProxyRanges []string `json:"trustedProxyRanges,omitempty"`
	// Annotations are added to the Ingress; they never override the preset. Refused: a snippet of the
	// controller (a key with "snippet"), anything that sets what the preset sets or touches the
	// restriction of the source or the check of the backend (nginx proxy-ssl-*, backend-protocol,
	// ssl-passthrough, affinity and session-cookie-*, whitelist-source-range, allowlist-source-range;
	// traefik router.middlewares and every service.* but service.serverstransport). Those that start with
	// traefik.ingress.kubernetes.io/service. go to the console Service instead, because Traefik reads them
	// from the Service (the servers transport of the preset traefik is the one that may be given).
	// +kubebuilder:validation:MaxProperties=32
	// +kubebuilder:validation:XValidation:rule="self.all(k, !k.lowerAscii().contains('snippet') && !k.lowerAscii().startsWith('nginx.ingress.kubernetes.io/proxy-ssl-') && !k.lowerAscii().startsWith('nginx.ingress.kubernetes.io/session-cookie-') && !k.lowerAscii().startsWith('nginx.ingress.kubernetes.io/affinity') && !(k.lowerAscii() in ['nginx.ingress.kubernetes.io/backend-protocol', 'nginx.ingress.kubernetes.io/ssl-passthrough', 'nginx.ingress.kubernetes.io/whitelist-source-range', 'nginx.ingress.kubernetes.io/allowlist-source-range', 'nginx.ingress.kubernetes.io/ssl-redirect', 'nginx.ingress.kubernetes.io/force-ssl-redirect', 'traefik.ingress.kubernetes.io/router.middlewares', 'traefik.ingress.kubernetes.io/router.entrypoints', 'traefik.ingress.kubernetes.io/router.tls']) && !k.lowerAscii().startsWith('traefik.ingress.kubernetes.io/router.tls.') && !(k.lowerAscii().startsWith('traefik.ingress.kubernetes.io/service.') && k.lowerAscii() != 'traefik.ingress.kubernetes.io/service.serverstransport'))",message="an annotation of the console Ingress may not be a snippet, may not set what the preset sets, and may not touch the check of the backend or the restriction of the source"
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`
}

// IngressPath is one path of the Ingress.
type IngressPath struct {
	// +kubebuilder:default="/"
	Path string `json:"path"`
	// +kubebuilder:validation:Enum=Prefix;Exact
	// +kubebuilder:default=Prefix
	PathType string `json:"pathType"`
}

// NetworkPolicySpec is the network policy of the pods.
type NetworkPolicySpec struct {
	// +kubebuilder:default=true
	// +optional
	Enabled bool `json:"enabled"`
	// ClientSelectors are the peers that may reach the PostgreSQL port 5432.
	// +kubebuilder:validation:MaxItems=32
	// +optional
	ClientSelectors []NetworkPeer `json:"clientSelectors,omitempty"`
	// ConsoleSelectors are the peers that may reach the console and REST port
	// 8091, besides the operator's pods.
	// +kubebuilder:validation:MaxItems=32
	// +optional
	ConsoleSelectors []NetworkPeer `json:"consoleSelectors,omitempty"`
	// OperatorSelector names the operator's pods; the default is the pods labelled
	// app.kubernetes.io/name=kingres-operator in the namespace of the cluster.
	// +optional
	OperatorSelector *NetworkPeer `json:"operatorSelector,omitempty"`
}

// NetworkPeer is a peer of a network policy rule.
type NetworkPeer struct {
	// +optional
	NamespaceSelector *metav1.LabelSelector `json:"namespaceSelector,omitempty"`
	// +optional
	PodSelector *metav1.LabelSelector `json:"podSelector,omitempty"`
}

// UpdateSpec is the staged update (K-m: no automatic mode).
type UpdateSpec struct {
	// ImageCheck is Manual (the guide gives the command) or Pod (the operator
	// runs a short-lived pod per node).
	// +kubebuilder:validation:Enum=Manual;Pod
	// +kubebuilder:default=Manual
	ImageCheck string `json:"imageCheck,omitempty"`
	// Approve is the person's approval of the staged revision with the
	// confirmations that phase 19's run asks for. The operator passes them
	// through unchanged and never supplies one (K8, A4).
	// +optional
	// +kubebuilder:default={}
	Approve ApproveSpec `json:"approve,omitempty"`
}

// ApproveSpec is the approval of an update.
type ApproveSpec struct {
	// Revision names the staged revision that is approved; 0 approves nothing.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:default=0
	// +optional
	Revision int64 `json:"revision"`
	// ImageDigest is the digest of the target image; a tag alone is refused (A3).
	// +kubebuilder:validation:Pattern=`^(sha256:[0-9a-f]{64})?$`
	// +optional
	ImageDigest string `json:"imageDigest,omitempty"`
	// RunnerImageDigest is the digest of the runner image of the target version; required when cdc.enabled (the pod gets both images at once).
	// +kubebuilder:validation:Pattern=`^(sha256:[0-9a-f]{64})?$`
	// +optional
	RunnerImageDigest string `json:"runnerImageDigest,omitempty"`
	// BackupConfirmed is the administrator's confirmation that a backup exists
	// and is restorable.
	// +kubebuilder:default=false
	// +optional
	BackupConfirmed bool `json:"backupConfirmed"`
	// AcceptedOutages lists the groups whose outage the administrator accepted.
	// +optional
	AcceptedOutages []string `json:"acceptedOutages,omitempty"`
	// AcceptVisibilityGap is the confirmation of the visibility gap.
	// +kubebuilder:default=false
	// +optional
	AcceptVisibilityGap bool `json:"acceptVisibilityGap"`
	// TypedVersion is the target version typed by the administrator.
	// +optional
	TypedVersion string `json:"typedVersion,omitempty"`
}

// ---------------------------------------------------------------------------
// Status: ids, versions, counts and conditions; never a secret and never an
// address that someone else could use as a destination (Th11, Th16).

// Phases of a cluster.
const (
	PhaseForming  = "Forming"
	PhaseReady    = "Ready"
	PhaseDegraded = "Degraded"
	PhaseUpdating = "Updating"
	PhaseScaling  = "Scaling"
	PhaseBlocked  = "Blocked"
)

// Condition types (design 16.2).
const (
	ConditionAvailable       = "Available"
	ConditionFormed          = "Formed"
	ConditionHealthy         = "Healthy"
	ConditionProgressing     = "Progressing"
	ConditionRestartRequired = "RestartRequired"
	ConditionUpdatePending   = "UpdatePending"
	// ConditionUpdateBlocked says why a staged or running update does not go on: the approval lacks something, kingresd's preflight refuses, the run is paused or stopped.
	ConditionUpdateBlocked    = "UpdateBlocked"
	ConditionBlocked          = "Blocked"
	ConditionCaKeyNotEscrowed = "CaKeyNotEscrowed"
	ConditionPdbOverride      = "PdbOverrideNeeded"
	ConditionCertExpiring     = "CertificateExpiring"
	ConditionAutoFailoverOff  = "AutoFailoverOff"
	// ConditionRangesMasked (reason HostBitsMasked) says that a range of the console Ingress has host bits set and the operator used its
	// network instead; write the network in the resource.
	ConditionRangesMasked = "RangesMasked"
	// ConditionUpgradeUnsupported says that the operator does not upgrade a
	// cluster: phase 19's image variant is not there (R-P21-4, design 15.3).
	ConditionUpgradeUnsupported = "UpgradeUnsupported"
	// ConditionDrainWaiting is set while a drain waits for an answer that does not come.
	ConditionDrainWaiting = "DrainWaiting"

	// ConditionConsoleBlocked and ConditionCertificateBlocked say that an object of the console
	// (the Ingress, the CA bundle) or the cert-manager Certificate exists under the name the
	// operator wants and is not the operator's. They do not stop the pass: observation, scale,
	// the budget and a running drain go on.
	ConditionConsoleBlocked     = "ConsoleBlocked"
	ConditionCertificateBlocked = "CertificateBlocked"
)

// Reasons of the Blocked condition.
const (
	ReasonInvalidSpec               = "InvalidSpec"
	ReasonObjectNotManaged          = "ObjectNotManaged"
	ReasonScaleBlocked              = "ScaleBlocked"
	ReasonNamespaceInUse            = "NamespaceInUse"
	ReasonSecretMissing             = "SecretMissing"
	ReasonSecretNotReadable         = "SecretNotReadable"
	ReasonDrainStalled              = "DrainStalled"
	ReasonNameTooLong               = "NameTooLong"
	ReasonFormationRecordedEmpty    = "FormationRecordedButPodsEmpty"
	ReasonClusterIdentityConflict   = "ClusterIdentityConflict"
	ReasonPinMismatch               = "PinMismatch"
	ReasonServerLost                = "ServerLost"
	ReasonUnsupportedVersion        = "UnsupportedVersion"
	ReasonImageCheckFailed          = "ImageCheckFailed"
	ReasonImageCheckNotAllowed      = "ImageCheckNotAllowed"
	ReasonImageCheckRefusedByPolicy = "ImageCheckRefusedByPolicy"
	ReasonImageCheckPolicyMissing   = "ImageCheckPolicyMissing"
	ReasonFormationFailed           = "FormationFailed"
)

// KingresClusterStatus is the observed state.
type KingresClusterStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +kubebuilder:validation:Enum=Forming;Ready;Degraded;Updating;Scaling;Blocked
	// +optional
	Phase string `json:"phase,omitempty"`
	// ClusterID is the UUID of the cluster once formed.
	// +optional
	ClusterID string `json:"clusterId,omitempty"`
	// Version is the KingresDB version that all servers run.
	// +optional
	Version string `json:"version,omitempty"`
	// +optional
	Formation FormationStatus `json:"formation,omitempty"`
	// +optional
	Servers []ServerStatus `json:"servers,omitempty"`
	// +optional
	Scale ScaleStatus `json:"scale,omitempty"`
	// +optional
	Update UpdateStatus `json:"update,omitempty"`
	// OrphanedVolumes lists the claims of removed servers; a person deletes
	// them (K4).
	// OperatorPasswordRotation is the value of spec.auth.rotateOperatorPassword that was
	// last carried out.
	// +optional
	OperatorPasswordRotation int64 `json:"operatorPasswordRotation,omitempty"`
	// +optional
	OrphanedVolumes []string `json:"orphanedVolumes,omitempty"`
	// +optional
	CertificateExpiresAt *metav1.Time `json:"certificateExpiresAt,omitempty"`
	// +optional
	AutoFailover AutoFailoverStatus `json:"autoFailover,omitempty"`
	// +optional
	Alerts AlertsStatus `json:"alerts,omitempty"`
	// +optional
	Cdc CdcStatus `json:"cdc,omitempty"`
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// FormationStatus mirrors the phase of the formation record (13.4).
type FormationStatus struct {
	// +kubebuilder:validation:Enum="";Initiating;Initialised;Complete
	// +optional
	Phase string `json:"phase,omitempty"`
}

// ServerStatus is one server; the state is kingresd's, the pod's own condition
// is separate because a NotReady pod is not a dead server (8.2).
type ServerStatus struct {
	Name     string `json:"name"`
	ServerID string `json:"serverId,omitempty"`
	// +kubebuilder:validation:Enum=Ready;NotReady;Missing
	Pod     string `json:"pod,omitempty"`
	State   string `json:"state,omitempty"`
	Version string `json:"version,omitempty"`
	// +optional
	ManagerLeader bool `json:"managerLeader,omitempty"`
}

// ScaleStatus is a scale-down in progress.
type ScaleStatus struct {
	Phase  string `json:"phase,omitempty"`
	Server string `json:"server,omitempty"`
	TaskID int64  `json:"taskId,omitempty"`
}

// UpdateStatus is the staged update.
type UpdateStatus struct {
	Target         string `json:"target,omitempty"`
	Revision       int64  `json:"revision,omitempty"`
	Phase          string `json:"phase,omitempty"`
	AwaitingServer string `json:"awaitingServer,omitempty"`
	// RunID is the id of the task cluster.upgrade.image that the operator started for this revision; it is written before anything else is done after the start.
	RunID int64 `json:"runId,omitempty"`
	// ReleasedRevision is the controller-revision-hash of the StatefulSet template that carries the new image, as the operator read it back after it released the template.
	ReleasedRevision string `json:"releasedRevision,omitempty"`
	// ImageDigest is the digest of the image that the person approved for this revision. While the update runs the template is made from Target and this digest, whatever the resource says
	// meanwhile.
	ImageDigest string `json:"imageDigest,omitempty"`
	// RunnerImageDigest is the digest of the runner image that the person approved (cdc.enabled).
	RunnerImageDigest string `json:"runnerImageDigest,omitempty"`
	// ImageCheck is the result of the image check that update.imageCheck: Pod asks for before the start (design kubernetes-upgrade-image-run.md, section 14).
	// +optional
	ImageCheck *ImageCheckStatus `json:"imageCheck,omitempty"`
}

// The phases of the image check.
const (
	ImageCheckRunning = "Running"
	ImageCheckPassed  = "Passed"
	ImageCheckFailed  = "Failed"
)

// ImageCheckStatus is what the operator remembers of the image check of the staged revision: it is repeated when the revision or the approved digest changes, a failed check no
// sooner than two minutes after it ended, and a passed one after an hour.
type ImageCheckStatus struct {
	// +kubebuilder:validation:Enum=Running;Passed;Failed
	Phase string `json:"phase,omitempty"`
	// Revision is the staged revision that was checked.
	Revision int64 `json:"revision,omitempty"`
	// ImageDigest is the digest that was checked.
	ImageDigest string `json:"imageDigest,omitempty"`
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`
	// +optional
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`
	// Message names each node that failed and why (the registry's own answer), or the nodes that passed. It holds no secret and no log line.
	Message string `json:"message,omitempty"`
}

// AutoFailoverStatus is the cluster's setting as read from kingresd.
type AutoFailoverStatus struct {
	// +optional
	Enabled bool `json:"enabled"`
}

// AlertsStatus counts the alerts of kingresd.
type AlertsStatus struct {
	Critical int32 `json:"critical"`
	Warning  int32 `json:"warning"`
}

// KingresCluster is a KingresDB cluster on Kubernetes.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:metadata:annotations="helm.sh/resource-policy=keep"
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:printcolumn:name="Servers",type=integer,JSONPath=`.spec.servers`
// +kubebuilder:printcolumn:name="Version",type=string,JSONPath=`.status.version`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="self.metadata.name.size() + string(self.spec.servers - 1).size() <= 45",message="the name is too long: the server id <name>-<n>.kingres-hl.<namespace>.svc may not exceed 63 characters"
type KingresCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   KingresClusterSpec   `json:"spec"`
	Status KingresClusterStatus `json:"status,omitempty"`
}

// KingresClusterList is a list of clusters.
//
// +kubebuilder:object:root=true
type KingresClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KingresCluster `json:"items"`
}

func init() {
	SchemeBuilder.Register(&KingresCluster{}, &KingresClusterList{})
}
