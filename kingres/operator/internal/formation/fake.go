// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package formation

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// This file is a fake kingresd and a fake namespace in one. It is not a test
// file because the tests of the controller use the same fake as the tests of the
// formation: the Job of the chart and the operator must give the same result
// against it. Nothing in the binary refers to it.

var errKilled = errors.New("killed")

const (
	fkey = "0123456789012345678901234567890123456789012345678901234567890123"
	pin1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	pin2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// fake is a kingresd cluster and a Kubernetes namespace in one: it implements
// both interfaces, counts every call, and can be killed at call number killAt
// (the operator or the Job dies in the middle of a step).
type Fake struct {
	mu sync.Mutex

	// kubernetes
	StsUID    string
	Owner     map[string]string // pod -> owner uid
	Missing   map[string]bool   // pods that do not exist
	Logs      map[string]string
	Secrets   map[string]map[string][]byte
	Rec       *Record
	RecordLog []string

	// kingresd
	State     map[string]string // server id -> uninitialized|clustered|standalone
	ClusterID map[string]string
	Tasks     map[string]*SetupTask
	Pins      map[string]string // REST-side fingerprint
	Members   []string
	Tokens    map[string]string // server id -> the setup token it accepts
	Roles     map[string]bool
	// RoleHasCluster notes the roles that were made with a cluster role in the call that made them.
	RoleHasCluster map[string]bool
	AutoFail       bool
	Escrow         bool
	TaskState      map[int64]string
	NextTask       int64

	// What the observation reads (design 16.3 step 5).
	Catalog          map[string]string // server id -> status of the catalog
	Versions         map[string]string
	AlertsCritical   int
	AlertsWarning    int
	FailoverState    string
	RebalanceState   string
	EscrowComplete   bool
	Previews         map[string]DrainPreview
	DrainTicks       int // polls of Task before a drain ends
	drains           map[int64]*drain
	Drains           []string // servers a drain was started for
	Removed          []string // servers removed by RemoveServer
	RemoveErr        error
	OperatorPassword string // the password of the operator account; empty is the default of NewFake
	PasswordErr      error
	// JoinStays keeps a running setup task running across reads (a join that takes long).
	JoinStays map[string]bool
	// Terminating marks pods that are being deleted.
	Terminating map[string]bool
	// PodAge gives the age of a pod; a pod without an entry is an hour old.
	PodAge map[string]time.Duration
	// NothingToRebalance makes Drain answer as kingresd does for a cluster without distributed tables.
	NothingToRebalance bool
	// SecretFunc, when set, answers Secret for the names it knows (a test reads the Secrets of
	// the cluster it runs in, so that the Secret that the controller changes is the one read).
	SecretFunc     func(name string) (map[string][]byte, bool)
	ForgetSessions bool // the next use of the operator token is a 401
	// LimitLogins makes the next that many logins answer 429 with RetryAfterSeconds.
	LimitLogins       int
	RetryAfterSeconds int
	// Logins counts every call of Login (also the refused ones), by user.
	Logins     map[string]int
	StuckDrain bool // a drain task ends but the server stays listed (the manager restarted)

	Calls     map[string]int
	Count     int
	KillAt    int
	Sleeps    int
	Inits     int           // initCluster calls that took effect (a killed call has none)
	InitRules []NetworkRule // the networkRules of the last initCluster that took effect
	InitErr   []error       // errors returned by InitCluster in turn
}

func NewFake(n int) *Fake {
	f := &Fake{
		StsUID: "sts-uid", Owner: map[string]string{}, Missing: map[string]bool{}, Logs: map[string]string{},
		Secrets: map[string]map[string][]byte{
			"kdb-formation":       {"key": []byte(fkey)},
			"kdb-admin":           {"admin-username": []byte("root_admin"), "admin-password": []byte("a-good-password-1")},
			"kdb-admin-bootstrap": {"admin-username": []byte("root_admin"), "admin-password": []byte("a-good-password-1")},
			"kdb-operator":        {"password": []byte("operator-password-1")},
		},
		State: map[string]string{}, ClusterID: map[string]string{}, Tasks: map[string]*SetupTask{},
		Pins: map[string]string{}, Tokens: map[string]string{}, Roles: map[string]bool{},
		TaskState: map[int64]string{}, Calls: map[string]int{},
		Catalog: map[string]string{}, Versions: map[string]string{}, Previews: map[string]DrainPreview{}, drains: map[int64]*drain{},
	}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("kdb-%d.kingres-hl.db.svc", i)
		pod := fmt.Sprintf("kdb-%d", i)
		f.Owner[pod] = f.StsUID
		f.State[id] = "uninitialized"
		f.Tokens[id] = SetupToken(fkey, id)
		p := pin1
		if i%2 == 0 {
			p = pin2
		}
		f.Pins[id] = p
		f.Logs[pod] = fmt.Sprintf("{\"level\":\"INFO\",\"msg\":\"starting\"}\n{\"level\":\"INFO\",\"msg\":\"internal API bootstrap certificate\",\"sha256\":%q}\n{\"msg\":\"bootstrap certificate of the internal API\",\"sha256\":%q}\n", p, "cccc")
	}
	return f
}

