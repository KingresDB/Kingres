// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package config reads the configuration file of kingres-witness. The file is trusted input of the operator, so it is read strictly: an
// unknown member, a duplicate origin, a key that is not an Ed25519 point of full order, or trailing data is an error and never ignored.
package config

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"

	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// MaxFileSize bounds the configuration file.
const MaxFileSize = 1 << 20

// MaxLogs bounds the logs a witness follows.
const MaxLogs = 4096

// Defaults of the rate limits (a zero member means the default).
const (
	DefaultPerIPPerMinute     = 60
	DefaultPerOriginPerMinute = 120
	DefaultCloseLogPerHour    = 6
	DefaultCloseLogPerDay     = 10
	DefaultEvidenceMaxBytes   = 16 << 20
)

// Log is one log the witness follows.
type Log struct {
	// Origin is the origin line of the log's checkpoints.
	Origin string `json:"origin"`
	// Keys are the standard base64 of the 32 byte Ed25519 public keys that sign the checkpoints under the name of the origin.
	Keys []string `json:"keys"`
	// Epochs says that the witness accepts a closing statement (an epoch change) for this log.
	Epochs bool `json:"epochs"`
	// Successors are the origins an epoch change of this log may name (at most 8). None of them may be a log of this file: a closing
	// statement of one log must not decide the first checkpoint of another. A log with epochs and no successor cannot change epoch.
	Successors []string `json:"successors,omitempty"`
}

// Rate holds the limits. Tokens refill evenly over the period; the burst is the whole amount.
type Rate struct {
	PerIPPerMinute     int `json:"per_ip_per_minute"`
	PerOriginPerMinute int `json:"per_origin_per_minute"`
	// CloseLogPerHour limits closing statements for each source address, CloseLogPerDay for each log (epoch changes are rare).
	CloseLogPerHour int `json:"close_log_per_hour"`
	CloseLogPerDay  int `json:"close_log_per_day"`
}

// Config is the configuration file.
type Config struct {
	// Name is the cosigner name of this witness (a schema-less URL is recommended).
	Name string `json:"name"`
	// Listen is the address of the HTTP(S) listener, for example "127.0.0.1:8443".
	Listen string `json:"listen"`
	// KeyFile holds the base64 seed of the witness key, mode 0600.
	KeyFile string `json:"key_file"`
	// StateDir holds one file for each log and the evidence log.
	StateDir string `json:"state_dir"`
	TLSCert  string `json:"tls_cert,omitempty"`
	TLSKey   string `json:"tls_key,omitempty"`
	Logs     []Log  `json:"logs"`
	Rate     Rate   `json:"rate"`
	// EvidenceMaxBytes is the size at which the evidence log is rotated (one older file is kept).
	EvidenceMaxBytes int64 `json:"evidence_max_bytes,omitempty"`
	// TrustedProxies are the addresses (IP or CIDR) of reverse proxies in front of the witness. Only a request from one of them is read for
	// the header X-Forwarded-For, whose last entry that is not a trusted proxy is then the source address of the limits. Without any, the
	// address of the connection is the source (behind a proxy that is the proxy: one bucket for everybody).
	TrustedProxies []string `json:"trusted_proxies,omitempty"`
}

