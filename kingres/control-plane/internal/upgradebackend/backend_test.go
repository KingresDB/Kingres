// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/githubrel"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradepeer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

func fetchIn() clusterupgrade.FetchInput {
	return clusterupgrade.FetchInput{Version: "0.3.0", Major: 18, Servers: []clusterupgrade.Server{
		{ID: "10.0.0.1", Platform: "deb-amd64"}, {ID: "10.0.0.2", Platform: "deb-amd64"}}}
}

// ---- release

func TestLoadReleaseChecksTheSignedFiles(t *testing.T) {
	f := newFx(t)
	if _, err := LoadRelease(f.store, []upgradestore.Key{f.key}, "0.3.0", 18); err == nil {
		t.Fatal("an empty store")
	}
	f.install()
	rel, err := LoadRelease(f.store, []upgradestore.Key{f.key}, "0.3.0", 18)
	if err != nil || len(rel.Signers) != 1 || rel.Signers[0] != f.key.Fingerprint() || rel.Manifest.SysdbVersion != 61 {
		t.Fatalf("%+v %v", rel.Signers, err)
	}
	if _, err := LoadRelease(f.store, nil, "0.3.0", 18); err == nil {
		t.Error("a release that no trusted key signed")
	}
	if err := rel.CheckFiles(f.store, []string{debMain, debJit}); err != nil {
		t.Error(err)
	}
	if err := rel.CheckFiles(f.store, []string{"other.deb"}); err == nil {
		t.Error("a file that is not in the sums")
	}
	// the set follows the parts that are installed on the server
	for parts, want := range map[string]string{"": debMain, "jit": debMain + "," + debJit} {
		var in []string
		if parts != "" {
			in = strings.Split(parts, ",")
		}
		got, err := SetFor(rel.Manifest, 18, "deb-amd64", in)
		if err != nil || strings.Join(got, ",") != want {
			t.Errorf("parts %q: %v %v", parts, got, err)
		}
	}
	if _, err := SetFor(rel.Manifest, 18, "deb-amd64", []string{"plpython"}); err == nil || !strings.Contains(err.Error(), "plpython") {
		t.Errorf("a part that the release does not build: %v", err)
	}
	if _, err := SetFor(rel.Manifest, 18, "el9-amd64", nil); err == nil {
		t.Error("a platform that the release does not build")
	}
}

func TestADamagedFileInTheStoreIsNotTheSignedOne(t *testing.T) {
	f := newFx(t)
	f.files[debMain] = []byte("tampered")
	f.install(debMain)
	f.files[debMain] = nil
	f.install(upgradestore.ManifestName("0.3.0"), upgradepeer.SumsName, upgradepeer.NoteName)
	rel, err := LoadRelease(f.store, []upgradestore.Key{f.key}, "0.3.0", 18)
	if err != nil {
		t.Fatal(err)
	}
	if err := rel.CheckFiles(f.store, []string{debMain}); err == nil || !strings.Contains(err.Error(), "not the file that the signed sums list") {
		t.Errorf("%v", err)
	}
}

// ---- fetcher

type gh struct {
	list    []githubrel.Release
	listErr error
	fetched int
	put     func()
	err     error
}

func (g *gh) List(context.Context, int, string, string) ([]githubrel.Release, string, bool, error) {
	return g.list, "", false, g.listErr
}
func (g *gh) Fetch(_ context.Context, _ githubrel.Release, _ []string, _ []upgradestore.Key, _ *upgradestore.Store) (upgradestore.Manifest, []string, []string, error) {
	g.fetched++
	if g.put != nil && g.fetched == 1 {
		g.put()
	}
	return upgradestore.Manifest{}, nil, []string{"sig-fp"}, g.err
}

func newFetcher(f *fx, g GitHub, r upgradepeer.Remote) *Fetcher {
	return &Fetcher{Repo: f.repo, Store: f.store, GitHub: g, Keys: f.keys, Peers: r}
}