func (f *Fake) tick(name string) error {
	f.Count++
	f.Calls[name]++
	if f.KillAt > 0 && f.Count == f.KillAt {
		panic(errKilled) // the process dies: no retry of the code under test may swallow it
	}
	return nil
}

func FakeConfig(n int) Config {
	var c Config
	c.Namespace, c.StatefulSet, c.HeadlessService = "db", "kdb", "kingres-hl"
	c.Servers, c.PostgresMajor, c.RestPort = n, 18, 8091
	c.ClusterName, c.StandbysPerGroup, c.MemoryQuotaMiB = "kdb", 1, 2048
	c.Initial.Durability, c.Initial.Sharding, c.Initial.Ledger, c.Initial.CAKeyEscrow = "sync", true, true, true
	c.AdminUsername = "root_admin"
	c.Secrets.AdminBootstrap, c.Secrets.Operator, c.Secrets.FormationKey, c.Secrets.RestTLS = "kdb-admin", "kdb-operator", "kdb-formation", "kdb-tls"
	c.FormationRecord = "kdb-formation-record"
	return c
}

func (f *Fake) NewFormer(n int) *Former {
	return &Former{Cfg: FakeConfig(n), K8s: f, REST: f, Sleep: func(time.Duration) { f.Sleeps++ }, PollAttempts: 20}
}

// --- K8s ---

func (f *Fake) StatefulSet(context.Context) (StatefulSetInfo, error) {
	if err := f.tick("sts"); err != nil {
		return StatefulSetInfo{}, err
	}
	return StatefulSetInfo{UID: f.StsUID}, nil
}
func (f *Fake) Pod(_ context.Context, name string) (PodInfo, error) {
	if err := f.tick("pod"); err != nil {
		return PodInfo{}, err
	}
	if f.Missing[name] {
		return PodInfo{}, ErrNotFound
	}
	return PodInfo{Name: name, UID: "uid-" + name, OwnerUID: f.Owner[name], Terminating: f.Terminating[name], Age: f.podAge(name)}, nil
}
func (f *Fake) PodLog(_ context.Context, name string) (string, error) {
	if err := f.tick("log"); err != nil {
		return "", err
	}
	return f.Logs[name], nil
}
func (f *Fake) Secret(_ context.Context, name string) (map[string][]byte, error) {
	if err := f.tick("secret"); err != nil {
		return nil, err
	}
	if f.SecretFunc != nil {
		if d, ok := f.SecretFunc(name); ok {
			return d, nil
		}
	}
	s, ok := f.Secrets[name]
	if !ok {
		return nil, ErrNotFound
	}
	return s, nil
}
func (f *Fake) Record(context.Context) (*Record, error) {
	if err := f.tick("record"); err != nil {
		return nil, err
	}
	if f.Rec == nil {
		return nil, nil
	}
	r := *f.Rec
	r.Applied = append([]string(nil), f.Rec.Applied...)
	return &r, nil
}
func (f *Fake) CreateRecord(_ context.Context, r Record) error {
	if err := f.tick("createRecord"); err != nil {
		return err
	}
	if f.Rec != nil {
		return ErrExists
	}
	f.Rec = &r
	f.RecordLog = append(f.RecordLog, "create "+r.Phase)
	return nil
}
func (f *Fake) UpdateRecord(_ context.Context, r Record) error {
	if err := f.tick("updateRecord"); err != nil {
		return err
	}
	r.Applied = append([]string(nil), r.Applied...)
	f.Rec = &r
	f.RecordLog = append(f.RecordLog, "update "+r.Phase)
	return nil
}