// Parse reads and validates a configuration. Defaults are filled in.
func Parse(data []byte) (*Config, error) {
	if len(data) > MaxFileSize {
		return nil, fmt.Errorf("the configuration has %d bytes, expected at most %d", len(data), MaxFileSize)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("the configuration is not valid: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("the configuration has data after the object")
	}
	if !witness.ValidName(c.Name) {
		return nil, fmt.Errorf("name %q is not valid, expected 1 to %d bytes without spaces, plus signs or control characters", c.Name, witness.MaxNameLength)
	}
	if c.Listen == "" || c.KeyFile == "" || c.StateDir == "" {
		return nil, errors.New("listen, key_file and state_dir are required")
	}
	if (c.TLSCert == "") != (c.TLSKey == "") {
		return nil, errors.New("tls_cert and tls_key are given together or not at all")
	}
	if len(c.Logs) == 0 || len(c.Logs) > MaxLogs {
		return nil, fmt.Errorf("the witness follows %d logs, expected 1 to %d", len(c.Logs), MaxLogs)
	}
	seen := map[string]bool{}
	for i, l := range c.Logs {
		if !witness.ValidName(l.Origin) {
			return nil, fmt.Errorf("logs[%d]: origin %q is not valid", i, l.Origin)
		}
		if seen[l.Origin] {
			return nil, fmt.Errorf("logs[%d]: origin %q is listed twice", i, l.Origin)
		}
		seen[l.Origin] = true
		if len(l.Keys) == 0 || len(l.Keys) > 8 {
			return nil, fmt.Errorf("logs[%d]: %d keys, expected 1 to 8", i, len(l.Keys))
		}
		if _, err := l.PublicKeys(); err != nil {
			return nil, fmt.Errorf("logs[%d] (%s): %w", i, l.Origin, err)
		}
	}
	declaredBy := map[string]int{}
	for i, l := range c.Logs {
		if len(l.Successors) > 0 && !l.Epochs {
			return nil, fmt.Errorf("logs[%d]: successors need epochs", i)
		}
		if len(l.Successors) > 8 {
			return nil, fmt.Errorf("logs[%d]: %d successors, expected at most 8", i, len(l.Successors))
		}
		dup := map[string]bool{}
		for _, s := range l.Successors {
			if by, taken := declaredBy[s]; taken {
				return nil, fmt.Errorf("logs[%d]: the successor %q is also declared by logs[%d]: a successor belongs to one log (N8)", i, s, by)
			}
			declaredBy[s] = i
		}
		for _, s := range l.Successors {
			if !witness.ValidName(s) || s == l.Origin || seen[s] || dup[s] {
				return nil, fmt.Errorf("logs[%d]: the successor %q is not valid, is the log itself, is listed twice, or is a log of this file", i, s)
			}
			dup[s] = true
		}
	}
	if len(c.TrustedProxies) > 16 {
		return nil, errors.New("at most 16 trusted proxies")
	}
	for _, p := range c.TrustedProxies {
		if _, err := parseProxy(p); err != nil {
			return nil, err
		}
	}
	r := &c.Rate
	for _, p := range []struct {
		v *int
		d int
	}{{&r.PerIPPerMinute, DefaultPerIPPerMinute}, {&r.PerOriginPerMinute, DefaultPerOriginPerMinute}, {&r.CloseLogPerHour, DefaultCloseLogPerHour}, {&r.CloseLogPerDay, DefaultCloseLogPerDay}} {
		if *p.v < 0 || *p.v > 1_000_000 {
			return nil, errors.New("a rate limit is negative or above 1000000")
		}
		if *p.v == 0 {
			*p.v = p.d
		}
	}
	if c.EvidenceMaxBytes < 0 {
		return nil, errors.New("evidence_max_bytes is negative")
	}
	if c.EvidenceMaxBytes == 0 {
		c.EvidenceMaxBytes = DefaultEvidenceMaxBytes
	}
	return &c, nil
}

// Load reads and parses a file.
func Load(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// PublicKeys decodes the keys of a log and checks each as the library does (canonical point, not of small order).
func (l Log) PublicKeys() ([][]byte, error) {
	var out [][]byte
	for _, k := range l.Keys {
		b, err := base64.StdEncoding.Strict().DecodeString(k)
		if err != nil || base64.StdEncoding.EncodeToString(b) != k {
			return nil, errors.New("a key is not canonical base64")
		}
		if _, err := witness.NewCosigner(l.Origin, b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// parseProxy reads an IP address or a CIDR.
func parseProxy(s string) (netip.Prefix, error) {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p, nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("trusted proxy %q is not an IP address or a CIDR", s)
	}
	return netip.PrefixFrom(a, a.BitLen()), nil
}

// ProxyPrefixes are the trusted proxies as prefixes.
func (c *Config) ProxyPrefixes() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range c.TrustedProxies {
		if x, err := parseProxy(p); err == nil {
			out = append(out, x)
		}
	}
	return out
}
