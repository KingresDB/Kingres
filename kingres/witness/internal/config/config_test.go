// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package config

import (
	"crypto/ed25519"
	"encoding/base64"
	"strings"
	"testing"
)

func key(b byte) string {
	s := make([]byte, ed25519.SeedSize)
	for i := range s {
		s[i] = b
	}
	return base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(s).Public().(ed25519.PublicKey))
}

func good() string {
	return `{"name":"w.example/w1","listen":"127.0.0.1:8443","key_file":"/k","state_dir":"/s","logs":[{"origin":"o.example/a","keys":["` + key(1) + `"],"epochs":true}]}`
}

func TestParseDefaults(t *testing.T) {
	c, err := Parse([]byte(good()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Rate.PerIPPerMinute != DefaultPerIPPerMinute || c.Rate.CloseLogPerDay != DefaultCloseLogPerDay || c.EvidenceMaxBytes != DefaultEvidenceMaxBytes {
		t.Fatalf("%+v", c)
	}
}

func TestParseRefusals(t *testing.T) {
	k := key(1)
	for name, in := range map[string]string{
		"empty":            ``,
		"unknown member":   strings.Replace(good(), `"listen"`, `"extra":1,"listen"`, 1),
		"trailing data":    good() + `{}`,
		"bad name":         strings.Replace(good(), "w.example/w1", "w 1", 1),
		"no listen":        strings.Replace(good(), `"127.0.0.1:8443"`, `""`, 1),
		"tls half":         strings.Replace(good(), `"state_dir"`, `"tls_cert":"c","state_dir"`, 1),
		"no logs":          `{"name":"w","listen":"x","key_file":"k","state_dir":"s","logs":[]}`,
		"duplicate origin": `{"name":"w","listen":"x","key_file":"k","state_dir":"s","logs":[{"origin":"o","keys":["` + k + `"]},{"origin":"o","keys":["` + k + `"]}]}`,
		"no key":           `{"name":"w","listen":"x","key_file":"k","state_dir":"s","logs":[{"origin":"o","keys":[]}]}`,
		"short key":        `{"name":"w","listen":"x","key_file":"k","state_dir":"s","logs":[{"origin":"o","keys":["AAAA"]}]}`,
		"small order key":  `{"name":"w","listen":"x","key_file":"k","state_dir":"s","logs":[{"origin":"o","keys":["` + base64.StdEncoding.EncodeToString(make([]byte, 32)) + `"]}]}`,
		"negative rate":    strings.Replace(good(), `"logs"`, `"rate":{"per_ip_per_minute":-1},"logs"`, 1),
		"bad origin":       strings.Replace(good(), "o.example/a", "o a", 1),
	} {
		if _, err := Parse([]byte(in)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(good()))
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		if c, err := Parse(b); err == nil && (len(c.Logs) == 0 || c.Name == "") {
			t.Fatal("an accepted configuration without a log or a name")
		}
	})
}
