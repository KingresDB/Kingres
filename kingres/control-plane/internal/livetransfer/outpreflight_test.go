// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"strings"
	"testing"
)

func goodInput() OutInput {
	g := func(n int) GroupFacts {
		return GroupFacts{Group: n, Major: 18, WALLevel: "logical", MaxSlots: 10, MaxWALSenders: 10, WALFreeBytes: 500 << 30, WALDeviceBytes: 1000 << 30}
	}
	return OutInput{
		Database: "app",
		Tables:   []Table{{Schema: "public", Name: "orders", Kind: KindHash}},
		Groups:   []GroupFacts{g(0), g(1)},
		Leaves: []LeafFacts{
			{Group: 0, Schema: "public", Name: "orders_p0", Root: "public.orders", Identity: 'd', HasPrimary: true},
			{Group: 1, Schema: "public", Name: "orders_p1", Root: "public.orders", Identity: 'd', HasPrimary: true},
		},
		TargetAddresses:     []string{"203.0.113.0/24"},
		Target:              TargetFacts{Major: 17, SyncWorkers: 2, EncodingMatch: true, Superuser: true},
		MaxRetainedWALBytes: 20 << 30,
		WALFreeMinPercent:   15,
	}
}

func ids(r Report, sev Severity) map[string]int {
	m := map[string]int{}
	for _, it := range r.Items {
		if it.Severity == sev {
			m[it.ID]++
		}
	}
	return m
}

func TestPreflightOutGoodNeedsOnlyTheTrustedAck(t *testing.T) {
	r := PreflightOut(goodInput(), nil)
	if r.CanStart || len(ids(r, Blocker)) != 0 {
		t.Fatalf("%+v", r)
	}
	if ids(r, Acknowledge)[ItemTrustedTarget] != 1 {
		t.Fatalf("the trusted target is not asked: %+v", r.Items)
	}
	r = PreflightOut(goodInput(), []string{ItemTrustedTarget})
	if !r.CanStart {
		t.Fatalf("%+v", r.Items)
	}
	if ids(r, Note)[ItemNoFailoverSlots] != 1 || ids(r, Note)[ItemTruncateNotCarried] != 1 {
		t.Errorf("notes: %+v", r.Items)
	}
}

func TestPreflightOutBlockers(t *testing.T) {
	cases := map[string]struct {
		mut  func(*OutInput)
		item string
	}{
		"container":     {func(in *OutInput) { in.Container = true }, ItemContainer},
		"target 15":     {func(in *OutInput) { in.Target.Major = 15 }, ItemTargetVersion},
		"target 20":     {func(in *OutInput) { in.Target.Major = 20 }, ItemTargetVersion},
		"encoding":      {func(in *OutInput) { in.Target.EncodingMatch = false }, ItemTargetEncoding},
		"wal level":     {func(in *OutInput) { in.Groups[1].WALLevel = "replica" }, ItemWALLevel},
		"slots":         {func(in *OutInput) { in.Groups[0].UsedSlots = 8 }, ItemSlots},
		"senders":       {func(in *OutInput) { in.Groups[0].UsedWALSenders = 8 }, ItemSlots},
		"wal headroom":  {func(in *OutInput) { in.Groups[0].WALFreeBytes = 100 << 30 }, ItemWALHeadroom},
		"rebalance":     {func(in *OutInput) { in.Rebalance = true }, ItemRebalance},
		"large objects": {func(in *OutInput) { in.LargeObjects = 3 }, ItemLargeObjects},
		"table exists": {func(in *OutInput) {
			in.Target.Existing = []TargetTable{{Schema: "public", Name: "orders", Empty: true}}
		}, ItemTargetTables},
		"adopted filled": {func(in *OutInput) {
			in.AdoptTables = []string{"public.orders"}
			in.Target.Existing = []TargetTable{{Schema: "public", Name: "orders"}}
		}, ItemTargetTables},
		"no identity": {func(in *OutInput) {
			in.Leaves[1] = LeafFacts{Group: 1, Schema: "public", Name: "orders_p1", Root: "public.orders", Identity: 'd'}
		}, ItemReplicaIdentity},
	}
	for name, c := range cases {
		in := goodInput()
		c.mut(&in)
		r := PreflightOut(in, []string{ItemTrustedTarget})
		if r.CanStart || ids(r, Blocker)[c.item] == 0 {
			t.Errorf("%s: %+v", name, r.Items)
		}
	}
}