func TestFetchOfAnUploadedReleaseChecksItAndRecordsIt(t *testing.T) {
	f := newFx(t)
	f.install()
	ctx := context.Background()
	_ = f.repo.PutRelease(ctx, upgradesvc.ReleaseRec{Version: "0.3.0", Source: "upload"})
	fe := newFetcher(f, nil, newRemote())
	if err := fe.Fetch(ctx, fetchIn()); err != nil {
		t.Fatal(err)
	}
	recs, _ := f.repo.Releases(ctx)
	if len(recs) != 1 || !recs[0].Stored || !recs[0].Verified || recs[0].SignedBy != f.key.Fingerprint() || recs[0].Source != "upload" {
		t.Errorf("%+v", recs)
	}
	// a file that is missing from the store of an uploaded release
	_ = f.store.Remove("0.3.0", 18, debMain)
	if err := fe.Fetch(ctx, fetchIn()); err == nil {
		t.Error("an uploaded release without its package")
	}
	// no key trusts anything
	fe.Keys = func(context.Context) ([]upgradestore.Key, error) { return nil, nil }
	if err := fe.Fetch(ctx, fetchIn()); err == nil {
		t.Error("no trusted key")
	}
}

func TestFetchFromGitHubDownloadsAndRecords(t *testing.T) {
	f := newFx(t)
	ctx := context.Background()
	g := &gh{list: []githubrel.Release{{Tag: "kingres-0.3.0-pg18", Version: "0.3.0", Major: 18}}, put: func() { f.install() }}
	fe := newFetcher(f, g, newRemote())
	if err := fe.Fetch(ctx, fetchIn()); err != nil {
		t.Fatal(err)
	}
	recs, _ := f.repo.Releases(ctx)
	if g.fetched != 1 || len(recs) != 1 || !recs[0].Verified || recs[0].SignedBy != "sig-fp" || recs[0].Source != "github" {
		t.Errorf("fetched %d %+v", g.fetched, recs)
	}
	g.list = nil
	if err := fe.Fetch(ctx, fetchIn()); err == nil || !strings.Contains(err.Error(), "does not list") {
		t.Errorf("a release that GitHub does not list: %v", err)
	}
	g.listErr = errors.New("no route")
	if err := fe.Fetch(ctx, fetchIn()); err == nil || !strings.Contains(err.Error(), "cannot be reached") {
		t.Errorf("GitHub down: %v", err)
	}
	g.listErr, g.list, g.err = nil, []githubrel.Release{{Version: "0.3.0", Major: 18}}, errors.New("hash mismatch")
	if err := fe.Fetch(ctx, fetchIn()); err == nil {
		t.Error("a download that failed")
	}
	if err := newFetcher(f, nil, newRemote()).Fetch(ctx, fetchIn()); err == nil {
		t.Error("no client for GitHub")
	}
}

func TestVerifyOnSendsTheSetAndAsksTheHelper(t *testing.T) {
	f := newFx(t)
	f.install()
	r := newRemote("10.0.0.1", "10.0.0.2")
	r.servers["10.0.0.2"].status.Installed = "kingres 0.2.0-1 pg18; kingres-jit 0.2.0-1 pg18"
	fe := newFetcher(f, nil, r)
	ctx := context.Background()
	in := fetchIn()
	if err := fe.VerifyOn(ctx, in, in.Servers[0]); err != nil {
		t.Fatal(err)
	}
	if err := fe.VerifyOn(ctx, in, in.Servers[1]); err != nil {
		t.Fatal(err)
	}
	// server 1 got the main package, server 2 also the part that it has installed; both the signed files and the manifest
	if n := r.count("receive 10.0.0.1"); n != 4 {
		t.Errorf("server 1 received %d files: %v", n, r.calls)
	}
	if n := r.count("receive 10.0.0.2"); n != 5 {
		t.Errorf("server 2 received %d files: %v", n, r.calls)
	}
	if r.count("verify 10.0.0.1 "+debMain) != 1 || r.count("verify 10.0.0.2 "+debMain+","+debJit) != 1 {
		t.Errorf("the verify calls: %v", r.calls)
	}
	// a second verify does not send what the server has
	before := r.count("receive")
	if err := fe.VerifyOn(ctx, in, in.Servers[0]); err != nil {
		t.Fatal(err)
	}
	if r.count("receive") != before {
		t.Error("files that the server holds were sent again")
	}
	// the helper refuses: the refusal is returned as it is, so the step can read its code
	r.verifyEr["10.0.0.1"] = &helperclient.Error{Server: "10.0.0.1", Code: "E_HASH", Message: "damaged"}
	err := fe.VerifyOn(ctx, in, in.Servers[0])
	var he *helperclient.Error
	if !errors.As(err, &he) || he.Code != "E_HASH" {
		t.Errorf("%v", err)
	}
	// a server of another platform than the one that the input says
	r.servers["10.0.0.1"].status.Platform = "el9-amd64"
	if err := fe.VerifyOn(ctx, in, in.Servers[0]); err == nil {
		t.Error("a platform that is not the recorded one")
	}
	// a server that does not answer
	r.servers["10.0.0.2"].statusErr = errors.New("down")
	if err := fe.VerifyOn(ctx, in, in.Servers[1]); err == nil {
		t.Error("a server that does not answer")
	}
	// an installed part that the release does not build
	r.servers["10.0.0.1"].status = upgradepeer.StatusResult{Platform: "deb-amd64", Installed: "kingres 0.2.0-1 pg18; kingres-plpython 0.2.0-1 pg18"}
	if err := fe.VerifyOn(ctx, in, in.Servers[0]); err == nil || !strings.Contains(err.Error(), "plpython") {
		t.Errorf("%v", err)
	}
}

