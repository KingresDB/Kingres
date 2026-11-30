// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradepeer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

const (
	debMain = "kingres_0.3.0+pg18-1_amd64.deb"
	debJit  = "kingres-jit_0.3.0+pg18-1_amd64.deb"
	debPy   = "kingres-plpython_0.3.0+pg18-1_amd64.deb"
)

// fx is a signed release 0.3.0 in a store, with the key that signed it.
type fx struct {
	t     *testing.T
	store *upgradestore.Store
	key   upgradestore.Key
	repo  *upgradesvc.MemRepo
	files map[string][]byte
}

func newFx(t *testing.T) *fx {
	t.Helper()
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, ed25519.SeedSize))
	pub := priv.Public().(ed25519.PublicKey)
	id := sha256.Sum256(append([]byte(upgradestore.KeyName+"\n\x01"), pub...))
	ks := upgradestore.KeyName + "+" + hex.EncodeToString(id[:4]) + "+" + base64.StdEncoding.EncodeToString(append([]byte{1}, pub...))
	key, err := upgradestore.ParseKeyString(ks)
	if err != nil {
		t.Fatal(err)
	}
	f := &fx{t: t, store: &upgradestore.Store{Root: t.TempDir()}, key: key, repo: upgradesvc.NewMemRepo(), files: map[string][]byte{}}
	manifest := []byte(`{"format":1,"version":"0.3.0","min_from":"0.2.0","sysdb_version":61,"internal_version":"1","packages":{"pg18":{"deb-amd64":{"main":"` + debMain +
		`","optional":["` + debJit + `"]}}},"extensions":{"kingres_shard":{"default_version":"0.10","updates_from":"0.1"}},"routing_settings":["kingres_shard.enable_routing","kingres_shard.enable_pushdown"],` +
		`"preload_changes":false,"conffile_changes":{"removed":[],"renamed":{},"new_mandatory":[]},"notes_url":"https://example.org/n"}` + "\n")
	f.files[debMain], f.files[debJit] = bytes.Repeat([]byte("m"), 3000), bytes.Repeat([]byte("j"), 2000)
	f.files[upgradestore.ManifestName("0.3.0")] = manifest
	h := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	var sums bytes.Buffer
	for _, n := range []string{upgradestore.ManifestName("0.3.0"), debMain, debJit} {
		sums.WriteString(h(f.files[n]) + "  " + n + "\n")
	}
	f.files[upgradepeer.SumsName] = sums.Bytes()
	line := append(append([]byte{}, id[:4]...), ed25519.Sign(priv, sums.Bytes())...)
	f.files[upgradepeer.NoteName] = append(append(append([]byte{}, sums.Bytes()...), '\n'), []byte("— "+upgradestore.KeyName+" "+base64.StdEncoding.EncodeToString(line)+"\n")...)
	return f
}

