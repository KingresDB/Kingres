// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package formation

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Errors that name a reason a person must resolve (design 16.2, Blocked).
var (
	// ErrConflict is returned by the REST client for a 409.
	ErrConflict = errors.New("conflict")
	// ErrExists is returned by CreateRecord when the record exists.
	ErrExists = errors.New("already exists")
	// ErrNotFound is returned when an object does not exist.
	ErrNotFound = errors.New("not found")
	// ErrNothingToDrain is returned by Drain when kingresd answers 409 nothing_to_rebalance: the
	// server owns no bucket, so there is nothing to move (a cluster without distributed tables).
	ErrNothingToDrain = errors.New("nothing to drain: the server owns no bucket")

	ErrRecordedButEmpty = errors.New("FormationRecordedButPodsEmpty: the formation was recorded but the pods are empty (the volumes were replaced or the data was lost); delete the record " + "only if you really want a new cluster in these pods")
	ErrIdentityConflict = errors.New("ClusterIdentityConflict: the pods report different clusters or a standalone node; nothing was changed")
	ErrPinMismatch      = errors.New("PinMismatch: the certificate pin read from the pod's log and over REST are not the same, or one is missing; nothing was sent to the new server")
	ErrNotOwned         = errors.New("a pod is not owned by the StatefulSet")
	ErrFormationFailed  = errors.New("FormationFailed: the setup task failed")
	ErrUnsupported      = errors.New("not supported by this version of the formation")
)

// Config is formation.json, written by the chart (and later by the operator).
// It holds names and facts and no secret.
type Config struct {
	Namespace        string `json:"namespace"`
	StatefulSet      string `json:"statefulSet"`
	HeadlessService  string `json:"headlessService"`
	Servers          int    `json:"servers"`
	PostgresMajor    int    `json:"postgresMajor"`
	RestPort         int    `json:"restPort"`
	ClusterName      string `json:"clusterName"`
	StandbysPerGroup int    `json:"standbysPerGroup"`
	MemoryQuotaMiB   int    `json:"memoryQuotaMiB"`
	Initial          struct {
		Durability   string        `json:"durability"`
		Sharding     bool          `json:"sharding"`
		Ledger       bool          `json:"ledger"`
		AutoFailover bool          `json:"autoFailover"`
		CAKeyEscrow  bool          `json:"caKeyEscrow"`
		NetworkRules []NetworkRule `json:"networkRules"`
	} `json:"initial"`
	AdminUsername string `json:"adminUsername"`
	Secrets       struct {
		AdminBootstrap string `json:"adminBootstrap"`
		Operator       string `json:"operator"`
		FormationKey   string `json:"formationKey"`
		RestTLS        string `json:"restTls"`
	} `json:"secrets"`
	FormationRecord string `json:"formationRecord"`
	// RemoveConsoleIngress is set by the chart when ingress.console.enabled is false: the Ingress (and the
	// Middleware of the preset traefik) that an earlier install or upgrade of the release made as hooks, which
	// Helm does not track, is deleted by name. Nil: nothing to remove.
	RemoveConsoleIngress *RemoveConsoleIngress `json:"removeConsoleIngress,omitempty"`
}

// RemoveConsoleIngress names what the Job may remove: objects of this release only.
type RemoveConsoleIngress struct {
	Ingress    string `json:"ingress"`
	Middleware string `json:"middleware"`
	Release    string `json:"release"`
}

// Phases of the formation record (design 13.4).
const (
	PhaseInitiating  = "Initiating"
	PhaseInitialised = "Initialised"
	PhaseComplete    = "Complete"
)

// OperatorUser is the account the operator makes in the cluster (K-h).
const OperatorUser = "k8s_operator"

// Record answers "has this cluster been formed?" even when the resource is
// lost (K5). It has no owner reference.
type Record struct {
	Phase     string   `json:"phase"`
	Initiator string   `json:"initiator"`
	ClusterID string   `json:"clusterId,omitempty"`
	StartedAt string   `json:"startedAt,omitempty"`
	Applied   []string `json:"appliedInitial,omitempty"`
}

func (r *Record) applied(k string) bool {
	for _, a := range r.Applied {
		if a == k {
			return true
		}
	}
	return false
}

// StatefulSetInfo and PodInfo are what the formation needs of Kubernetes.
type StatefulSetInfo struct {
	UID      string
	Replicas int
}