func TestPreflightOutAdoptedEmptyTableIsFine(t *testing.T) {
	in := goodInput()
	in.AdoptTables = []string{"public.orders"}
	in.Target.Existing = []TargetTable{{Schema: "public", Name: "orders", Empty: true}}
	if r := PreflightOut(in, []string{ItemTrustedTarget}); !r.CanStart {
		t.Fatalf("%+v", r.Items)
	}
}

func TestPreflightOutGroupThatPublishesNothingNeedsNoSlot(t *testing.T) {
	in := goodInput()
	in.Tables = []Table{{Schema: "public", Name: "t", Kind: KindLocal, Group: 0}}
	in.Groups[1].UsedSlots = 10
	in.Groups[1].WALFreeBytes = 0
	in.Leaves = nil
	if r := PreflightOut(in, []string{ItemTrustedTarget}); !r.CanStart {
		t.Fatalf("%+v", r.Items)
	}
	// wal_level is the cluster's own rule (K13), so it is a blocker even on a group that publishes nothing
	in.Groups[1].WALLevel = "minimal"
	if r := PreflightOut(in, []string{ItemTrustedTarget}); r.CanStart {
		t.Fatal("wal_level of an unused group ignored")
	}
}

func TestReplicaIdentityRule(t *testing.T) {
	for _, c := range []struct {
		l  LeafFacts
		ok bool
	}{
		{LeafFacts{Identity: 'd', HasPrimary: true}, true},
		{LeafFacts{Identity: 'd'}, false},
		{LeafFacts{Identity: 'n', HasPrimary: true}, false},
		{LeafFacts{Identity: 'f'}, true},
		{LeafFacts{Identity: 'i', IndexUsable: true}, true},
		{LeafFacts{Identity: 'i'}, false},
		{LeafFacts{}, false},
	} {
		if ReplicaIdentityOK(c.l) != c.ok {
			t.Errorf("%+v", c.l)
		}
	}
}

func TestReplicaIdentityItemPrintsTheStatementAndNeverRunsIt(t *testing.T) {
	in := goodInput()
	in.Leaves[0] = LeafFacts{Group: 0, Schema: "public", Name: `o"1`, Root: "public.orders", Identity: 'd'}
	r := PreflightOut(in, nil)
	for _, it := range r.Items {
		if it.ID == ItemReplicaIdentity {
			if it.Statement != `ALTER TABLE "public"."o""1" REPLICA IDENTITY FULL` || it.Subject != `group 0: public.o"1` {
				t.Errorf("%+v", it)
			}
			return
		}
	}
	t.Fatal("no item")
}

func TestAcknowledgementsAndLargeObjects(t *testing.T) {
	in := goodInput()
	in.Columnar = []string{"b", "a"}
	in.LargeObjects = 2
	r := PreflightOut(in, []string{ItemTrustedTarget})
	if r.CanStart {
		t.Fatal("started with an open acknowledgement")
	}
	r = PreflightOut(in, []string{ItemTrustedTarget, ItemColumnarOrder, ItemLargeObjects})
	if !r.CanStart {
		t.Fatalf("%+v", r.Items)
	}
	for _, it := range r.Items {
		if it.ID == ItemLargeObjects && (it.Severity != Acknowledge || !it.Given) {
			t.Errorf("%+v", it)
		}
		if it.ID == ItemColumnarOrder && it.Subject != "a, b" {
			t.Errorf("subject %q", it.Subject)
		}
	}
	// an acknowledgement that names nothing that was found changes nothing
	if r := PreflightOut(goodInput(), []string{ItemTrustedTarget, ItemLargeObjects}); len(ids(r, Blocker)) != 0 || !r.CanStart {
		t.Fatalf("%+v", r.Items)
	}
}

