// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
)

// The checks of the preflight of an adoption, each against a fixture of facts (issue 59, design section 4): no database is read here.

// healthy is a database that SQL made on the leader "a", with its owner on both servers, and nothing in the way.
func healthy() adoptFacts {
	in := DatabaseInspection{Exists: true, AllowConn: true, Connected: true, Owner: "app", Encoding: "UTF8", LcCollate: "C", LcCtype: "C", Provider: "libc", UserObjects: 3,
		Extensions: []InspectedExtension{{Name: "plpgsql", Version: "1.0"}}, Roles: map[string]RoleFacts{"app": {Exists: true}}}
	peer := DatabaseInspection{Roles: map[string]RoleFacts{"app": {Exists: true}}}
	return adoptFacts{Name: "kexp", Self: "a", Order: []string{"a", "b"}, Insp: map[string]DatabaseInspection{"a": in, "b": peer}, Registry: extregistry.Default()}
}

func codes(p api.DatabaseAdoptionPreflight, severity string) []string {
	var out []string
	for _, c := range p.Checks {
		if c.Severity == severity {
			out = append(out, c.Code)
		}
	}
	return out
}

func has(list []string, code string) bool {
	for _, c := range list {
		if c == code {
			return true
		}
	}
	return false
}

func TestAHealthyDatabaseIsAdoptableAndStatesWhatItFound(t *testing.T) {
	p := evaluateAdoption(healthy(), nil)
	if !p.Adoptable || len(codes(p, api.AdoptionRefuse)) != 0 || len(codes(p, api.AdoptionWarn)) != 0 {
		t.Fatalf("%+v", p.Checks)
	}
	// information: the locale, the missing copy on the other server (adoption creates nothing there), the cost of the ledger, the sessions and the size
	for _, c := range []string{checkLocale, checkMissingOn, checkLedgerTriggers, checkConnections, checkSize} {
		if !has(codes(p, api.AdoptionInfo), c) {
			t.Errorf("no info %s in %+v", c, p.Checks)
		}
	}
	d := p.Detected
	if d.Owner != "app" || d.Encoding != "UTF8" || d.Durability == nil || *d.Durability != "sync" || d.Ledger.Present || len(d.ExistsOn) != 1 || d.ExistsOn[0] != "a" || len(d.MissingOn) != 1 || d.MissingOn[0] != "b" {
		t.Errorf("detected %+v", d)
	}
	// the refusals come first, then the warnings, then the information
	last := -1
	for _, c := range p.Checks {
		if r := severityRank[c.Severity]; r < last {
			t.Fatalf("the checks are not ordered by severity: %+v", p.Checks)
		} else {
			last = r
		}
	}
}

