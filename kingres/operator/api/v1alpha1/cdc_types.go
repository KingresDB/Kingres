// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package v1alpha1

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
)

// Change data capture on Kubernetes (design docs/design/cdc-kubernetes.md, ADR 0086). Everything here is additive and optional: with cdc.enabled false the pod template is the
// template of 0.5.x, byte for byte (the golden test of K12). The operator builds the pod and never runs a mirror (K7); the runner of the Debezium kinds is a sidecar container of
// every server pod, in its own image.

// Defaults of the sidecar (the CRD gives the same ones; the methods below apply them to a resource that was written without them).
const (
	DefaultCdcRunnerImage       = "kingres/cdc-runner"
	DefaultCdcHeapMB      int32 = 512
	DefaultCdcMaxRunners  int32 = 2
	DefaultCdcCPU               = "500m"
	DefaultCdcStateSize         = "512Mi"
	// CdcRuntimeMiB is what a runner needs beyond its heap: the JVM's own memory, the driver and the thread stacks (the unit of a host uses the same figure).
	CdcRuntimeMiB int64 = 512
	// CdcLauncherMiB is the launcher's own share.
	CdcLauncherMiB int64 = 128
)

// CdcSpec switches the runner sidecar on and sizes it.
//
// +kubebuilder:validation:XValidation:rule="!has(self.enabled) || !self.enabled || (has(self.runner) && has(self.runner.digest) && size(self.runner.digest) > 0)",message="cdc.runner.digest is required with cdc.enabled: a tag alone is refused"
// +kubebuilder:validation:XValidation:rule="!has(self.drivers) || self.drivers.all(a, self.drivers.exists_one(b, b.kind == a.kind && b.url.split('/')[size(b.url.split('/')) - 1] == a.url.split('/')[size(a.url.split('/')) - 1]))",message="cdc.drivers: at most one entry per kind and file name"
type CdcSpec struct {
	// Enabled adds the sidecar and its volumes to the pod template. It is not immutable, but a change of it changes the template and is staged (RestartRequired): nothing restarts.
	// A change that disables it is not carried out while the product reports an active mirror.
	// +optional
	Enabled bool `json:"enabled,omitempty"`
	// +optional
	Runner CdcRunnerSpec `json:"runner,omitempty"`
	// Drivers are JDBC drivers (Oracle, IBM Db2, MySQL) that an init container downloads before the pod starts, checks against the SHA-256 given here and hands to
	// kingres-cdc-driver. The other path is a derived runner image (guide). At most 6.
	// +kubebuilder:validation:MaxItems=6
	// +optional
	Drivers []CdcDriverSpec `json:"drivers,omitempty"`
	// +optional
	Egress CdcEgressSpec `json:"egress,omitempty"`
}

// CdcRunnerSpec is the sidecar container.
//
// +kubebuilder:validation:XValidation:rule="!has(self.resources) || !has(self.resources.memory) || size(self.resources.memory) == 0 || int(self.resources.memory.substring(0, size(self.resources.memory) - 2)) * (self.resources.memory.endsWith('Gi') ? 1024 : 1) >= (has(self.maxRunners) ? self.maxRunners : 2) * ((has(self.heapMB) ? self.heapMB : 512) + 512) + 128",message="cdc.runner.resources.memory is below the floor maxRunners x (heapMB + 512 MiB) + 128 MiB"
type CdcRunnerSpec struct {
	// Image is the repository of the runner image; the tag is the version of the cluster (spec.version), so a pod never has a sidecar of another version than its server.
	// +kubebuilder:default="kingres/cdc-runner"
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Image string `json:"image,omitempty"`
	// Digest is the digest of the runner image of the version. Required with cdc.enabled, and for an update (update.approve.runnerImageDigest).
	// +kubebuilder:validation:Pattern=`^(sha256:[0-9a-f]{64})?$`
	// +optional
	Digest string `json:"digest,omitempty"`
	// HeapMB is the heap of one runner (the launcher accepts 128 to 1024).
	// +kubebuilder:validation:Minimum=128
	// +kubebuilder:validation:Maximum=1024
	// +kubebuilder:default=512
	// +optional
	HeapMB int32 `json:"heapMB,omitempty"`
	// MaxRunners is the most runners (JVMs, one per mirror) at once in one pod. The product's cdc.maxMirrors is clamped to it by kingresd.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=16
	// +kubebuilder:default=2
	// +optional
	MaxRunners int32 `json:"maxRunners,omitempty"`
	// +optional
	Resources CdcResourcesSpec `json:"resources,omitempty"`
	// StateSize is the size limit of the cache volume of the runner (the schema history cache and the JVM's temporary directory).
	// +kubebuilder:validation:Pattern=`^[1-9][0-9]*(Mi|Gi)$`
	// +kubebuilder:validation:MaxLength=12
	// +kubebuilder:default="512Mi"
	// +optional
	StateSize string `json:"stateSize,omitempty"`
}