func TestDigestIsStaleOnAChangeAndNotOnAnAcknowledgement(t *testing.T) {
	in := goodInput()
	r := PreflightOut(in, nil)
	if r.Stale(in) {
		t.Fatal("stale for the same input")
	}
	if r2 := PreflightOut(in, []string{ItemTrustedTarget}); r2.Digest != r.Digest {
		t.Fatal("an acknowledgement changed the digest")
	}
	in.Groups[0].MaxSlots++
	if !r.Stale(in) {
		t.Fatal("not stale after a change")
	}
	a, b := goodInput(), goodInput()
	if a.Digest() != b.Digest() {
		t.Fatal("digest is not deterministic")
	}
}

// A login that is not a superuser of the target cannot keep the replication password out of the target's log, so every start asks for target_may_log_password as well,
// names what was read, and the acknowledgement is not part of the digest (giving it does not make the report stale). A superuser login is not asked.
func TestPreflightOutAsksForTheLogAcknowledgementOfALoginThatIsNotASuperuser(t *testing.T) {
	in := goodInput()
	if r := PreflightOut(in, []string{ItemTrustedTarget}); !r.CanStart || ids(r, Acknowledge)[ItemTargetMayLogSecret] != 0 {
		t.Fatalf("a superuser login is asked: %+v", r.Items)
	}
	in.Target.Superuser = false
	in.Target.Logging = []string{"log_statement=all", "pg_stat_statements"}
	r := PreflightOut(in, []string{ItemTrustedTarget})
	if r.CanStart || ids(r, Acknowledge)[ItemTargetMayLogSecret] != 1 {
		t.Fatalf("the acknowledgement is not asked: %+v", r.Items)
	}
	for _, it := range r.Items {
		if it.ID == ItemTargetMayLogSecret && (it.Given || !strings.Contains(it.Detail, "log_statement=all, pg_stat_statements")) {
			t.Errorf("%+v", it)
		}
	}
	r2 := PreflightOut(in, []string{ItemTrustedTarget, ItemTargetMayLogSecret})
	if !r2.CanStart || r2.Digest != r.Digest {
		t.Errorf("giving it must start the transfer and keep the report valid: %+v", r2)
	}
	// the other acknowledgement alone is not enough
	if PreflightOut(in, []string{ItemTargetMayLogSecret}).CanStart {
		t.Error("the trusted target was not given")
	}
}

// A logger of an extension is named in the acknowledgement: it cannot be switched off by a login and writes the statement whatever the settings say.
func TestPreflightOutNamesTheLoggersThatCannotBeSwitchedOff(t *testing.T) {
	in := goodInput()
	in.Target.Superuser = false
	in.Target.Logging = []string{"ext:pgaudit.log=all", "log_statement=ddl"}
	r := PreflightOut(in, []string{ItemTrustedTarget})
	for _, it := range r.Items {
		if it.ID == ItemTargetMayLogSecret {
			if !strings.Contains(it.Detail, "ext:pgaudit.log=all") || !strings.Contains(it.Detail, "cannot be switched off by a login") {
				t.Errorf("%s", it.Detail)
			}
			return
		}
	}
	t.Error("the acknowledgement is not asked")
}

func TestPreflightOutSaysWhenTheWALVolumeIsNotMeasured(t *testing.T) {
	r := PreflightOut(goodInput(), nil)
	if ids(r, Note)[ItemWALNotMeasured] != 0 {
		t.Fatalf("a measured volume is reported as not measured: %+v", r.Items)
	}
	in := goodInput()
	in.Groups[1].WALDeviceBytes = 0
	r = PreflightOut(in, []string{ItemTrustedTarget})
	var subj string
	for _, it := range r.Items {
		if it.ID == ItemWALNotMeasured {
			subj = it.Subject
		}
	}
	if subj != "group 1" || !r.CanStart {
		t.Fatalf("subject %q, canStart %v: %+v", subj, r.CanStart, r.Items)
	}
}

