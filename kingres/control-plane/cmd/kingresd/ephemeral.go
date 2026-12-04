// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
)

const (
	ephemeralRangeFile  = "/proc/sys/net/ipv4/ip_local_port_range"
	ephemeralReservedFS = "/proc/sys/net/ipv4/ip_local_reserved_ports"
)

// portSpan is a port or a range of ports that a setting names.
type portSpan struct {
	name   string
	lo, hi int
}

// ephemeralWarning says, for the ports kingresd and its instances listen on, which of them lie in the range that the kernel gives to the source ports of
// outgoing connections (and are not reserved from it): a connection can then hold such a port when the instance binds it, and PostgreSQL only warns that it
// could not bind that address. "" when there is nothing to say, the files cannot be read (not Linux) or the settings name no such port. rangeFile and
// reservedFile are the proc files (parameters for the tests).
func ephemeralWarning(rangeFile, reservedFile string, spans []portSpan) string {
	b, err := os.ReadFile(rangeFile) //nolint:gosec // a fixed proc file, or a test file
	if err != nil {
		return ""
	}
	f := strings.Fields(string(b))
	if len(f) != 2 {
		return ""
	}
	lo, e1 := strconv.Atoi(f[0])
	hi, e2 := strconv.Atoi(f[1])
	if e1 != nil || e2 != nil || lo > hi {
		return ""
	}
	reserved := map[int]bool{}
	if rb, err := os.ReadFile(reservedFile); err == nil { //nolint:gosec // as above
		for _, part := range strings.Split(strings.TrimSpace(string(rb)), ",") {
			a, z, isRange := strings.Cut(strings.TrimSpace(part), "-")
			x, ex := strconv.Atoi(a)
			if ex != nil {
				continue
			}
			y := x
			if isRange {
				if y, ex = strconv.Atoi(z); ex != nil {
					continue
				}
			}
			for p := x; p <= y && p <= 65535; p++ {
				reserved[p] = true
			}
		}
	}
	var hits []string
	for _, s := range spans {
		var exposed []int
		for p := max(s.lo, lo); p <= min(s.hi, hi); p++ {
			if !reserved[p] {
				exposed = append(exposed, p)
			}
		}
		if len(exposed) == 0 {
			continue
		}
		if s.lo == s.hi {
			hits = append(hits, fmt.Sprintf("%s %d", s.name, s.lo))
		} else {
			hits = append(hits, fmt.Sprintf("%s %d-%d (%d of its ports)", s.name, s.lo, s.hi, len(exposed)))
		}
	}
	if len(hits) == 0 {
		return ""
	}
	return fmt.Sprintf("these ports lie in the range of source ports of the kernel (%d-%d, %s) and are not in %s: %s; a connection can hold one when an instance binds it, and the instance then starts without that address; move the ports out of the range or add them to net.ipv4.ip_local_reserved_ports",
		lo, hi, ephemeralRangeFile, ephemeralReservedFS, strings.Join(hits, ", "))
}

// configPortSpans is the ports of a configuration that other programs connect to: the instance, the standby range, the REST API and the internal API.
func configPortSpans(cfg *config.Config) []portSpan {
	var spans []portSpan
	if cfg.PGPort > 0 {
		spans = append(spans, portSpan{"pg-port", cfg.PGPort, cfg.PGPort})
	}
	base := cfg.HA.EffectiveStandbyPortBase(cfg.PGPort)
	end := cfg.HA.StandbyPortEnd
	if end == 0 {
		end = base + 498
	}
	spans = append(spans, portSpan{"the standby ports", base, min(end, 65535)})
	for _, a := range []struct{ name, addr string }{{"listen", cfg.Listen}, {"internal-listen", cfg.InternalListen}} {
		if _, ps, err := net.SplitHostPort(a.addr); err == nil {
			if p, err := strconv.Atoi(ps); err == nil && p > 0 {
				spans = append(spans, portSpan{a.name, p, p})
			}
		}
	}
	return spans
}