// CdcResourcesSpec is the size of the sidecar.
type CdcResourcesSpec struct {
	// Memory is the limit and the request (equal). The default and the floor are maxRunners x (heapMB + 512 MiB) + 128 MiB.
	// +kubebuilder:validation:Pattern=`^([1-9][0-9]*(Mi|Gi))?$`
	// +kubebuilder:validation:MaxLength=12
	// +optional
	Memory string `json:"memory,omitempty"`
	// CPU is the request; there is no limit (a limit throttles a JVM).
	// +kubebuilder:default="500m"
	// +kubebuilder:validation:MaxLength=16
	// +optional
	CPU string `json:"cpu,omitempty"`
}

// CdcDriverSpec is one driver for the init container.
type CdcDriverSpec struct {
	// +kubebuilder:validation:Enum=oracle;db2;mysql
	Kind string `json:"kind"`
	// URL is an https URL that carries no login; the file name is the last element of its path and ends in .jar.
	// +kubebuilder:validation:Pattern=`^https://[^/@?#\s]+(/[^\s]*)?$`
	// +kubebuilder:validation:MaxLength=512
	URL string `json:"url"`
	// SHA256 is the digest of the file; the init container refuses a file that differs and the pod does not start.
	// +kubebuilder:validation:Pattern=`^[0-9a-fA-F]{64}$`
	SHA256 string `json:"sha256"`
	// AuthSecret names a Secret with the keys username and password for a private mirror; it is mounted into the init container only.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	AuthSecret string `json:"authSecret,omitempty"`
}

// CdcEgressSpec is the opt-in restriction of what the pods may connect to.
type CdcEgressSpec struct {
	// Restrict adds an egress section to the pod's NetworkPolicy: the servers among themselves, the cluster's DNS and the destinations of Allow; nothing else leaves the pod
	// (so the anchors and backup targets must be in Allow too). Off: nothing changes.
	// +optional
	Restrict bool `json:"restrict,omitempty"`
	// +kubebuilder:validation:MaxItems=64
	// +optional
	Allow []CdcEgressAllow `json:"allow,omitempty"`
}

// CdcEgressAllow is one destination.
//
// +kubebuilder:validation:XValidation:rule="isCIDR(self.cidr)",message="cidr must be a network in CIDR form, for example 10.20.0.0/24"
// +kubebuilder:validation:XValidation:rule="size(self.cidr.split('/')) != 2 || int(self.cidr.split('/')[1]) >= (self.cidr.contains(':') ? 32 : 8)",message="cidr may not be wider than /8 (IPv4) or /32 (IPv6), and never 0.0.0.0/0 or ::/0"
type CdcEgressAllow struct {
	// +kubebuilder:validation:MaxLength=64
	CIDR string `json:"cidr"`
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:Minimum=1
	// +kubebuilder:validation:items:Maximum=65535
	Ports []int32 `json:"ports"`
}

// SecretsSpec names the Secret of the root key of the credential store.
type SecretsSpec struct {
	// KeySecret names a Secret with the key `key` that is mounted read-only (mode 0400) into kingresd only, and becomes the setting secrets-key-file. Without it the key sits beside the
	// sealed files on the data volume, so a copy of the claim carries both. A Secret that is missing leaves the stored credentials unreadable (credential_missing); the store never makes a new key.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	KeySecret string `json:"keySecret,omitempty"`
}

// ---------------------------------------------------------------------------
// Status.

// Condition types of change data capture (design 7). They are information: they block nothing and never restart anything (K8).
const (
	// ConditionCdcRunnerReady is true when every server's sidecar reports a ready runner.
	ConditionCdcRunnerReady = "CdcRunnerReady"
	// ConditionCdcDriversDiffer says that two servers report different driver digests.
	ConditionCdcDriversDiffer = "CdcDriversDiffer"
	// ConditionCdcImageMismatch says that a sidecar's version is not its server's (during an image run: expected).
	ConditionCdcImageMismatch = "CdcImageMismatch"
	// ConditionCdcSidecarMissing says that mirrors are active and the resource has no sidecar: a mirror needs a leader that has one.
	ConditionCdcSidecarMissing = "CdcSidecarMissing"
	// ConditionCdcDisableRefused says that cdc.enabled: false was not carried out because mirrors are active (the template keeps the sidecar).
	ConditionCdcDisableRefused = "CdcDisableRefused"
)