type PodInfo struct {
	Name string
	UID  string
	// OwnerUID is the uid of the controller owner reference of kind StatefulSet.
	OwnerUID string
	// Terminating is true while the pod is being deleted (deletionTimestamp set): its log and its
	// certificate belong to a process that is going away, so nothing is read from it or sent to it.
	Terminating bool
	// Age is the time since the pod was created.
	Age time.Duration
}

// PinGrace is how long after its creation a pod whose two pins differ is only waited for: a server
// whose volume holds the certificate of a cluster it left shows that certificate over REST until it
// has reset itself, while its log shows the new bootstrap certificate (found on kind, 10 to 20
// seconds after the start of a re-added server). Nothing is sent to it meanwhile. A pod older than
// this with differing pins is a PinMismatch for a person.
const PinGrace = 2 * time.Minute

// K8s is the small part of the Kubernetes API the formation uses.
type K8s interface {
	StatefulSet(ctx context.Context) (StatefulSetInfo, error)
	Pod(ctx context.Context, name string) (PodInfo, error)
	PodLog(ctx context.Context, name string) (string, error)
	Secret(ctx context.Context, name string) (map[string][]byte, error)
	Record(ctx context.Context) (*Record, error)
	CreateRecord(ctx context.Context, r Record) error
	UpdateRecord(ctx context.Context, r Record) error
}

// NodeState is the answer of GET /setup/state.
type NodeState struct {
	State               string
	ClusterID           string
	ServerID            string
	SetupTask           *SetupTask
	InternalFingerprint string
}

// SetupTask is the summary of the setup task.
type SetupTask struct{ State, Error string }

// InitRequest is the body of initCluster.
type InitRequest struct {
	ClusterName   string
	AdminUser     string
	AdminPassword string
	DataDir       string
	MemoryMB      int
	Sharding      bool
	Ledger        bool
	Replicas      int
	Durability    string
	// NetworkRules are added to the default network rules at the creation of the cluster (initCluster networkRules).
	NetworkRules []NetworkRule
}

// Kingres is the small part of the REST API of kingresd the formation uses.
// id is the server id (the name the REST client dials and verifies).
type Kingres interface {
	// NodeState reads GET /setup/state; with a setup token the answer carries the fingerprint.
	NodeState(ctx context.Context, id, setupToken string) (NodeState, error)
	InitCluster(ctx context.Context, id, setupToken string, r InitRequest) error
	// Login returns a bearer token.
	Login(ctx context.Context, id, user, password string) (string, error)
	CreateRole(ctx context.Context, id, bearer, name, password string, clusterRoles []string) error
	SetClusterRoles(ctx context.Context, id, bearer, name string, roles []string) error
	ListServers(ctx context.Context, id, bearer string) ([]string, error)
	AddServer(ctx context.Context, id, bearer, address, setupToken, pin string) (int64, error)
	Task(ctx context.Context, id, bearer string, taskID int64) (state, errMsg string, err error)
	SetAutoFailover(ctx context.Context, id, bearer string, enabled bool) error
	SetCaEscrow(ctx context.Context, id, bearer string, enabled bool) error
}

// Former runs the formation.
type Former struct {
	Cfg   Config
	K8s   K8s
	REST  Kingres
	Log   func(format string, args ...any)
	Sleep func(time.Duration)
	// PollInterval and PollAttempts bound every wait (a pod that answers, a
	// task that ends). Zero attempts means 120.
	PollInterval time.Duration
	PollAttempts int
	// SetupRetries is how many times initCluster is repeated after a failed task.
	SetupRetries int
}

func (f *Former) logf(format string, a ...any) {
	if f.Log != nil {
		f.Log(format, a...)
	}
}

func (f *Former) sleep() {
	if f.Sleep != nil {
		f.Sleep(f.PollInterval)
		return
	}
	time.Sleep(f.PollInterval)
}

func (f *Former) attempts() int {
	if f.PollAttempts > 0 {
		return f.PollAttempts
	}
	return 120
}

// ServerID is the id of server i (design K2).
func (f *Former) ServerID(i int) string {
	return fmt.Sprintf("%s-%d.%s.%s.svc", f.Cfg.StatefulSet, i, f.Cfg.HeadlessService, f.Cfg.Namespace)
}

