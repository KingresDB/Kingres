// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import (
	"context"
	"strings"
	"testing"
)

const (
	projectKey = "kingres-verify-release+dc5771ec+AW28IvL0KLUPGpksjDjO9JpNUPiUkg9oJmwQ8Z2Ik5mt"
	projectFP  = "81ac03cf18cf327bcdb757473e71851ec1d8c19eb6d6a8f33a08cb2574bcffd5"
)

type shippedKeys struct {
	statesKeys
	shipped map[string]string
}

func (k shippedKeys) Shipped(context.Context) (map[string]string, error) { return k.shipped, nil }

// Issue 89: every server of an image lists the key of its files as trusted and the table has no row: the key is recorded as trusted. A server that lacks it, a key that the table
// knows (even retired), a string that is not the key of its fingerprint, and a Service whose helper does not report key strings adopt nothing.
func TestTheKeyOfTheImageFilesIsRecordedWhenEveryServerListsIt(t *testing.T) {
	ctx := context.Background()
	tr := func(ids ...string) []KeyServer {
		var out []KeyServer
		for _, id := range ids {
			out = append(out, KeyServer{ServerID: id, State: "trusted"})
		}
		return out
	}
	for name, tc := range map[string]struct {
		states  map[string][]KeyServer
		shipped map[string]string
		known   string
		want    []string
	}{
		"every server lists it":    {states: map[string][]KeyServer{projectFP: tr("a", "b", "c")}, shipped: map[string]string{projectFP: projectKey}, want: []string{projectFP + " trusted"}},
		"one server lacks it":      {states: map[string][]KeyServer{projectFP: tr("a", "b")}, shipped: map[string]string{projectFP: projectKey}},
		"one server says absent":   {states: map[string][]KeyServer{projectFP: append(tr("a", "b"), KeyServer{ServerID: "c", State: "absent"})}, shipped: map[string]string{projectFP: projectKey}},
		"retired in the table":     {states: map[string][]KeyServer{projectFP: tr("a", "b", "c")}, shipped: map[string]string{projectFP: projectKey}, known: "retired", want: []string{projectFP + " retired"}},
		"string of another key":    {states: map[string][]KeyServer{strings.Repeat("a", 64): tr("a", "b", "c")}, shipped: map[string]string{strings.Repeat("a", 64): projectKey}},
		"no string from a helper":  {states: map[string][]KeyServer{projectFP: tr("a", "b", "c")}},
		"the table knows it as is": {states: map[string][]KeyServer{projectFP: tr("a", "b", "c")}, shipped: map[string]string{projectFP: projectKey}, known: "pending", want: []string{projectFP + " trusted"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, _, repo, _ := jobService(t)
			s.Topo = forcedTopo{} // three servers
			if tc.known != "" {
				_ = repo.PutKey(ctx, KeyRec{Fingerprint: projectFP, KeyString: projectKey, State: tc.known, AddedBy: "t"})
			}
			s.Keys = shippedKeys{statesKeys: statesKeys{states: tc.states}, shipped: tc.shipped}
			s.reconcileKeys(ctx)
			var got []string
			recs, _ := repo.Keys(ctx)
			for _, k := range recs {
				got = append(got, k.Fingerprint+" "+k.State)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("got %v, want %v", got, tc.want)
			}
			if tc.known == "" && len(recs) == 1 && recs[0].AddedBy != "image" {
				t.Errorf("added by %q", recs[0].AddedBy)
			}
		})
	}
}

// The final check of a run, an upload or a preflight that comes before the next pass of the job asks the servers itself about a pending key; a key that a server lacks, or that was
// retired, is still not used.
func TestTheTrustedKeysAskTheServersAboutAPendingKey(t *testing.T) {
	ctx := context.Background()
	all := []KeyServer{{ServerID: "a", State: "trusted"}, {ServerID: "b", State: "trusted"}, {ServerID: "c", State: "trusted"}}
	lacks := []KeyServer{all[0], all[1], {ServerID: "c", State: "absent"}}
	for name, tc := range map[string]struct {
		state string
		list  []KeyServer
		want  int
	}{
		"every server lists it": {"pending", all, 1},
		"two of three answer":   {"pending", all[:2], 0},
		"one server lacks it":   {"pending", lacks, 0},
		"retired":               {"retired", all, 0},
		"trusted, two answer":   {"trusted", all[:2], 1},
	} {
		s, _, _, repo, _ := jobService(t)
		s.Topo = forcedTopo{} // three servers
		_ = repo.PutKey(ctx, KeyRec{Fingerprint: projectFP, KeyString: projectKey, State: tc.state, AddedBy: "t"})
		s.Keys = statesKeys{states: map[string][]KeyServer{projectFP: tc.list}}
		if got, err := s.TrustedKeys(ctx); err != nil || len(got) != tc.want {
			t.Errorf("%s: %d keys, want %d (%v)", name, len(got), tc.want, err)
		}
	}
}

// Issue 91 (4): servers that run different versions are a mixed cluster although no run recorded it; the recorded target stays empty.
func TestServersOfDifferentVersionsAreAMixedCluster(t *testing.T) {
	ctx := context.Background()
	s, _, _, _, _ := jobService(t)
	s.Topo = mixedTopo{}
	st, err := s.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "mixed" || st.TargetVersion != "" {
		t.Errorf("state %q target %q", st.State, st.TargetVersion)
	}
	s.Topo = forcedTopo{} // 0.3.0 and one server that did not answer (no version)
	if st, _ = s.Status(ctx); st.State != "none" {
		t.Errorf("a server without a version made the state %q", st.State)
	}
}

type mixedTopo struct{}

func (mixedTopo) Servers(context.Context) ([]ServerInfo, error) {
	return []ServerInfo{{ID: "a", Version: "0.4.1"}, {ID: "b", Version: "0.5.0"}}, nil
}
func (mixedTopo) Major(context.Context) (int, error) { return 18, nil }

// Issue 91 (3): P6 counts the critical alerts of the whole cluster that the overview counts, and a count that misses a server blocks.
func TestP6ReadsTheAlertsOfTheCluster(t *testing.T) {
	var f Facts
	f.CriticalAlerts = 1
	p := Evaluate(f, "0.5.1")
	for _, c := range p.Checks {
		if c.ID == "P6" && (c.Status != "blocked" || !strings.Contains(c.Reason, "1 critical alerts")) {
			t.Errorf("%+v", c)
		}
	}
	f = Facts{AlertsPartial: true}
	for _, c := range Evaluate(f, "0.5.1").Checks {
		if c.ID == "P6" && (c.Status != "blocked" || !strings.Contains(c.Reason, "cannot be counted")) {
			t.Errorf("%+v", c)
		}
	}
	ctx := WithOpenAlerts(context.Background(), OpenAlertFact{Critical: 2, Partial: true})
	if got, ok := OpenAlertsFrom(ctx); !ok || got.Critical != 2 || !got.Partial {
		t.Errorf("%+v %v", got, ok)
	}
}