func TestEachRefusalOfThePreflight(t *testing.T) {
	cases := []struct {
		name string
		mut  func(f *adoptFacts)
		want string
	}{
		{"a name that no operation can handle", func(f *adoptFacts) { f.Name = "Shop" }, checkNameUnsupported},
		{"a name with a dash", func(f *adoptFacts) { f.Name = "my-db" }, checkNameUnsupported},
		{"a system database", func(f *adoptFacts) { f.Name = "template1" }, checkNameUnsupported},
		{"the private database of a task", func(f *adoptFacts) { i := f.Insp["a"]; i.Private = true; f.Insp["a"] = i }, checkPrivateDatabase},
		{"a database that is managed", func(f *adoptFacts) { f.Managed = true }, checkAlreadyManaged},
		{"a database that accepts no connection", func(f *adoptFacts) { i := f.Insp["a"]; i.AllowConn = false; f.Insp["a"] = i }, checkConnectionsNotOK},
		{"a template", func(f *adoptFacts) { i := f.Insp["a"]; i.Template = true; f.Insp["a"] = i }, checkConnectionsNotOK},
		{"a server that did not answer", func(f *adoptFacts) { delete(f.Insp, "b"); f.Unreachable = []string{"b"} }, checkServerUnreachable},
		{"not on the primary of the map group", func(f *adoptFacts) {
			f.Insp["a"] = DatabaseInspection{Roles: map[string]RoleFacts{"app": {Exists: true}}}
			i := healthy().Insp["a"]
			f.Insp["b"] = i
		}, checkNotHere},
		{"objects of its own on two servers", func(f *adoptFacts) { i := f.Insp["a"]; f.Insp["b"] = i }, checkNotHere},
		{"an owner that is missing on a server", func(f *adoptFacts) { f.Insp["b"] = DatabaseInspection{Roles: map[string]RoleFacts{"app": {}}} }, checkOwnerMissing},
		{"the sharding extension", func(f *adoptFacts) { i := f.Insp["a"]; i.ShardPresent = true; f.Insp["a"] = i }, checkShardPresent},
		{"a foreign schema kingres", func(f *adoptFacts) {
			i := f.Insp["a"]
			i.SchemaForeign, i.SchemaDetail = true, "the schema kingres exists and no extension of KingresDB owns it"
			f.Insp["a"] = i
		}, checkSchemaForeign},
		{"a refused extension", func(f *adoptFacts) {
			i := f.Insp["a"]
			i.Extensions = append(i.Extensions, InspectedExtension{Name: "citus", Version: "13"})
			f.Insp["a"] = i
		}, checkExtensionRefused},
		{"a stale ledger", func(f *adoptFacts) {
			i := f.Insp["a"]
			i.LedgerPresent, i.LedgerVersion, i.LedgerLibrary = true, "0.2", "0.3"
			f.Insp["a"] = i
		}, checkLedgerStale},
		{"a ledger chain shared with another database", func(f *adoptFacts) {
			i := f.Insp["a"]
			i.LedgerPresent, i.LedgerVersion, i.LedgerLibrary, i.ChainSharedWith = true, "0.3", "0.3", []string{"shop"}
			f.Insp["a"] = i
		}, checkLedgerChainShared},
		{"a ledger that fails its own verification", func(f *adoptFacts) {
			i := f.Insp["a"]
			i.LedgerPresent, i.LedgerVersion, i.LedgerLibrary, i.LedgerVerifyProblems = true, "0.3", "0.3", 2
			f.Insp["a"] = i
		}, checkLedgerVerifyFailed},
		{"an event trigger whose function a role that is no superuser owns", func(f *adoptFacts) {
			i := f.Insp["a"]
			i.EventTriggers = []InspectedEventTrigger{{Name: "audit", Event: "login", FunctionOwnerSuper: false}}
			f.Insp["a"] = i
		}, checkEventTriggerUnsafe},
		{"an extension that is there with no chain identity", func(f *adoptFacts) {
			i := f.Insp["a"]
			i.LedgerPresent, i.LedgerVersion, i.LedgerLibrary, i.LedgerChainID = true, "0.3", "0.3", ""
			f.Insp["a"] = i
		}, checkLedgerIncomplete},
		{"an extension that has no kingres.ledger_verify", func(f *adoptFacts) {
			i := f.Insp["a"]
			i.LedgerPresent, i.LedgerVersion, i.LedgerLibrary, i.LedgerChainID, i.LedgerVerifyProblems = true, "0.3", "0.3", strings.Repeat("ab", 32), -2
			f.Insp["a"] = i
		}, checkLedgerIncomplete},
		{"the ledger on one server and not on the other that has the database", func(f *adoptFacts) {
			i := f.Insp["a"]
			i.LedgerPresent, i.LedgerVersion, i.LedgerLibrary, i.LedgerChainID = true, "0.3", "0.3", strings.Repeat("ab", 32)
			f.Insp["a"] = i
			f.Insp["b"] = healthy().Insp["a"]
		}, checkLedgerDiffers},
		{"two versions of the ledger", func(f *adoptFacts) {
			i := f.Insp["a"]
			i.LedgerPresent, i.LedgerVersion, i.LedgerLibrary, i.LedgerChainID = true, "0.3", "0.3", strings.Repeat("ab", 32)
			f.Insp["a"] = i
			j := i
			j.LedgerVersion = "0.2"
			j.LedgerLibrary = "0.2"
			f.Insp["b"] = j
		}, checkLedgerDiffers},
		{"a failover that is unfinished", func(f *adoptFacts) { f.Busy = "server.failover" }, checkClusterBusy},
		{"a mixed cluster", func(f *adoptFacts) { f.MixedTarget = "0.4.0" }, checkClusterBusy},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := healthy()
			c.mut(&f)
			p := evaluateAdoption(f, nil)
			if p.Adoptable || !has(codes(p, api.AdoptionRefuse), c.want) {
				t.Errorf("want a refusal %s, got adoptable %v %+v", c.want, p.Adoptable, p.Checks)
			}
		})
	}
}