// ---- planner

func newPlanner(f *fx, m *members, o *observer, r upgradepeer.Remote) *Planner {
	return &Planner{Repo: f.repo, Store: f.store, Members: m, Obs: o, Peers: r, Keys: f.keys}
}

func TestFactsOfAHealthyClusterAndTheEvaluation(t *testing.T) {
	f := newFx(t)
	f.install()
	_ = f.repo.PutRelease(context.Background(), upgradesvc.ReleaseRec{Version: "0.3.0", Source: "github", Stored: true, Verified: true})
	r := newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	for id, s := range r.servers {
		for _, n := range []string{debMain, upgradestore.ManifestName("0.3.0"), upgradepeer.SumsName, upgradepeer.NoteName} {
			s.files[n] = true
		}
		_ = id
	}
	o := &observer{facts: healthyFacts()}
	o.facts.Groups = []upgradesvc.GroupFacts{{ID: 1, SynchronousCommit: true, StandbyInSync: true, HasSynchronousStandby: true}}
	p := newPlanner(f, threeMembers(), o, r)
	facts, err := p.Facts(context.Background(), "0.3.0", "console")
	if err != nil {
		t.Fatal(err)
	}
	if facts.Manifest == nil || !facts.SignedByTrusted || !facts.ReleaseVerified || facts.Major != 18 || len(facts.Servers) != 3 || facts.FileSizes[debMain] != 3000 || facts.InternalVersion != "1" {
		t.Fatalf("%+v", facts)
	}
	for _, s := range facts.Servers {
		if !s.Reachable || !s.HelperPresent || !s.StoreVerified || !s.DryRunOK || s.Platform != "deb-amd64" || !s.InstancesRunning || s.DiskFreeData == 0 {
			t.Errorf("server %+v", s)
		}
	}
	if r.count("verify") != 3 {
		t.Errorf("the dry run was asked %d times", r.count("verify"))
	}
	pf, err := p.Preflight(context.Background(), "0.3.0", "console")
	if err != nil || pf.Version != "0.3.0" || len(pf.Checks) < 14 {
		t.Fatalf("%+v %v", pf, err)
	}
	for _, c := range pf.Checks {
		if c.ID == "P1" || c.ID == "P2" || c.ID == "P3" || c.ID == "P4" {
			if c.Status == clusterupgrade.CheckBlocked {
				t.Errorf("%s is blocked: %s", c.ID, c.Reason)
			}
		}
	}
}