// --- Kingres ---

func (f *Fake) NodeState(_ context.Context, id, token string) (NodeState, error) {
	if err := f.tick("nodeState"); err != nil {
		return NodeState{}, err
	}
	st, ok := f.State[id]
	if !ok {
		return NodeState{}, errors.New("no such server")
	}
	ns := NodeState{State: st, ClusterID: f.ClusterID[id], SetupTask: f.Tasks[id]}
	if token != "" && token == f.Tokens[id] && st == "uninitialized" {
		ns.InternalFingerprint = strings.ToUpper(f.Pins[id]) // an upper-case answer: it is normalised
	}
	// A setup task that ran ends at the next read.
	if t := f.Tasks[id]; t != nil && t.State == "running" && !f.JoinStays[id] {
		t.State = "done"
		f.State[id] = "clustered"
		f.ClusterID[id] = "cluster-1"
		f.Catalog[id] = "live"
	}
	return ns, nil
}
func (f *Fake) InitCluster(_ context.Context, id, token string, r InitRequest) error {
	if err := f.tick("initCluster"); err != nil {
		return err
	}
	if len(f.InitErr) > 0 {
		e := f.InitErr[0]
		f.InitErr = f.InitErr[1:]
		if e != nil {
			return e
		}
	}
	if f.State[id] != "uninitialized" {
		return ErrConflict
	}
	if token != f.Tokens[id] {
		return errors.New("bad token")
	}
	if r.MemoryMB != 2048 || r.AdminUser != "root_admin" || r.DataDir != "/var/lib/kingres" || r.Replicas != 1 {
		return fmt.Errorf("unexpected init request %+v", r)
	}
	f.Tasks[id] = &SetupTask{State: "running"}
	f.Inits++
	f.InitRules = append([]NetworkRule(nil), r.NetworkRules...)
	return nil
}

// FakeAPIError is an answer of the fake with a status; it has the two methods that the formation
// reads from the client's error.
type FakeAPIError struct {
	Status int
	Retry  time.Duration
}

func (e *FakeAPIError) Error() string             { return fmt.Sprintf("fake: %d", e.Status) }
func (e *FakeAPIError) RateLimited() bool         { return e.Status == 429 }
func (e *FakeAPIError) Unauthorized() bool        { return e.Status == 401 }
func (e *FakeAPIError) RetryAfter() time.Duration { return e.Retry }

