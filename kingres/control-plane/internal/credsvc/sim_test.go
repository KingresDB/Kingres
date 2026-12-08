// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credsvc

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// The simulation of a cluster: every server has its own directory, its own key and its own Local; the "network" refuses a call from a server that is not the
// leader (the policy LeaderOnly of the internal API, tested in internal/internalapi) and answers ErrUnreachable for a server that is down.

var ErrNotLeaderSim = errors.New("sim: not the leader")

type fakeAlerts struct {
	mu   sync.Mutex
	open map[partsched.OpenAlert]string
	sev  map[partsched.OpenAlert]string
}

func newFakeAlerts() *fakeAlerts {
	return &fakeAlerts{open: map[partsched.OpenAlert]string{}, sev: map[partsched.OpenAlert]string{}}
}

func (a *fakeAlerts) Open(_ context.Context, kinds []string) ([]partsched.OpenAlert, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []partsched.OpenAlert
	for k := range a.open {
		for _, kind := range kinds {
			if k.Kind == kind {
				out = append(out, k)
			}
		}
	}
	return out, nil
}

func (a *fakeAlerts) Raise(_ context.Context, kind, severity, subject, message string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	k := partsched.OpenAlert{Kind: kind, Subject: subject}
	a.open[k], a.sev[k] = message, severity
	return nil
}

func (a *fakeAlerts) Clear(_ context.Context, kind, subject string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.open, partsched.OpenAlert{Kind: kind, Subject: subject})
	return nil
}

func (a *fakeAlerts) has(kind, subjectPart string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k := range a.open {
		if k.Kind == kind && strings.Contains(k.Subject, subjectPart) {
			return true
		}
	}
	return false
}

func (a *fakeAlerts) count(kind string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for k := range a.open {
		if k.Kind == kind {
			n++
		}
	}
	return n
}

func (a *fakeAlerts) text() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var b strings.Builder
	for k, m := range a.open {
		b.WriteString(k.Kind + " " + k.Subject + " " + m + "\n")
	}
	return b.String()
}

type collector struct {
	mu     sync.Mutex
	events []Event
	local  []string
}

func (c *collector) audit(_ context.Context, e Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, e)
}

func (c *collector) PushRefused(id string, k secretstore.Kind, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.local = append(c.local, "pushRefused:"+id+":"+reason)
}
func (c *collector) BindingMismatch(id string, k secretstore.Kind) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.local = append(c.local, "mismatch:"+id)
}
func (c *collector) Unreadable(id string, k secretstore.Kind) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.local = append(c.local, "unreadable:"+id)
}

func (c *collector) hasLocal(s string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, x := range c.local {
		if strings.HasPrefix(x, s) {
			return true
		}
	}
	return false
}

func (c *collector) actions() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, e := range c.events {
		out = append(out, e.Action+":"+e.Result)
	}
	return out
}

type sim struct {
	t         *testing.T
	names     []string
	mapGroup  []string
	locals    map[string]*Local
	dirs      map[string]string
	down      map[string]bool
	leader    string
	records   *MemRecords
	owners    *MemOwners
	alerts    *fakeAlerts
	ev        *collector
	mu        sync.Mutex
	fenceSeen map[int64]int64
}

func newSim(t *testing.T, names ...string) *sim {
	t.Helper()
	c := &sim{t: t, names: names, mapGroup: names[:min(2, len(names))], locals: map[string]*Local{}, dirs: map[string]string{}, down: map[string]bool{}, leader: names[0],
		records: NewMemRecords(), owners: NewMemOwners(), alerts: newFakeAlerts(), ev: &collector{}}
	for _, n := range names {
		dir := filepath.Join(tempDir(t), n)
		st, err := secretstore.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		name := n
		c.dirs[n] = dir
		c.locals[n] = &Local{Store: st, ServerID: n, RecordWait: -1, Records: c.records, Events: c.ev, InMapGroup: func(context.Context) bool {
			for _, m := range c.mapGroup {
				if m == name {
					return true
				}
			}
			return false
		}}
	}
	for _, k := range secretstore.Kinds() {
		if k != secretstore.KindLDAPBind {
			t.Cleanup(secretstore.SetKindAvailable(k, true))
		}
	}
	return c
}