func TestFactsSayWhatIsMissing(t *testing.T) {
	f := newFx(t)
	r := newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	r.servers["10.0.0.2"].statusErr = errors.New("down")
	r.servers["10.0.0.3"].status.HelperPresent = false
	m := threeMembers()
	m.list[0].Reachable = false
	p := newPlanner(f, m, &observer{facts: healthyFacts()}, r)
	// no release in the store: the manifest is nil and the checks that need it block
	facts, err := p.Facts(context.Background(), "0.3.0", "console")
	if err != nil {
		t.Fatal(err)
	}
	if facts.Manifest != nil || facts.SignedByTrusted || facts.ReleaseVerified {
		t.Errorf("a release that is not in the store: %+v", facts)
	}
	reach := map[string]bool{}
	for _, s := range facts.Servers {
		reach[s.ID] = s.Reachable
	}
	if reach["10.0.0.1"] || reach["10.0.0.2"] || !reach["10.0.0.3"] {
		t.Errorf("reachable: %v", reach)
	}
	pf, _ := p.Preflight(context.Background(), "0.3.0", "console")
	if pf.Startable {
		t.Error("a cluster with servers that do not answer is startable")
	}
	// the state of the cluster cannot be read: an error, not a pass
	p.Obs.(*observer).err = errors.New("no database")
	if _, err := p.Facts(context.Background(), "0.3.0", "console"); err == nil {
		t.Error("the cluster facts failed silently")
	}
}

func TestADryRunThatTheHelperRefusesIsAReasonNotAPass(t *testing.T) {
	f := newFx(t)
	f.install()
	r := newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	for _, s := range r.servers {
		for _, n := range []string{debMain, upgradestore.ManifestName("0.3.0"), upgradepeer.SumsName, upgradepeer.NoteName} {
			s.files[n] = true
		}
	}
	r.verifyEr["10.0.0.1"] = &helperclient.Error{Code: "E_DEPENDENCIES", Message: "libx is not installed"}
	r.verifyEr["10.0.0.2"] = &helperclient.Error{Code: "E_UNKNOWN_INSTALLED", Message: "a package of the family is installed"}
	r.servers["10.0.0.3"].files = map[string]bool{debMain: true} // the rest was not sent
	p := newPlanner(f, threeMembers(), &observer{facts: healthyFacts()}, r)
	facts, _ := p.Facts(context.Background(), "0.3.0", "console")
	by := map[string]upgradesvc.ServerFacts{}
	for _, s := range facts.Servers {
		by[s.ID] = s
	}
	if s := by["10.0.0.1"]; s.DryRunOK || !strings.Contains(s.DryRunReason, "E_DEPENDENCIES") || !s.StoreVerified {
		t.Errorf("%+v", s)
	}
	if s := by["10.0.0.2"]; s.DryRunOK || len(s.UnknownInstalled) != 1 {
		t.Errorf("%+v", s)
	}
	if s := by["10.0.0.3"]; s.DryRunOK || s.StoreVerified || !strings.Contains(s.DryRunReason, "not on the server") {
		t.Errorf("%+v", s)
	}
	if r.count("verify 10.0.0.3") != 0 {
		t.Error("the helper was asked to verify files that are not on the server")
	}
}

func TestBuildInputOrdersTheServersAndTakesTheirSets(t *testing.T) {
	f := newFx(t)
	f.install()
	r := newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	r.servers["10.0.0.3"].status.Installed = "kingres 0.2.0-1 pg18; kingres-jit 0.2.0-1 pg18"
	p := newPlanner(f, threeMembers(), &observer{facts: healthyFacts()}, r)
	in, err := p.BuildInput(context.Background(), upgradesvc.StartRequest{Version: "0.3.0", AcceptOutageGroups: []int64{2}, AcceptVisibilityGap: true})
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, s := range in.Servers {
		order = append(order, s.ID+":"+strings.Join(s.Files, "+"))
	}
	want := []string{"10.0.0.1:" + debMain, "10.0.0.3:" + debMain + "+" + debJit, "10.0.0.2:" + debMain} // the leader (10.0.0.2) last
	if strings.Join(order, " ") != strings.Join(want, " ") {
		t.Errorf("order %v, want %v", order, want)
	}
	if in.Version != "0.3.0" || in.SysdbVersion != 61 || len(in.AcceptOutageGroups) != 1 || !in.AcceptVisibilityGap {
		t.Errorf("%+v", in)
	}
	r.servers["10.0.0.1"].statusErr = errors.New("down")
	if _, err := p.BuildInput(context.Background(), upgradesvc.StartRequest{Version: "0.3.0"}); err == nil {
		t.Error("a run was built with a server that does not answer")
	}
	if _, err := p.BuildInput(context.Background(), upgradesvc.StartRequest{Version: "0.9.0"}); err == nil {
		t.Error("a run was built for a release that is not in the store")
	}
}

