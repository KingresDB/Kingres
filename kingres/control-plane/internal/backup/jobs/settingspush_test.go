// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/enable"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

type pushedFile struct {
	server string
	cfg    enable.ServerConfig
}

// pushPeers are the servers: a server in down answers every call with an error.
type pushPeers struct {
	mu      sync.Mutex
	servers []string
	down    map[string]bool
	got     []pushedFile
}

func (p *pushPeers) Servers(context.Context) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.servers...), nil
}

func (p *pushPeers) PutState(_ context.Context, server string, cfg enable.ServerConfig) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down[server] {
		return errors.New("the connection to " + server + " broke")
	}
	p.got = append(p.got, pushedFile{server, cfg})
	return nil
}

func (p *pushPeers) take() []pushedFile {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.got
	p.got = nil
	return out
}

func newPusher(t *testing.T, peers *pushPeers, st *settings.Settings, over *map[string]settings.ServerOverride, on *bool) *SettingsPusher {
	t.Helper()
	dir := t.TempDir()
	if err := enable.WriteServerConfig(dir, enable.ServerConfig{ClusterID: "c1", Compression: "gzip", CompressionLvl: 3, DeadlineSeconds: 120}); err != nil {
		t.Fatal(err)
	}
	return &SettingsPusher{Peers: peers, DataDir: dir, Load: func(context.Context) (bool, settings.Settings, map[string]settings.ServerOverride, error) {
		return *on, *st, *over, nil
	}}
}

func byServer(fs []pushedFile) map[string]enable.ServerConfig {
	out := map[string]enable.ServerConfig{}
	for _, f := range fs {
		out[f.server] = f.cfg
	}
	return out
}

// The file of a server is the cluster's settings with the override of that server over them, and nothing else of the file changes.
func TestServerFileLaysTheOverrideOfTheServerOverTheCluster(t *testing.T) {
	st := settings.Defaults()
	st.Archive.PushParallelism = 3
	st.Repository.HardFloorPercentFree = 4
	base := enable.ServerConfig{ClusterID: "c1", Helper: "/bin/helper", Compression: "none", CompressionLvl: 1, DeadlineSeconds: 5}
	eight := 8
	got, err := ServerFile(base, st, settings.ServerOverride{PushParallelism: &eight})
	if err != nil || got.PushParallelism != 8 || got.HardFloorPercent != 4 || got.Helper != "/bin/helper" || got.ClusterID != "c1" || got.Compression != "gzip" {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = ServerFile(base, st, settings.ServerOverride{})
	if err != nil || got.PushParallelism != 3 {
		t.Fatalf("no override: %+v %v", got, err)
	}
	nine := 9
	if _, err := ServerFile(base, st, settings.ServerOverride{PushParallelism: &nine}); err == nil {
		t.Fatal("an override out of its range was laid over the file")
	}
}

// A change of the settings reaches every server at once, each with its own override; a server that is down gets nothing and is tried again at the next call, until it takes the
// file; a server that joins is sent the file by the next call; a call with nothing left to send asks the catalogue nothing.
func TestAServerThatWasDownTakesTheSettingsWhenItIsBack(t *testing.T) {
	st := settings.Defaults()
	three := 3
	over := map[string]settings.ServerOverride{"b": {PushParallelism: &three}}
	on := true
	peers := &pushPeers{servers: []string{"a", "b", "c"}, down: map[string]bool{"c": true}}
	p := newPusher(t, peers, &st, &over, &on)
	loads := 0
	load := p.Load
	p.Load = func(ctx context.Context) (bool, settings.Settings, map[string]settings.ServerOverride, error) {
		loads++
		return load(ctx)
	}

	st.Archive.PushParallelism = 5
	p.Changed(context.Background())
	got := byServer(peers.take())
	if len(got) != 2 || got["a"].PushParallelism != 5 || got["b"].PushParallelism != 3 {
		t.Fatalf("the first push: %+v", got)
	}
	// the server that is down is tried again at every call and has the file when it answers
	p.Sync(context.Background())
	if len(peers.take()) != 0 {
		t.Fatal("a server that is down took a file")
	}
	peers.down["c"] = false
	p.Sync(context.Background())
	got = byServer(peers.take())
	if len(got) != 1 || got["c"].PushParallelism != 5 {
		t.Fatalf("the server that was down: %+v", got)
	}
	// nothing is left: the catalogue is not read
	loads = 0
	p.Sync(context.Background())
	if len(peers.take()) != 0 || loads != 0 {
		t.Fatalf("a call with nothing to send sent or read: loads %d", loads)
	}
	// a server that joins gets the file at the next call, with its override
	peers.mu.Lock()
	peers.servers = append(peers.servers, "d")
	peers.mu.Unlock()
	four := 4
	over["d"] = settings.ServerOverride{PushParallelism: &four}
	p.Sync(context.Background())
	if got = byServer(peers.take()); len(got) != 1 || got["d"].PushParallelism != 4 {
		t.Fatalf("the joiner: %+v", got)
	}
	// a change after that goes to everyone again
	st.Archive.PushParallelism = 6
	p.Changed(context.Background())
	if got = byServer(peers.take()); len(got) != 4 || got["a"].PushParallelism != 6 || got["b"].PushParallelism != 3 {
		t.Fatalf("the second push: %+v", got)
	}
	// a leader that has just started has pushed nothing: it sends the file to every server at its first call
	q := newPusher(t, peers, &st, &over, &on)
	q.Sync(context.Background())
	if got = byServer(peers.take()); len(got) != 4 {
		t.Fatalf("the new leader: %+v", got)
	}
}

// Nothing is sent while backup is off, and a server whose override does not validate is left out (the others get the file).
func TestTheSettingsAreNotSentWhileBackupIsOffOrForAnOverrideThatDoesNotValidate(t *testing.T) {
	st := settings.Defaults()
	nine := 9
	over := map[string]settings.ServerOverride{"b": {PushParallelism: &nine}}
	on := false
	peers := &pushPeers{servers: []string{"a", "b"}}
	p := newPusher(t, peers, &st, &over, &on)
	p.Changed(context.Background())
	if len(peers.take()) != 0 {
		t.Fatal("a file was sent while backup is off")
	}
	on = true
	p.Sync(context.Background())
	got := byServer(peers.take())
	if len(got) != 1 || got["a"].PushParallelism != 2 {
		t.Fatalf("%+v", got)
	}
}

// archive.timeoutSeconds is in the file of every server (issue 72), so that the server can set archive_timeout from it.
func TestServerFileCarriesTheArchiveTimeout(t *testing.T) {
	st := settings.Defaults()
	st.Archive.TimeoutSeconds = 60
	got, err := ServerFile(enable.ServerConfig{TimeoutSeconds: 300}, st, settings.ServerOverride{})
	if err != nil || got.TimeoutSeconds != 60 {
		t.Fatalf("%+v %v", got, err)
	}
}