func (f *Fake) Login(_ context.Context, id, user, pw string) (string, error) {
	if f.Logins == nil {
		f.Logins = map[string]int{}
	}
	f.Logins[user]++
	if f.LimitLogins > 0 {
		f.LimitLogins--
		return "", &FakeAPIError{Status: 429, Retry: time.Duration(f.RetryAfterSeconds) * time.Second}
	}
	if err := f.tick("login"); err != nil {
		return "", err
	}
	if f.State[id] != "clustered" {
		return "", errors.New("not clustered")
	}
	if user == "root_admin" && pw == "a-good-password-1" {
		return "admin-token", nil
	}
	if user == OperatorUser && f.Roles[user] && pw == f.operatorPassword() {
		return "operator-token", nil
	}
	return "", &FakeAPIError{Status: 401}
}
func (f *Fake) CreateRole(_ context.Context, _, bearer, name, pw string, clusterRoles []string) error {
	if err := f.tick("createRole"); err != nil {
		return err
	}
	if bearer != "admin-token" {
		return errors.New("403")
	}
	if f.Roles[name] {
		return ErrConflict
	}
	f.Roles[name] = true
	if len(clusterRoles) > 0 {
		if f.RoleHasCluster == nil {
			f.RoleHasCluster = map[string]bool{}
		}
		f.RoleHasCluster[name] = true
	}
	return nil
}
func (f *Fake) SetClusterRoles(_ context.Context, _, bearer, name string, roles []string) error {
	if err := f.tick("setRoles"); err != nil {
		return err
	}
	// What kingresd does on PostgreSQL 16 and later: a role made without its cluster role cannot be
	// given kingres_admin afterwards (a circle of memberships).
	if !f.RoleHasCluster[name] {
		return errors.New("422 sql_error role \"kingres_admin\" is a member of role \"" + name + "\"")
	}
	if bearer != "admin-token" || !f.Roles[name] || len(roles) != 1 || roles[0] != "kingres_admin" {
		return errors.New("refused")
	}
	return nil
}
func (f *Fake) ListServers(_ context.Context, _, bearer string) ([]string, error) {
	if err := f.tick("listServers"); err != nil {
		return nil, err
	}
	if !f.okBearer(bearer) {
		return nil, errors.New("401")
	}
	var ids []string
	for id := range f.Catalog {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}
func (f *Fake) AddServer(_ context.Context, leader, bearer, address, token, pin string) (int64, error) {
	if err := f.tick("addServer"); err != nil {
		return 0, err
	}
	id := strings.TrimSuffix(address, ":8091")
	if !f.okBearer(bearer) {
		return 0, errors.New("401")
	}
	if pin != f.Pins[id] {
		return 0, errors.New("the pin does not match the certificate")
	}
	if token != f.Tokens[id] {
		return 0, errors.New("bad token")
	}
	if f.State[id] != "uninitialized" {
		return 0, ErrConflict
	}
	f.NextTask++
	f.TaskState[f.NextTask] = "running"
	f.State[id], f.ClusterID[id] = "clustered", f.ClusterID[leader]
	f.Members = append(f.Members, id)
	f.Catalog[id] = "live"
	return f.NextTask, nil
}
func (f *Fake) Task(_ context.Context, _, _ string, id int64) (string, string, error) {
	if err := f.tick("task"); err != nil {
		return "", "", err
	}
	if d := f.drains[id]; d != nil {
		if d.left > 0 {
			d.left--
			return "running", "", nil
		}
		if !d.done {
			d.done = true
			// A server that is removed resets itself and gets a new token that nobody knows (F18).
			if f.StuckDrain {
				return "done", "", nil
			}
			delete(f.Catalog, d.server)
			f.State[d.server] = "uninitialized"
			f.ClusterID[d.server] = ""
			f.Tasks[d.server] = nil
			f.Tokens[d.server] = "reset-" + d.server
		}
		return "done", "", nil
	}
	return "done", "", nil
}
func (f *Fake) SetAutoFailover(_ context.Context, _, _ string, on bool) error {
	if err := f.tick("autoFailover"); err != nil {
		return err
	}
	f.AutoFail = on
	return nil
}
func (f *Fake) SetCaEscrow(_ context.Context, _, _ string, on bool) error {
	if err := f.tick("escrow"); err != nil {
		return err
	}
	f.Escrow = on
	return nil
}

type drain struct {
	server string
	left   int
	done   bool
}

// --- Observer ---

func (f *Fake) version(id string) string {
	if v := f.Versions[id]; v != "" {
		return v
	}
	return "0.3.0"
}

func (f *Fake) Servers(_ context.Context, _, bearer string) ([]ServerInfo, error) {
	if err := f.tick("servers"); err != nil {
		return nil, err
	}
	if !f.okBearer(bearer) {
		return nil, errors.New("401")
	}
	var ids []string
	for id := range f.Catalog {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	leader := ""
	if len(ids) > 0 {
		leader = ids[0]
	}
	var out []ServerInfo
	for _, id := range ids {
		out = append(out, ServerInfo{ID: id, Address: id + ":8091", Status: f.Catalog[id], Version: f.version(id), ManagerLeader: id == leader})
	}
	return out, nil
}

func (f *Fake) OpenAlerts(_ context.Context, _, bearer string) (int, int, error) {
	if err := f.tick("alerts"); err != nil {
		return 0, 0, err
	}
	return f.AlertsCritical, f.AlertsWarning, nil
}

func (f *Fake) Activity(_ context.Context, _, bearer string) (Activity, error) {
	if err := f.tick("activity"); err != nil {
		return Activity{}, err
	}
	a := Activity{Failover: f.FailoverState, Rebalance: f.RebalanceState}
	if a.Failover == "" {
		a.Failover = "idle"
	}
	if a.Rebalance == "" {
		a.Rebalance = "idle"
	}
	return a, nil
}

func (f *Fake) AutoFailover(_ context.Context, _, _ string) (bool, error) {
	if err := f.tick("getAutoFailover"); err != nil {
		return false, err
	}
	return f.AutoFail, nil
}

func (f *Fake) CaEscrow(_ context.Context, _, _ string) (EscrowInfo, error) {
	if err := f.tick("getEscrow"); err != nil {
		return EscrowInfo{}, err
	}
	return EscrowInfo{Enabled: f.Escrow, Complete: f.Escrow && f.EscrowComplete}, nil
}

func (f *Fake) PreviewDrain(_ context.Context, _, _, server string) (DrainPreview, error) {
	if err := f.tick("previewDrain"); err != nil {
		return DrainPreview{}, err
	}
	if p, ok := f.Previews[server]; ok {
		return p, nil
	}
	if _, ok := f.Catalog[server]; !ok {
		return DrainPreview{}, ErrNotFound
	}
	return DrainPreview{CanDrain: true}, nil
}

func (f *Fake) Drain(_ context.Context, _, _, server string) (int64, error) {
	if err := f.tick("drain"); err != nil {
		return 0, err
	}
	if _, ok := f.Catalog[server]; !ok {
		return 0, ErrNotFound
	}
	if f.NothingToRebalance {
		return 0, ErrNothingToDrain
	}
	f.NextTask++
	f.TaskState[f.NextTask] = "draining"
	f.Catalog[server] = "draining"
	f.drains[f.NextTask] = &drain{server: server, left: f.DrainTicks}
	f.Drains = append(f.Drains, server)
	return f.NextTask, nil
}

var (
	_ Remote = (*Fake)(nil)
	_ K8s    = (*Fake)(nil)
)

// RemoveServer removes a server that was drained but is still listed (the manager
// restarted between the end of the drain and the removal).
func (f *Fake) RemoveServer(_ context.Context, _, _, server string) (int64, error) {
	if err := f.tick("removeServer"); err != nil {
		return 0, err
	}
	if _, ok := f.Catalog[server]; !ok {
		return 0, ErrNotFound
	}
	if f.RemoveErr != nil {
		return 0, f.RemoveErr
	}
	delete(f.Catalog, server)
	f.State[server] = "uninitialized"
	f.ClusterID[server] = ""
	f.Tasks[server] = nil
	f.Tokens[server] = "reset-" + server
	f.Removed = append(f.Removed, server)
	f.NextTask++
	f.TaskState[f.NextTask] = "done"
	return f.NextTask, nil
}

// okBearer is the token that Login gives the operator's account, valid while the
// account exists in the cluster.
func (f *Fake) okBearer(b string) bool {
	if f.ForgetSessions && b == "operator-token" {
		// The server restarted and forgot the session: one 401, then a new login is good.
		f.ForgetSessions = false
		return false
	}
	return b == "operator-token" && f.Roles[OperatorUser]
}

// SetPassword changes the password of the operator's account.
func (f *Fake) SetPassword(_ context.Context, _, bearer, role, password string) error {
	if err := f.tick("setPassword"); err != nil {
		return err
	}
	if !f.okBearer(bearer) || role != OperatorUser {
		return errors.New("403")
	}
	if f.PasswordErr != nil {
		return f.PasswordErr
	}
	f.OperatorPassword = password
	return nil
}

func (f *Fake) operatorPassword() string {
	if f.OperatorPassword != "" {
		return f.OperatorPassword
	}
	return "operator-password-1"
}

func (f *Fake) podAge(name string) time.Duration {
	if a, ok := f.PodAge[name]; ok {
		return a
	}
	return time.Hour
}