func TestFetchInputNeedsEveryServerAndItsPlatform(t *testing.T) {
	f := newFx(t)
	r := newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	p := newPlanner(f, threeMembers(), &observer{}, r)
	in, err := p.FetchInput(context.Background(), "0.3.0")
	if err != nil || in.Major != 18 || len(in.Servers) != 3 || in.Servers[0].Platform != "deb-amd64" {
		t.Fatalf("%+v %v", in, err)
	}
	r.servers["10.0.0.2"].status.Platform = ""
	if _, err := p.FetchInput(context.Background(), "0.3.0"); err == nil {
		t.Error("a server of a platform that no release is built for")
	}
}

func TestTopologyListsTheServersWithTheirHelpers(t *testing.T) {
	f := newFx(t)
	r := newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	r.servers["10.0.0.1"].status.Installed = "kingres 0.2.0-1 pg18; kingres-jit 0.2.0-1 pg18"
	r.servers["10.0.0.1"].status.Keys = []helperclient.KeyInfo{{Fingerprint: "aa"}, {Fingerprint: "bb", Retired: true}}
	r.servers["10.0.0.3"].statusErr = errors.New("down")
	_ = f.repo.PutRelease(context.Background(), upgradesvc.ReleaseRec{Version: "0.3.0", Source: "github", Stored: true})
	r.servers["10.0.0.1"].files[debMain] = true
	top := Topology{Members: threeMembers(), Peers: r, Repo: f.repo}
	list, err := top.Servers(context.Background())
	if err != nil || len(list) != 3 {
		t.Fatalf("%v %v", list, err)
	}
	a, c := list[0], list[2]
	if a.Platform != "deb-amd64" || !a.HelperPresent || len(a.Packages) != 2 || len(a.TrustedKeys) != 1 || a.TrustedKeys[0] != "aa" || !a.StoreVerified || a.Version != "0.2.0" {
		t.Errorf("%+v", a)
	}
	if c.HelperPresent || c.Platform != "" || c.ID != "10.0.0.3" {
		t.Errorf("a server that does not answer: %+v", c)
	}
	if m, err := top.Major(context.Background()); err != nil || m != 18 {
		t.Errorf("%d %v", m, err)
	}
}

// ---- keys

func TestKeysAreGivenToEveryHelperAndAcceptedWhenOneAccepts(t *testing.T) {
	r := newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	k := Keys{Members: threeMembers(), Peers: r}
	ctx := context.Background()
	r.servers["10.0.0.2"].keyErr = &helperclient.Error{Code: "E_KEY_EXISTS"}
	if err := k.Add(ctx, "kingres-verify-release+x+y", nil); err != nil {
		t.Errorf("one server refused, two accepted: %v", err)
	}
	if r.count("addkey") != 3 {
		t.Errorf("the key went to %d servers", r.count("addkey"))
	}
	for _, s := range r.servers {
		s.keyErr = &helperclient.Error{Code: "E_KEY_NOT_ENDORSED", Message: "not endorsed"}
	}
	if err := k.Add(ctx, "k", []byte("e")); err == nil || !strings.Contains(err.Error(), "E_KEY_NOT_ENDORSED") {
		t.Errorf("no server accepted: %v", err)
	}
	if err := k.Retire(ctx, strings.Repeat("a", 64), []byte("s")); err == nil {
		t.Error("no helper accepted the statement")
	}
	for _, s := range r.servers {
		s.keyErr = nil
	}
	if err := k.Retire(ctx, strings.Repeat("a", 64), []byte("s")); err != nil {
		t.Error(err)
	}
	k.Members = &members{major: 18}
	if err := k.Add(ctx, "k", nil); err == nil {
		t.Error("a cluster with no server")
	}
}