type simNode struct {
	c      *sim
	caller string
	target string
}

var ErrNoFenceSim = errors.New("sim: the call carries no fence header")
var ErrFencedSim = errors.New("sim: fenced")

func (n simNode) gate(ctx context.Context, write bool) (*Local, error) {
	n.c.mu.Lock()
	defer n.c.mu.Unlock()
	if write && !n.c.down[n.target] && n.caller == n.c.leader {
		// what the internal API does with fenceRequired and the registry of the epochs: no header is 400, a lower epoch than one seen is 409
		tok, ok := fence.From(ctx)
		if !ok {
			return nil, ErrNoFenceSim
		}
		if n.c.fenceSeen == nil {
			n.c.fenceSeen = map[int64]int64{}
		}
		if seen, have := n.c.fenceSeen[tok.Task]; have && tok.Epoch < seen {
			return nil, ErrFencedSim
		}
		n.c.fenceSeen[tok.Task] = tok.Epoch
	}
	if n.c.down[n.target] {
		return nil, ErrUnreachable
	}
	if n.caller != n.c.leader {
		return nil, ErrNotLeaderSim
	}
	return n.c.locals[n.target], nil
}

func (n simNode) Put(ctx context.Context, w PutWire) (Ack, error) {
	l, err := n.gate(ctx, true)
	if err != nil {
		return Ack{}, err
	}
	// the wire: the body is serialised and read again, as the internal API does
	b, _ := json.Marshal(w.Wire())
	var w2 PutWire
	if err := json.Unmarshal(b, &w2); err != nil {
		return Ack{}, err
	}
	return l.Put(ctx, w2)
}
func (n simNode) Promote(ctx context.Context, id string, gen int64) error {
	l, err := n.gate(ctx, true)
	if err != nil {
		return err
	}
	return l.Promote(ctx, id, gen)
}
func (n simNode) Discard(ctx context.Context, id string, gen int64) error {
	l, err := n.gate(ctx, true)
	if err != nil {
		return err
	}
	return l.Discard(ctx, id, gen)
}
func (n simNode) Delete(ctx context.Context, id string, gen int64) error {
	l, err := n.gate(ctx, true)
	if err != nil {
		return err
	}
	return l.Delete(ctx, id, gen)
}
func (n simNode) Forget(ctx context.Context, id string) error {
	l, err := n.gate(ctx, true)
	if err != nil {
		return err
	}
	return l.Forget(ctx, id)
}
func (n simNode) Wipe(ctx context.Context) error {
	l, err := n.gate(ctx, true)
	if err != nil {
		return err
	}
	return l.Wipe(ctx)
}
func (n simNode) Report(ctx context.Context) (ServerReport, error) {
	l, err := n.gate(ctx, false)
	if err != nil {
		return ServerReport{}, err
	}
	return l.Report(ctx)
}

type simPeers struct {
	c    *sim
	from string
}

func (p simPeers) Node(server string) Node { return simNode{c: p.c, caller: p.from, target: server} }

type simDir struct{ c *sim }

func (d simDir) Servers(context.Context) (Servers, error) {
	return Servers{All: append([]string(nil), d.c.names...), MapGroup: append([]string(nil), d.c.mapGroup...)}, nil
}

// svc is the service as it runs on the named server (only the leader's writes get through).
func (c *sim) svc(name string) *Service {
	return &Service{Self: name, Local: c.locals[name], Peers: simPeers{c: c, from: name}, Dir: simDir{c}, Records: c.records, Owners: c.owners, Alerts: c.alerts, Audit: c.ev.audit}
}

func (c *sim) setDown(name string, down bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.down[name] = down
}

func (c *sim) setLeader(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.leader = name
}