func (f *Former) podName(i int) string { return fmt.Sprintf("%s-%d", f.Cfg.StatefulSet, i) }

func (f *Former) address(i int) string { return fmt.Sprintf("%s:%d", f.ServerID(i), f.Cfg.RestPort) }

// Run forms the cluster, adopts one that exists, or adds the pods that are not
// members yet. It is idempotent: every step looks at the state first (13.1).
func (f *Former) Run(ctx context.Context) error {
	c := f.Cfg
	if c.Servers < 1 {
		return errors.New("servers must be at least 1")
	}

	// 1. Wait: the pods exist, are owned by the StatefulSet and answer.
	sts, err := f.K8s.StatefulSet(ctx)
	if err != nil {
		return fmt.Errorf("reading the StatefulSet: %w", err)
	}
	states := make([]NodeState, c.Servers)
	for i := 0; i < c.Servers; i++ {
		if err := f.checkOwner(ctx, i, sts); err != nil {
			return err
		}
		st, err := f.waitState(ctx, i)
		if err != nil {
			return err
		}
		states[i] = st
	}

	// 2. Read the state of every pod; the four cases decide everything (K5).
	rec, err := f.K8s.Record(ctx)
	if err != nil {
		return fmt.Errorf("reading the formation record: %w", err)
	}
	// A record that says Complete (read before any rebuild of it) means the operator's account exists.
	formedBefore := rec != nil && rec.Phase == PhaseComplete
	var clustered, empty []int
	clusterID := ""
	for i, s := range states {
		switch s.State {
		case "uninitialized":
			empty = append(empty, i)
		case "clustered":
			if clusterID != "" && clusterID != s.ClusterID {
				return ErrIdentityConflict
			}
			clusterID = s.ClusterID
			clustered = append(clustered, i)
		default:
			return ErrIdentityConflict
		}
	}
	if rec != nil && rec.ClusterID != "" && clusterID != "" && rec.ClusterID != clusterID {
		return ErrIdentityConflict
	}

	var leader int
	switch {
	case len(clustered) > 0:
		// Adopt: never initialise. Rebuild the record when it is missing.
		leader = clustered[0]
		if rec == nil {
			nr := Record{Phase: PhaseComplete, Initiator: f.ServerID(leader), ClusterID: clusterID,
				StartedAt: time.Now().UTC().Format(time.RFC3339),
				Applied:   []string{"autoFailover", "caKeyEscrow"}}
			if err := f.K8s.CreateRecord(ctx, nr); err != nil && !errors.Is(err, ErrExists) {
				return err
			}
			rec = &nr
		}
	case rec != nil && (rec.Phase == PhaseInitialised || rec.Phase == PhaseComplete):
		return ErrRecordedButEmpty
	default:
		// All pods uninitialized: a new formation, or the resume of an Initiating one.
		leader = 0
		if rec == nil {
			nr := Record{Phase: PhaseInitiating, Initiator: f.ServerID(0), StartedAt: time.Now().UTC().Format(time.RFC3339)}
			if err := f.K8s.CreateRecord(ctx, nr); err != nil {
				return fmt.Errorf("creating the formation record: %w", err)
			}
			rec = &nr
		} else if rec.Initiator != f.ServerID(0) {
			return fmt.Errorf("the record names the initiator %q, not server 0: %w", rec.Initiator, ErrIdentityConflict)
		}
		// 3. Initiate (resume when the record is Initiating and the pod has no setup task).
		if err := f.initiate(ctx, rec, states[0]); err != nil {
			return err
		}
		empty = nil
		for i := 1; i < c.Servers; i++ {
			empty = append(empty, i)
		}
		clusterID = rec.ClusterID
	}

	// 4. The operator's account and its session.
	bearer, err := f.operatorSession(ctx, leader, formedBefore)
	if err != nil {
		return err
	}

	// 5. Add every uninitialized pod, one at a time, in ordinal order.
	members, err := f.REST.ListServers(ctx, f.ServerID(leader), bearer)
	if err != nil {
		return fmt.Errorf("listing the servers: %w", err)
	}
	isMember := map[string]bool{}
	for _, m := range members {
		isMember[m] = true
	}
	key, err := f.formationKey(ctx)
	if err != nil {
		return err
	}
	for _, i := range empty {
		id := f.ServerID(i)
		if isMember[id] {
			// A server of the catalog whose pod is empty: its volume was lost. A person
			// removes it (design 6, ServerLost); the formation adds nothing twice.
			return fmt.Errorf("server %s is in the catalog but its pod is uninitialized (ServerLost): remove the dead server, then run again: %w", id, ErrConflict)
		}
		if err := f.addServer(ctx, leader, bearer, i, key); err != nil {
			return err
		}
	}

	// 6. Apply initial once.
	if rec.Phase != PhaseComplete {
		if err := f.applyInitial(ctx, rec, leader, bearer); err != nil {
			return err
		}
		// 7. Complete.
		rec.Phase = PhaseComplete
		rec.ClusterID = clusterID
		if err := f.K8s.UpdateRecord(ctx, *rec); err != nil {
			return err
		}
	}
	f.logf("formation complete: %d servers, cluster %s", c.Servers, rec.ClusterID)
	return nil
}

