// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package formation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

var errKilled = errors.New("killed")

const (
	fkey = "0123456789012345678901234567890123456789012345678901234567890123"
	pin1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	pin2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// fake is a kingresd cluster and a Kubernetes namespace in one: it implements
// both interfaces, counts every call, and can be killed at call number killAt
// (the operator or the Job dies in the middle of a step).
type fake struct {
	mu sync.Mutex

	// kubernetes
	stsUID    string
	owner     map[string]string // pod -> owner uid
	missing   map[string]bool   // pods that do not exist
	logs      map[string]string
	secrets   map[string]map[string][]byte
	record    *Record
	recordLog []string

	// kingresd
	state     map[string]string // server id -> uninitialized|clustered|standalone
	clusterID map[string]string
	task      map[string]*SetupTask
	pins      map[string]string // REST-side fingerprint
	members   []string
	tokens    map[string]string // server id -> the setup token it accepts
	roles     map[string]bool
	autoFail  bool
	escrow    bool
	taskState map[int64]string
	nextTask  int64

	calls   map[string]int
	count   int
	killAt  int
	sleeps  int
	inits   int     // initCluster calls that took effect (a killed call has none)
	initErr []error // errors returned by InitCluster in turn
}

func newFake(n int) *fake {
	f := &fake{
		stsUID: "sts-uid", owner: map[string]string{}, missing: map[string]bool{}, logs: map[string]string{},
		secrets: map[string]map[string][]byte{
			"kdb-formation": {"key": []byte(fkey)},
			"kdb-admin":     {"admin-username": []byte("root_admin"), "admin-password": []byte("a-good-password-1")},
			"kdb-operator":  {"password": []byte("operator-password-1")},
		},
		state: map[string]string{}, clusterID: map[string]string{}, task: map[string]*SetupTask{},
		pins: map[string]string{}, tokens: map[string]string{}, roles: map[string]bool{},
		taskState: map[int64]string{}, calls: map[string]int{},
	}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("kdb-%d.kingres-hl.db.svc", i)
		pod := fmt.Sprintf("kdb-%d", i)
		f.owner[pod] = f.stsUID
		f.state[id] = "uninitialized"
		f.tokens[id] = SetupToken(fkey, id)
		p := pin1
		if i%2 == 0 {
			p = pin2
		}
		f.pins[id] = p
		f.logs[pod] = fmt.Sprintf("{\"level\":\"INFO\",\"msg\":\"starting\"}\n{\"level\":\"INFO\",\"msg\":\"internal API bootstrap certificate\",\"sha256\":%q}\n{\"msg\":\"bootstrap certificate of the internal API\",\"sha256\":%q}\n", p, "cccc")
	}
	return f
}

func (f *fake) tick(name string) error {
	f.count++
	f.calls[name]++
	if f.killAt > 0 && f.count == f.killAt {
		panic(errKilled) // the process dies: no retry of the code under test may swallow it
	}
	return nil
}