// The state of a server's sidecar in the status.
const (
	CdcRunnerReady        = "Ready"
	CdcRunnerAbsent       = "Absent"
	CdcRunnerIncompatible = "Incompatible"
	CdcRunnerUnreachable  = "Unreachable"
)

// CdcStatus is what the operator read of change data capture from kingresd (listCdcServers, listCdcMirrors). Ids, versions and counts only: never a credential, never a source address.
type CdcStatus struct {
	// +optional
	Enabled bool `json:"enabled,omitempty"`
	// RunnerImageDigest is the digest the template has.
	// +optional
	RunnerImageDigest string `json:"runnerImageDigest,omitempty"`
	// +optional
	Servers []CdcServerStatus `json:"servers,omitempty"`
	// +optional
	Mirrors CdcMirrorsStatus `json:"mirrors,omitempty"`
}

// CdcServerStatus is one server's sidecar.
type CdcServerStatus struct {
	Name string `json:"name"`
	// +kubebuilder:validation:Enum=Ready;Absent;Incompatible;Unreachable
	Runner string `json:"runner"`
	// +optional
	Protocol int32 `json:"protocol,omitempty"`
	// Version is the version the sidecar reports.
	// +optional
	Version string `json:"version,omitempty"`
	// +optional
	Drivers []CdcDriverStatus `json:"drivers,omitempty"`
	// +optional
	Runners int32 `json:"runners,omitempty"`
}

// CdcDriverStatus is a driver as the sidecar reports it.
type CdcDriverStatus struct {
	Kind   string `json:"kind"`
	File   string `json:"file"`
	Digest string `json:"digest"`
}

// CdcMirrorsStatus counts the mirrors.
type CdcMirrorsStatus struct {
	Active int32 `json:"active"`
	Paused int32 `json:"paused"`
}

// ---------------------------------------------------------------------------
// The values with their defaults, for the builder and the checks.

// RunnerImageRepository is the repository of the runner image.
func (c *CdcSpec) RunnerImageRepository() string {
	if c.Runner.Image != "" {
		return c.Runner.Image
	}
	return DefaultCdcRunnerImage
}

// HeapMB is the heap of one runner.
func (c *CdcSpec) HeapMB() int32 {
	if c.Runner.HeapMB != 0 {
		return c.Runner.HeapMB
	}
	return DefaultCdcHeapMB
}

// MaxRunners is the most runners in one pod.
func (c *CdcSpec) MaxRunners() int32 {
	if c.Runner.MaxRunners != 0 {
		return c.Runner.MaxRunners
	}
	return DefaultCdcMaxRunners
}

// RunnerMemoryFloorMiB is maxRunners x (heapMB + 512) + 128: the least the sidecar may have.
func (c *CdcSpec) RunnerMemoryFloorMiB() int64 {
	return int64(c.MaxRunners())*(int64(c.HeapMB())+CdcRuntimeMiB) + CdcLauncherMiB
}

// RunnerMemory is the memory limit and request of the sidecar: the given one, or the floor.
func (c *CdcSpec) RunnerMemory() string {
	if c.Runner.Resources.Memory != "" {
		return c.Runner.Resources.Memory
	}
	return fmt.Sprintf("%dMi", c.RunnerMemoryFloorMiB())
}

// RunnerCPU is the CPU request of the sidecar.
func (c *CdcSpec) RunnerCPU() string {
	if c.Runner.Resources.CPU != "" {
		return c.Runner.Resources.CPU
	}
	return DefaultCdcCPU
}

// StateSize is the size limit of the cache volume.
func (c *CdcSpec) StateSize() string {
	if c.Runner.StateSize != "" {
		return c.Runner.StateSize
	}
	return DefaultCdcStateSize
}

// DriverFileName is the name a driver file gets: the last element of the path of its URL.
func DriverFileName(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	i := strings.LastIndex(u.Path, "/")
	return u.Path[i+1:]
}

