// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/githubrel"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

type upTopo struct{ version string }

func (t upTopo) Servers(context.Context) ([]upgradesvc.ServerInfo, error) {
	var out []upgradesvc.ServerInfo
	for _, id := range []string{"10.0.0.1", "10.0.0.2"} {
		out = append(out, upgradesvc.ServerInfo{ID: id, Version: t.version, Platform: "deb-amd64", HelperPresent: true, HelperVersion: "0.2.0"})
	}
	return out, nil
}
func (upTopo) Major(context.Context) (int, error) { return 18, nil }

type upTasks struct {
	e     *env
	tasks map[int64]task.Task
	next  int64
	open  *task.Task
}

func (u *upTasks) put(t task.Task) {
	u.tasks[t.ID] = t
	list := u.e.mem.TaskList[:0]
	for _, x := range u.e.mem.TaskList {
		if x.ID != t.ID {
			list = append(list, x)
		}
	}
	u.e.mem.TaskList = append(list, taskToAPI(t))
}

func (u *upTasks) Start(_ context.Context, kind, st, sid string, in any, actor string) (task.Task, error) {
	u.next++
	t := task.Task{ID: u.next, Kind: kind, State: task.Pending, SubjectType: st, SubjectID: sid, CreatedBy: actor, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	u.put(t)
	return t, nil
}
func (u *upTasks) Get(_ context.Context, id int64) (task.Task, error) {
	if t, ok := u.tasks[id]; ok {
		return t, nil
	}
	return task.Task{}, task.ErrNotFound
}
func (u *upTasks) Resume(_ context.Context, id int64) error {
	t := u.tasks[id]
	t.State = task.Pending
	u.put(t)
	return nil
}
func (u *upTasks) Cancel(_ context.Context, id int64) error {
	t := u.tasks[id]
	t.State = task.Failed
	u.put(t)
	return nil
}
func (u *upTasks) Unfinished(context.Context, string) (*task.Task, error) { return u.open, nil }

type upPlanner struct {
	blocked bool
}

func (p upPlanner) Preflight(context.Context, string, string) (upgradesvc.Preflight, error) {
	st := "ok"
	if p.blocked {
		st = "blocked"
	}
	pause := 12
	return upgradesvc.Preflight{Checks: []upgradesvc.Check{{ID: "P1", Name: "Servers", Status: st, Reason: "reason"}}, Groups: []upgradesvc.GroupPause{{GroupID: 0, ExpectedPauseSeconds: &pause, SynchronousStandby: true}},
		VisibilityDatabases: []string{}}, nil
}
func (upPlanner) BuildInput(_ context.Context, req upgradesvc.StartRequest) (clusterupgrade.Input, error) {
	return clusterupgrade.Input{Version: req.Version, Servers: []clusterupgrade.Server{{ID: "10.0.0.1", Platform: "deb-amd64", Files: []string{"f"}}}, SysdbVersion: 1}, nil
}
func (upPlanner) FetchInput(_ context.Context, v string) (clusterupgrade.FetchInput, error) {
	return clusterupgrade.FetchInput{Version: v, Major: 18, Servers: []clusterupgrade.Server{{ID: "10.0.0.1", Platform: "deb-amd64"}}}, nil
}

type upSource struct{ fail error }

func (s upSource) List(context.Context, int, string, string) ([]githubrel.Release, string, bool, error) {
	if s.fail != nil {
		return nil, "", false, s.fail
	}
	return []githubrel.Release{{Tag: "kingres-0.3.0-pg18", Version: "0.3.0", Major: 18, Notes: "<b>notes</b>", PublishedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}}, `"e"`, false, nil
}

type upKeys struct{ fail error }

func (k upKeys) Add(context.Context, string, []byte) error                         { return k.fail }
func (k upKeys) Retire(context.Context, string, []byte) error                      { return k.fail }
func (k upKeys) States(context.Context) (map[string][]upgradesvc.KeyServer, error) { return nil, nil }

func upgradeEnv(t *testing.T, version string) (*env, *upgradesvc.Service, *upTasks, *upgradesvc.MemRepo) {
	var svc *upgradesvc.Service
	tasks := &upTasks{tasks: map[int64]task.Task{}}
	repo := upgradesvc.NewMemRepo()
	dir := t.TempDir()
	svc = &upgradesvc.Service{Repo: repo, Topo: upTopo{version}, Tasks: tasks, Source: upSource{}, Keys: upKeys{}, Planner: upPlanner{},
		Uploads: &upgradesvc.Uploads{Root: dir + "/uploads"}, Store: &upgradestore.Store{Root: dir + "/store"}}
	svc.WireUploads()
	e := newEnv(t, func(d *Deps) { d.Upgrade = svc })
	e.initialize()
	tasks.e = e
	return e, svc, tasks, repo
}

func TestUpgradeOperationsMatchTheContractAndTheRoles(t *testing.T) {
	e, _, tasks, repo := upgradeEnv(t, "0.2.0")
	chk := newSchemaChecker(t)
	ro, ops, admin := e.token(auth.RoleReadonly), e.token(auth.RoleOps), e.token(auth.RoleAdmin)
	// a run that exists, for the control operations
	run := task.Task{ID: 50, Kind: clusterupgrade.Kind, State: task.Running, SubjectType: "cluster", SubjectID: "upgrade", CreatedBy: "admin", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	tasks.put(run)
	// a release must be known before it can be fetched or checked
	e.do(req{method: "POST", path: "/api/v1/upgrade/check", bearer: admin})

	type call struct {
		op, method, path string
		body             any
		bearer           string
		want             string
		code             int
		read             bool
	}
	for _, c := range []call{
		{"getUpgradeStatus", "GET", "/api/v1/upgrade", nil, ro, "200", 200, true},
		{"getUpgradeSettings", "GET", "/api/v1/upgrade/settings", nil, ro, "200", 200, true},
		{"updateUpgradeSettings", "PUT", "/api/v1/upgrade/settings", map[string]any{"checkEnabled": true, "checkIntervalSeconds": 7200, "fetchEnabled": false}, admin, "200", 200, false},
		{"checkUpgrade", "POST", "/api/v1/upgrade/check", nil, admin, "200", 200, false},
		{"listUpgradeReleases", "GET", "/api/v1/upgrade/releases", nil, ro, "200", 200, true},
		{"fetchUpgradeRelease", "POST", "/api/v1/upgrade/releases/0.3.0/fetch", nil, admin, "202", 202, false},
		{"getUpgradePreflight", "POST", "/api/v1/upgrade/preflight", map[string]any{"version": "0.3.0"}, admin, "200", 200, false},
		{"pauseUpgrade", "POST", "/api/v1/upgrade/runs/50/pause", nil, admin, "200", 200, false},
		{"listUpgradeKeys", "GET", "/api/v1/upgrade/keys", nil, ro, "200", 200, true},
		{"declareUpgradeConsistent", "POST", "/api/v1/upgrade/state/clear", nil, admin, "200", 200, false},
	} {
		w := e.do(req{method: c.method, path: c.path, body: c.body, bearer: c.bearer})
		if w.Code != c.code {
			t.Fatalf("%s: %d %s", c.op, w.Code, w.Body.String())
		}
		if c.want == "202" {
			// the contract shows an accepted task by a shared response without an inline schema
		} else if err := chk.validateResponse(c.op, c.want, w.Body.Bytes()); err != nil {
			t.Errorf("%s does not match the contract: %v\n%s", c.op, err, w.Body.String())
		}
		if !c.read && !forwardsToLeader(operationOf(t, c.op)) {
			t.Errorf("%s is not run by the leader", c.op)
		}
		if !c.read {
			// ops may read and nothing more; a read-only user changes nothing
			wantProblem(t, e.do(req{method: c.method, path: c.path, body: c.body, bearer: ro}), 403, "forbidden")
			wantProblem(t, e.do(req{method: c.method, path: c.path, body: c.body, bearer: ops}), 403, "forbidden")
		}
	}
	if st, _, _ := repo.State(context.Background()); st != "none" {
		t.Errorf("state %s", st)
	}
	// the request to pause reached the repository, and a resume of a run that is not paused is refused
	if p, _ := repo.PausePending(context.Background()); !p {
		t.Error("the request to pause was not recorded")
	}
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/runs/50/resume", bearer: admin}), 409, "operation_in_progress")
	paused := run
	paused.State = task.Paused
	tasks.put(paused)
	w := e.do(req{method: "POST", path: "/api/v1/upgrade/runs/50/resume", bearer: admin})
	if w.Code != 200 {
		t.Fatalf("resume: %d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("resumeUpgrade", "200", w.Body.Bytes()); err != nil {
		t.Errorf("resumeUpgrade: %v", err)
	}
	if p, _ := repo.PausePending(context.Background()); p {
		t.Error("a resume left the request to pause")
	}
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/runs/99/pause", bearer: admin}), 404, "not_found")
}

func TestStartingAnUpgrade(t *testing.T) {
	e, svc, tasks, repo := upgradeEnv(t, "0.2.0")
	admin := e.token(auth.RoleAdmin)
	e.do(req{method: "POST", path: "/api/v1/upgrade/check", bearer: admin})
	good := map[string]any{"version": "0.3.0", "confirm": "0.3.0", "confirmBackup": true, "acceptOutageGroups": []int{}, "acceptVisibilityGap": false}
	start := func(m map[string]any) *httptest.ResponseRecorder {
		return e.do(req{method: "POST", path: "/api/v1/upgrade/runs", body: m, bearer: admin})
	}
	// the body: the version typed again and the backup confirmed, nothing else
	wantProblem(t, start(map[string]any{"version": "0.3.0", "confirm": "0.4.0", "confirmBackup": true}), 400, "validation_failed")
	wantProblem(t, start(map[string]any{"version": "0.3.0", "confirm": "0.3.0", "confirmBackup": false}), 400, "validation_failed")
	wantProblem(t, start(map[string]any{"version": "latest", "confirm": "latest", "confirmBackup": true}), 400, "validation_failed")
	wantProblem(t, start(map[string]any{"version": "0.3.0", "confirm": "0.3.0", "confirmBackup": true, "extra": 1}), 400, "validation_failed")
	// a release that is not known
	wantProblem(t, start(map[string]any{"version": "0.9.0", "confirm": "0.9.0", "confirmBackup": true}), 404, "not_found")
	// a blocked check
	svc.Planner = upPlanner{blocked: true}
	m := wantProblem(t, start(good), 409, "upgrade_blocked")
	if !strings.Contains(fmt.Sprint(m["detail"]), "P1: reason") {
		t.Errorf("%v", m["detail"])
	}
	svc.Planner = upPlanner{}
	// a mixed cluster of another target
	if err := repo.SetMixed(context.Background(), "0.2.5"); err != nil {
		t.Fatal(err)
	}
	wantProblem(t, start(good), 409, "cluster_upgrade_in_progress")
	if err := repo.ClearState(context.Background()); err != nil {
		t.Fatal(err)
	}
	// an unfinished run
	open := task.Task{ID: 7, Kind: clusterupgrade.Kind, State: task.Paused}
	tasks.open = &open
	wantProblem(t, start(good), 409, "upgrade_in_progress")
	tasks.open = nil
	w := start(good)
	if w.Code != 202 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Location") == "" {
		t.Error("no Location")
	}
	// the cancel: the version typed again; another kind of task is not an upgrade run
	id := int(decode(t, w)["id"].(float64))
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/runs/" + strconv.Itoa(id) + "/cancel", body: map[string]any{"confirm": "0.4.0"}, bearer: admin}), 400, "validation_failed")
	// the input of the fake planner names version 0.3.0
	tasks.tasks[int64(id)] = task.Task{ID: int64(id), Kind: clusterupgrade.Kind, State: task.Running, Input: []byte(`{"version":"0.3.0"}`)}
	w = e.do(req{method: "POST", path: "/api/v1/upgrade/runs/" + strconv.Itoa(id) + "/cancel", body: map[string]any{"confirm": "0.3.0"}, bearer: admin})
	if w.Code != 200 {
		t.Fatalf("cancel: %d %s", w.Code, w.Body.String())
	}
	other := task.Task{ID: 60, Kind: "rebalance", State: task.Running}
	tasks.put(other)
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/runs/60/pause", bearer: admin}), 404, "not_found")
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/runs/" + strconv.Itoa(id) + "/cancel", body: map[string]any{}, bearer: admin}), 400, "validation_failed")
}

func TestCheckingForReleasesAndTheSettings(t *testing.T) {
	e, svc, _, _ := upgradeEnv(t, "0.2.0")
	admin := e.token(auth.RoleAdmin)
	wantProblem(t, e.do(req{method: "PUT", path: "/api/v1/upgrade/settings", body: map[string]any{"checkEnabled": true, "checkIntervalSeconds": 100, "fetchEnabled": false}, bearer: admin}), 400, "validation_failed")
	wantProblem(t, e.do(req{method: "PUT", path: "/api/v1/upgrade/settings", body: map[string]any{"checkEnabled": true}, bearer: admin}), 400, "validation_failed")
	svc.Source = upSource{fail: errors.New("dial tcp: no route")}
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/check", bearer: admin}), 409, "upgrade_check_unavailable")
	svc.Source = upSource{}
	w := e.do(req{method: "POST", path: "/api/v1/upgrade/check", bearer: admin})
	m := decode(t, w)
	items := m["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["version"] != "0.3.0" || items[0].(map[string]any)["notes"] != "<b>notes</b>" {
		t.Errorf("%v", m)
	}
	// the status offers it as available
	st := decode(t, e.do(req{method: "GET", path: "/api/v1/upgrade", bearer: e.token(auth.RoleReadonly)}))
	if st["state"] != "none" || st["available"].(map[string]any)["version"] != "0.3.0" || len(st["servers"].([]any)) != 2 {
		t.Errorf("%v", st)
	}
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/releases/9.9.9/fetch", bearer: admin}), 404, "not_found")
}

func TestClearingTheMixedState(t *testing.T) {
	e, svc, _, repo := upgradeEnv(t, "0.2.0")
	admin := e.token(auth.RoleAdmin)
	if err := repo.SetMixed(context.Background(), "0.3.0"); err != nil {
		t.Fatal(err)
	}
	// the servers run 0.2.0: the state is not cleared, and the answer names them
	m := wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/state/clear", bearer: admin}), 409, "upgrade_not_consistent")
	if !strings.Contains(fmt.Sprint(m["detail"]), "10.0.0.1") {
		t.Errorf("%v", m["detail"])
	}
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/state/clear", body: map[string]any{"force": true}, bearer: admin}), 400, "validation_failed")
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/state/clear", body: map[string]any{"force": true, "confirm": "0.3.0", "servers": []string{"10.0.0.1"}}, bearer: admin}), 409, "upgrade_not_consistent")
	svc.Topo = upTopo{version: ""} // now neither server answers: both may be left out
	w := e.do(req{method: "POST", path: "/api/v1/upgrade/state/clear", body: map[string]any{"force": true, "confirm": "0.3.0", "servers": []string{"10.0.0.1", "10.0.0.2"}}, bearer: admin})
	if w.Code != 200 || decode(t, w)["state"] != "none" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestTheKeysOfTheUpgrade(t *testing.T) {
	e, svc, _, _ := upgradeEnv(t, "0.2.0")
	chk := newSchemaChecker(t)
	admin := e.token(auth.RoleAdmin)
	pub, _, _ := ed25519.GenerateKey(nil)
	k := upgradestore.Key{Public: pub}
	id := sha256.Sum256(append([]byte(upgradestore.KeyName+"\n\x01"), pub...))
	ks := upgradestore.KeyName + "+" + hex.EncodeToString(id[:4]) + "+" + base64.StdEncoding.EncodeToString(append([]byte{1}, pub...))
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/keys", body: map[string]any{"key": "nonsense"}, bearer: admin}), 400, "validation_failed")
	w := e.do(req{method: "POST", path: "/api/v1/upgrade/keys", body: map[string]any{"key": ks}, bearer: admin})
	if w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if m := decode(t, w); m["state"] != "pending" || m["endorsed"] != false || m["fingerprint"] != k.Fingerprint() {
		t.Errorf("a key without an endorsement is pending: %v", m)
	}
	if err := chk.validateResponse("addUpgradeKey", "201", w.Body.Bytes()); err != nil {
		t.Error(err)
	}
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/keys", body: map[string]any{"key": ks}, bearer: admin}), 409, "conflict")
	fp := k.Fingerprint()
	// a retirement needs the statement, and the helpers must accept it
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/keys/" + fp + "/retire", body: map[string]any{"statement": ""}, bearer: admin}), 422, "statement_invalid")
	svc.Keys = upKeys{fail: errors.New("E_STATEMENT")}
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/keys/" + fp + "/retire", body: map[string]any{"statement": "text"}, bearer: admin}), 422, "statement_invalid")
	svc.Keys = upKeys{}
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/keys/" + strings.Repeat("a", 64) + "/retire", body: map[string]any{"statement": "text"}, bearer: admin}), 404, "not_found")
	w = e.do(req{method: "POST", path: "/api/v1/upgrade/keys/" + fp + "/retire", body: map[string]any{"statement": "text"}, bearer: admin})
	if w.Code != 200 || decode(t, w)["state"] != "retired" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	// a key that was retired is not added again
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/keys", body: map[string]any{"key": ks}, bearer: admin}), 409, "key_withdrawn")
	// an endorsement that no helper accepts
	svc.Keys = upKeys{fail: errors.New("E_KEY_NOT_ENDORSED")}
	pub2, _, _ := ed25519.GenerateKey(nil)
	id2 := sha256.Sum256(append([]byte(upgradestore.KeyName+"\n\x01"), pub2...))
	ks2 := upgradestore.KeyName + "+" + hex.EncodeToString(id2[:4]) + "+" + base64.StdEncoding.EncodeToString(append([]byte{1}, pub2...))
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/keys", body: map[string]any{"key": ks2, "endorsement": "x"}, bearer: admin}), 422, "statement_invalid")
	svc.Keys = upKeys{}
	w = e.do(req{method: "POST", path: "/api/v1/upgrade/keys", body: map[string]any{"key": ks2, "endorsement": "x"}, bearer: admin})
	if m := decode(t, w); w.Code != 201 || m["state"] != "trusted" || m["endorsed"] != true {
		t.Errorf("%d %v", w.Code, m)
	}
}

// signNoteFor signs the sums as the release tool does, with the key.
func signNoteFor(text []byte, priv ed25519.PrivateKey) []byte {
	pub := priv.Public().(ed25519.PublicKey)
	id := sha256.Sum256(append([]byte(upgradestore.KeyName+"\n\x01"), pub...))
	line := append(append([]byte{}, id[:4]...), ed25519.Sign(priv, text)...)
	return append(append(append([]byte{}, text...), '\n'), []byte("— "+upgradestore.KeyName+" "+base64.StdEncoding.EncodeToString(line)+"\n")...)
}

func TestTheUploadOfAReleaseInOrder(t *testing.T) {
	e, svc, _, repo := upgradeEnv(t, "0.2.0")
	chk := newSchemaChecker(t)
	admin := e.token(auth.RoleAdmin)
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
	pub := priv.Public().(ed25519.PublicKey)
	idh := sha256.Sum256(append([]byte(upgradestore.KeyName+"\n\x01"), pub...))
	ks := upgradestore.KeyName + "+" + hex.EncodeToString(idh[:4]) + "+" + base64.StdEncoding.EncodeToString(append([]byte{1}, pub...))
	pk, err := upgradestore.ParseKeyString(ks)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.PutKey(context.Background(), upgradesvc.KeyRec{Fingerprint: pk.Fingerprint(), KeyString: ks, State: "trusted", Endorsed: true, AddedBy: "t"}); err != nil {
		t.Fatal(err)
	}
	deb := "kingres_0.3.0+pg18-1_amd64.deb"
	pkg := bytes.Repeat([]byte("p"), 70000) // two chunks: 65536 and the rest
	manifest := []byte(`{"format":1,"version":"0.3.0","min_from":"0.2.0","sysdb_version":61,"internal_version":"1","packages":{"pg18":{"deb-amd64":{"main":"` + deb + `"}}},` +
		`"extensions":{"kingres_shard":{"default_version":"0.10","updates_from":"0.1"}},"routing_settings":[],"preload_changes":false,` +
		`"conffile_changes":{"removed":[],"renamed":{},"new_mandatory":[]},"notes_url":"https://example.org/n"}` + "\n")
	h := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	sums := []byte(h(manifest) + "  kingres-upgrade-0.3.0.json\n" + h(pkg) + "  " + deb + "\n")
	note := signNoteFor(sums, priv)

	create := func(name string, size int, sum string) *httptest.ResponseRecorder {
		body := map[string]any{"fileName": name, "sizeBytes": size}
		if sum != "" {
			body["sha256"] = sum
		}
		return e.do(req{method: "POST", path: "/api/v1/upgrade/uploads", body: body, bearer: admin})
	}
	chunk := func(id string, off int64, b []byte) *httptest.ResponseRecorder {
		return e.do(req{method: "PATCH", path: "/api/v1/upgrade/uploads/" + id, body: b, bearer: admin, header: map[string]string{"Upload-Offset": strconv.FormatInt(off, 10), "Content-Type": "application/octet-stream"}})
	}
	// the package first: the order rule
	wantProblem(t, create(deb, len(pkg), ""), 409, "upgrade_upload_order")
	// names that are not files of a release
	wantProblem(t, create("../x", 5, ""), 400, "validation_failed")
	wantProblem(t, create("notes.txt", 5, ""), 400, "validation_failed")
	wantProblem(t, create(upgradesvc.SumsName, 0, ""), 400, "validation_failed")
	// the sums
	w := create(upgradesvc.SumsName, len(sums), h(sums))
	if w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("createUpgradeUpload", "201", w.Body.Bytes()); err != nil {
		t.Error(err)
	}
	if w.Header().Get("Location") == "" {
		t.Error("no Location")
	}
	sid := decode(t, w)["uploadId"].(string)
	wantProblem(t, create(upgradesvc.SumsName, 5, ""), 409, "conflict")
	if w := chunk(sid, 5, sums); w.Code != 409 || w.Header().Get("Upload-Offset") != "0" {
		t.Errorf("a chunk at another offset: %d %v", w.Code, w.Header())
	}
	if w := chunk(sid, 0, sums); w.Code != 204 || w.Header().Get("Upload-Offset") != strconv.Itoa(len(sums)) {
		t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body.String())
	}
	if err := chk.validateResponse("getUpgradeUpload", "200", e.do(req{method: "GET", path: "/api/v1/upgrade/uploads/" + sid, bearer: admin}).Body.Bytes()); err != nil {
		t.Error(err)
	}
	// still not in order: the note is missing
	wantProblem(t, create(deb, len(pkg), ""), 409, "upgrade_upload_order")
	// a note that no trusted key signed is refused and deleted
	bad := signNoteFor(sums, ed25519.NewKeyFromSeed(bytes.Repeat([]byte{8}, ed25519.SeedSize)))
	nid := decode(t, create(upgradesvc.NoteName, len(bad), ""))["uploadId"].(string)
	wantProblem(t, chunk(nid, 0, bad), 422, "upload_checksum_mismatch")
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/upgrade/uploads/" + nid, bearer: admin}), 404, "not_found")
	nid = decode(t, create(upgradesvc.NoteName, len(note), ""))["uploadId"].(string)
	if w := chunk(nid, 0, note); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	// a file that the sums do not list
	wantProblem(t, create("kingres-jit_0.3.0+pg18-1_amd64.deb", 10, ""), 400, "validation_failed")
	// the package in two chunks: the first is not the last and is a multiple of 65536; one that is not is refused
	pid := decode(t, create(deb, len(pkg), ""))["uploadId"].(string)
	wantProblem(t, chunk(pid, 0, pkg[:1000]), 400, "validation_failed")
	if w := chunk(pid, 0, pkg[:65536]); w.Code != 204 || w.Header().Get("Upload-Offset") != "65536" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	wantProblem(t, chunk(pid, 65536, bytes.Repeat([]byte("x"), 70000-65536)), 422, "upload_checksum_mismatch") // the bytes are not the listed ones
	// again with the right bytes
	pid = decode(t, create(deb, len(pkg), ""))["uploadId"].(string)
	chunk(pid, 0, pkg[:65536])
	if w := chunk(pid, 65536, pkg[65536:]); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if got, _ := svc.Store.List("0.3.0", 18); strings.Join(got, ",") != "kingres-SHA256SUMS,kingres-SHA256SUMS.note,"+deb {
		t.Errorf("the store holds %v", got)
	}
	// the manifest completes the release: it is stored and verified
	mid := decode(t, create("kingres-upgrade-0.3.0.json", len(manifest), ""))["uploadId"].(string)
	if w := chunk(mid, 0, manifest); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	rels := decode(t, e.do(req{method: "GET", path: "/api/v1/upgrade/releases", bearer: admin}))["items"].([]any)
	if len(rels) != 1 || rels[0].(map[string]any)["source"] != "upload" || rels[0].(map[string]any)["verified"] != true || rels[0].(map[string]any)["stored"] != true || rels[0].(map[string]any)["signedBy"] != pk.Fingerprint() {
		t.Errorf("%v", rels)
	}
	// delete, and a missing upload
	did := decode(t, create(upgradesvc.SumsName+".note", 0, ""))
	_ = did
	if w := e.do(req{method: "DELETE", path: "/api/v1/upgrade/uploads/" + pid, bearer: admin}); w.Code != 204 {
		t.Errorf("delete: %d %s", w.Code, w.Body.String())
	}
	wantProblem(t, e.do(req{method: "DELETE", path: "/api/v1/upgrade/uploads/" + pid, bearer: admin}), 404, "not_found")
	wantProblem(t, e.do(req{method: "PATCH", path: "/api/v1/upgrade/uploads/" + pid, body: []byte("x"), bearer: admin, header: map[string]string{"Upload-Offset": "0", "Content-Type": "application/octet-stream"}}), 404, "not_found")
	wantProblem(t, chunk(sid, -1, sums), 400, "validation_failed")
	// the roles
	ro := e.token(auth.RoleReadonly)
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/upgrade/uploads/" + sid, bearer: ro}), 403, "forbidden")
}

func TestWithoutTheServiceTheUpgradeAnswersUnsupported(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/upgrade", bearer: e.token(auth.RoleReadonly)}), 422, "unsupported_operation")
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/upgrade/check", bearer: e.token(auth.RoleAdmin)}), 422, "unsupported_operation")
}

var _ = binary.BigEndian

// M1 of the review: a task that cannot be read is not cancelled by cancelTask (the refusal of an upgrade run must not depend on a read that happened to work).
func TestCancelTaskFailsClosedWhenTheTaskCannotBeRead(t *testing.T) {
	e, eng := cancelEnv(t, task.NewMemStore(), nil)
	ctx := context.Background()
	tk, err := eng.Submit(ctx, "test.cancel", task.Subject{Type: "x", ID: "1"}, nil, "u")
	if err != nil {
		t.Fatal(err)
	}
	// the engine knows the task, the read store does not: 404, and the task is not cancelled
	if code, out := e.cancelRequest(tk.ID); code != 404 || out["code"] != "not_found" {
		t.Fatalf("%d %v", code, out)
	}
	if got, _ := eng.Get(ctx, tk.ID); got.State != task.Pending || got.CancelRequested {
		t.Errorf("the task was touched: %+v", got)
	}
	// an upgrade run the read store knows is refused whatever the engine says
	e.mem.TaskList = append(e.mem.TaskList, api.Task{ID: tk.ID, Kind: "cluster.upgrade", State: "running"})
	if code, out := e.cancelRequest(tk.ID); code != 422 || out["code"] != "use_cancel_upgrade" {
		t.Fatalf("%d %v", code, out)
	}
}

// P9 and P13: the start must accept the outage of a group without a synchronous standby and the gap of atomic visibility; naming them is the acceptance.
func TestTheStartMustAcceptTheOutageAndTheGap(t *testing.T) {
	e, svc, _, _ := upgradeEnv(t, "0.2.0")
	admin := e.token(auth.RoleAdmin)
	e.do(req{method: "POST", path: "/api/v1/upgrade/check", bearer: admin})
	svc.Planner = acceptPlanner{}
	body := func(groups []int, gap bool) map[string]any {
		return map[string]any{"version": "0.3.0", "confirm": "0.3.0", "confirmBackup": true, "acceptOutageGroups": groups, "acceptVisibilityGap": gap}
	}
	start := func(m map[string]any) *httptest.ResponseRecorder {
		return e.do(req{method: "POST", path: "/api/v1/upgrade/runs", body: m, bearer: admin})
	}
	if m := wantProblem(t, start(body([]int{}, true)), 409, "upgrade_blocked"); !strings.Contains(fmt.Sprint(m["detail"]), "acceptOutageGroups") {
		t.Errorf("%v", m["detail"])
	}
	if m := wantProblem(t, start(body([]int{2}, false)), 409, "upgrade_blocked"); !strings.Contains(fmt.Sprint(m["detail"]), "acceptVisibilityGap") {
		t.Errorf("%v", m["detail"])
	}
	wantProblem(t, start(body([]int{3}, true)), 409, "upgrade_blocked")
	if w := start(body([]int{2}, true)); w.Code != 202 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

type acceptPlanner struct{ upPlanner }

func (acceptPlanner) Preflight(context.Context, string, string) (upgradesvc.Preflight, error) {
	return upgradesvc.Preflight{Checks: []upgradesvc.Check{{ID: "P1", Status: "ok", Reason: "r"}}, Groups: []upgradesvc.GroupPause{{GroupID: 0, SynchronousStandby: true}, {GroupID: 2}},
		VisibilityDatabases: []string{"ledgerdb"}}, nil
}

// The checksums of a release of 0.5.0 are several signed parts (a signed note holds 32 lines): the parts go first, each with its note, the package and the manifest after them; a part
// that lists a file another part lists is refused and deleted, and the store ends with the parts and no single kingres-SHA256SUMS.
func TestTheUploadOfAReleaseSignedInParts(t *testing.T) {
	e, svc, _, repo := upgradeEnv(t, "0.2.0")
	admin := e.token(auth.RoleAdmin)
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
	pub := priv.Public().(ed25519.PublicKey)
	idh := sha256.Sum256(append([]byte(upgradestore.KeyName+"\n\x01"), pub...))
	ks := upgradestore.KeyName + "+" + hex.EncodeToString(idh[:4]) + "+" + base64.StdEncoding.EncodeToString(append([]byte{1}, pub...))
	pk, err := upgradestore.ParseKeyString(ks)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.PutKey(context.Background(), upgradesvc.KeyRec{Fingerprint: pk.Fingerprint(), KeyString: ks, State: "trusted", Endorsed: true, AddedBy: "t"}); err != nil {
		t.Fatal(err)
	}
	deb := "kingres_0.3.0+pg18-1_amd64.deb"
	pkg := bytes.Repeat([]byte("p"), 1000)
	manifest := []byte(`{"format":1,"version":"0.3.0","min_from":"0.2.0","sysdb_version":61,"internal_version":"1","packages":{"pg18":{"deb-amd64":{"main":"` + deb + `"}}},` +
		`"extensions":{"kingres_shard":{"default_version":"0.10","updates_from":"0.1"}},"routing_settings":[],"preload_changes":false,` +
		`"conffile_changes":{"removed":[],"renamed":{},"new_mandatory":[]},"notes_url":"https://example.org/n"}` + "\n")
	h := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	debPart, manPart := []byte(h(pkg)+"  "+deb+"\n"), []byte(h(manifest)+"  kingres-upgrade-0.3.0.json\n")
	create := func(name string, size int) *httptest.ResponseRecorder {
		return e.do(req{method: "POST", path: "/api/v1/upgrade/uploads", body: map[string]any{"fileName": name, "sizeBytes": size}, bearer: admin})
	}
	send := func(name string, b []byte) *httptest.ResponseRecorder {
		w := create(name, len(b))
		if w.Code != 201 {
			return w
		}
		return e.do(req{method: "PATCH", path: "/api/v1/upgrade/uploads/" + decode(t, w)["uploadId"].(string), body: b, bearer: admin, header: map[string]string{"Upload-Offset": "0", "Content-Type": "application/octet-stream"}})
	}
	wantProblem(t, create(deb, len(pkg)), 409, "upgrade_upload_order")
	for _, p := range []struct {
		name string
		text []byte
	}{{"kingres-SHA256SUMS-pg18-deb", debPart}, {"kingres-SHA256SUMS-manifest", manPart}} {
		if w := send(p.name, p.text); w.Code != 204 {
			t.Fatalf("%s: %d %s", p.name, w.Code, w.Body.String())
		}
		if w := send(p.name+".note", signNoteFor(p.text, priv)); w.Code != 204 {
			t.Fatalf("%s.note: %d %s", p.name, w.Code, w.Body.String())
		}
	}
	// a part of another key and a part that lists a file twice are refused
	bad := send("kingres-SHA256SUMS-pg19-deb", debPart)
	if bad.Code != 204 {
		t.Fatalf("%d %s", bad.Code, bad.Body.String())
	}
	wantProblem(t, send("kingres-SHA256SUMS-pg19-deb.note", signNoteFor(debPart, priv)), 422, "upload_checksum_mismatch")
	rpmPart := []byte(h([]byte("r")) + "  kingres-pg18-0.3.0-1.el9.x86_64.rpm\n")
	if w := send("kingres-SHA256SUMS-pg18-rpm", rpmPart); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	wantProblem(t, send("kingres-SHA256SUMS-pg18-rpm.note", signNoteFor(rpmPart, ed25519.NewKeyFromSeed(bytes.Repeat([]byte{8}, ed25519.SeedSize)))), 422, "upload_checksum_mismatch")
	if w := send(deb, pkg); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if w := send("kingres-upgrade-0.3.0.json", manifest); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	got, _ := svc.Store.List("0.3.0", 18)
	if strings.Join(got, ",") != "kingres-SHA256SUMS-manifest,kingres-SHA256SUMS-manifest.note,kingres-SHA256SUMS-pg18-deb,kingres-SHA256SUMS-pg18-deb.note,kingres-upgrade-0.3.0.json,"+deb { // the store lists in byte order: the hyphen sorts before the underscore
		t.Errorf("the store holds %v", got)
	}
	rels := decode(t, e.do(req{method: "GET", path: "/api/v1/upgrade/releases", bearer: admin}))["items"].([]any)
	if len(rels) != 1 || rels[0].(map[string]any)["verified"] != true || rels[0].(map[string]any)["signedBy"] != pk.Fingerprint() {
		t.Errorf("%v", rels)
	}
}