func TestEachWarningOfThePreflightNeedsItsAcknowledgement(t *testing.T) {
	cases := []struct {
		name string
		mut  func(f *adoptFacts)
		want string
	}{
		{"an owner that is a superuser", func(f *adoptFacts) { f.Insp["a"].Roles["app"] = RoleFacts{Exists: true, Super: true} }, checkOwnerSuperuser},
		{"an event trigger of a superuser's function", func(f *adoptFacts) {
			i := f.Insp["a"]
			i.EventTriggers = []InspectedEventTrigger{{Name: "audit", Event: "ddl_command_start", FunctionOwnerSuper: true}}
			f.Insp["a"] = i
		}, checkEventTriggerThere},
		{"an extension that the registry does not list", func(f *adoptFacts) {
			i := f.Insp["a"]
			i.Extensions = append(i.Extensions, InspectedExtension{Name: "made_up_ext", Version: "1"})
			f.Insp["a"] = i
		}, checkExtensionUnlisted},
		{"a synchronous_commit that is none of the levels", func(f *adoptFacts) { i := f.Insp["a"]; i.SyncCommit = "remote_write"; f.Insp["a"] = i }, checkDurabilityCustom},
		{"objects in public that no extension owns", func(f *adoptFacts) {
			i := f.Insp["a"]
			i.SearchPathObjects = []string{"operator public.=(text,text)"}
			f.Insp["a"] = i
		}, checkSearchPathObjects},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := healthy()
			c.mut(&f)
			p := evaluateAdoption(f, nil)
			if !p.Adoptable || !has(codes(p, api.AdoptionWarn), c.want) {
				t.Fatalf("want a warning %s, got adoptable %v %+v", c.want, p.Adoptable, p.Checks)
			}
			if un := unacknowledged(p, nil); !has(un, c.want) {
				t.Errorf("unacknowledged %v", un)
			}
			if un := unacknowledged(p, []string{c.want}); has(un, c.want) {
				t.Errorf("acknowledged but still listed: %v", un)
			}
		})
	}
	// the warning about the owner is about the owner that the database will have: naming another owner clears it
	f := healthy()
	f.Insp["a"].Roles["app"] = RoleFacts{Exists: true, Super: true}
	f.Insp["a"].Roles["other"] = RoleFacts{Exists: true}
	f.Insp["b"].Roles["other"] = RoleFacts{Exists: true}
	p := evaluateAdoption(f, &api.AdoptDatabaseRequest{General: &api.AdoptGeneral{Owner: "other"}})
	if has(codes(p, api.AdoptionWarn), checkOwnerSuperuser) || !p.Adoptable {
		t.Errorf("a new owner that is no superuser still warns: %+v", p.Checks)
	}
	// a durability that the request names resolves the custom value
	f = healthy()
	i := f.Insp["a"]
	i.SyncCommit = "off"
	f.Insp["a"] = i
	p = evaluateAdoption(f, &api.AdoptDatabaseRequest{Replication: &api.AdoptReplication{Durability: "async"}})
	if has(codes(p, api.AdoptionWarn), checkDurabilityCustom) {
		t.Errorf("a named durability still warns: %+v", p.Checks)
	}
}

func TestADatabaseThatAlreadyHasTheLedgerIsTakenWithItsChainAndNeedsOptIn(t *testing.T) {
	f := healthy()
	i := f.Insp["a"]
	i.LedgerPresent, i.LedgerVersion, i.LedgerLibrary, i.LedgerChainID = true, "0.3", "0.3", strings.Repeat("ab", 32)
	f.Insp["a"] = i
	// Q59-1: accepted, with the three checks; the chain is reported and nothing about a new identity
	p := evaluateAdoption(f, nil)
	if !p.Adoptable || !has(codes(p, api.AdoptionInfo), checkLedgerPresent) || has(codes(p, api.AdoptionInfo), checkLedgerTriggers) {
		t.Fatalf("%+v", p.Checks)
	}
	if !p.Detected.Ledger.Present || p.Detected.Ledger.ChainID == nil || *p.Detected.Ledger.ChainID != strings.Repeat("ab", 32) {
		t.Errorf("detected %+v", p.Detected.Ledger)
	}
	// the request must ask for optIn: the extension cannot be removed, off would be a false record
	for _, req := range []*api.AdoptDatabaseRequest{{}, {Ledger: &api.AdoptLedger{Mode: "off"}}} {
		if p := evaluateAdoption(f, req); p.Adoptable || !has(codes(p, api.AdoptionRefuse), checkLedgerNeedsOptIn) {
			t.Errorf("request %+v: %+v", req, p.Checks)
		}
	}
	if p := evaluateAdoption(f, &api.AdoptDatabaseRequest{Ledger: &api.AdoptLedger{Mode: "optIn"}}); !p.Adoptable {
		t.Errorf("optIn: %+v", p.Checks)
	}
	// the cost of the ledger is stated: no clone, no snapshot, no revert
	if !has(codes(p, api.AdoptionInfo), checkLedgerBlocksClone) {
		t.Errorf("no ledger_blocks_clone: %+v", p.Checks)
	}
}