// checkOwner is Th13: the pod is owned by the StatefulSet.
func (f *Former) checkOwner(ctx context.Context, i int, sts StatefulSetInfo) error {
	var pod PodInfo
	var err error
	for a := 0; a < f.attempts(); a++ {
		pod, err = f.K8s.Pod(ctx, f.podName(i))
		if err == nil {
			break
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		f.sleep()
	}
	if err != nil {
		return fmt.Errorf("%w: pod %s does not exist: %v", ErrNotReady, f.podName(i), err)
	}
	if sts.UID == "" || pod.OwnerUID != sts.UID {
		return fmt.Errorf("%s: %w", pod.Name, ErrNotOwned)
	}
	if pod.Terminating {
		return fmt.Errorf("%w: pod %s is being deleted", ErrNotReady, pod.Name)
	}
	return nil
}

func (f *Former) waitState(ctx context.Context, i int) (NodeState, error) {
	var last error
	for a := 0; a < f.attempts(); a++ {
		st, err := f.REST.NodeState(ctx, f.ServerID(i), "")
		if err == nil {
			return st, nil
		}
		last = err
		f.sleep()
	}
	return NodeState{}, fmt.Errorf("%w: server %s does not answer: %v", ErrNotReady, f.ServerID(i), last)
}

func (f *Former) formationKey(ctx context.Context) (string, error) {
	sec, err := f.K8s.Secret(ctx, f.Cfg.Secrets.FormationKey)
	if err != nil {
		return "", fmt.Errorf("reading the formation key: %w", err)
	}
	k := strings.TrimRight(string(sec["key"]), "\n")
	if len(k) < MinKeyLength {
		return "", fmt.Errorf("the formation key is shorter than %d characters", MinKeyLength)
	}
	return k, nil
}

// initiate runs initCluster on server 0 and waits for its task (13.1 step 3).
func (f *Former) initiate(ctx context.Context, rec *Record, s0 NodeState) error {
	id := f.ServerID(0)
	key, err := f.formationKey(ctx)
	if err != nil {
		return err
	}
	admin, err := f.K8s.Secret(ctx, f.Cfg.Secrets.AdminBootstrap)
	if err != nil {
		return fmt.Errorf("reading the administrator's Secret: %w", err)
	}
	user := string(admin["admin-username"])
	if user == "" {
		user = f.Cfg.AdminUsername
	}
	pw := strings.TrimRight(string(admin["admin-password"]), "\n")
	token := SetupToken(key, id)
	req := InitRequest{
		ClusterName: f.Cfg.ClusterName, AdminUser: user, AdminPassword: pw,
		DataDir: "/var/lib/kingres", MemoryMB: f.Cfg.MemoryQuotaMiB,
		Sharding: f.Cfg.Initial.Sharding, Ledger: f.Cfg.Initial.Ledger,
		Replicas: f.Cfg.StandbysPerGroup, Durability: f.Cfg.Initial.Durability,
		NetworkRules: f.Cfg.Initial.NetworkRules,
	}
	retries := f.SetupRetries
	if retries == 0 {
		retries = 3
	}
	task := s0.SetupTask
	for try := 0; ; try++ {
		// Resume: call again only when the pod has no setup task running or done.
		if task == nil || task.State == "failed" {
			if err := f.REST.InitCluster(ctx, id, token, req); err != nil {
				return fmt.Errorf("initCluster: %w", err)
			}
		}
		final, err := f.waitSetup(ctx)
		if err != nil {
			return err
		}
		if final.State == "clustered" {
			rec.Phase = PhaseInitialised
			rec.ClusterID = final.ClusterID
			return f.K8s.UpdateRecord(ctx, *rec)
		}
		task = final.SetupTask
		if try >= retries {
			msg := ""
			if task != nil {
				msg = task.Error
			}
			return fmt.Errorf("%w: %s", ErrFormationFailed, msg)
		}
	}
}

func (f *Former) waitSetup(ctx context.Context) (NodeState, error) {
	id := f.ServerID(0)
	for a := 0; a < f.attempts(); a++ {
		st, err := f.REST.NodeState(ctx, id, "")
		if err == nil {
			if st.State == "clustered" {
				return st, nil
			}
			if st.SetupTask != nil && st.SetupTask.State == "failed" {
				return st, nil
			}
		}
		f.sleep()
	}
	return NodeState{}, fmt.Errorf("%w: the setup task of server 0 did not end in time", ErrNotReady)
}

// operatorSession makes the operator's account (13.1 step 4) and signs in as it.
//
// formed says that the record is Complete and was not just rebuilt: the operator's account
// exists, so a sign-in that fails is never answered with the administrator's Secret. That
// Secret is used only while the cluster is being formed (or adopted without a record), and
// only when the server rejected the operator's credentials (401); a limit on logins (429),
// a timeout or a server error is a reason to try again later.
func (f *Former) operatorSession(ctx context.Context, leader int, formed bool) (string, error) {
	id := f.ServerID(leader)
	opSec, err := f.K8s.Secret(ctx, f.Cfg.Secrets.Operator)
	if err != nil {
		return "", fmt.Errorf("reading the operator's Secret: %w", err)
	}
	pw := strings.TrimRight(string(opSec["password"]), "\n")
	if len(pw) < 8 {
		return "", errors.New("the operator's password is shorter than 8 characters")
	}
	// Sign in as the operator first: the account may exist from an earlier pass.
	tok0, lerr := f.REST.Login(ctx, id, OperatorUser, pw)
	if lerr == nil {
		return tok0, nil
	}
	if formed || !isRejected(lerr) {
		return "", fmt.Errorf("%w: %w: cannot sign in as %s on %s (%v); the administrator's Secret is not used for this, the next pass tries again", ErrNoSession, ErrNotReady, OperatorUser, id, lerr)
	}
	admin, err := f.K8s.Secret(ctx, f.Cfg.Secrets.AdminBootstrap)
	if err != nil {
		return "", fmt.Errorf("reading the administrator's Secret: %w", err)
	}
	user := string(admin["admin-username"])
	if user == "" {
		user = f.Cfg.AdminUsername
	}
	adminTok, err := f.REST.Login(ctx, id, user, strings.TrimRight(string(admin["admin-password"]), "\n"))
	if err != nil {
		return "", fmt.Errorf("signing in as the administrator: %w", err)
	}
	// The role is made with its cluster role in one call: a role made first and given the cluster
	// role after is refused by kingresd (a circle of memberships on PostgreSQL 16 and later).
	err = f.REST.CreateRole(ctx, id, adminTok, OperatorUser, pw, []string{"kingres_admin"})
	if err != nil && !errors.Is(err, ErrConflict) {
		return "", fmt.Errorf("creating the operator's account: %w", err)
	}
	if errors.Is(err, ErrConflict) {
		// It exists from an earlier pass: make sure it holds the role (a no-op when it does).
		if err := f.REST.SetClusterRoles(ctx, id, adminTok, OperatorUser, []string{"kingres_admin"}); err != nil {
			return "", fmt.Errorf("giving the operator's account its role: %w", err)
		}
	}
	tok, err := f.REST.Login(ctx, id, OperatorUser, pw)
	if err != nil {
		return "", fmt.Errorf("signing in as the operator: %w", err)
	}
	return tok, nil
}

// addServer adds pod i (13.1 step 5): the token is derived, the pin is read
// through two channels that must agree, and there is no unpinned join.
func (f *Former) addServer(ctx context.Context, leader int, bearer string, i int, key string) error {
	id := f.ServerID(i)
	token := SetupToken(key, id)

	// Channel A: the log of the pod through the Kubernetes API.
	logText, err := f.K8s.PodLog(ctx, f.podName(i))
	if err != nil {
		return fmt.Errorf("reading the log of %s: %w", f.podName(i), err)
	}
	pinA := PinFromLog(logText)
	// Channel B: the setup state over TLS with the token.
	st, err := f.REST.NodeState(ctx, id, token)
	if err != nil {
		return fmt.Errorf("reading the setup state of %s: %w", id, err)
	}
	if t := st.SetupTask; t != nil && (t.State == "running" || t.State == "pending") {
		// A join of this server is under way (the task of an earlier pass did not end in time): the
		// server serves another certificate now, so the pins would differ. Nothing is sent; wait for
		// the task. (Found on kind: a PinMismatch right after every join.)
		return fmt.Errorf("%w: the join of %s is under way", ErrNotReady, id)
	}
	pinB := NormalizePin(st.InternalFingerprint)
	if pinA == "" || pinB == "" || pinA != pinB {
		if pod, perr := f.K8s.Pod(ctx, f.podName(i)); perr == nil && pod.Age > 0 && pod.Age < PinGrace {
			return fmt.Errorf("%w: the pins of %s differ (log %s, REST %s) and the pod is only %s old: the server may still be resetting itself", ErrNotReady, id, short(pinA), short(pinB), pod.Age.Round(time.Second))
		}
		return fmt.Errorf("server %s: %w (the log gives %s, the REST answer gives %s; the first 12 characters, a fingerprint is public)", id, ErrPinMismatch, short(pinA), short(pinB))
	}
	taskID, err := f.REST.AddServer(ctx, f.ServerID(leader), bearer, f.address(i), token, pinA)
	if err != nil {
		return fmt.Errorf("addServer %s: %w", id, err)
	}
	for a := 0; a < f.attempts(); a++ {
		state, msg, err := f.REST.Task(ctx, f.ServerID(leader), bearer, taskID)
		if err == nil {
			switch state {
			case "done":
				return nil
			case "failed":
				return fmt.Errorf("the task adding %s failed: %s: %w", id, msg, ErrFormationFailed)
			}
		}
		f.sleep()
	}
	return fmt.Errorf("%w: the task adding %s did not end in time", ErrNotReady, id)
}

// applyInitial applies the settings of initial once, each recorded so that no
// later pass applies it again (13.1 step 6). It does not wait for the escrow to
// be complete.
func (f *Former) applyInitial(ctx context.Context, rec *Record, leader int, bearer string) error {
	id := f.ServerID(leader)
	if f.Cfg.Initial.AutoFailover && !rec.applied("autoFailover") {
		if err := f.REST.SetAutoFailover(ctx, id, bearer, true); err != nil {
			return fmt.Errorf("switching automatic failover on: %w", err)
		}
		rec.Applied = append(rec.Applied, "autoFailover")
		if err := f.K8s.UpdateRecord(ctx, *rec); err != nil {
			return err
		}
	}
	if f.Cfg.Initial.CAKeyEscrow && !rec.applied("caKeyEscrow") {
		if err := f.REST.SetCaEscrow(ctx, id, bearer, true); err != nil {
			return fmt.Errorf("switching the CA key escrow on: %w", err)
		}
		rec.Applied = append(rec.Applied, "caKeyEscrow")
		if err := f.K8s.UpdateRecord(ctx, *rec); err != nil {
			return err
		}
	}
	return nil
}

// PinFromLog finds the fingerprint of the bootstrap certificate of the internal
// API in the JSON log of a kingresd: the first line whose message is
// "internal API bootstrap certificate", field sha256. The second message,
// "bootstrap certificate of the internal API", is ignored (design 13.1).
func PinFromLog(log string) string {
	sc := bufio.NewScanner(strings.NewReader(log))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		if m["msg"] != "internal API bootstrap certificate" {
			continue
		}
		if s, ok := m["sha256"].(string); ok {
			return NormalizePin(s)
		}
	}
	return ""
}

