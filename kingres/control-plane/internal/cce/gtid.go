// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cce

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// The position rule of MySQL with GTID and of MariaDB (design section 4): the progress holds the executed set, a transaction is already applied when its GTID is a member of
// the set (MySQL: uuid:n in the intervals of the uuid; MariaDB: its sequence number is at or below the highest one of its domain), and the progress advances by adding the
// transaction's GTID to the set. A heartbeat of an idle source carries the executed set itself; adding it is a union.

type gtidInterval struct{ lo, hi uint64 }

// mysqlSet is a MySQL GTID set: per server uuid (lower case) the sorted, merged intervals.
type mysqlSet map[string][]gtidInterval

func parseMySQLSet(s string) (mysqlSet, error) {
	out := mysqlSet{}
	for _, part := range strings.Split(s, ",") {
		part = strings.Join(strings.Fields(part), "")
		if part == "" {
			continue
		}
		f := strings.Split(part, ":")
		if len(f) < 2 {
			return nil, fmt.Errorf("cce: %q is not a MySQL GTID (uuid:interval)", part)
		}
		uuid := strings.ToLower(f[0])
		if len(uuid) != 36 {
			return nil, fmt.Errorf("cce: %q is not a MySQL server uuid", f[0])
		}
		for _, iv := range f[1:] {
			lo, hi, err := parseInterval(iv)
			if err != nil {
				return nil, err
			}
			out[uuid] = append(out[uuid], gtidInterval{lo, hi})
		}
	}
	for u := range out {
		out[u] = mergeIntervals(out[u])
	}
	return out, nil
}

func parseInterval(s string) (uint64, uint64, error) {
	a, b, two := strings.Cut(s, "-")
	lo, err := strconv.ParseUint(a, 10, 64)
	if err != nil || lo == 0 {
		return 0, 0, fmt.Errorf("cce: %q is not a GTID interval", s)
	}
	hi := lo
	if two {
		if hi, err = strconv.ParseUint(b, 10, 64); err != nil || hi < lo {
			return 0, 0, fmt.Errorf("cce: %q is not a GTID interval", s)
		}
	}
	return lo, hi, nil
}

func mergeIntervals(iv []gtidInterval) []gtidInterval {
	sort.Slice(iv, func(i, j int) bool { return iv[i].lo < iv[j].lo })
	out := iv[:0]
	for _, x := range iv {
		if n := len(out); n > 0 && x.lo <= out[n-1].hi+1 && out[n-1].hi+1 != 0 {
			if x.hi > out[n-1].hi {
				out[n-1].hi = x.hi
			}
			continue
		}
		out = append(out, x)
	}
	return out
}

func (m mysqlSet) union(o mysqlSet) {
	for u, iv := range o {
		m[u] = mergeIntervals(append(append([]gtidInterval(nil), m[u]...), iv...))
	}
}

func (m mysqlSet) contains(o mysqlSet) bool {
	for u, iv := range o {
		have := m[u]
		for _, x := range iv {
			ok := false
			for _, h := range have {
				if h.lo <= x.lo && x.hi <= h.hi {
					ok = true
					break
				}
			}
			if !ok {
				return false
			}
		}
	}
	return true
}

func (m mysqlSet) String() string {
	us := make([]string, 0, len(m))
	for u := range m {
		us = append(us, u)
	}
	sort.Strings(us)
	var b strings.Builder
	for i, u := range us {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(u)
		for _, x := range m[u] {
			if x.lo == x.hi {
				fmt.Fprintf(&b, ":%d", x.lo)
			} else {
				fmt.Fprintf(&b, ":%d-%d", x.lo, x.hi)
			}
		}
	}
	return b.String()
}

// mariaSet is a MariaDB GTID position: per replication domain the server id and sequence number of the highest transaction.
type mariaSet map[uint32]mariaEntry

type mariaEntry struct {
	server uint32
	seq    uint64
}

func parseMariaSet(s string) (mariaSet, error) {
	out := mariaSet{}
	for _, part := range strings.Split(s, ",") {
		part = strings.Join(strings.Fields(part), "")
		if part == "" {
			continue
		}
		f := strings.Split(part, "-")
		if len(f) != 3 {
			return nil, fmt.Errorf("cce: %q is not a MariaDB GTID (domain-server-seq)", part)
		}
		d, err1 := strconv.ParseUint(f[0], 10, 32)
		sv, err2 := strconv.ParseUint(f[1], 10, 32)
		sq, err3 := strconv.ParseUint(f[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return nil, fmt.Errorf("cce: %q is not a MariaDB GTID (domain-server-seq)", part)
		}
		if cur, ok := out[uint32(d)]; !ok || sq > cur.seq {
			out[uint32(d)] = mariaEntry{uint32(sv), sq}
		}
	}
	return out, nil
}

func (m mariaSet) union(o mariaSet) {
	for d, e := range o {
		if cur, ok := m[d]; !ok || e.seq > cur.seq {
			m[d] = e
		}
	}
}

func (m mariaSet) contains(o mariaSet) bool {
	for d, e := range o {
		if cur, ok := m[d]; !ok || e.seq > cur.seq {
			return false
		}
	}
	return true
}

func (m mariaSet) String() string {
	ds := make([]int, 0, len(m))
	for d := range m {
		ds = append(ds, int(d))
	}
	sort.Ints(ds)
	parts := make([]string, len(ds))
	for i, d := range ds {
		e := m[uint32(d)]
		parts[i] = fmt.Sprintf("%d-%d-%d", d, e.server, e.seq)
	}
	return strings.Join(parts, ",")
}

// GTIDContains says whether every transaction of sub (a single GTID or a set) is in set. An empty sub is contained; an empty set contains nothing else.
func GTIDContains(k Kind, set, sub string) (bool, error) {
	switch k {
	case KindMySQL:
		a, err := parseMySQLSet(set)
		if err != nil {
			return false, err
		}
		b, err := parseMySQLSet(sub)
		if err != nil {
			return false, err
		}
		return a.contains(b), nil
	case KindMariaDB:
		a, err := parseMariaSet(set)
		if err != nil {
			return false, err
		}
		b, err := parseMariaSet(sub)
		if err != nil {
			return false, err
		}
		return a.contains(b), nil
	}
	return false, fmt.Errorf("cce: %s has no GTIDs", k)
}

// GTIDUnion is the set a with the transactions of b (a single GTID or a set) added, in the canonical text of the kind.
func GTIDUnion(k Kind, a, b string) (string, error) {
	switch k {
	case KindMySQL:
		x, err := parseMySQLSet(a)
		if err != nil {
			return "", err
		}
		y, err := parseMySQLSet(b)
		if err != nil {
			return "", err
		}
		x.union(y)
		return x.String(), nil
	case KindMariaDB:
		x, err := parseMariaSet(a)
		if err != nil {
			return "", err
		}
		y, err := parseMariaSet(b)
		if err != nil {
			return "", err
		}
		x.union(y)
		return x.String(), nil
	}
	return "", fmt.Errorf("cce: %s has no GTIDs", k)
}