func s3Bind() secretstore.S3Binding {
	return secretstore.S3Binding{Host: "s3.example.net", Region: "eu-1", Bucket: "wal", CADigest: strings.Repeat("ab", 32)}
}

func connBind() secretstore.ConnectionBinding {
	return secretstore.ConnectionBinding{Purpose: "source", Host: "db.example.net", Database: "app", User: "repl", SSLMode: "verify-full", RootCertDigest: strings.Repeat("cd", 32)}
}

func s3Fields(c string) secretstore.Fields {
	return secretstore.Fields{secretstore.FieldAccessKeyID: secretstore.SecretString("AKIA" + c), secretstore.FieldSecretAccessKey: secretstore.SecretString("sk-" + c)}
}

func connFields(c string) secretstore.Fields {
	return secretstore.Fields{secretstore.FieldPassword: secretstore.SecretString("pw-" + c)}
}

var repoOwner = OwnerRef{Kind: "backupRepository", ID: "repo1"}
var connOwner = OwnerRef{Kind: "transferConnection", ID: "conn1"}

func (c *sim) stageS3(canary string, id string) (Staged, error) {
	c.owners.SetBinding(repoOwner, s3Bind())
	return c.svc(c.leader).Stage(context.Background(), StageRequest{ID: id, Kind: secretstore.KindBackupS3, Owner: repoOwner, Binding: s3Bind(), Fields: s3Fields(canary), Actor: "admin"})
}

func (c *sim) stageConn(canary string, id string) (Staged, error) {
	c.owners.SetBinding(connOwner, connBind())
	return c.svc(c.leader).Stage(context.Background(), StageRequest{ID: id, Kind: secretstore.KindTransferConnection, Owner: connOwner, Binding: connBind(), Fields: connFields(canary), Actor: "admin"})
}

func (c *sim) openS3(server, id string) (secretstore.Doc, error) {
	return c.locals[server].Open(id, secretstore.KindBackupS3, s3Bind())
}

// ------------------------------------------------------------------ the canary harness (section 12)

func canaryForms(c string) []string {
	return []string{c, base64.StdEncoding.EncodeToString([]byte(c)), base64.RawStdEncoding.EncodeToString([]byte(c)), base64.URLEncoding.EncodeToString([]byte(c)), hex.EncodeToString([]byte(c)), url.QueryEscape(c)}
}

// noCanary fails the test if any form of the canary is in a file of any server's store directory, in the records, in the audit events, in the alerts or in the
// reports. The one place where it is expected is the sealed value inside the file, which is encrypted and cannot match.
func (c *sim) noCanary(canary string) {
	c.t.Helper()
	forms := canaryForms(canary)
	for n, dir := range c.dirs {
		_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return nil
			}
			b, _ := os.ReadFile(p)
			for _, f := range forms {
				if bytes.Contains(b, []byte(f)) {
					c.t.Errorf("canary %q found in %s of %s", f, filepath.Base(p), n)
				}
			}
			return nil
		})
	}
	recs, _ := c.records.List(context.Background())
	blob := fmt.Sprintf("%+v|%#v", recs, recs)
	b, _ := json.Marshal(recs)
	blob += string(b)
	c.ev.mu.Lock()
	blob += fmt.Sprintf("%+v|%#v", c.ev.events, c.ev.events) + strings.Join(c.ev.local, ",")
	c.ev.mu.Unlock()
	blob += c.alerts.text()
	for _, n := range c.names {
		sr, _ := c.locals[n].Report(context.Background())
		b, _ := json.Marshal(sr)
		blob += string(b) + fmt.Sprintf("%+v", sr)
	}
	vs, _ := c.svc(c.leader).List(context.Background())
	b, _ = json.Marshal(vs)
	blob += string(b) + fmt.Sprintf("%+v", vs)
	for _, f := range forms {
		if strings.Contains(blob, f) {
			c.t.Errorf("canary form %q found in a record, event, alert, report or view", f)
		}
	}
}

func sortedKeys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
