// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The preload list of every INSTANCE (standby/preload race, part ii of the fix). The preload task, the state page and the alert used to read the primary instance
// of each server only; a standby that was copied while the list changed kept the old list and nobody saw it. Here every server reports each of its instances
// (the internal call POST /preload/instances), the standby records of the system database name the copies that have not begun on their server, and the
// read back of the task, the state and the alert are made from that one view.

// PreloadInstance is what one server says of one of its instances.
type PreloadInstance struct {
	// ID is the directory id of the instance on its server, Port its port (0: not chosen yet, the copy has not got that far).
	ID    int    `json:"id"`
	Port  int    `json:"port"`
	Role  string `json:"role"`
	Group int    `json:"group"`
	// Running says that the postmaster runs; Copying that the instance is a copy that is not complete (no data directory, no managed configuration yet, or the
	// mark of an unfinished copy).
	Running bool `json:"running"`
	Copying bool `json:"copying"`
	// HasConfig says that the instance has its managed configuration; Configured is the list in it (what the next start loads).
	HasConfig  bool     `json:"hasConfig"`
	Configured []string `json:"configured"`
	// LoadedKnown says that Loaded (shared_preload_libraries as the instance runs it) could be read.
	LoadedKnown bool     `json:"loadedKnown"`
	Loaded      []string `json:"loaded"`
	// Held says why a preload change must not start or restart this instance: "operator" (an operator stopped it on purpose) or "service" (the service of its
	// server is being stopped). Empty: it may be restarted.
	Held string `json:"held,omitempty"`
}

// PreloadInstances is the answer of the internal call POST /preload/instances.
type PreloadInstances struct {
	Instances []PreloadInstance `json:"instances"`
}

// PreloadInstanceReader is the part of the fanout that reads the instances of another server (membership.Manager implements it).
type PreloadInstanceReader interface {
	PreloadInstances(ctx context.Context, server string) ([]PreloadInstance, error)
}

// Instance states of the view.
const (
	instRunning = "running"
	instStopped = "stopped"
	instCopying = "copying"
	instUnknown = "unknown"
)

// preloadInst is one instance of the view.
type preloadInst struct {
	Server      string
	ID          int
	Port        int
	Role        string
	Group       int
	State       string
	HasConfig   bool
	Configured  []string
	LoadedKnown bool
	Loaded      []string
	Held        string
}

func (v preloadInst) key() string { return fmt.Sprintf("%s/%d", v.Server, v.Port) }

func (v preloadInst) label() string {
	return fmt.Sprintf("instance %d (%s of group %d) on server %s", v.ID, v.Role, v.Group, v.Server)
}

// pending says that the instance runs another list than its file has.
func (v preloadInst) pending() bool {
	return v.State == instRunning && v.HasConfig && v.LoadedKnown && !equalLists(v.Loaded, v.Configured)
}

// preloadView is every instance of the cluster, and the servers that could not be read.
type preloadView struct {
	Instances  []preloadInst
	Unreadable []string
	// Records says that the standby records of the system database were read.
	Records bool
}

// preloadStandbyRec is a row of kingres_cp.standby, as far as the preload task needs it.
type preloadStandbyRec struct {
	Group      int
	Server     string
	InstanceID int
	Port       int
	State      string
}

func (r preloadStandbyRec) copying() bool { return r.State == "creating" || r.State == "rebuilding" }