func cfg(n int) Config {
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

func (f *fake) former(n int) *Former {
	return &Former{Cfg: cfg(n), K8s: f, REST: f, Sleep: func(time.Duration) { f.sleeps++ }, PollAttempts: 20}
}

// --- K8s ---

func (f *fake) StatefulSet(context.Context) (StatefulSetInfo, error) {
	if err := f.tick("sts"); err != nil {
		return StatefulSetInfo{}, err
	}
	return StatefulSetInfo{UID: f.stsUID}, nil
}
func (f *fake) Pod(_ context.Context, name string) (PodInfo, error) {
	if err := f.tick("pod"); err != nil {
		return PodInfo{}, err
	}
	if f.missing[name] {
		return PodInfo{}, ErrNotFound
	}
	return PodInfo{Name: name, UID: "uid-" + name, OwnerUID: f.owner[name]}, nil
}
func (f *fake) PodLog(_ context.Context, name string) (string, error) {
	if err := f.tick("log"); err != nil {
		return "", err
	}
	return f.logs[name], nil
}
func (f *fake) Secret(_ context.Context, name string) (map[string][]byte, error) {
	if err := f.tick("secret"); err != nil {
		return nil, err
	}
	s, ok := f.secrets[name]
	if !ok {
		return nil, ErrNotFound
	}
	return s, nil
}
func (f *fake) Record(context.Context) (*Record, error) {
	if err := f.tick("record"); err != nil {
		return nil, err
	}
	if f.record == nil {
		return nil, nil
	}
	r := *f.record
	r.Applied = append([]string(nil), f.record.Applied...)
	return &r, nil
}
func (f *fake) CreateRecord(_ context.Context, r Record) error {
	if err := f.tick("createRecord"); err != nil {
		return err
	}
	if f.record != nil {
		return ErrExists
	}
	f.record = &r
	f.recordLog = append(f.recordLog, "create "+r.Phase)
	return nil
}
func (f *fake) UpdateRecord(_ context.Context, r Record) error {
	if err := f.tick("updateRecord"); err != nil {
		return err
	}
	r.Applied = append([]string(nil), r.Applied...)
	f.record = &r
	f.recordLog = append(f.recordLog, "update "+r.Phase)
	return nil
}

// --- Kingres ---

func (f *fake) NodeState(_ context.Context, id, token string) (NodeState, error) {
	if err := f.tick("nodeState"); err != nil {
		return NodeState{}, err
	}
	st, ok := f.state[id]
	if !ok {
		return NodeState{}, errors.New("no such server")
	}
	ns := NodeState{State: st, ClusterID: f.clusterID[id], SetupTask: f.task[id]}
	if token != "" && token == f.tokens[id] && st == "uninitialized" {
		ns.InternalFingerprint = strings.ToUpper(f.pins[id]) // an upper-case answer: it is normalised
	}
	// A setup task that ran ends at the next read.
	if t := f.task[id]; t != nil && t.State == "running" {
		t.State = "done"
		f.state[id] = "clustered"
		f.clusterID[id] = "cluster-1"
	}
	return ns, nil
}
func (f *fake) InitCluster(_ context.Context, id, token string, r InitRequest) error {
	if err := f.tick("initCluster"); err != nil {
		return err
	}
	if len(f.initErr) > 0 {
		e := f.initErr[0]
		f.initErr = f.initErr[1:]
		if e != nil {
			return e
		}
	}
	if f.state[id] != "uninitialized" {
		return ErrConflict
	}
	if token != f.tokens[id] {
		return errors.New("bad token")
	}
	if r.MemoryMB != 2048 || r.AdminUser != "root_admin" || r.DataDir != "/var/lib/kingres" || r.Replicas != 1 {
		return fmt.Errorf("unexpected init request %+v", r)
	}
	f.task[id] = &SetupTask{State: "running"}
	f.inits++
	return nil
}
func (f *fake) Login(_ context.Context, id, user, pw string) (string, error) {
	if err := f.tick("login"); err != nil {
		return "", err
	}
	if f.state[id] != "clustered" {
		return "", errors.New("not clustered")
	}
	if user == "root_admin" && pw == "a-good-password-1" {
		return "admin-token", nil
	}
	if user == OperatorUser && f.roles[user] && pw == "operator-password-1" {
		return "operator-token", nil
	}
	return "", errors.New("401")
}
func (f *fake) CreateRole(_ context.Context, _, bearer, name, pw string) error {
	if err := f.tick("createRole"); err != nil {
		return err
	}
	if bearer != "admin-token" {
		return errors.New("403")
	}
	if f.roles[name] {
		return ErrConflict
	}
	f.roles[name] = true
	return nil
}
func (f *fake) SetClusterRoles(_ context.Context, _, bearer, name string, roles []string) error {
	if err := f.tick("setRoles"); err != nil {
		return err
	}
	if bearer != "admin-token" || !f.roles[name] || len(roles) != 1 || roles[0] != "kingres_admin" {
		return errors.New("refused")
	}
	return nil
}
func (f *fake) ListServers(_ context.Context, _, bearer string) ([]string, error) {
	if err := f.tick("listServers"); err != nil {
		return nil, err
	}
	if bearer != "operator-token" {
		return nil, errors.New("401")
	}
	return append([]string(nil), f.members...), nil
}
func (f *fake) AddServer(_ context.Context, leader, bearer, address, token, pin string) (int64, error) {
	if err := f.tick("addServer"); err != nil {
		return 0, err
	}
	id := strings.TrimSuffix(address, ":8091")
	if bearer != "operator-token" {
		return 0, errors.New("401")
	}
	if pin != f.pins[id] {
		return 0, errors.New("the pin does not match the certificate")
	}
	if token != f.tokens[id] {
		return 0, errors.New("bad token")
	}
	if f.state[id] != "uninitialized" {
		return 0, ErrConflict
	}
	f.nextTask++
	f.taskState[f.nextTask] = "running"
	f.state[id], f.clusterID[id] = "clustered", f.clusterID[leader]
	f.members = append(f.members, id)
	return f.nextTask, nil
}
func (f *fake) Task(_ context.Context, _, _ string, id int64) (string, string, error) {
	if err := f.tick("task"); err != nil {
		return "", "", err
	}
	return "done", "", nil
}
func (f *fake) SetAutoFailover(_ context.Context, _, _ string, on bool) error {
	if err := f.tick("autoFailover"); err != nil {
		return err
	}
	f.autoFail = on
	return nil
}
func (f *fake) SetCaEscrow(_ context.Context, _, _ string, on bool) error {
	if err := f.tick("escrow"); err != nil {
		return err
	}
	f.escrow = on
	return nil
}

// ---------------------------------------------------------------------------

func assertFormed(t *testing.T, f *fake, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("kdb-%d.kingres-hl.db.svc", i)
		if f.state[id] != "clustered" || f.clusterID[id] != "cluster-1" {
			t.Errorf("%s: %s %s", id, f.state[id], f.clusterID[id])
		}
	}
	if f.record == nil || f.record.Phase != PhaseComplete || f.record.ClusterID != "cluster-1" {
		t.Errorf("record: %+v", f.record)
	}
	if f.inits != 1 {
		t.Errorf("initCluster took effect %d times, want exactly 1 (K5)", f.inits)
	}
	if len(f.members) != n-1 {
		t.Errorf("members added: %v", f.members)
	}
}