// Adoption creates no database on any server: a database that is missing on a server is information, not a refusal and not a plan to create it.
func TestAMissingCopyIsInformationAndNothingIsPlannedForIt(t *testing.T) {
	p := evaluateAdoption(healthy(), nil)
	if !p.Adoptable {
		t.Fatalf("%+v", p.Checks)
	}
	var found bool
	for _, c := range p.Checks {
		if c.Code == checkMissingOn {
			found = true
			if c.Severity != api.AdoptionInfo || len(c.Servers) != 1 || c.Servers[0] != "b" || !strings.Contains(c.Message, "creates no database") {
				t.Errorf("%+v", c)
			}
		}
	}
	if !found {
		t.Error("no missing_on")
	}
}

func TestDurabilityLevelsOfSynchronousCommit(t *testing.T) {
	for v, want := range map[string]string{"": "sync", "on": "sync", "ON": "sync", "local": "async", "remote_apply": "syncApply"} {
		if got, ok := durabilityOfGUC(v); !ok || got != want {
			t.Errorf("%q: %q %v", v, got, ok)
		}
	}
	for _, v := range []string{"off", "remote_write", "true"} {
		if _, ok := durabilityOfGUC(v); ok {
			t.Errorf("%q has a level", v)
		}
	}
}

// The kinds of ApplyLocal that an adoption uses on the other servers take structured values and refuse everything else before they touch an instance.
func TestTheApplyKindsOfAnAdoptionRefuseWhatIsNotTheirs(t *testing.T) {
	o := &Ops{}
	for name, c := range map[string]struct{ kind, params string }{
		"a protected name":              {ApplyAdoptLedger, `{"name":"postgres"}`},
		"a template":                    {ApplyAdoptDurability, `{"name":"template1","durability":"sync"}`},
		"a name that no op handles":     {ApplyAdoptOwner, `{"name":"Shop","owner":"app"}`},
		"an unknown member":             {ApplyAdoptLedger, `{"name":"kexp","sql":"drop database kexp"}`},
		"an owner that is no role name": {ApplyAdoptOwner, `{"name":"kexp","owner":""}`},
		"another kind":                  {"database.adopt.drop", `{"name":"kexp"}`},
	} {
		if err := o.applyAdopt(context.Background(), c.kind, json.RawMessage(c.params)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// An owner that is a superuser on the other server only is found too (the owner is the same role by name, but a role can differ between servers).
func TestTheOwnerThatIsASuperuserOnAnotherServerWarns(t *testing.T) {
	f := healthy()
	f.Insp["b"].Roles["app"] = RoleFacts{Exists: true, Super: true}
	p := evaluateAdoption(f, nil)
	var servers []string
	for _, c := range p.Checks {
		if c.Code == checkOwnerSuperuser {
			servers = c.Servers
		}
	}
	if len(servers) != 1 || servers[0] != "b" {
		t.Fatalf("%+v", p.Checks)
	}
}

// The list of the databases that are not managed is kept for a short time and dropped when an adoption commits.
func TestTheListOfUnmanagedDatabasesIsKeptAndDropped(t *testing.T) {
	var c adoptListCache
	if _, ok := c.get(); ok {
		t.Fatal("an empty cache answered")
	}
	c.set(api.UnmanagedDatabaseList{Items: []api.UnmanagedDatabase{{Name: "kexp"}}})
	if v, ok := c.get(); !ok || len(v.Items) != 1 {
		t.Fatalf("%v %v", v, ok)
	}
	c.drop()
	if _, ok := c.get(); ok {
		t.Fatal("a dropped cache answered")
	}
}