func TestKeyStatesAreReadFromEveryHelper(t *testing.T) {
	r := newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	r.servers["10.0.0.1"].status.Keys = []helperclient.KeyInfo{{Fingerprint: "aa"}, {Fingerprint: "bb", Retired: true}}
	r.servers["10.0.0.2"].status.Keys = []helperclient.KeyInfo{{Fingerprint: "aa"}}
	r.servers["10.0.0.3"].statusErr = errors.New("down")
	got, err := (Keys{Members: threeMembers(), Peers: r}).States(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	fmtOf := func(l []upgradesvc.KeyServer) string {
		var s []string
		for _, x := range l {
			s = append(s, x.ServerID+"="+x.State)
		}
		return strings.Join(s, ",")
	}
	if fmtOf(got["aa"]) != "10.0.0.1=trusted,10.0.0.2=trusted" || fmtOf(got["bb"]) != "10.0.0.1=retired,10.0.0.2=absent" || len(got) != 2 {
		t.Errorf("%v", got)
	}
}

// While a run installs on a server its helper refuses the status (E_HALF_INSTALLED) and the answer has no keys: that server did not answer, it does not lack the key. A helper that
// answers with an empty key set does lack it.
func TestAHelperThatRefusesTheStatusSaysNothingAboutItsKeys(t *testing.T) {
	r := newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	r.servers["10.0.0.1"].status.Keys = []helperclient.KeyInfo{{Fingerprint: "aa"}}
	r.servers["10.0.0.2"].status = upgradepeer.StatusResult{Platform: "deb-amd64", HelperPresent: true}
	got, err := (Keys{Members: threeMembers(), Peers: r}).States(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, x := range got["aa"] {
		s = append(s, x.ServerID+"="+x.State)
	}
	if strings.Join(s, ",") != "10.0.0.1=trusted,10.0.0.3=absent" || len(got) != 1 {
		t.Errorf("%v", got)
	}
}

// A file that the helper finds damaged on a server is sent again with the order to replace it, and the set is verified again; a second refusal ends the step.
func TestADamagedFileOnAServerIsReplacedOnce(t *testing.T) {
	f := newFx(t)
	f.install()
	r := newRemote("10.0.0.1")
	fe := newFetcher(f, nil, r)
	in := clusterupgrade.FetchInput{Version: "0.3.0", Major: 18, Servers: []clusterupgrade.Server{{ID: "10.0.0.1", Platform: "deb-amd64"}}}
	r.verifyOnce["10.0.0.1"] = &helperclient.Error{Code: "E_HASH", Message: "damaged"}
	if err := fe.VerifyOn(context.Background(), in, in.Servers[0]); err != nil {
		t.Fatal(err)
	}
	if r.count("verify 10.0.0.1") != 2 || r.count("receive 10.0.0.1 "+debMain+" replace") != 1 {
		t.Errorf("%v", r.calls)
	}
	// the helper refuses again: the answer is the refusal
	r.verifyEr["10.0.0.1"] = &helperclient.Error{Code: "E_HASH", Message: "damaged"}
	var he *helperclient.Error
	if err := fe.VerifyOn(context.Background(), in, in.Servers[0]); !errors.As(err, &he) {
		t.Errorf("%v", err)
	}
}

type blockingRemote struct {
	*remote
	slow string
}

func (b blockingRemote) Status(ctx context.Context, server string, ref *upgradepeer.ReleaseRef, key string) (upgradepeer.StatusResult, error) {
	if server == b.slow {
		<-ctx.Done() // a helper that never answers
		return upgradepeer.StatusResult{}, ctx.Err()
	}
	return b.remote.Status(ctx, server, ref, key)
}

// A helper that does not answer holds up the page for the time of the timeout and no longer: the other servers are listed with what they say, and the one that is silent is
// listed without a helper (the page of the first cluster run answered 500 while one helper was stuck).
func TestAServerThatDoesNotAnswerDoesNotHoldUpTheTopology(t *testing.T) {
	old := StatusTimeout
	StatusTimeout = 100 * time.Millisecond
	defer func() { StatusTimeout = old }()
	f := newFx(t)
	r := blockingRemote{remote: newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3"), slow: "10.0.0.2"}
	top := Topology{Members: threeMembers(), Peers: r, Repo: f.repo}
	start := time.Now()
	list, err := top.Servers(context.Background())
	if err != nil || len(list) != 3 {
		t.Fatalf("%v %v", list, err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("the page waited %s", time.Since(start))
	}
	if !list[0].HelperPresent || list[1].HelperPresent || !list[2].HelperPresent {
		t.Errorf("%+v", list)
	}
	k := Keys{Members: threeMembers(), Peers: r}
	if _, err := k.States(context.Background()); err != nil {
		t.Error(err)
	}
}

// The dry run of the package manager is what the preflight, the fetch and the verify of a run ask the helper for: every verify of the backend is a check (the first cluster run
// found that a plain verify never made the dry run, so a server whose dependencies were not met passed P3).
func TestEveryVerifyOfTheBackendAsksForTheCheck(t *testing.T) {
	f := newFx(t)
	f.install()
	r := newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	for _, s := range r.servers {
		for _, n := range []string{debMain, upgradestore.ManifestName("0.3.0"), upgradepeer.SumsName, upgradepeer.NoteName} {
			s.files[n] = true
		}
	}
	obs, _, _, _ := allPorts(f)
	p := &Planner{Repo: f.repo, Store: f.store, Members: threeMembers(), Obs: obs, Peers: r, Keys: f.keys}
	if _, err := p.Preflight(context.Background(), "0.3.0", "console"); err != nil {
		t.Fatal(err)
	}
	if r.count("verify") != 3 || r.count("check") != 3 {
		t.Errorf("the preflight made %d verifies and %d checks: %v", r.count("verify"), r.count("check"), r.calls)
	}
	g := newCrig(t)
	if err := g.c.Verify(g.ctx(), g.in.Servers[0]); err != nil {
		t.Fatal(err)
	}
	if g.r.count("check 10.0.0.1") != 1 {
		t.Errorf("the verify of a run made no check: %v", g.r.calls)
	}
	in := clusterupgrade.FetchInput{Version: "0.3.0", Major: 18, Servers: []clusterupgrade.Server{{ID: "10.0.0.1", Platform: "deb-amd64"}}}
	fe := newFetcher(f, nil, r)
	before := r.count("check")
	if err := fe.VerifyOn(context.Background(), in, in.Servers[0]); err != nil {
		t.Fatal(err)
	}
	if r.count("check") != before+1 {
		t.Errorf("the verify of the fetch made no check")
	}
}

// A server that already runs the target (a run that stopped after it was installed) is not part of the next run to the same target: the run does not receive or install on it,
// and the preflight does not make the dry run of a set that it would refuse as not newer.
func TestAServerThatRunsTheTargetAlreadyIsLeftOutOfTheNextRun(t *testing.T) {
	f := newFx(t)
	f.install()
	r := newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	m := threeMembers()
	m.list[0].Version = "0.3.0"
	r.servers["10.0.0.1"].status.Installed = "kingres 0.3.0-1 pg18"
	r.verifyEr["10.0.0.1"] = &helperclient.Error{Code: "E_NOT_NEWER", Message: "the package is not newer than the installed one"}
	for _, s := range r.servers {
		for _, n := range []string{debMain, upgradestore.ManifestName("0.3.0"), upgradepeer.SumsName, upgradepeer.NoteName} {
			s.files[n] = true
		}
	}
	p := newPlanner(f, m, &observer{facts: healthyFacts()}, r)
	in, err := p.BuildInput(context.Background(), upgradesvc.StartRequest{Version: "0.3.0", AcceptOutageGroups: []int64{2}})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range in.Servers {
		if s.ID == "10.0.0.1" {
			t.Errorf("a server that runs the target is in the run: %+v", in.Servers)
		}
	}
	if len(in.Servers) != 2 {
		t.Errorf("%d servers in the run", len(in.Servers))
	}
	facts, _ := p.Facts(context.Background(), "0.3.0", "console")
	for _, s := range facts.Servers {
		if s.ID == "10.0.0.1" && (!s.DryRunOK || !s.StoreVerified) {
			t.Errorf("a server at the target blocks P3: %+v", s)
		}
	}
	if r.count("verify 10.0.0.1") != 0 {
		t.Error("the dry run was made for a server that runs the target")
	}
}

// A release that does not verify says how many trusted keys the server knew: no key at all (a key set that was not read) is told from keys that did not sign the note.
func TestAReleaseThatDoesNotVerifySaysHowManyKeysTheServerKnew(t *testing.T) {
	f := newFx(t)
	f.install()
	_, err := LoadRelease(f.store, nil, "0.3.0", 18)
	if err == nil || !strings.Contains(err.Error(), "knows 0 trusted release keys") {
		t.Fatalf("%v", err)
	}
}

// A server of an image has no helper; the keys of its image files count as its key set (ADR 0080). A server that has no valid key file does not answer, and a server of an older
// version that has no helper and no files does not either.
func TestKeyStatesOfImageServersComeFromTheirFiles(t *testing.T) {
	r := newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	image := func(keys ...helperclient.KeyInfo) upgradepeer.StatusResult {
		return upgradepeer.StatusResult{Platform: "deb-amd64", FromImage: true, Orchestrator: "kubernetes", ImageRun: true, Keys: keys}
	}
	r.servers["10.0.0.1"].status = image(helperclient.KeyInfo{Fingerprint: "aa"})
	r.servers["10.0.0.2"].status = image(helperclient.KeyInfo{Fingerprint: "aa"}, helperclient.KeyInfo{Fingerprint: "bb"})
	r.servers["10.0.0.3"].status = image() // no valid key file
	got, err := (Keys{Members: threeMembers(), Peers: r}).States(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, x := range got["aa"] {
		s = append(s, x.ServerID+"="+x.State)
	}
	if strings.Join(s, ",") != "10.0.0.1=trusted,10.0.0.2=trusted" || len(got["bb"]) != 2 || got["bb"][0].State != "absent" || len(got) != 2 {
		t.Errorf("%v", got)
	}
	// a package server with its helper next to image servers: the same rule for all
	r.servers["10.0.0.3"].status = upgradepeer.StatusResult{Platform: "deb-amd64", HelperPresent: true, Keys: []helperclient.KeyInfo{{Fingerprint: "aa"}}}
	got, _ = (Keys{Members: threeMembers(), Peers: r}).States(context.Background())
	if len(got["aa"]) != 3 || got["aa"][2].State != "trusted" {
		t.Errorf("mixed cluster: %v", got)
	}
}

// The key strings of the files of an image (ADR 0083): a key that the servers report with one string is given; one with two strings, a retired one and one a helper lists are not.
func TestShippedKeyStringsAreTheOnesEveryImageServerReports(t *testing.T) {
	r := newRemote("10.0.0.1", "10.0.0.2", "10.0.0.3")
	image := func(keys ...helperclient.KeyInfo) upgradepeer.StatusResult {
		return upgradepeer.StatusResult{Platform: "deb-amd64", FromImage: true, Orchestrator: "none", Keys: keys}
	}
	r.servers["10.0.0.1"].status = image(helperclient.KeyInfo{Fingerprint: "aa", KeyString: "ks-a"}, helperclient.KeyInfo{Fingerprint: "bb", KeyString: "ks-b"}, helperclient.KeyInfo{Fingerprint: "cc", KeyString: "ks-c"})
	r.servers["10.0.0.2"].status = image(helperclient.KeyInfo{Fingerprint: "aa", KeyString: "ks-a"}, helperclient.KeyInfo{Fingerprint: "bb", KeyString: "other"}, helperclient.KeyInfo{Fingerprint: "cc", KeyString: "ks-c", Retired: true})
	r.servers["10.0.0.3"].status = upgradepeer.StatusResult{Platform: "deb-amd64", HelperPresent: true, Keys: []helperclient.KeyInfo{{Fingerprint: "aa"}}}
	got, err := (Keys{Members: threeMembers(), Peers: r}).Shipped(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["aa"] != "ks-a" {
		t.Errorf("%v", got)
	}
}
