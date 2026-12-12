// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import (
	"strings"
	"testing"
)

func TestSourceBindingRoundTripAndRefusals(t *testing.T) {
	digest := strings.Repeat("ab", 32)
	b := SourceBinding{Engine: "oracle", Host: "Db.Example.org", Port: 1521, Database: "FREEPDB1", Container: "FREEPDB1", User: "dbz", SSLMode: "verify-full", RootCertDigest: digest}
	c, err := b.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseBinding(KindCDCSource, c)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if again, _ := got.Canonical(); again != c {
		t.Fatalf("round trip: %q != %q", again, c)
	}
	// the host is folded to lower case, so the same address in another case is the same binding
	b2 := b
	b2.Host = "db.example.org"
	if c2, _ := b2.Canonical(); c2 != c {
		t.Error("the host case changes the binding")
	}
	// a change of any member is another binding (decision C12)
	for name, mut := range map[string]func(*SourceBinding){
		"engine": func(x *SourceBinding) { x.Engine = "db2" }, "host": func(x *SourceBinding) { x.Host = "other.example.org" }, "port": func(x *SourceBinding) { x.Port = 1522 },
		"database": func(x *SourceBinding) { x.Database = "X" }, "container": func(x *SourceBinding) { x.Container = "" }, "instance": func(x *SourceBinding) { x.Instance = "I" },
		"user": func(x *SourceBinding) { x.User = "u" }, "ssl": func(x *SourceBinding) { x.SSLMode = "verify-ca" }, "ca": func(x *SourceBinding) { x.RootCertDigest = strings.Repeat("cd", 32) },
	} {
		x := b
		mut(&x)
		if cx, err := x.Canonical(); err != nil || cx == c {
			t.Errorf("%s: a changed member keeps the binding (%v)", name, err)
		}
	}
	for name, mut := range map[string]func(*SourceBinding){
		"engine": func(x *SourceBinding) { x.Engine = "mongodb" }, "port": func(x *SourceBinding) { x.Port = 0 }, "sslmode": func(x *SourceBinding) { x.SSLMode = "disable" },
		"digest": func(x *SourceBinding) { x.RootCertDigest = "" }, "newline": func(x *SourceBinding) { x.User = "a\nb" },
	} {
		x := b
		mut(&x)
		if _, err := x.Canonical(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if AudienceOf(KindCDCSource) != AudienceMapGroup || !ValidKind(KindCDCSource) {
		t.Error("the kind is not registered for the servers that can lead")
	}
}

func TestSourceFields(t *testing.T) {
	b := SourceBinding{Engine: "mysql", Host: "h", Port: 3306, Database: "d", User: "u", SSLMode: "verify-ca", RootCertDigest: strings.Repeat("0", 64)}
	ok := Fields{FieldPassword: SecretString("p")}
	if err := ValidateFields(KindCDCSource, b, ok); err != nil {
		t.Fatalf("password: %v", err)
	}
	if err := ValidateFields(KindCDCSource, b, Fields{FieldClientKey: SecretString("k"), FieldClientCert: SecretString("c")}); err != nil {
		t.Fatalf("certificate login: %v", err)
	}
	for name, f := range map[string]Fields{
		"empty": {}, "key without certificate": {FieldClientKey: SecretString("k")}, "unknown": {FieldPassword: SecretString("p"), "token": SecretString("t")},
	} {
		if err := ValidateFields(KindCDCSource, b, f); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := ValidateFields(KindTransferConnection, b, ok); err == nil {
		t.Error("a source binding is accepted for another kind")
	}
}
