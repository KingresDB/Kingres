// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/credstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
)

// Primary is the primary of a group that runs on this server.
type Primary struct {
	// Ref connects the replication session of the backup (the service role, the private socket).
	Ref engine.InstanceRef
	// SystemIdentifier is the system identifier of the instance: the lineage of the group.
	SystemIdentifier string
}

// Instances is what a Worker needs of the server it runs on.
type Instances interface {
	// PrimaryOf returns the primary of the group when it runs here, ErrNoPrimaryHere otherwise.
	PrimaryOf(ctx context.Context, group int) (Primary, error)
}

// StandbyInstances is implemented by an Instances that can also name a ready standby of a group that runs here (design 10.1). Without it a request for a standby gets
// ErrNoStandbyHere.
type StandbyInstances interface {
	StandbyOf(ctx context.Context, group int) (Primary, error)
}

// jobKeep is how long a finished job stays readable.
const jobKeep = time.Hour

type job struct {
	st     RunStatus
	cancel context.CancelFunc
	ended  time.Time
}

// Worker does on one server what the tasks ask of it: the probe of a repository and the backup of the primary that runs here. A backup runs as a job in the
// background of the process (a request that asked for it may end), and the leader follows it with Status.
type Worker struct {
	// Self names the server in the markers of a probe.
	Self string
	// Engine reads and writes the repository.
	Engine engine.Engine
	// Instances finds the primary of a group on this server.
	Instances Instances
	// DataDir is the data directory of kingresd: the directory of a repository must lie below it. InstancesDir holds the data directories of the instances
	// (default <DataDir>/instances): a repository must not lie on their file system.
	DataDir      string
	InstancesDir string
	// WorkDir is where the manifest of a parent is put for an incremental backup (default <DataDir>/backup/work/<key>).
	WorkDir string
	// BG gives the context the jobs run under: it ends when kingresd stops. Nil means the background context.
	BG  func() context.Context
	Log *slog.Logger
	Now func() time.Time

	// Switch does the part of this server in the switch-on and the switch-off of the feature; nil on a server that cannot.
	Switch Switcher

	// Restore runs the steps of the restore of an instance on this server; nil on a server that cannot.
	Restore *restoreinst.Server

	// Sequences reads and raises the sequences of the primary of a group that runs here (the restore of a cluster); Exit schedules the exit of this kingresd after the
	// answer of the call that asked for it (the unit starts it again). Nil on a server that cannot.
	Sequences SequenceHost
	Exit      func()

	// RemoteSwitch asks the server that runs the primary of a group to close its segment; it is what a backup of a standby whose primary is on another server uses.
	RemoteSwitch func(ctx context.Context, server string, req SwitchRequest) error

	mu   sync.Mutex
	jobs map[string]*job
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func (w *Worker) log() *slog.Logger {
	if w.Log != nil {
		return w.Log
	}
	return slog.Default()
}

func (w *Worker) repository(s RepoSpec) engine.Repository {
	dir := w.InstancesDir
	if dir == "" {
		dir = filepath.Join(w.DataDir, "instances")
	}
	return s.Repository(filepath.Clean(w.DataDir), []string{dir})
}

// Probe proves that this server can use the repository (design 8.2).
func (w *Worker) Probe(ctx context.Context, req ProbeRequest) (engine.ProbeResult, error) {
	o := repo.ProbeOptions{Server: w.Self, ClusterID: req.Repo.ClusterID}
	switch {
	case req.Megabytes <= 0:
		o.SkipThroughput = true
	case req.Megabytes > 1024:
		o.ThroughputBytes = 1 << 30
	default:
		o.ThroughputBytes = int64(req.Megabytes) << 20
	}
	res, err := w.Engine.RepositoryProbe(ctx, w.repository(req.Repo), o)
	if errors.Is(err, credstore.ErrMissing) {
		// a server that holds no keys of the repository is not a server that cannot reach it: the probe says which, so that the administrator sets the keys and does not
		// look for a network fault (design 8.5: credentialsMissing)
		res.Server = w.Self
		res.Steps = []repo.ProbeStep{{Name: "credentials", Error: "credentialsMissing: this server holds no keys of the repository; set them again and the task sends them to every server"}}
		return res, nil
	}
	return res, err
}

func (w *Worker) purgeLocked() {
	for k, j := range w.jobs {
		if !j.ended.IsZero() && w.now().Sub(j.ended) > jobKeep {
			delete(w.jobs, k)
		}
	}
}

// Start begins the backup of the primary of the group, or answers the job with this key when there is one. A job that failed is not started again under the same key:
// the leader asks for a new key (the task step reads the failure first).
func (w *Worker) Start(ctx context.Context, req RunRequest) (RunStatus, error) {
	if req.Key == "" {
		return RunStatus{}, errors.New("a backup job needs a key")
	}
	if req.Kind != string(engine.Full) && req.Kind != string(engine.Incremental) {
		return RunStatus{}, fmt.Errorf("the kind of a backup is full or incremental, not %q", req.Kind)
	}
	w.mu.Lock()
	w.purgeLocked()
	if j, ok := w.jobs[req.Key]; ok {
		st := j.st
		w.mu.Unlock()
		return st, nil
	}
	w.mu.Unlock()

	var p Primary
	var err error
	role := "primary"
	if req.Source == "standby" {
		role = "standby"
		si, ok := w.Instances.(StandbyInstances)
		if !ok {
			return RunStatus{}, ErrNoStandbyHere
		}
		p, err = si.StandbyOf(ctx, req.Group)
	} else {
		p, err = w.Instances.PrimaryOf(ctx, req.Group)
	}
	if err != nil {
		return RunStatus{}, err
	}
	lin := engine.Lineage{Repository: w.repository(req.Repo), GroupID: req.Group, SystemIdentifier: p.SystemIdentifier}
	inst := p.Ref
	inst.Role = role
	opts := engine.BackupOpts{Fast: req.Fast, RateLimitBytesPerSec: req.RateLimitBytesPerSec, FallbackToFull: req.FallbackToFull, WorkDir: w.WorkDir}
	if opts.WorkDir == "" {
		opts.WorkDir = filepath.Join(w.DataDir, "backup", "work", req.Key)
	}
	if role == "standby" {
		group, server := req.Group, req.PrimaryServer
		opts.SwitchWAL = func(c context.Context) error { return w.switchPrimary(c, server, group) }
	}
	if req.SwitchWALSeconds > 0 {
		opts.SwitchWALInterval = time.Duration(req.SwitchWALSeconds) * time.Second
	}
	if req.EndSegmentDeadlineSeconds > 0 {
		opts.EndSegmentDeadline = time.Duration(req.EndSegmentDeadlineSeconds) * time.Second
	}

	bg := context.Background()
	if w.BG != nil {
		bg = w.BG()
	}
	jctx, cancel := context.WithCancel(bg)
	j := &job{cancel: cancel, st: RunStatus{Key: req.Key, State: JobRunning, Group: req.Group, SystemIdentifier: p.SystemIdentifier, InstanceID: inst.ID, Role: inst.Role, Phase: "starting"}}
	w.mu.Lock()
	if w.jobs == nil {
		w.jobs = map[string]*job{}
	}
	if old, ok := w.jobs[req.Key]; ok { // two starts raced: the first one wins
		st := old.st
		w.mu.Unlock()
		cancel()
		return st, nil
	}
	w.jobs[req.Key] = j
	first := j.st
	w.mu.Unlock()

	opts.Progress = func(pr engine.Progress) {
		w.mu.Lock()
		j.st.Phase, j.st.Files, j.st.Bytes = pr.Phase, pr.Files, pr.Bytes
		w.mu.Unlock()
	}
	go w.runJob(jctx, cancel, j, inst, lin, req, opts) //nolint:contextcheck // the job outlives the request that started it
	return first, nil
}

func (w *Worker) runJob(ctx context.Context, cancel context.CancelFunc, j *job, inst engine.InstanceRef, lin engine.Lineage, req RunRequest, opts engine.BackupOpts) {
	defer cancel()
	ref, err := w.Engine.Backup(ctx, inst, lin, engine.BackupKind(req.Kind), opts)
	var rec *repo.BackupRecord
	if err == nil {
		var recs []repo.BackupRecord
		if recs, err = w.Engine.List(ctx, lin); err == nil {
			for i := range recs {
				if recs[i].Label == ref.Label {
					rec = &recs[i]
				}
			}
			if rec == nil {
				err = fmt.Errorf("the backup %s is not in the repository after it was taken", ref.Label)
			}
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	j.ended = w.now()
	if err != nil {
		j.st.State, j.st.Error = JobFailed, err.Error()
		var ee *engine.Error
		if errors.As(err, &ee) {
			j.st.Code = ee.Code
		}
		w.log().Warn("a backup failed", "group", req.Group, "key", req.Key, "code", j.st.Code, "error", err)
		return
	}
	j.st.State, j.st.Record, j.st.Phase = JobDone, rec, "done"
}

// Status answers a job; cancel ends one that runs (the child of the backup is killed and what it wrote is left for the sweep).
func (w *Worker) Status(req StatusRequest) RunStatus {
	w.mu.Lock()
	j, ok := w.jobs[req.Key]
	if !ok {
		w.mu.Unlock()
		return RunStatus{Key: req.Key, State: JobUnknown}
	}
	st := j.st
	cancel := j.cancel
	w.mu.Unlock()
	if req.Cancel && st.State == JobRunning {
		cancel()
	}
	return st
}

// HandleCall answers the internal calls of this package. A refusal is an *internalapi.CallError: 400 for a body that is not valid, 409 no_primary_here when the primary
// of the group does not run on this server, 409 backup_failed for any other failure of the call.
func (w *Worker) HandleCall(ctx context.Context, key string, body []byte) (any, error) {
	out, err := w.handle(ctx, key, body)
	if err == nil {
		return out, nil
	}
	var ce *internalapi.CallError
	switch {
	case errors.As(err, &ce):
		return nil, err
	case errors.Is(err, ErrNoPrimaryHere):
		return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "no_primary_here", Message: err.Error()}
	case errors.Is(err, ErrNoStandbyHere):
		return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "no_standby_here", Message: err.Error()}
	}
	w.log().Warn("a backup call failed", "call", key, "error", err)
	return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "backup_failed", Message: err.Error()}
}

