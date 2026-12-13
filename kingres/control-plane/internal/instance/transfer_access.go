// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"fmt"
	"net/netip"
)

// MaxTargetAddresses bounds the addresses that one outgoing transfer may name for its target.
const MaxTargetAddresses = 16

// Narrowest networks that a transfer may name at all. A network between these and the /24 (IPv4) or /64 (IPv6) of TransferRule needs the acknowledgement
// wide_target_network; a network below these is refused: it would admit a large part of the Internet.
const (
	hardMinTargetPrefix4 = 8
	hardMinTargetPrefix6 = 32
)

// TargetAddressError is the refusal of one address of the list: Index is the position in the list the caller gave, Code is out_of_range, pattern or duplicate.
type TargetAddressError struct {
	Index   int
	Message string
	Code    string
}

// ParseTargetAddresses reads the addresses that a transfer names for its target: each is an address (a network of one) or a network in CIDR notation. A network with
// host bits set is refused with the network to write (as the network rules are, at the setup of a cluster). The result is the canonical text of each network, in the
// order given, without a repeat. The refusals name the position of the address.
func ParseTargetAddresses(list []string) ([]string, []TargetAddressError) {
	var out []string
	var errs []TargetAddressError
	seen := map[string]bool{}
	bad := func(i int, code, format string, a ...any) {
		errs = append(errs, TargetAddressError{Index: i, Message: fmt.Sprintf(format, a...), Code: code})
	}
	if len(list) > MaxTargetAddresses {
		bad(MaxTargetAddresses, "out_of_range", "at most %d addresses", MaxTargetAddresses)
	}
	for i, s := range list {
		if i >= MaxTargetAddresses {
			break
		}
		var p netip.Prefix
		if a, err := netip.ParseAddr(s); err == nil {
			if a.Zone() != "" {
				bad(i, "pattern", "an address with a zone is not accepted")
				continue
			}
			a = a.Unmap()
			p = netip.PrefixFrom(a, a.BitLen())
		} else if q, err := netip.ParsePrefix(s); err == nil {
			p = q
		} else {
			bad(i, "pattern", "must be an address or a network in CIDR notation (not all)")
			continue
		}
		if p.Addr().Is4In6() {
			// ::ffff:a.b.c.d/n is the IPv4 network of the same address.
			p = netip.PrefixFrom(p.Addr().Unmap(), max(p.Bits()-96, 0))
		}
		switch {
		case p.Addr().IsUnspecified(), p.Addr().IsMulticast():
			bad(i, "out_of_range", "an unspecified or multicast address cannot be the address of a target")
			continue
		case p.Addr().Is4() && p.Bits() < hardMinTargetPrefix4, p.Addr().Is6() && p.Bits() < hardMinTargetPrefix6:
			bad(i, "out_of_range", "too wide: at least /%d for IPv4 and /%d for IPv6", hardMinTargetPrefix4, hardMinTargetPrefix6)
			continue
		case p != p.Masked():
			bad(i, "pattern", "has host bits set: write the network (%s)", p.Masked())
			continue
		}
		if seen[p.String()] {
			bad(i, "duplicate", "is listed twice")
			continue
		}
		seen[p.String()] = true
		out = append(out, p.String())
	}
	return out, errs
}

// WideTargetNetworks returns the networks of a list (canonical, as ParseTargetAddresses gives it) that need the acknowledgement wide_target_network: wider than /24
// for IPv4 and /64 for IPv6.
func WideTargetNetworks(addrs []string) []string {
	var wide []string
	for _, s := range addrs {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			continue
		}
		floor := minTransferPrefix6
		if p.Addr().Is4() {
			floor = minTransferPrefix4
		}
		if p.Bits() < floor {
			wide = append(wide, s)
		}
	}
	return wide
}

// TransferAccessRules returns the rules of one transfer: with addresses, a rule that admits the role to the database from each of them and a rule that refuses the
// role everything else; with none, the one rule that refuses the role every connection without TLS and every physical replication connection (the role is then admitted
// by the rules of the administrator, which the preflight says to the person who starts the transfer). wide is the acknowledgement wide_target_network.
func TransferAccessRules(database, role string, addrs []string, wide bool) ([]TransferRule, error) {
	var rules []TransferRule
	for _, a := range addrs {
		rules = append(rules, TransferRule{Database: database, Role: role, Address: a, Wide: wide})
	}
	if len(addrs) == 0 {
		rules = append(rules, TransferRule{Role: role, Kind: TransferRejectNoTLS})
	} else {
		rules = append(rules, TransferRule{Role: role, Kind: TransferRejectOther})
	}
	if err := (TransferRules{Rules: rules}).Validate(); err != nil {
		return nil, err
	}
	return rules, nil
}

// placeholderTransferRole stands for the role of a transfer that is not made yet when the preflight asks whether the rules would let the target in.
const placeholderTransferRole = "kingres_xfer_1"

// TargetAddressesTurnedAway says which of the addresses (canonical networks) the rules of this server would not admit the role of a transfer from, with the transfer
// rules in place: a rule of a peer's network that holds for every role (it comes first and asks for a certificate), or no rule that admits a password over TLS (AcceptsTransferRole). The first
// address of each network is tried, and a network that overlaps the network of a peer is turned away as a whole, because a client of that network that is not a peer
// would meet the certificate rule. A rule set that cannot be rendered is an error.
func TargetAddressesTurnedAway(rules []HBARule, tlsRequired bool, nodes NodeTrust, database string, addrs []string) ([]string, error) {
	tr, err := TransferAccessRules(database, placeholderTransferRole, addrs, true)
	if err != nil {
		return nil, err
	}
	text, err := RenderHBAFull(rules, tlsRequired, nodes, TransferRules{Rules: tr})
	if err != nil {
		return nil, err
	}
	var away []string
	for _, s := range addrs {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, err
		}
		turned := false
		if m, ok := AcceptsTransferRole(text, database, placeholderTransferRole, p.Addr()); !ok || m.Method != "scram-sha-256" {
			turned = true
		}
		for _, peer := range nodes.Peers {
			if len(peer.Roles) > 0 {
				continue // the certificate rules of this peer are for named roles, never for the role of a transfer
			}
			for _, c := range peer.CIDRs {
				if q, err := netip.ParsePrefix(c); err == nil && q.Overlaps(p) {
					turned = true
				}
			}
		}
		if turned {
			away = append(away, s)
		}
	}
	return away, nil
}

// DatabaseNameFitsHBA says whether pg_hba.conf can carry the name of a database (the access rules of a transfer name it): a name with a space, a comma, a quote, a
// number sign or a backslash, or one that starts with + or @, cannot, and the start of a transfer of that database is refused at the preflight.
func DatabaseNameFitsHBA(name string) error {
	_, err := hbaName(name)
	return err
}