func (o *Ops) preloadStandbyRecords(ctx context.Context) ([]preloadStandbyRec, error) {
	if o.preloadStandbysOverride != nil {
		return o.preloadStandbysOverride(ctx)
	}
	var out []preloadStandbyRec
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		var have bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('kingres_cp.standby') IS NOT NULL`).Scan(&have); err != nil || !have {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT group_id, server_id, instance_id, coalesce(port, 0), state FROM kingres_cp.standby WHERE state IN ('creating', 'rebuilding', 'ready') ORDER BY group_id, server_id, standby_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r preloadStandbyRec
			if err := rows.Scan(&r.Group, &r.Server, &r.InstanceID, &r.Port, &r.State); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, wrap(err)
}

// refuseWhileCopying is the guard of the request: a standby that is being created or rebuilt is a copy that the list would meet half way, so the change waits
// (409 operation_in_progress). The read back of the task is for the copy that begins after this check.
func (o *Ops) refuseWhileCopying(ctx context.Context) error {
	recs, err := o.preloadStandbyRecords(ctx)
	if err != nil {
		// The records cannot be read (no system database here): the guard cannot say that a copy is going on, and the read back of the task still looks at every instance.
		return nil
	}
	for _, r := range recs {
		if r.copying() {
			return problem.New(problem.OperationInProgress, fmt.Sprintf("A standby is being copied: instance %d, group %d, server %s (%s). Change the preload list when it streams; a copy that is made while the list changes can come up without the new library.", r.InstanceID, r.Group, r.Server, r.State))
		}
	}
	return nil
}

// ---------------------------------------------------------------- the local side

// localPreloadInstances reports the instances of this server.
func (o *Ops) localPreloadInstances(ctx context.Context) ([]PreloadInstance, error) {
	if o.preloadInstancesOverride != nil {
		return o.preloadInstancesOverride(ctx, o.ServerHost)
	}
	if o.Local == nil || o.Local.Manager() == nil {
		return nil, errors.New("this server has no managed instance")
	}
	m := o.Local.Manager()
	var out []PreloadInstance
	for _, li := range o.Local.LocalInstances() {
		pi := PreloadInstance{ID: li.ID, Port: li.Port, Group: int(li.Role.Group), Role: "primary"}
		if li.Role.Role == instance.RoleStandby {
			pi.Role = "standby"
		}
		pi.Copying = li.Unfinished || m.CopyInProgress(li.ID)
		if libs, present, err := m.ManagedPreload(li.ID); err == nil && present {
			pi.HasConfig, pi.Configured = true, libs
		}
		if !pi.Copying {
			if up, err := m.Running(ctx, li.ID); err == nil && up {
				pi.Running = true
				if li.Port != 0 {
					pi.Loaded, pi.LoadedKnown = o.loadedList(ctx, li.ID)
				}
			}
		}
		// An instance that runs is not held by the operator stop (the lifecycle state follows the process late); one that does not run is.
		pi.Held = o.heldReason(m.ServiceStopping(), li.Role.Writable() && !pi.Running)
		out = append(out, pi)
	}
	return out, nil
}

// loadedList reads shared_preload_libraries of a local instance through the service role (a standby on its private socket).
func (o *Ops) loadedList(ctx context.Context, id int) ([]string, bool) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, err := o.Local.InstanceConn(cctx, id, "postgres")
	if err != nil {
		return nil, false
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var s string
	if err := c.QueryRow(cctx, `SELECT current_setting('shared_preload_libraries')`).Scan(&s); err != nil {
		return nil, false
	}
	return splitLibraries(s), true
}

// PreloadInstancesLocal is the answer of the internal call POST /preload/instances.
func (o *Ops) PreloadInstancesLocal(ctx context.Context) (PreloadInstances, error) {
	l, err := o.localPreloadInstances(ctx)
	return PreloadInstances{Instances: l}, err
}

// serverPreloadInstances asks one server for its instances. ok is false when this installation has no way to ask (no instance manager here, a fanout that cannot
// ask): the caller then uses the one instance that the state of the server shows.
func (o *Ops) serverPreloadInstances(ctx context.Context, server string) (list []PreloadInstance, ok bool, err error) {
	if o.preloadInstancesOverride != nil {
		l, err := o.preloadInstancesOverride(ctx, server)
		return l, true, err
	}
	if server == o.ServerHost || server == "" {
		if o.Local == nil || o.Local.Manager() == nil {
			return nil, false, nil
		}
		l, err := o.localPreloadInstances(ctx)
		return l, true, err
	}
	if r, yes := o.Fanout.(PreloadInstanceReader); yes && r != nil {
		l, err := r.PreloadInstances(ctx, server)
		return l, true, err
	}
	return nil, false, nil
}

// instancesOfState is the view of a server when the instances cannot be asked: its state, as the primary instance shows it.
func instancesOfState(st extServerState) []PreloadInstance {
	return []PreloadInstance{{ID: 0, Role: "primary", Running: len(st.Preload) > 0, HasConfig: len(st.PreloadConfigured) > 0, Configured: st.PreloadConfigured, LoadedKnown: true, Loaded: st.Preload}}
}

// preloadCluster is the view of every instance of every server in servers. states (may be nil) are the states that the caller has read already.
func (o *Ops) preloadCluster(ctx context.Context, servers []string, states map[string]extServerState) preloadView {
	var v preloadView
	read := map[string]bool{}
	for _, s := range servers {
		list, ok, err := o.serverPreloadInstances(ctx, s)
		if err == nil && !ok {
			st, have := states[s]
			if !have {
				var serr error
				st, serr = o.extReaderOrDefault().ServerState(ctx, s, "postgres", nil)
				if serr != nil {
					err = serr
				}
			}
			if err == nil {
				list = instancesOfState(st)
			}
		}
		if err != nil {
			v.Unreadable = append(v.Unreadable, s)
			continue
		}
		read[s] = true
		for _, pi := range list {
			in := preloadInst{Server: s, ID: pi.ID, Port: pi.Port, Role: pi.Role, Group: pi.Group, HasConfig: pi.HasConfig, Configured: pi.Configured, LoadedKnown: pi.LoadedKnown, Loaded: pi.Loaded, Held: pi.Held}
			switch {
			case pi.Copying:
				in.State = instCopying
			case pi.Running:
				in.State = instRunning
			default:
				in.State = instStopped
			}
			v.Instances = append(v.Instances, in)
		}
	}
	// The catalog names the instances of a server that could not be read: they are unknown, not absent.
	if len(v.Unreadable) > 0 {
		if ins, err := o.topology().Instances(ctx); err == nil {
			for _, in := range ins {
				for _, u := range v.Unreadable {
					if in.Server == u {
						v.Instances = append(v.Instances, preloadInst{Server: u, ID: in.ID, Port: in.Port, Role: in.Role, Group: in.Group, State: instUnknown})
					}
				}
			}
		}
	}
	// The standby records: a copy that a record names and its server does not report (it has not begun there yet), or that the server reports as running while the
	// record says it is being made again.
	if recs, err := o.preloadStandbyRecords(ctx); err == nil {
		v.Records = true
		for _, r := range recs {
			if !r.copying() || !read[r.Server] {
				continue
			}
			found := false
			for i := range v.Instances {
				if v.Instances[i].Server == r.Server && v.Instances[i].ID == r.InstanceID {
					v.Instances[i].State = instCopying
					found = true
				}
			}
			if !found {
				v.Instances = append(v.Instances, preloadInst{Server: r.Server, ID: r.InstanceID, Port: r.Port, Role: "standby", Group: r.Group, State: instCopying})
			}
		}
	}
	sort.SliceStable(v.Instances, func(a, b int) bool {
		x, y := v.Instances[a], v.Instances[b]
		if x.Server != y.Server {
			return x.Server < y.Server
		}
		return x.ID < y.ID
	})
	return v
}

// ---------------------------------------------------------------- the state page

// instanceStates are the instances of a server in the form of the contract; the ones that are behind come first.
func instanceStates(list []preloadInst, eff []string) []api.PreloadInstanceState {
	out := []api.PreloadInstanceState{}
	for _, v := range list {
		is := api.PreloadInstanceState{InstanceID: int32(v.ID), Role: v.Role, ShardGroupID: int32(v.Group), State: v.State, Configured: nzs(v.Configured), PendingRestart: v.pending()}
		if v.State == instRunning && v.LoadedKnown {
			is.Running = nzs(v.Loaded)
		}
		out = append(out, is)
	}
	behind := func(i int) bool {
		v := list[i]
		return v.State == instCopying || v.State == instUnknown || v.pending() || (v.HasConfig && !equalLists(v.Configured, eff)) || (v.State == instRunning && v.LoadedKnown && !equalLists(v.Loaded, eff))
	}
	idx := make([]int, len(list))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return behind(idx[a]) && !behind(idx[b]) })
	sorted := make([]api.PreloadInstanceState, len(out))
	for i, j := range idx {
		sorted[i] = out[j]
	}
	return sorted
}

// instanceDiffers says that an instance has, or runs, another list than eff (an instance that is being copied has none yet and does not count).
func instanceDiffers(v preloadInst, eff []string) bool {
	if v.State == instCopying || v.State == instUnknown {
		return false
	}
	if v.HasConfig && !equalLists(v.Configured, eff) {
		return true
	}
	return v.State == instRunning && v.LoadedKnown && !equalLists(v.Loaded, eff)
}

// ---------------------------------------------------------------- the read back

// preloadCopyWait is how long the read back waits for the copy of a standby; preloadReadPoll is how often it looks (tests shorten both).
var (
	preloadCopyWait = 30 * time.Minute
	preloadReadPoll = 5 * time.Second
)

// readBackProblems lists what is wrong with the view for a task that wanted eff: the file of an instance that has another list, and (with restart) an instance
// that runs another list or does not run.
func readBackProblems(v preloadView, eff []string, restart bool) []string {
	var bad []string
	for _, s := range v.Unreadable {
		bad = append(bad, s+" cannot be read")
	}
	for _, in := range v.Instances {
		switch {
		case in.State == instCopying || in.State == instUnknown:
		case in.HasConfig && !equalLists(in.Configured, eff):
			bad = append(bad, fmt.Sprintf("%s has the list %s", in.label(), strings.Join(in.Configured, ",")))
		case restart && in.State == instStopped:
			bad = append(bad, fmt.Sprintf("%s does not run", in.label()))
		case restart && in.State == instRunning && in.LoadedKnown && !equalLists(in.Loaded, eff):
			bad = append(bad, fmt.Sprintf("%s runs the list %s", in.label(), strings.Join(in.Loaded, ",")))
		}
	}
	return bad
}

// rewriteBehindServers writes the list again on every server that has an instance (not a copy) whose file has another list: the write of the task met that
// instance as a copy (it was skipped), or the copy had put the old list into its file. The write is the idempotent one of the task. It reports whether it wrote.
func (o *Ops) rewriteBehindServers(ctx context.Context, env *task.Env, p preloadParams, v preloadView) (bool, []string, error) {
	need := map[string]bool{}
	for _, in := range v.Instances {
		if in.State != instCopying && in.State != instUnknown && in.HasConfig && !equalLists(in.Configured, p.Effective) {
			need[in.Server] = true
		}
	}
	if len(need) == 0 {
		return false, nil, nil
	}
	var servers []string
	for s := range need {
		servers = append(servers, s)
	}
	sort.Strings(servers)
	op := preloadOp{Extra: p.Extra}
	var failed []string
	for _, s := range servers {
		err := o.onEveryServer(ctx, env, []string{s}, "write the preload list again", func() error { return o.preloadWriteLocal(ctx, p.Extra) },
			func(s string) error { return o.Fanout.Apply(ctx, s, ApplyPreloadWrite, op) })
		if err != nil {
			if ctx.Err() != nil {
				return true, nil, err
			}
			failed = append(failed, fmt.Sprintf("the list could not be written again on server %s (%s)", s, clipText(err.Error())))
		}
	}
	return true, failed, nil
}

// catalogNodeFor finds the catalog node of an instance (by server and port).
func catalogNodeFor(ins []extregistry.Instance, v preloadInst) (extregistry.Instance, bool) {
	for _, in := range ins {
		if in.Server == v.Server && in.Port == v.Port && v.Port != 0 {
			return in, true
		}
	}
	return extregistry.Instance{}, false
}

// stepPreloadRead reads every instance of every server back (the catalog and the standby records included): the file of each one has the effective list, and,
// when the task restarts, each one runs it. An instance that runs another list is restarted here, in the order of the design (standbys first when a library is
// added); a standby that is being copied is waited for, and when the wait is over the task pauses and names it (the list is written and recorded everywhere,
// so the task neither fails nor is done). The step is one pass: the wait for a copy ends the run (task.Later) and the step begins again a few seconds later.
func (o *Ops) stepPreloadRead(ctx context.Context, env *task.Env) error {
	p, err := inputOf[preloadParams](env.Task)
	if err != nil {
		return err
	}
	servers := p.Servers
	view := o.preloadCluster(ctx, servers, nil)
	var bad []string
	if len(view.Unreadable) == 0 {
		wrote, failed, werr := o.rewriteBehindServers(ctx, env, p, view)
		if werr != nil {
			return werr
		}
		bad = append(bad, failed...)
		if wrote {
			view = o.preloadCluster(ctx, servers, nil)
		}
	}
	if p.Restart {
		// An instance that an operator stopped on purpose, or whose server is being stopped, is never started by this task: it pauses and names it.
		for _, in := range view.Instances {
			if in.Held != "" && behindOf(in, p.Effective) {
				return task.Pause(heldText(in) + ". The list is written and recorded everywhere. Start the instance (or let the service start) and resume the task, or leave it stopped and cancel the task.")
			}
		}
	}
	if p.Restart && len(view.Unreadable) == 0 {
		restarted, err := o.restartBehind(ctx, env, p, view)
		if err != nil {
			return err
		}
		if restarted {
			view = o.preloadCluster(ctx, servers, nil)
		}
	}
	if p.Restart {
		var copying []preloadInst
		for _, in := range view.Instances {
			if in.State == instCopying {
				copying = append(copying, in)
			}
		}
		if len(copying) > 0 {
			// The wait does not hold the polling loop of the engine: the run ends with task.Later and the step begins again in a few seconds, from the
			// recorded start of the wait. The loop meanwhile claims the task that makes the copy (it can only be claimed by the poll when its lease has
			// lapsed, for example when the instance that holds the system database was restarted). A store that cannot be read or written now (that same
			// restart) is not a failure of the task: the pass is repeated, and the bound of the wait is the recorded start.
			since, err := o.markCopyWait(ctx, env, true)
			if err != nil {
				return task.Later(preloadReadPoll, fmt.Sprintf("Waiting for the copy of %s (the record of the wait cannot be read now: %s).", copying[0].label(), clipText(err.Error())))
			}
			if time.Since(since) > preloadCopyWait {
				_, _ = o.markCopyWait(ctx, env, false) // a resumed task begins a new wait
				return task.Pause(fmt.Sprintf("The list is written and recorded everywhere; %s is still being copied, so it has not been read back. When the copy has finished, resume the task (POST /api/v1/tasks/{id}/resume, or cancel it and send the same request again): the read back then restarts the instance if it came up with the old list.", copying[0].label()))
			}
			return task.Later(preloadReadPoll, fmt.Sprintf("Waiting for the copy of %s.", copying[0].label()))
		}
		_, _ = o.markCopyWait(ctx, env, false)
	}
	bad = append(bad, readBackProblems(view, p.Effective, p.Restart)...)
	if len(bad) > 0 {
		return extErr(problem.ServerRequirementMissing, "the servers do not have one preload list: %s", strings.Join(bad, "; "))
	}
	return nil
}

// restartBehind restarts the instances that run another list than the effective one, standbys first when a library is added (the order of RestartOrder), the map
// group last. An instance is restarted once by a task. It reports whether it restarted any.
func (o *Ops) restartBehind(ctx context.Context, env *task.Env, p preloadParams, view preloadView) (bool, error) {
	var set []extregistry.Instance
	byKey := map[string]preloadInst{}
	for _, in := range view.Instances {
		if in.Held != "" || !behindOf(in, p.Effective) {
			continue
		}
		if in.State == instStopped && !in.HasConfig {
			continue
		}
		set = append(set, extregistry.Instance{Server: in.Server, ID: in.ID, Role: in.Role, Group: in.Group, Port: in.Port})
		byKey[fmt.Sprintf("%s/%d", in.Server, in.ID)] = in
	}
	if len(set) == 0 {
		return false, nil
	}
	dir := p.Direction
	if dir != extregistry.DirectionRemove {
		dir = extregistry.DirectionAdd
	}
	store := o.preloadStore()
	prog, err := store.Progress(ctx)
	if err != nil {
		return false, task.Later(preloadReadPoll, "the record of the progress cannot be read now: "+clipText(err.Error()))
	}
	if prog.Task != env.Task.ID {
		prog = preloadProgress{Task: env.Task.ID}
	}
	catalog, _ := o.topology().Instances(ctx)
	did := false
	for _, x := range extregistry.RestartOrder(dir, set) {
		in := byKey[fmt.Sprintf("%s/%d", x.Server, x.ID)]
		if containsStr(prog.ReadBack, in.key()) {
			continue // restarted by an earlier pass of this step and still behind: the check at the end says so
		}
		if err := o.pauseForHazard(ctx); err != nil {
			return did, err
		}
		st := preloadStep{Server: in.Server, Instance: in.ID, Role: in.Role, Group: in.Group, Port: in.Port}
		if cn, ok := catalogNodeFor(catalog, in); ok {
			st.Instance = cn.ID
			if err := o.checkInstanceRole(ctx, st); err != nil {
				return did, err
			}
		}
		_ = env.SetDetail(ctx, fmt.Sprintf("Restarting %s: it runs another list than the new one.", in.label()))
		if err := o.restartStep(ctx, env, st); err != nil {
			if ctx.Err() != nil {
				return did, err
			}
			if isServiceStopping(err) {
				return did, fmt.Errorf("%w: %s", task.ErrLeaseLost, err.Error())
			}
			return did, extErr(problem.ServerRequirementMissing, "%s did not come back with the new list (%s); the list is written and recorded on every server, restart the instance and read the list again", in.label(), clipText(err.Error()))
		}
		did = true
		prog.ReadBack = append(prog.ReadBack, in.key())
		if err := store.SetProgress(ctx, prog); err != nil {
			return did, task.Later(preloadReadPoll, "the record of the progress cannot be written now: "+clipText(err.Error()))
		}
	}
	return did, nil
}

func containsStr(l []string, x string) bool {
	for _, y := range l {
		if y == x {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- the alert

// preloadGrace counts the evaluations in a row in which an instance ran another list than the record: an alert is raised at the second one, so that a restart
// that is going on (or the minute between a write and a restart) does not raise it.
type preloadGrace struct {
	mu   sync.Mutex
	seen map[string]int
}

// observe records the subjects that differ now and returns the ones that have differed in two evaluations in a row; the others are forgotten.
func (g *preloadGrace) observe(now []string) map[string]bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	next := map[string]int{}
	out := map[string]bool{}
	for _, s := range now {
		next[s] = g.seen[s] + 1
		if next[s] >= 2 {
			out[s] = true
		}
	}
	g.seen = next
	return out
}

// heldReason says why a preload change must leave an instance of this server as it is: the service is being stopped (nothing is started behind the stop), or an
// operator stopped the server's primaries on purpose (the lifecycle state of the server; an instance stopped that way stays stopped until the operator starts it).
func (o *Ops) heldReason(serviceStopping, primary bool) string {
	if serviceStopping {
		return "service"
	}
	if primary {
		o.life.mu.Lock()
		defer o.life.mu.Unlock()
		if o.life.mem == StateStopped {
			return "operator"
		}
	}
	return ""
}

// heldText is the reason of a held instance in the words of the pause.
func heldText(in preloadInst) string {
	if in.Held == "operator" {
		return fmt.Sprintf("%s was stopped on purpose by an operator, so the task does not start it", in.label())
	}
	return fmt.Sprintf("the service of server %s is being stopped, so the task does not restart %s", in.Server, in.label())
}

// behindOf says that the instance has to be restarted for the list: it does not run, or it runs another list than eff.
func behindOf(in preloadInst, eff []string) bool {
	return in.Port != 0 && (in.State == instStopped || (in.State == instRunning && in.LoadedKnown && !equalLists(in.Loaded, eff)))
}

// heldStep asks the server of a planned restart step whether the instance is held (stopped on purpose, or its service is stopping). A server that cannot be asked
// or that cannot say (no instance report) holds nothing: the restart goes on as before and fails the way it always did.
func (o *Ops) heldStep(ctx context.Context, st preloadStep) (preloadInst, bool) {
	list, ok, err := o.serverPreloadInstances(ctx, st.Server)
	if err != nil || !ok {
		return preloadInst{}, false
	}
	for _, pi := range list {
		if (st.Port != 0 && pi.Port == st.Port) || (st.Port == 0 && pi.ID == st.Instance) {
			if pi.Held == "" {
				return preloadInst{}, false
			}
			return preloadInst{Server: st.Server, ID: pi.ID, Port: pi.Port, Role: pi.Role, Group: pi.Group, Held: pi.Held}, true
		}
	}
	return preloadInst{}, false
}

// markCopyWait keeps the start of the wait of this task for the copy of a standby in the progress record, so that the bound of the wait is measured from the first
// time the read back met a copy and not from the start of a run (a run ends at every pass, see task.Later). With set it returns the start (and records it when there
// is none); without set it clears it.
func (o *Ops) markCopyWait(ctx context.Context, env *task.Env, set bool) (time.Time, error) {
	store := o.preloadStore()
	prog, err := store.Progress(ctx)
	if err != nil {
		return time.Time{}, err
	}
	if prog.Task != env.Task.ID {
		prog = preloadProgress{Task: env.Task.ID}
	}
	if !set {
		if prog.WaitSince == "" {
			return time.Time{}, nil
		}
		prog.WaitSince = ""
		return time.Time{}, store.SetProgress(ctx, prog)
	}
	if t, perr := time.Parse(time.RFC3339Nano, prog.WaitSince); perr == nil {
		return t, nil
	}
	now := time.Now()
	prog.WaitSince = now.Format(time.RFC3339Nano)
	return now, store.SetProgress(ctx, prog)
}

// unsupportedCall says that a server answered 404 to an internal call: it is of an earlier version that does not know the call.
func unsupportedCall(err error) bool {
	var ae *peerclient.APIError
	return errors.As(err, &ae) && (ae.Status == 404 || ae.Code == "not_found")
}

const finishUpgradeText = "A server of the cluster does not know the call that reads its instances for the preload list (it runs an earlier version of KingresDB): finish the upgrade of every server first, then change the preload list. Nothing was changed."

// refuseUnsupportedPeers refuses the change of the preload list while a server of the cluster is of a version that does not answer POST /internal/v1/preload/instances
// (a rolling upgrade that is not finished): the read back could not look at that server's instances, and the task would fail after the restarts were made. It is
// asked at the request and again at the first step of the task, before anything is written or restarted. A server that cannot be reached is not "unsupported": the
// check of the task and the guards of the restarts deal with it.
func (o *Ops) refuseUnsupportedPeers(ctx context.Context, servers []string) error {
	for _, s := range servers {
		if s == o.ServerHost || s == "" {
			continue
		}
		_, asked, err := o.serverPreloadInstances(ctx, s)
		if asked && err != nil && unsupportedCall(err) {
			return extErr(problem.ServerRequirementMissing, "server %s: %s", s, finishUpgradeText)
		}
	}
	return nil
}