func TestFormsACluster(t *testing.T) {
	f := newFake(3)
	if err := f.former(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertFormed(t, f, 3)
	if !f.escrow || f.autoFail {
		t.Errorf("escrow %v (want on), automatic failover %v (want off, K-i)", f.escrow, f.autoFail)
	}
	if f.calls["addServer"] != 2 {
		t.Errorf("addServer calls: %d", f.calls["addServer"])
	}
}

func TestOneServer(t *testing.T) {
	f := newFake(1)
	if err := f.former(1).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.record.Phase != PhaseComplete || f.calls["addServer"] != 0 {
		t.Errorf("%+v %v", f.record, f.calls)
	}
}

func TestAutoFailoverOnlyWhenAsked(t *testing.T) {
	f := newFake(3)
	fm := f.former(3)
	fm.Cfg.Initial.AutoFailover = true
	if err := fm.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !f.autoFail {
		t.Errorf("automatic failover was asked for and is off")
	}
}

// T4: a kill at every step, then the next pass; the result is one cluster of
// three, formed once, every time.
func TestKilledAtEveryStep(t *testing.T) {
	probe := newFake(3)
	if err := probe.former(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	total := probe.count
	if total < 20 {
		t.Fatalf("only %d calls: the probe is not a formation", total)
	}
	for k := 1; k <= total; k++ {
		f := newFake(3)
		f.killAt = k
		err := runKillable(f.former(3))
		if !errors.Is(err, errKilled) {
			t.Fatalf("kill at %d: %v", k, err)
		}
		f.killAt = 0
		if err := f.former(3).Run(context.Background()); err != nil {
			t.Fatalf("kill at call %d, second pass: %v (record %+v, log %v)", k, err, f.record, f.recordLog)
		}
		assertFormed(t, f, 3)
		if t.Failed() {
			t.Fatalf("kill at call %d", k)
		}
	}
}

// A third pass changes nothing.
func TestSecondRunIsANoOp(t *testing.T) {
	f := newFake(3)
	if err := f.former(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := f.calls["addServer"] + f.calls["initCluster"] + f.calls["escrow"] + f.calls["createRole"]
	if err := f.former(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	after := f.calls["addServer"] + f.calls["initCluster"] + f.calls["escrow"] + f.calls["createRole"]
	if before != after {
		t.Errorf("a pass over a formed cluster made %d changing calls", after-before)
	}
}

// T5: the record is there and the pods are empty: stop, change nothing.
func TestRecordedButPodsEmpty(t *testing.T) {
	for _, phase := range []string{PhaseInitialised, PhaseComplete} {
		f := newFake(3)
		f.record = &Record{Phase: phase, Initiator: "kdb-0.kingres-hl.db.svc", ClusterID: "cluster-1"}
		err := f.former(3).Run(context.Background())
		if !errors.Is(err, ErrRecordedButEmpty) {
			t.Fatalf("%s: %v", phase, err)
		}
		if f.calls["initCluster"] != 0 {
			t.Errorf("%s: initCluster was called", phase)
		}
	}
}

// T33: the record Initiating and pod 0 untouched: resume with initCluster.
func TestInitiatingResumes(t *testing.T) {
	f := newFake(3)
	f.record = &Record{Phase: PhaseInitiating, Initiator: "kdb-0.kingres-hl.db.svc"}
	if err := f.former(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertFormed(t, f, 3)
}

// The status was deleted after the formation: adopt, no second initCluster (T5).
func TestAdoptsAFormedClusterWithoutARecord(t *testing.T) {
	f := newFake(3)
	if err := f.former(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.record = nil
	n := f.calls["initCluster"]
	if err := f.former(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.calls["initCluster"] != n {
		t.Errorf("a second initCluster")
	}
	if f.record == nil || f.record.Phase != PhaseComplete || f.record.ClusterID != "cluster-1" {
		t.Errorf("the record was not rebuilt: %+v", f.record)
	}
}

// A scale-up: the new pod is added, the others are left alone.
func TestScaleUpAddsOnlyTheNewPod(t *testing.T) {
	f := newFake(4)
	// Three servers were formed earlier; pod 3 is new.
	three := f.former(3)
	if err := three.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := f.former(4).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.calls["initCluster"] != 1 || f.calls["addServer"] != 3 || len(f.members) != 3 {
		t.Errorf("calls %v members %v", f.calls, f.members)
	}
}

// Th13 and T19a: a pod that the StatefulSet does not own gets nothing.
func TestPodNotOwnedByTheStatefulSet(t *testing.T) {
	f := newFake(3)
	f.owner["kdb-2"] = "someone-else"
	err := f.former(3).Run(context.Background())
	if !errors.Is(err, ErrNotOwned) {
		t.Fatalf("%v", err)
	}
	if f.calls["initCluster"] != 0 || f.calls["addServer"] != 0 {
		t.Errorf("something was done: %v", f.calls)
	}
}

// T19a: the two pins differ, or one is missing: nothing is sent to the new server.
func TestPinMismatch(t *testing.T) {
	cases := map[string]func(*fake){
		"the log says another pin": func(f *fake) {
			f.logs["kdb-1"] = strings.Replace(f.logs["kdb-1"], pin1, pin2, 1)
		},
		"no line in the log": func(f *fake) { f.logs["kdb-1"] = `{"msg":"starting"}` + "\n" },
		"only the second message": func(f *fake) {
			f.logs["kdb-1"] = fmt.Sprintf("{\"msg\":\"bootstrap certificate of the internal API\",\"sha256\":%q}\n", pin1)
		},
		"REST gives none":    func(f *fake) { f.pins["kdb-1.kingres-hl.db.svc"] = "" },
		"REST gives garbage": func(f *fake) { f.pins["kdb-1.kingres-hl.db.svc"] = "xyz" },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake(3)
			// The log matches the REST pin by default; break one side.
			mut(f)
			err := f.former(3).Run(context.Background())
			if !errors.Is(err, ErrPinMismatch) {
				t.Fatalf("%v", err)
			}
			if f.calls["addServer"] != 0 {
				t.Errorf("addServer was called although the pins disagree")
			}
			if f.state["kdb-1.kingres-hl.db.svc"] != "uninitialized" {
				t.Errorf("server 1 was changed")
			}
		})
	}
}

func TestIdentityConflict(t *testing.T) {
	f := newFake(3)
	f.state["kdb-0.kingres-hl.db.svc"], f.clusterID["kdb-0.kingres-hl.db.svc"] = "clustered", "a"
	f.state["kdb-1.kingres-hl.db.svc"], f.clusterID["kdb-1.kingres-hl.db.svc"] = "clustered", "b"
	if err := f.former(3).Run(context.Background()); !errors.Is(err, ErrIdentityConflict) {
		t.Fatalf("%v", err)
	}
	f = newFake(3)
	f.state["kdb-1.kingres-hl.db.svc"] = "standalone"
	if err := f.former(3).Run(context.Background()); !errors.Is(err, ErrIdentityConflict) {
		t.Fatalf("standalone: %v", err)
	}
	if f.calls["initCluster"]+f.calls["addServer"] != 0 {
		t.Errorf("something was changed")
	}
}

// An empty pod whose id is still in the catalog is a lost volume: not added twice.
func TestServerLost(t *testing.T) {
	f := newFake(3)
	if err := f.former(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.state["kdb-2.kingres-hl.db.svc"] = "uninitialized"
	f.tokens["kdb-2.kingres-hl.db.svc"] = SetupToken(fkey, "kdb-2.kingres-hl.db.svc")
	n := f.calls["addServer"]
	err := f.former(3).Run(context.Background())
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "ServerLost") {
		t.Fatalf("%v", err)
	}
	if f.calls["addServer"] != n {
		t.Errorf("a lost server was added again")
	}
}

func TestSetupFailsThenRetries(t *testing.T) {
	f := newFake(1)
	fm := f.former(1)
	// The first task fails: the node stays uninitialized with a failed task.
	f.initErr = []error{nil}
	f.task["kdb-0.kingres-hl.db.svc"] = &SetupTask{State: "failed", Error: "disk"}
	if err := fm.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.calls["initCluster"] != 1 {
		t.Errorf("initCluster %d", f.calls["initCluster"])
	}
}

func TestSetupGivesUp(t *testing.T) {
	f := newFake(1)
	fm := f.former(1)
	fm.SetupRetries = 2
	id := "kdb-0.kingres-hl.db.svc"
	f.task[id] = &SetupTask{State: "failed", Error: "disk full"}
	// Every InitCluster succeeds but the task is made to fail at once.
	fm.REST = &failingSetup{fake: f}
	err := fm.Run(context.Background())
	if !errors.Is(err, ErrFormationFailed) || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("%v", err)
	}
}

type failingSetup struct{ *fake }

func (s *failingSetup) InitCluster(ctx context.Context, id, token string, r InitRequest) error {
	s.calls["initCluster"]++
	s.task[id] = &SetupTask{State: "failed", Error: "disk full"}
	return nil
}

func TestNetworkRulesAreRefusedNotIgnored(t *testing.T) {
	f := newFake(3)
	fm := f.former(3)
	fm.Cfg.Initial.NetworkRules = append(fm.Cfg.Initial.NetworkRules, []byte(`{"type":"host"}`))
	if err := fm.Run(context.Background()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("%v", err)
	}
	if f.calls["initCluster"] != 0 {
		t.Errorf("the cluster was formed with rules that would be ignored")
	}
}

func TestShortFormationKeyIsRefused(t *testing.T) {
	f := newFake(3)
	f.secrets["kdb-formation"]["key"] = []byte("short")
	if err := f.former(3).Run(context.Background()); err == nil {
		t.Fatal("a short key was accepted")
	}
	if f.calls["initCluster"] != 0 {
		t.Errorf("initCluster was called")
	}
}

func TestSecretsAreNeverLogged(t *testing.T) {
	f := newFake(3)
	var logged []string
	fm := f.former(3)
	fm.Log = func(format string, a ...any) { logged = append(logged, fmt.Sprintf(format, a...)) }
	if err := fm.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(logged, "\n")
	for _, secret := range []string{fkey, "a-good-password-1", "operator-password-1", SetupToken(fkey, "kdb-1.kingres-hl.db.svc")} {
		if strings.Contains(all, secret) {
			t.Errorf("a secret is in the log")
		}
	}
}

func TestPinFromLog(t *testing.T) {
	good := pin1
	cases := []struct{ name, log, want string }{
		{"the first message", fmt.Sprintf("noise\n{\"msg\":\"internal API bootstrap certificate\",\"sha256\":%q}\n", good), good},
		{"upper case and colons", fmt.Sprintf("{\"msg\":\"internal API bootstrap certificate\",\"sha256\":%q}\n", strings.ToUpper(good[:2])+":"+good[2:]), good},
		{"the second message is ignored", fmt.Sprintf("{\"msg\":\"bootstrap certificate of the internal API\",\"sha256\":%q}\n", good), ""},
		{"the first one wins", fmt.Sprintf("{\"msg\":\"internal API bootstrap certificate\",\"sha256\":%q}\n{\"msg\":\"internal API bootstrap certificate\",\"sha256\":%q}\n", good, pin2), good},
		{"not 64 hex", `{"msg":"internal API bootstrap certificate","sha256":"abc"}`, ""},
		{"not json", "internal API bootstrap certificate sha256=" + good, ""},
		{"empty", "", ""},
	}
	for _, c := range cases {
		if got := PinFromLog(c.log); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// runKillable runs the formation and turns the panic of a kill into an error.
func runKillable(fm *Former) (err error) {
	defer func() {
		if r := recover(); r != nil {
			e, ok := r.(error)
			if !ok || !errors.Is(e, errKilled) {
				panic(r)
			}
			err = e
		}
	}()
	return fm.Run(context.Background())
}
