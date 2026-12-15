// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// Security review of increment 11, L7: the package state of every server is read by the leader (a follower showed a partial page).
func TestServerPackagesGoToTheLeader(t *testing.T) {
	if !forwardsToLeader(operationOf(t, "getServerPackages")) {
		t.Fatal("getServerPackages is not run by the leader")
	}
}

// Security review of increment 11, L7: a role below kingres_ops sees the file name of the source of the LDAP TLS setting, not the directory it is in.
func TestHidePackagePaths(t *testing.T) {
	in := api.ServerPackages{Items: []api.ServerPackageState{
		{ServerID: "a", LdapTLS: api.LdapTLSState{Request: "demand", Source: "/var/lib/kingres/data/ldaprc"}},
		{ServerID: "b", LdapTLS: api.LdapTLSState{Request: "demand", Source: "LDAPTLS_REQCERT"}},
		{ServerID: "c", LdapTLS: api.LdapTLSState{Request: "demand", Source: "/etc/ldap/ldap.conf"}},
	}}
	out := hidePackagePaths(in)
	want := []string{"ldaprc", "LDAPTLS_REQCERT", "ldap.conf"}
	for i, w := range want {
		if out.Items[i].LdapTLS.Source != w {
			t.Errorf("%d: %q, want %q", i, out.Items[i].LdapTLS.Source, w)
		}
	}
	if in.Items[0].LdapTLS.Source != "/var/lib/kingres/data/ldaprc" {
		t.Error("the answer of the leader was changed in place")
	}
}

// A follower has no network rules, preload setting or client-key actors of its own: the three reads that use them go to the leader
// (the follower answered 503 "The local PostgreSQL instance is not available" for getNetworkAccess).
func TestSystemDatabaseReadsGoToTheLeader(t *testing.T) {
	for _, id := range []string{"getNetworkAccess", "getPreloadLibraries", "listLedgerClientKeys", "getUpgradeStatus", "listUpgradeReleases", "listUpgradeKeys", "getUpgradeSettings"} {
		op := operationOf(t, id)
		if op.Mutating() {
			t.Errorf("%s is expected to be a read", id)
		}
		if !forwardsToLeader(op) {
			t.Errorf("%s is not run by the leader", id)
		}
	}
}