// NormalizePin lower-cases a fingerprint and removes colons; it returns "" for
// anything that is not 64 hexadecimal characters.
func NormalizePin(p string) string {
	p = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(p), ":", ""))
	if len(p) != 64 {
		return ""
	}
	for _, c := range p {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ""
		}
	}
	return p
}

// ErrNotReady is returned when the pods are not there or do not answer yet, or
// a task has not ended: the caller waits and tries again (it is not a reason a
// person must resolve).
var ErrNotReady = errors.New("not ready yet")

// ErrNoSession is returned when the operator's account cannot be signed in to and nothing
// else may be tried: a formed cluster never falls back to the administrator's Secret (the
// operator drops it at the end of the formation), so the pass says what is wrong and the
// next one tries again. It always wraps ErrNotReady.
var ErrNoSession = errors.New("no session of the operator's account")

// RetryAfterer is an error that says how long to wait before the call is repeated (a 429).
type RetryAfterer interface{ RetryAfter() time.Duration }

// Limited is an error that says the server limited the calls (429).
type Limited interface{ RateLimited() bool }

// Rejected is an error that says the server did not accept the credentials (a 401). Only
// that answer, and only while the cluster is being formed, lets the formation make the
// operator's account with the administrator's Secret.
type Rejected interface{ Unauthorized() bool }

