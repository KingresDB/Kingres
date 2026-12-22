// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package v1alpha1

import (
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// MaxServerIDLength is the longest server id kingresd accepts (design F9).
const MaxServerIDLength = 63

// HeadlessServiceName is the fixed name of the headless Service (design 6): a
// namespace holds one cluster.
const HeadlessServiceName = "kingres-hl"

var memoryRE = regexp.MustCompile(`^([1-9][0-9]*)(Mi|Gi|Ti)$`)

// MemoryMiB parses a memory quantity with the suffix Mi, Gi or Ti.
func MemoryMiB(q string) (int64, error) {
	m := memoryRE.FindStringSubmatch(q)
	if m == nil {
		return 0, fmt.Errorf("%q must be a whole number with the suffix Mi, Gi or Ti", q)
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, err
	}
	switch m[2] {
	case "Ti":
		return n * 1024 * 1024, nil
	case "Gi":
		return n * 1024, nil
	}
	return n, nil
}

// ServerID is the id of server i: <pod>.kingres-hl.<namespace>.svc (K2).
func ServerID(name string, i int32, namespace string) string {
	return fmt.Sprintf("%s-%d.%s.%s.svc", name, i, HeadlessServiceName, namespace)
}

// QuotaMiB is the memory quota given to initCluster and joinCluster (design
// section 12): floor(limit x 0.5 / (1 + standbysPerGroup)), at least 512. It is
// the same formula as the chart's.
func QuotaMiB(limitMiB int64, standbysPerGroup int32) int64 {
	q := limitMiB / 2 / int64(1+standbysPerGroup)
	if q < 512 {
		return 512
	}
	return q
}

// FormationComplete reports whether the formation record says Complete; after
// that the values of initial and replication are frozen.
func (c *KingresCluster) FormationComplete() bool {
	return c.Status.Formation.Phase == "Complete"
}

// Validate re-checks the rules of the CRD (the CRD installed in a cluster can
// be older than the operator) and the rules that the CRD cannot express: the
// namespace is not visible to a CEL rule on the object, and the values frozen
// by the formation need the status. old is the last accepted spec (the
// operator keeps it in an annotation of the status; nil when there is none).
// It returns every problem, so that the Blocked condition says them all.
func (c *KingresCluster) Validate(old *KingresClusterSpec) []string {
	var p []string
	s := &c.Spec
	add := func(f string, a ...any) { p = append(p, fmt.Sprintf(f, a...)) }

	if s.Servers < 1 || s.Servers > 99 {
		add("servers must be between 1 and 99")
	}
	if s.Servers == 2 && !s.AcceptTwoServers {
		add("servers: 2 cannot survive the loss of one server; use 3, or set acceptTwoServers")
	}
	if s.PostgresMajor != 18 && s.PostgresMajor != 19 {
		add("postgresMajor must be 18 or 19")
	}
	if !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$`).MatchString(s.Version) {
		add("version %q is not a KingresDB version", s.Version)
	}
	if s.Servers >= 1 {
		if id := ServerID(c.Name, s.Servers-1, c.Namespace); len(id) > MaxServerIDLength {
			add("the longest server id %q has %d characters; it may not exceed %d", id, len(id), MaxServerIDLength)
		}
	}
	if s.Replication.StandbysPerGroup < 0 || s.Replication.StandbysPerGroup > 8 {
		add("replication.standbysPerGroup must be between 0 and 8")
	}
	mem, err := MemoryMiB(s.Resources.Memory)
	if err != nil {
		add("resources.memory: %v", err)
	} else if min := 1024 * int64(1+s.Replication.StandbysPerGroup); mem < min {
		add("resources.memory %s is below 1 GiB x (1 + standbysPerGroup) = %d MiB", s.Resources.Memory, min)
	}
	if _, err := MemoryMiB(s.Storage.Size); err != nil {
		add("storage.size: %v", err)
	}
	if s.Image.Digest != "" && !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(s.Image.Digest) {
		add("image.digest must be sha256: and 64 hexadecimal characters")
	}
	switch s.TLS.Mode {
	case "", "operator":
	case "secret":
		if s.TLS.SecretName == "" {
			add("tls.secretName is required with tls.mode secret")
		}
	case "certManager":
		if s.TLS.IssuerRef == nil || s.TLS.IssuerRef.Name == "" {
			add("tls.issuerRef.name is required with tls.mode certManager")
		}
	default:
		add("tls.mode must be operator, certManager or secret")
	}

	for i, r := range s.Initial.NetworkRules {
		if msg := checkNetworkRuleSource(r.Source); msg != "" {
			add("initial.networkRules[%d].source %q: %s", i, r.Source, msg)
		}
	}

	ing := s.Services.Console.Ingress
	if ing.Enabled {
		if ing.ClassName == "" || ing.Host == "" || ing.TLSSecretName == "" {
			add("the console Ingress needs className, host and tlsSecretName")
		}
		if len(ing.AllowedSourceRanges) == 0 {
			add("the console Ingress needs allowedSourceRanges")
		}
		if (ing.Preset == "" || ing.Preset == "generic") && !ing.SourceRangesEnforcedExternally {
			add("the preset generic enforces no source range: use nginx or traefik, or set sourceRangesEnforcedExternally to say that you enforce them outside the operator")
		}
		if len(ing.TrustedProxyRanges) == 0 {
			add("the console Ingress needs trustedProxyRanges")
		}
		if !s.NetworkPolicy.Enabled {
			add("the console Ingress with trustedProxyRanges needs the network policy")
		}
	}
	for _, r := range ing.TrustedProxyRanges {
		if r == "0.0.0.0/0" || r == "::/0" {
			add("trustedProxyRanges may not hold %s", r)
		} else if p, err := netip.ParsePrefix(r); err != nil {
			add("trustedProxyRanges: %q is not a network in CIDR form (for example 10.42.0.0/16)", r)
		} else {
			if min := map[bool]int{true: 8, false: 32}[p.Addr().Unmap().Is4()]; p.Bits() < min {
				add("trustedProxyRanges: %s is wider than /8 (IPv4) or /32 (IPv6): name the network of the controller pods", r)
			}
		}
	}
	for k := range ing.Annotations {
		if why := ForbiddenIngressAnnotation(k); why != "" {
			add("services.console.ingress.annotations: %s is refused: %s", k, why)
		}
	}
	if len(ing.TrustedProxyRanges) > 16 {
		add("trustedProxyRanges has more than 16 entries")
	}

	// An update needs a digest (A3): a tag alone is refused.
	if a := s.Update.Approve; a.Revision > 0 && a.ImageDigest == "" {
		add("update.approve.imageDigest is required: a tag alone is refused")
	}
	if a := s.Update.Approve; a.Revision > 0 && s.Cdc.Enabled && a.RunnerImageDigest == "" {
		add("update.approve.runnerImageDigest is required with cdc.enabled: the pod gets the server image and the runner image of the target version at the same moment, and a tag alone is refused")
	}
	if a := s.Update.Approve; a.RunnerImageDigest != "" && !runnerDigestR.MatchString(a.RunnerImageDigest) {
		add("update.approve.runnerImageDigest must be sha256: and 64 hexadecimal characters")
	}
	p = append(p, s.ValidateCdc()...)

	if old != nil {
		if old.PostgresMajor != 0 && old.PostgresMajor != s.PostgresMajor {
			add("postgresMajor is immutable (%d to %d): there is no move between majors", old.PostgresMajor, s.PostgresMajor)
		}
		if old.Image.Variant != "" && old.Image.Variant != s.Image.Variant {
			add("image.variant is immutable")
		}
		if oldMem, err := MemoryMiB(old.Storage.Size); err == nil {
			if newMem, err := MemoryMiB(s.Storage.Size); err == nil && newMem < oldMem {
				add("storage.size cannot be lowered")
			}
		}
		if c.FormationComplete() {
			if old.Replication != s.Replication {
				add("replication is applied once at the formation and cannot change after it")
			}
			if !initialEqual(old.Initial, s.Initial) {
				add("initial is applied once at the formation and cannot change after it")
			}
		}
		if s.Servers < old.Servers && old.Servers-s.Servers > 1 {
			add("servers cannot drop by more than one at a time (%d to %d): the operator drains one server per step", old.Servers, s.Servers)
		}
	}
	return p
}

func initialEqual(a, b InitialSpec) bool {
	if a.ClusterName != b.ClusterName || a.Durability != b.Durability || a.Sharding != b.Sharding ||
		a.Ledger != b.Ledger || a.AutoFailover != b.AutoFailover || a.CAKeyEscrow != b.CAKeyEscrow ||
		len(a.NetworkRules) != len(b.NetworkRules) {
		return false
	}
	for i := range a.NetworkRules {
		if a.NetworkRules[i] != b.NetworkRules[i] {
			return false
		}
	}
	return true
}

// Summary joins problems for a condition message.
func Summary(problems []string) string { return strings.Join(problems, "; ") }

// checkNetworkRuleSource says what is wrong with the network of an initial network rule ("" when it is fine). The limits are those
// of the setup of kingresd, which refuses anything else: a network, never every address, at least /8 (IPv4) or /32 (IPv6).
func checkNetworkRuleSource(src string) string {
	p, err := netip.ParsePrefix(src)
	switch {
	case err != nil:
		return "must be a network in CIDR notation, for example 10.244.0.0/16"
	case p.Addr().Is6() && p.Addr().As16()[0] == 0:
		return "an IPv6 network that overlaps ::/8 is not accepted (it holds ::1 and the IPv4 addresses in IPv6 form); write the IPv4 network"
	case p.Addr().Is4() && p.Bits() < 8:
		return "too wide: the network must be at least /8"
	case p.Addr().Is6() && p.Bits() < 32:
		return "too wide: the network must be at least /32"
	case p != p.Masked():
		return "has host bits set: write the network (" + p.Masked().String() + ")"
	}
	return ""
}

// MaskedRange is the network to use for a range of the console Ingress: a CIDR with host bits set (10.42.7.9/16) gives its network
// (10.42.0.0/16); anything else (a network without host bits, a bare address) is returned as it is. kingresd masks its trusted proxies
// and nginx masks its source ranges, so such a value has always worked and is not refused (initial.networkRules is, because
// kingresd refuses it); the operator passes the network on and says so in the condition RangesMasked.
func MaskedRange(r string) string {
	if p, err := netip.ParsePrefix(r); err == nil && p != p.Masked() {
		return p.Masked().String()
	}
	return r
}

// MaskedRanges lists the ranges of the console Ingress that have host bits set, as "path value: network".
func (c *KingresCluster) MaskedRanges() []string {
	ing := c.Spec.Services.Console.Ingress
	var out []string
	for _, r := range ing.AllowedSourceRanges {
		if m := MaskedRange(r); m != r {
			out = append(out, fmt.Sprintf("allowedSourceRanges %s: %s", r, m))
		}
	}
	for _, r := range ing.TrustedProxyRanges {
		if m := MaskedRange(r); m != r {
			out = append(out, fmt.Sprintf("trustedProxyRanges %s: %s", r, m))
		}
	}
	return out
}

// MaskedRangeList applies MaskedRange to every entry.
func MaskedRangeList(in []string) []string {
	out := make([]string, len(in))
	for i, r := range in {
		out[i] = MaskedRange(r)
	}
	return out
}