var (
	sha256HexRE   = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	driverFileRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*\.jar$`)
	dnsSubdomain  = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)
	runnerDigestR = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// ValidateCdc re-checks the rules of the CRD for change data capture (the CRD in a cluster can be older than the operator) and returns every problem.
func (s *KingresClusterSpec) ValidateCdc() []string {
	var p []string
	add := func(f string, a ...any) { p = append(p, fmt.Sprintf(f, a...)) }
	c := &s.Cdc
	if c.Enabled {
		if !runnerDigestR.MatchString(c.Runner.Digest) {
			add("cdc.runner.digest is required with cdc.enabled, as sha256: and 64 hexadecimal characters: a tag alone is refused")
		}
	} else if c.Runner.Digest != "" && !runnerDigestR.MatchString(c.Runner.Digest) {
		add("cdc.runner.digest must be sha256: and 64 hexadecimal characters")
	}
	if c.Runner.HeapMB != 0 && (c.Runner.HeapMB < 128 || c.Runner.HeapMB > 1024) {
		add("cdc.runner.heapMB must be between 128 and 1024")
	}
	if c.Runner.MaxRunners != 0 && (c.Runner.MaxRunners < 1 || c.Runner.MaxRunners > 16) {
		add("cdc.runner.maxRunners must be between 1 and 16")
	}
	if m := c.Runner.Resources.Memory; m != "" {
		mi, err := MemoryMiB(m)
		switch {
		case err != nil || strings.HasSuffix(m, "Ti"):
			add("cdc.runner.resources.memory must be a whole number with the suffix Mi or Gi")
		case mi < c.RunnerMemoryFloorMiB():
			add("cdc.runner.resources.memory %s is below the floor %d MiB = maxRunners %d x (heapMB %d + 512) + 128", m, c.RunnerMemoryFloorMiB(), c.MaxRunners(), c.HeapMB())
		}
	}
	if st := c.Runner.StateSize; st != "" {
		mi, err := MemoryMiB(st)
		switch {
		case err != nil || strings.HasSuffix(st, "Ti"):
			add("cdc.runner.stateSize must be a whole number with the suffix Mi or Gi")
		case mi < 256:
			add("cdc.runner.stateSize %s is below 256 Mi", st)
		}
	}
	if c.Egress.Restrict && !s.NetworkPolicy.Enabled {
		add("cdc.egress.restrict needs networkPolicy.enabled: the egress rules are part of the NetworkPolicy, and without it nothing is restricted")
	}
	if len(c.Drivers) > 6 {
		add("cdc.drivers has more than 6 entries")
	}
	auth := map[string]string{}
	seen := map[string]bool{}
	for i, d := range c.Drivers {
		switch d.Kind {
		case "oracle", "db2", "mysql":
		default:
			add("cdc.drivers[%d].kind %q is not oracle, db2 or mysql", i, d.Kind)
		}
		u, err := url.Parse(d.URL)
		switch {
		case err != nil || u.Scheme != "https" || u.Host == "":
			add("cdc.drivers[%d].url must be an https URL", i)
		case u.User != nil || strings.Contains(u.Host, "@"):
			add("cdc.drivers[%d].url must not carry a login: use authSecret", i)
		default:
			n := DriverFileName(d.URL)
			if !driverFileRE.MatchString(n) {
				add("cdc.drivers[%d].url: the path must end in a plain file name that ends in .jar, got %q", i, n)
			} else if k := d.Kind + "/" + n; seen[k] {
				add("cdc.drivers[%d]: more than one entry for %s", i, k)
			} else {
				seen[k] = true
			}
		}
		if !sha256HexRE.MatchString(d.SHA256) {
			add("cdc.drivers[%d].sha256 must be 64 hexadecimal characters", i)
		}
		if d.AuthSecret != "" && !dnsSubdomain.MatchString(d.AuthSecret) {
			add("cdc.drivers[%d].authSecret %q is not a Secret name", i, d.AuthSecret)
		}
		if d.AuthSecret != "" {
			if prev, ok := auth[d.Kind]; ok && prev != d.AuthSecret {
				add("cdc.drivers[%d]: the drivers of kind %s name two different authSecrets (one login per kind)", i, d.Kind)
			}
			auth[d.Kind] = d.AuthSecret
		}
	}
	if len(c.Egress.Allow) > 64 {
		add("cdc.egress.allow has more than 64 entries")
	}
	for i, a := range c.Egress.Allow {
		pf, err := netip.ParsePrefix(a.CIDR)
		switch {
		case err != nil:
			add("cdc.egress.allow[%d].cidr %q is not a network in CIDR form (for example 10.20.0.0/24)", i, a.CIDR)
		case pf.Bits() < map[bool]int{true: 8, false: 32}[pf.Addr().Unmap().Is4()]:
			add("cdc.egress.allow[%d].cidr %s is wider than /8 (IPv4) or /32 (IPv6): name the network of the source", i, a.CIDR)
		}
		if len(a.Ports) == 0 || len(a.Ports) > 16 {
			add("cdc.egress.allow[%d].ports needs 1 to 16 ports", i)
		}
		for _, port := range a.Ports {
			if port < 1 || port > 65535 {
				add("cdc.egress.allow[%d].ports: %d is not a port", i, port)
			}
		}
	}
	if k := s.Secrets.KeySecret; k != "" && !dnsSubdomain.MatchString(k) {
		add("secrets.keySecret %q is not a Secret name", k)
	}
	return p
}