func isRejected(err error) bool {
	var r Rejected
	return errors.As(err, &r) && r.Unauthorized()
}

// ServerInfo is one server of the catalog as kingresd reports it.
type ServerInfo struct {
	ID            string
	Address       string
	Status        string // live, suspect, dead, draining, decommissioning, pendingRebalance
	Version       string
	ManagerLeader bool
}

// Activity is the state of the failover and of the rebalance as kingresd reports them
// (contract: failover idle, running, paused, failed; rebalance idle, running,
// stopping, stopped, failed).
type Activity struct{ Failover, Rebalance string }

// Busy says whether anything is not idle. Only idle is idle: a failover that is paused
// (it waits for a person) or failed, and a rebalance that is stopping, stopped or
// failed, are half done, and the operator adds, drains and lets nodes go only when
// both are idle (design 16.4, review H3). A state that is empty is not known and is
// not idle either.
func (a Activity) Busy() (bool, string) {
	var why []string
	if a.Failover != "idle" {
		why = append(why, "the failover is "+orUnknown(a.Failover))
	}
	if a.Rebalance != "idle" {
		why = append(why, "the rebalance is "+orUnknown(a.Rebalance))
	}
	return len(why) > 0, strings.Join(why, "; ")
}

func orUnknown(s string) string {
	if s == "" {
		return "not reported"
	}
	return s
}