var errBadBody = errors.New("the body of the call is not valid")

func (w *Worker) handle(ctx context.Context, key string, body []byte) (any, error) {
	bad := func() error {
		return &internalapi.CallError{Status: http.StatusBadRequest, Code: "bad_request", Message: errBadBody.Error()}
	}
	switch key {
	case CallProbe:
		var req ProbeRequest
		if err := strict(body, &req); err != nil {
			return nil, bad()
		}
		return w.Probe(ctx, req)
	case CallRun:
		var req RunRequest
		if err := strict(body, &req); err != nil {
			return nil, bad()
		}
		return w.Start(ctx, req)
	case CallStatus:
		var req StatusRequest
		if err := strict(body, &req); err != nil {
			return nil, bad()
		}
		return w.Status(req), nil
	case CallSwitch:
		var req SwitchRequest
		if err := strict(body, &req); err != nil {
			return nil, bad()
		}
		if err := w.switchLocal(ctx, req.Group); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	case CallEnableCheck, CallEnable, CallDisable:
		return w.handleSwitch(ctx, key, body)
	case CallStatePut:
		return w.handleStatePut(ctx, body)
	case CallCredentialsPut, CallCredentialsGeneration:
		return w.handleCredentials(key, body)
	case CallRestoreFence, CallRestoreStep:
		return w.handleRestore(ctx, key, body)
	case CallRestoreSequences, CallRestoreExit:
		return w.handleRestoreCluster(ctx, key, body)
	case CallControl:
		var req ControlRequest
		if err := strict(body, &req); err != nil {
			return nil, bad()
		}
		return w.Control(ctx, req)
	}
	return nil, fmt.Errorf("unknown backup call %q", key)
}

func strict(body []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// switchPrimary closes the segment that the primary of a group writes: on this server when the primary runs here, otherwise through the server that runs it.
func (w *Worker) switchPrimary(ctx context.Context, server string, group int) error {
	if server == "" || server == w.Self {
		return w.switchLocal(ctx, group)
	}
	if w.RemoteSwitch == nil {
		return errors.New("this server has no connection to " + server)
	}
	return w.RemoteSwitch(ctx, server, SwitchRequest{Group: group})
}

// switchLocal is pg_switch_wal on the primary of the group that runs here.
func (w *Worker) switchLocal(ctx context.Context, group int) error {
	p, err := w.Instances.PrimaryOf(ctx, group)
	if err != nil {
		return err
	}
	inst := p.Ref
	inst.Role = "primary"
	return w.Engine.SwitchWAL(ctx, inst)
}