// install puts the named files (all when none are named) in the store of the leader.
func (f *fx) install(names ...string) {
	f.t.Helper()
	if len(names) == 0 {
		for n := range f.files {
			names = append(names, n)
		}
	}
	for _, n := range names {
		if _, err := f.store.Put("0.3.0", 18, n, bytes.NewReader(f.files[n]), int64(len(f.files[n]))); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *fx) keys(context.Context) ([]upgradestore.Key, error) { return []upgradestore.Key{f.key}, nil }

// ---- the transport to the helpers

type remote struct {
	mu         sync.Mutex
	calls      []string
	servers    map[string]*srv
	verifyEr   map[string]error
	verifyOnce map[string]error
	instErr    map[string]error
}

type srv struct {
	files     map[string]bool
	status    upgradepeer.StatusResult
	statusErr error
	keys      []string
	keyErr    error
}

func newRemote(ids ...string) *remote {
	r := &remote{servers: map[string]*srv{}, verifyEr: map[string]error{}, verifyOnce: map[string]error{}, instErr: map[string]error{}}
	for _, id := range ids {
		r.servers[id] = &srv{files: map[string]bool{}, status: upgradepeer.StatusResult{Platform: "deb-amd64", HelperPresent: true, HelperVersion: "0.2.0", Installed: "kingres 0.2.0-1 pg18",
			Space: upgradepeer.Space{FreeStore: 10 << 30, FreeOpt: 10 << 30, FreeData: 100 << 30, DataBytes: 1 << 30}}}
	}
	return r
}

func (r *remote) log(format string, a ...any) {
	r.mu.Lock()
	r.calls = append(r.calls, fmt.Sprintf(format, a...))
	r.mu.Unlock()
}

func (r *remote) count(prefix string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (r *remote) Receive(_ context.Context, server string, fr internalapi.UpgradeFrame, body io.Reader) (upgradepeer.ReceiveResult, error) {
	if fr.Replace {
		r.log("receive %s %s replace", server, fr.Name)
	} else {
		r.log("receive %s %s", server, fr.Name)
	}
	b, _ := io.ReadAll(body)
	s := r.servers[server]
	sum := sha256.Sum256(b)
	if int64(len(b)) != fr.Size || hex.EncodeToString(sum[:]) != fr.SHA256 {
		return upgradepeer.ReceiveResult{}, errors.New("the bytes are not the frame")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s.files[fr.Name] = true
	return upgradepeer.ReceiveResult{}, nil
}

func (r *remote) Verify(_ context.Context, server string, q upgradepeer.SetRequest) (upgradepeer.HelperAnswer, error) {
	r.log("verify %s %s", server, strings.Join(q.Names, ","))
	if q.Check {
		r.log("check %s", server)
	}
	if err := r.verifyOnce[server]; err != nil {
		delete(r.verifyOnce, server)
		return upgradepeer.HelperAnswer{}, err
	}
	return upgradepeer.HelperAnswer{}, r.verifyEr[server]
}

func (r *remote) Install(_ context.Context, server string, q upgradepeer.SetRequest) (upgradepeer.HelperAnswer, error) {
	r.log("install %s %s %s", server, q.RequestKey, strings.Join(q.Names, ","))
	if err := r.instErr[server]; err != nil {
		return upgradepeer.HelperAnswer{}, err
	}
	r.mu.Lock()
	r.servers[server].status.State = "done"
	r.mu.Unlock()
	return upgradepeer.HelperAnswer{}, nil
}

func (r *remote) Status(_ context.Context, server string, ref *upgradepeer.ReleaseRef, key string) (upgradepeer.StatusResult, error) {
	r.log("status %s %v %s", server, ref != nil, key)
	s, ok := r.servers[server]
	if !ok || s.statusErr != nil {
		if ok {
			return upgradepeer.StatusResult{}, s.statusErr
		}
		return upgradepeer.StatusResult{}, errors.New("unknown server")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := s.status
	out.Files = nil
	for n := range s.files {
		out.Files = append(out.Files, n)
	}
	sort.Strings(out.Files)
	if key != "" && out.State == "" {
		out.State = s.status.State
	}
	return out, nil
}

func (r *remote) AddKey(_ context.Context, server, key string, _ []byte) (upgradepeer.HelperAnswer, error) {
	r.log("addkey %s", server)
	s := r.servers[server]
	if s.keyErr != nil {
		return upgradepeer.HelperAnswer{}, s.keyErr
	}
	return upgradepeer.HelperAnswer{}, nil
}

func (r *remote) RetireKey(_ context.Context, server, fp string, _ []byte) (upgradepeer.HelperAnswer, error) {
	r.log("retire %s %s", server, fp)
	return upgradepeer.HelperAnswer{}, r.servers[server].keyErr
}

var _ upgradepeer.Remote = (*remote)(nil)

// ---- the ports

type members struct {
	list   []Member
	major  int
	leader string
	err    error
}

func (m *members) Servers(context.Context) ([]Member, error) { return m.list, m.err }
func (m *members) Major(context.Context) (int, error)        { return m.major, nil }
func (m *members) Leader(context.Context) (string, error)    { return m.leader, nil }

func threeMembers() *members {
	return &members{major: 18, leader: "10.0.0.2", list: []Member{{ID: "10.0.0.1", Name: "a", Version: "0.2.0", Reachable: true},
		{ID: "10.0.0.2", Name: "b", Version: "0.2.0", Reachable: true}, {ID: "10.0.0.3", Name: "c", Version: "0.2.0", Reachable: true}}}
}

type observer struct {
	facts    ClusterFacts
	err      error
	health   clusterupgrade.Health
	finalErr error
	asked    []string
}

func (o *observer) Cluster(context.Context) (ClusterFacts, error) { return o.facts, o.err }
func (o *observer) Health(_ context.Context, s, target string) (clusterupgrade.Health, error) {
	o.asked = append(o.asked, s+"@"+target)
	return o.health, nil
}
func (o *observer) FinalCheck(context.Context, clusterupgrade.Input) error { return o.finalErr }

func healthyFacts() ClusterFacts {
	f := ClusterFacts{InternalVersion: "1", SysdbReadableMax: 70, Servers: map[string]ServerFlags{}}
	for _, id := range []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"} {
		f.Servers[id] = ServerFlags{ServiceRunning: true, InstancesRunning: true, ConfigKeys: []string{"data_dir"}}
	}
	return f
}

type operator struct {
	mu       sync.Mutex
	log      []string
	settings map[string]string // what the cluster holds now
	read     map[string]string
	writes   []map[string]string
	err      map[string]error
	sysdb    int
	left     []string
	displace bool
}

func newOperator() *operator {
	return &operator{settings: map[string]string{"kingres_shard.enable_routing": "on", "kingres_shard.enable_pushdown": "partial"}, err: map[string]error{}, sysdb: 61}
}

func (o *operator) note(s string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.log = append(o.log, s)
	return o.err[s]
}

func (o *operator) RecordStart(_ context.Context, id int64, _ clusterupgrade.Input) error {
	return o.note(fmt.Sprintf("RecordStart %d", id))
}
func (o *operator) RestorePoint(context.Context) error { return o.note("RestorePoint") }
func (o *operator) ReadSettings(_ context.Context, names []string) (map[string]string, error) {
	if err := o.note("ReadSettings"); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, n := range names {
		v, ok := o.settings[n]
		if !ok {
			return nil, errors.New("unknown setting " + n)
		}
		out[n] = v
	}
	return out, nil
}
func (o *operator) WriteSettings(_ context.Context, v map[string]string) error {
	if err := o.note("WriteSettings"); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	cp := map[string]string{}
	for k, x := range v {
		cp[k] = x
		o.settings[k] = x
	}
	o.writes = append(o.writes, cp)
	return nil
}
func (o *operator) SwitchVisibilityOff(context.Context) error { return o.note("VisibilityOff") }
func (o *operator) RestoreVisibility(context.Context) ([]string, error) {
	return o.left, o.note("VisibilityBack")
}
func (o *operator) MigrateSystem(context.Context) (int, error) { return o.sysdb, o.note("Migrate") }
func (o *operator) UpdateExtensions(context.Context, clusterupgrade.Input) error {
	return o.note("UpdateExtensions")
}
func (o *operator) PrimariesDisplaced(context.Context) (bool, error) {
	return o.displace, o.note("Displaced")
}
func (o *operator) RestorePrimaries(context.Context) error { return o.note("RestorePrimaries") }

var _ Operator = (*operator)(nil)

func (r *remote) Clean(_ context.Context, server string, keep []upgradepeer.ReleaseRef) (upgradepeer.CleanResult, error) {
	r.log("clean %s %d", server, len(keep))
	if s, ok := r.servers[server]; !ok || s.statusErr != nil {
		return upgradepeer.CleanResult{}, errors.New("down")
	}
	return upgradepeer.CleanResult{}, nil
}