// A table whose structure would reach the target without a primary key or a replica identity is refused, even when the source is fine (review H1).
func TestATableWithoutAnIdentityOnTheTargetIsABlocker(t *testing.T) {
	in := goodInput()
	if r := PreflightOut(in, []string{ItemTrustedTarget}); !r.CanStart {
		t.Fatalf("the good input does not start: %+v", r.Items)
	}
	in.Leaves[0].NotCarried = true
	r := PreflightOut(in, []string{ItemTrustedTarget})
	if r.CanStart {
		t.Fatal("started although the target would have no way to find a row")
	}
	found := false
	for _, it := range r.Items {
		if it.ID == ItemReplicaIdentity && it.Severity == Blocker && strings.Contains(it.Detail, "no primary key") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no blocker: %+v", r.Items)
	}
}

// The counters that move on their own are not part of the digest, the facts that decide a blocker are (review N10).
func TestTheDigestIgnoresTheCountersThatMoveOnTheirOwn(t *testing.T) {
	base := OutInput{Database: "app", Groups: []GroupFacts{{Group: 0, WALLevel: "logical", MaxSlots: 10, UsedSlots: 1, MaxWALSenders: 10, UsedWALSenders: 1}}, Target: TargetFacts{SyncWorkers: 2}}
	moved := base
	moved.Groups = []GroupFacts{{Group: 0, WALLevel: "logical", MaxSlots: 10, UsedSlots: 4, MaxWALSenders: 10, UsedWALSenders: 3}}
	moved.LargeObjects, moved.Target.SyncWorkers = 5, 3
	if base.Digest() != moved.Digest() {
		t.Error("a standby that reconnected made the report stale")
	}
	other := base
	other.Groups = []GroupFacts{{Group: 0, WALLevel: "replica", MaxSlots: 10, UsedSlots: 1, MaxWALSenders: 10, UsedWALSenders: 1}}
	if base.Digest() == other.Digest() {
		t.Error("a change of wal_level did not change the digest")
	}
	if len(base.Groups) != 1 || base.Groups[0].UsedSlots != 1 {
		t.Error("the digest changed the input")
	}
}

// The free space of the WAL volume moves on its own (every write, every restart of a group), so it is not in the digest; the blocker that it decides is evaluated again
// by the recheck of the prepare on the bytes of that moment, so a volume that really is short still refuses the transfer. This tests the RULE with fed input: 0.4.0 does not measure the
// space (the feed leaves the fields 0, ADR 0079).
func TestTheDigestIgnoresTheWALSpaceButTheRecheckStillRefusesWhenItIsShort(t *testing.T) {
	started := goodInput()
	rep := PreflightOut(started, []string{ItemTrustedTarget})
	if !rep.CanStart {
		t.Fatalf("%+v", rep.Items)
	}
	// the volume moved: other free space, and a resized volume
	now := goodInput()
	for i := range now.Groups {
		now.Groups[i].WALFreeBytes -= 7 << 30
		now.Groups[i].WALDeviceBytes += 100 << 30
	}
	if rep.Stale(now) {
		t.Fatal("a change of the free space of the WAL volume made the report stale")
	}
	if r := PreflightOut(now, []string{ItemTrustedTarget}); !r.CanStart || r.Digest != rep.Digest {
		t.Fatalf("the report of the moved volume: %+v", r.Items)
	}
	// the volume is short now: the digest is the same, and the report that the recheck builds again cannot start
	short := goodInput()
	short.Groups[1].WALFreeBytes = 100 << 30
	if rep.Stale(short) {
		t.Fatal("the free space is in the digest")
	}
	r := PreflightOut(short, []string{ItemTrustedTarget})
	if r.CanStart || ids(r, Blocker)[ItemWALHeadroom] != 1 {
		t.Fatalf("a short WAL volume did not refuse the transfer: %+v", r.Items)
	}
	// what is in the digest still makes the report stale
	for name, mod := range map[string]func(in *OutInput){
		"wal level":  func(in *OutInput) { in.Groups[0].WALLevel = "replica" },
		"max slots":  func(in *OutInput) { in.Groups[0].MaxSlots = 3 },
		"the leaves": func(in *OutInput) { in.Leaves[0].Identity = 'n' },
		"the target": func(in *OutInput) { in.Target.Major = 18 },
		"the budget": func(in *OutInput) { in.MaxRetainedWALBytes = 1 << 30 },
	} {
		in := goodInput()
		mod(&in)
		if !rep.Stale(in) {
			t.Errorf("%s: the report is not stale", name)
		}
	}
}