// EscrowInfo is the state of the CA key escrow.
type EscrowInfo struct{ Enabled, Complete bool }

// DrainPreview is what a drain would do, and what stands in its way.
type DrainPreview struct {
	CanDrain bool
	Blockers []string
	// LocalData is true when ordinary tables would leave with the server and the
	// drain needs acknowledgeLocalData, which the operator never gives.
	LocalData bool
}

// Observer is what the controller reads and the one write it makes besides the
// formation: it observes the cluster and drains a server that is to be removed.
type Observer interface {
	Servers(ctx context.Context, id, bearer string) ([]ServerInfo, error)
	OpenAlerts(ctx context.Context, id, bearer string) (critical, warning int, err error)
	Activity(ctx context.Context, id, bearer string) (Activity, error)
	AutoFailover(ctx context.Context, id, bearer string) (bool, error)
	CaEscrow(ctx context.Context, id, bearer string) (EscrowInfo, error)
	PreviewDrain(ctx context.Context, id, bearer, server string) (DrainPreview, error)
	// Drain starts a drain with removeWhenDone and nothing else.
	Drain(ctx context.Context, id, bearer, server string) (int64, error)
	// RemoveServer removes a server whose drain ended (removeServer; it does not move data).
	RemoveServer(ctx context.Context, id, bearer, server string) (int64, error)
	// SetPassword changes the password of a role (updateRole): the rotation of the operator's own account.
	SetPassword(ctx context.Context, id, bearer, role, password string) error
}

// Remote is everything the controller needs of kingresd.
type Remote interface {
	Kingres
	Observer
}

// short is the first 12 characters of a fingerprint, or "none" when there is none: enough to see
// whether two pins are the same server, little enough for a status.
func short(p string) string {
	if p == "" {
		return "none"
	}
	if len(p) > 12 {
		return p[:12]
	}
	return p
}

// NetworkRule is one rule of initial.networkRules: clients from the network Source may open a TLS connection
// and sign in with a password. It becomes the rule {hostssl, all databases, all users, Source, scram-sha-256}
// of the setup request (the setup refuses any wider shape).
type NetworkRule struct {
	Source      string `json:"source"`
	Description string `json:"description,omitempty"`
}