// The target addresses (the limit of the replication login of the transfer to the target): without them the start asks for an acknowledgement, with a network
// that the rules of the servers would turn away it is refused, and a wide network asks for its own acknowledgement.
func TestPreflightOutTargetAddresses(t *testing.T) {
	in := goodInput()
	in.TargetAddresses = nil
	r := PreflightOut(in, []string{ItemTrustedTarget})
	if r.CanStart || ids(r, Acknowledge)[ItemTransferRoleAnyAddress] != 1 {
		t.Fatalf("no address: %+v", r.Items)
	}
	if r = PreflightOut(in, []string{ItemTrustedTarget, ItemTransferRoleAnyAddress}); !r.CanStart {
		t.Fatalf("acknowledged: %+v", r.Items)
	}
	// The same input with the addresses has no such item.
	if r = PreflightOut(goodInput(), []string{ItemTrustedTarget}); !r.CanStart || ids(r, Acknowledge)[ItemTransferRoleAnyAddress] != 0 {
		t.Fatalf("with an address: %+v", r.Items)
	}
	in = goodInput()
	in.TargetTurnedAway = []string{"203.0.113.0/24"}
	if r = PreflightOut(in, []string{ItemTrustedTarget, ItemTransferRoleAnyAddress}); r.CanStart || ids(r, Blocker)[ItemTargetAddressRefused] != 1 {
		t.Fatalf("turned away: %+v", r.Items)
	}
	in = goodInput()
	in.TargetAddresses = []string{"203.0.0.0/16", "198.51.100.5/32"}
	if r = PreflightOut(in, []string{ItemTrustedTarget}); r.CanStart || ids(r, Acknowledge)[ItemWideTargetNetwork] != 1 {
		t.Fatalf("wide: %+v", r.Items)
	}
	if r = PreflightOut(in, []string{ItemTrustedTarget, ItemWideTargetNetwork}); !r.CanStart {
		t.Fatalf("wide acknowledged: %+v", r.Items)
	}
	in = goodInput()
	in.Database = "my shop"
	if r = PreflightOut(in, []string{ItemTrustedTarget}); r.CanStart || ids(r, Blocker)[ItemDatabaseNameUnsupported] != 1 {
		t.Fatalf("a name that pg_hba.conf cannot carry: %+v", r.Items)
	}
	// The addresses are part of the digest: a report made for other addresses is stale.
	a, b := goodInput(), goodInput()
	b.TargetAddresses = []string{"198.51.100.0/24"}
	if a.Digest() == b.Digest() {
		t.Error("the digest ignores the target addresses")
	}
}

func TestAccessRulesOf(t *testing.T) {
	rules, role, err := AccessRulesOf(12, "shop", []string{"203.0.113.0/24"}, nil)
	if err != nil || role != "kingres_xfer_12" || len(rules) != 2 || rules[0].Address != "203.0.113.0/24" || rules[1].Kind == "" {
		t.Fatalf("%+v %q %v", rules, role, err)
	}
	if _, _, err := AccessRulesOf(12, "shop", []string{"203.0.0.0/16"}, nil); err == nil {
		t.Error("a wide network without the acknowledgement")
	}
	if _, _, err := AccessRulesOf(12, "shop", []string{"203.0.0.0/16"}, []string{AckWideTargetNetwork}); err != nil {
		t.Errorf("a wide network with it: %v", err)
	}
	if rules, _, err = AccessRulesOf(12, "shop", nil, nil); err != nil || len(rules) != 1 || rules[0].Kind != "reject_nossl" {
		t.Errorf("no address: %+v %v", rules, err)
	}
	if _, _, err := AccessRulesOf(12, "shop", []string{"203.0.113.5/24"}, nil); err == nil {
		t.Error("host bits")
	}
}
