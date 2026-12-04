// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/enable"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restartcard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/schedule"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/walallowance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The switch-on and the switch-off of the feature (design 9.1, 9.3, 9.6, 20): the tasks backup.enable and backup.disable and the three calls that make a server do its part.
// Switching on stages the archive parameters on every server and never restarts an instance.

const (
	KindEnable  = "backup.enable"
	KindDisable = "backup.disable"
	// SubjectSwitch and SwitchSubjectID are the subject of both tasks: one of the two at a time.
	SubjectSwitch   = "cluster"
	SwitchSubjectID = "backup-enable"
)

const (
	// CallStatePut gives a server that joins after the switch-on the file of what the archive of an instance is made of (design 9.3 and 19): the instances it makes are
	// staged from it at their first start. A server of an older package set does not know the call, and the join is refused for it.
	CallStatePut = "POST /backup/state/put"

	CallEnableCheck = "POST /backup/instance/enable-check"
	CallEnable      = "POST /backup/instance/enable"
	CallDisable     = "POST /backup/instance/disable"
)

const (
	PathStatePut = "/backup/state/put"

	PathEnableCheck = "/backup/instance/enable-check"
	PathEnable      = "/backup/instance/enable"
	PathDisable     = "/backup/instance/disable"
)

// SwitchCheck is the answer of a server to the question whether it can take part in the feature, and what the choice of the administrator depends on.
type SwitchCheck struct {
	Server string `json:"server"`
	// Helper is the path of kingres-backup that the archive line names; HelperOK is true when it is there and can be run.
	Helper   string `json:"helper"`
	HelperOK bool   `json:"helperOk"`
	// Instances is how many instances of the server take part (the finished ones).
	Instances int `json:"instances"`
	// SharedWALDevice is true when the WAL of an instance is on the shared WAL device (R-P22-3): the administrator must have chosen an exit level or acknowledged it.
	SharedWALDevice bool `json:"sharedWalDevice"`
	// WalDevice, WalFreeBytes, WalNeedBytes and WalInstances are the reading of the shared WAL device (backup design 9.4a, rule 1), filled only when SharedWALDevice is true: the
	// mount source and file system type, the room left, the need of phase 20's formula for the instances of the server without the allowance of backup, and how many
	// instances of the server have their WAL on it. The leader adds the allowance and refuses when the device has not the room.
	WalDevice    string `json:"walDevice,omitempty"`
	WalFreeBytes int64  `json:"walFreeBytes,omitempty"`
	WalNeedBytes int64  `json:"walNeedBytes,omitempty"`
	WalInstances int    `json:"walInstances,omitempty"`
	// Problems say, in words, why the server cannot take part.
	Problems []string `json:"problems,omitempty"`
}

// StatePutRequest is the body of CallStatePut: what the archive of the cluster is (the repository, the compression, the deadlines). The receiving server puts its own
// helper path in: the leader's would be the leader's.
type StatePutRequest struct {
	Config enable.ServerConfig `json:"config"`
}

// StatePutReply is the answer of CallStatePut.
type StatePutReply struct {
	Server  string `json:"server"`
	Written bool   `json:"written"`
}

// StatePutter is implemented by a Switcher that can take the file of a server that joins (internal/backup/switcher).
type StatePutter interface {
	PutState(ctx context.Context, cfg enable.ServerConfig) error
}

// ErrNoStatePutter is returned by a server whose switcher cannot take the file.
var ErrNoStatePutter = errors.New("this server cannot take the settings of the backup of the cluster")

// PutState gives a server the file of the archive: the server that receives it writes <data-dir>/backup/server.json with its own helper path.
func (d *Dispatcher) PutState(ctx context.Context, server string, cfg enable.ServerConfig) error {
	if server == d.Self {
		s, err := d.switcher()
		if err != nil {
			return err
		}
		sp, ok := s.(StatePutter)
		if !ok {
			return ErrNoStatePutter
		}
		return sp.PutState(ctx, cfg)
	}
	if err := d.remote(server); err != nil {
		return err
	}
	var out StatePutReply
	return d.Call(ctx, server, "POST", PathStatePut, StatePutRequest{Config: cfg}, &out)
}

// SwitchCheckRequest is the body of CallEnableCheck.
type SwitchCheckRequest struct{}

// EnableRequest is the body of CallEnable: where the archive goes and the settings it is written with.
type EnableRequest struct {
	Repo     RepoSpec          `json:"repo"`
	Settings settings.Settings `json:"settings"`
}

// DisableRequest is the body of CallDisable.
type DisableRequest struct{}

// SwitchedInstance is what happened to one instance of a server.
type SwitchedInstance struct {
	ID    int    `json:"id"`
	Group int    `json:"group"`
	Role  string `json:"role"`
	// Reloaded is false when the instance was not running (it takes the change when it starts).
	Reloaded bool `json:"reloaded"`
	// RestartPending is true while archive_mode waits for a restart; Pending lists every setting that waits.
	RestartPending bool     `json:"restartPending"`
	Pending        []string `json:"pending,omitempty"`
}

// SwitchReply is the answer of CallEnable and CallDisable.
type SwitchReply struct {
	Server    string             `json:"server"`
	Instances []SwitchedInstance `json:"instances"`
}

// Switcher is what a server does for the switch-on and the switch-off (implemented by internal/backup/switcher).
type Switcher interface {
	Check(ctx context.Context) (SwitchCheck, error)
	Enable(ctx context.Context, req EnableRequest) (SwitchReply, error)
	Disable(ctx context.Context) (SwitchReply, error)
}

// SwitchPeers reaches the Switcher of every server; Dispatcher implements it.
type SwitchPeers interface {
	Check(ctx context.Context, server string) (SwitchCheck, error)
	Enable(ctx context.Context, server string, req EnableRequest) (SwitchReply, error)
	Disable(ctx context.Context, server string) (SwitchReply, error)
}

var _ SwitchPeers = (*Dispatcher)(nil)

// ErrNoSwitcher is returned by a Worker that was made without a Switcher.
var ErrNoSwitcher = errors.New("this server cannot switch backup on or off")

func (d *Dispatcher) switcher() (Switcher, error) {
	if d.Worker == nil || d.Worker.Switch == nil {
		return nil, ErrNoSwitcher
	}
	return d.Worker.Switch, nil
}

// Check asks a server whether it can take part.
func (d *Dispatcher) Check(ctx context.Context, server string) (SwitchCheck, error) {
	if server == d.Self {
		s, err := d.switcher()
		if err != nil {
			return SwitchCheck{}, err
		}
		return s.Check(ctx)
	}
	var out SwitchCheck
	if err := d.remote(server); err != nil {
		return out, err
	}
	err := d.Call(ctx, server, "POST", PathEnableCheck, SwitchCheckRequest{}, &out)
	return out, err
}

// Enable asks a server to stage the archive on its instances.
func (d *Dispatcher) Enable(ctx context.Context, server string, req EnableRequest) (SwitchReply, error) {
	if server == d.Self {
		s, err := d.switcher()
		if err != nil {
			return SwitchReply{}, err
		}
		return s.Enable(ctx, req)
	}
	var out SwitchReply
	if err := d.remote(server); err != nil {
		return out, err
	}
	err := d.Call(ctx, server, "POST", PathEnable, req, &out)
	return out, err
}

// Disable asks a server to switch the archive off on its instances.
func (d *Dispatcher) Disable(ctx context.Context, server string) (SwitchReply, error) {
	if server == d.Self {
		s, err := d.switcher()
		if err != nil {
			return SwitchReply{}, err
		}
		return s.Disable(ctx)
	}
	var out SwitchReply
	if err := d.remote(server); err != nil {
		return out, err
	}
	err := d.Call(ctx, server, "POST", PathDisable, DisableRequest{}, &out)
	return out, err
}

func (w *Worker) handleStatePut(ctx context.Context, body []byte) (any, error) {
	var req StatePutRequest
	if err := strict(body, &req); err != nil {
		return nil, &internalapi.CallError{Status: http.StatusBadRequest, Code: "bad_request", Message: errBadBody.Error()}
	}
	sp, ok := w.Switch.(StatePutter)
	if !ok {
		return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "switch_unavailable", Message: ErrNoStatePutter.Error()}
	}
	if err := sp.PutState(ctx, req.Config); err != nil {
		return nil, err
	}
	return StatePutReply{Server: w.Self, Written: true}, nil
}

// handleSwitch answers the three calls on the server that receives them.
func (w *Worker) handleSwitch(ctx context.Context, key string, body []byte) (any, error) {
	if w.Switch == nil {
		return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "switch_unavailable", Message: ErrNoSwitcher.Error()}
	}
	bad := &internalapi.CallError{Status: http.StatusBadRequest, Code: "bad_request", Message: errBadBody.Error()}
	switch key {
	case CallEnableCheck:
		var req SwitchCheckRequest
		if err := strict(body, &req); err != nil {
			return nil, bad
		}
		return w.Switch.Check(ctx)
	case CallEnable:
		var req EnableRequest
		if err := strict(body, &req); err != nil {
			return nil, bad
		}
		return w.Switch.Enable(ctx, req)
	default:
		var req DisableRequest
		if err := strict(body, &req); err != nil {
			return nil, bad
		}
		return w.Switch.Disable(ctx)
	}
}

// ---------------------------------------------------------------- backup.enable

// RestorePointChoice is the answer to the question of R-P22-1.
type RestorePointChoice struct {
	// Mode is "aroundBackupsOnly" or "interval".
	Mode         string `json:"mode"`
	EveryMinutes int    `json:"everyMinutes,omitempty"`
}

// The restore point schedule of the switch-on is called this; an administrator may rename or remove it afterwards.
const switchOnScheduleName = "restore points (from the switch-on)"

// EnableInput is the input of backup.enable.
type EnableInput struct {
	RepositoryID  int64              `json:"repositoryId"`
	RestorePoints RestorePointChoice `json:"restorePoints"`
	// AutoAbandonPercent is the level of the shared WAL device at which the archive is abandoned (0: no level was chosen).
	AutoAbandonPercent int `json:"autoAbandonPercent,omitempty"`
}

// CronOfInterval is the cron expression of a restore point every n minutes: a divisor of 60 up to 30, or a whole number of hours that divides 24. Anything else cannot be
// said in five fields and is refused.
func CronOfInterval(n int) (string, error) {
	switch {
	case n >= 5 && n <= 30 && 60%n == 0:
		return fmt.Sprintf("*/%d * * * *", n), nil
	case n%60 == 0 && n >= 60 && n <= 1440 && 24%(n/60) == 0:
		if n == 1440 {
			return "0 0 * * *", nil
		}
		return fmt.Sprintf("0 */%d * * *", n/60), nil
	}
	return "", fmt.Errorf("a restore point every %d minutes cannot be scheduled: use 5, 6, 10, 12, 15, 20 or 30 minutes, or 1, 2, 3, 4, 6, 8, 12 or 24 hours", n)
}

func (t *Tasks) enableDefinition() task.Definition {
	return task.Definition{Kind: KindEnable, Steps: []task.Step{
		{Name: "Check every server and the repository", Interruptible: true, Run: t.enableCheckStep},
		{Name: "Switch the feature on in the catalogue", Run: t.enableRecordStep},
		{Name: "Stage the archive on every server", Run: t.enableStageStep},
		{Name: "Offer the restart that archiving needs", Run: t.enableCardStep},
	}}
}

func (t *Tasks) switchPeers() (SwitchPeers, error) {
	p, ok := t.Peers.(SwitchPeers)
	if !ok {
		return nil, fail("unsupported_operation", "this server cannot switch backup on or off")
	}
	return p, nil
}

// CheckServers asks every server whether it can take part and returns what each said; a server that cannot be asked, or that does not know the call (an older package
// set), is a server that lacks the requirement.
func CheckServers(ctx context.Context, p SwitchPeers, servers []string) ([]SwitchCheck, error) {
	sort.Strings(servers)
	out := make([]SwitchCheck, len(servers))
	for i, s := range servers {
		c, err := p.Check(ctx, s)
		var ce *internalapi.CallError
		switch {
		case err == nil:
		case errors.As(err, &ce) && ce.Status == http.StatusNotFound:
			c = SwitchCheck{Server: s, Problems: []string{"it runs a package set that has no backup and restore (an older version)"}}
		case ctx.Err() != nil:
			return nil, ctx.Err()
		default:
			c = SwitchCheck{Server: s, Problems: []string{"it cannot be asked: " + err.Error()}}
		}
		c.Server = s
		out[i] = c
	}
	return out, nil
}

// WalShortfalls applies the allowance of backup (archive.walAllowanceSegments for each instance on the device) to the readings of the servers (rule 1 of design 9.4a): the
// servers whose shared WAL device has not the room, sorted by server.
func WalShortfalls(checks []SwitchCheck, segments int) []walallowance.Shortfall {
	var rs []walallowance.Reading
	for _, c := range checks {
		if c.SharedWALDevice {
			rs = append(rs, walallowance.Reading{Server: c.Server, Device: c.WalDevice, FreeBytes: c.WalFreeBytes, NeedBytes: c.WalNeedBytes, Instances: c.WalInstances})
		}
	}
	out := walallowance.Check(rs, segments)
	sort.Slice(out, func(i, j int) bool { return out[i].Server < out[j].Server })
	return out
}

// WalShortfallText says what is short, for a refusal.
func WalShortfallText(s []walallowance.Shortfall) string {
	parts := make([]string, len(s))
	for i, x := range s {
		parts[i] = x.Text()
	}
	return strings.Join(parts, "; ")
}

// RequirementProblems lists, in words, what the answers say that stops the switch-on.
func RequirementProblems(checks []SwitchCheck) []string {
	var out []string
	for _, c := range checks {
		for _, p := range c.Problems {
			out = append(out, c.Server+": "+p)
		}
		if len(c.Problems) == 0 && !c.HelperOK {
			out = append(out, c.Server+": the helper kingres-backup is not installed there")
		}
	}
	return out
}

func (t *Tasks) enableCheckStep(ctx context.Context, env *task.Env) error {
	var in EnableInput
	if err := decode(env, &in); err != nil {
		return err
	}
	p, err := t.switchPeers()
	if err != nil {
		return err
	}
	servers, err := t.Peers.Servers(ctx)
	if err != nil {
		return fmt.Errorf("reading the servers of the cluster: %w", err)
	}
	if len(servers) == 0 {
		return fail("no_servers", "the cluster lists no server")
	}
	checks, err := CheckServers(ctx, p, servers)
	if err != nil {
		return err
	}
	if probs := RequirementProblems(checks); len(probs) > 0 {
		return fail("server_requirement_missing", "nothing was written: %s", strings.Join(probs, "; "))
	}
	if err := t.checkWalAllowance(ctx, checks); err != nil {
		return err
	}
	if in.AutoAbandonPercent == 0 {
		var need []string
		for _, c := range checks {
			if c.SharedWALDevice {
				need = append(need, c.Server)
			}
		}
		if len(need) > 0 {
			return fail("wal_device_choice_required", "the WAL of %s is on the shared WAL device and no choice was made for it", strings.Join(need, ", "))
		}
	}
	row, spec, err := t.loadRepository(ctx, in.RepositoryID)
	if err != nil {
		return err
	}
	if row.SheetUnchecked() {
		return fail("key_sheet_unchecked", "the recovery sheet of the repository %s was never checked: nothing was written", row.Name)
	}
	doc, detail, err := t.probeAll(ctx, in.RepositoryID, spec)
	if err != nil {
		return err
	}
	if !doc.OK {
		return fail("repository_unreachable", "the repository does not work from: %s", detail)
	}
	_ = env.SetDetail(ctx, fmt.Sprintf("%d servers can take part; %s", len(checks), probeSummary(doc)))
	return nil
}

// enableRecordStep writes the decisions of the administrator down: the switch, the default repository, the level of the automatic exit and the schedule of restore points.
// It runs before the servers are touched, so that a failure after it leaves a feature that can be switched off again.
func (t *Tasks) enableRecordStep(ctx context.Context, env *task.Env) error {
	var in EnableInput
	if err := decode(env, &in); err != nil {
		return err
	}
	return t.Sys(ctx, func(c *pgx.Conn) error {
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.backup_repository SET cluster_default = false WHERE cluster_default AND id <> $1`, in.RepositoryID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE kingres_cp.backup_repository SET cluster_default = true WHERE id = $1`, in.RepositoryID); err != nil {
			return err
		}
		if in.AutoAbandonPercent > 0 {
			patch := fmt.Sprintf(`{"archive":{"autoAbandonAtPercentOfWalDisk":%d}}`, in.AutoAbandonPercent)
			if _, err := catalog.PatchSettings(ctx, tx, []byte(patch)); err != nil {
				return fmt.Errorf("storing the exit level: %w", err)
			}
		}
		if in.RestorePoints.Mode == "interval" {
			cron, err := CronOfInterval(in.RestorePoints.EveryMinutes)
			if err != nil {
				return fail("bad_input", "%v", err)
			}
			now := t.now().UTC()
			v, err := schedule.Validate(schedule.KindRestorePoint, cron, "UTC", now)
			if err != nil {
				return fail("bad_input", "%v", err)
			}
			have, err := catalog.ListSchedules(ctx, tx)
			if err != nil {
				return err
			}
			found := false
			for _, s := range have {
				if s.Name == switchOnScheduleName {
					found = true
				}
			}
			if !found {
				next := v.NextAfter(now)
				if _, err := catalog.CreateSchedule(ctx, tx, catalog.Schedule{Name: switchOnScheduleName, Enabled: true, Cron: cron, Timezone: "UTC", Kind: schedule.KindRestorePoint,
					Options: []byte(`{}`), NextRunAt: &next}, env.Task.CreatedBy); err != nil {
					return err
				}
			}
		}
		if err := catalog.SetEnabled(ctx, tx, true); err != nil {
			return err
		}
		if err := catalog.SetPaused(ctx, tx, false); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
}

// switchReplies is what the stage step keeps for the card step: it is recorded in the detail of the task, so the card step reads it from the servers again.
func (t *Tasks) enableStageStep(ctx context.Context, env *task.Env) error {
	var in EnableInput
	if err := decode(env, &in); err != nil {
		return err
	}
	p, err := t.switchPeers()
	if err != nil {
		return err
	}
	_, spec, err := t.loadRepository(ctx, in.RepositoryID)
	if err != nil {
		return err
	}
	var st settings.Settings
	if err := t.Sys(ctx, func(c *pgx.Conn) error { var err error; st, err = catalog.LoadSettings(ctx, c); return err }); err != nil {
		return fmt.Errorf("reading the settings: %w", err)
	}
	servers, err := t.Peers.Servers(ctx)
	if err != nil {
		return fmt.Errorf("reading the servers of the cluster: %w", err)
	}
	sort.Strings(servers)
	n := 0
	for _, s := range servers {
		if err := checkHeld(ctx); err != nil {
			return err
		}
		rep, err := p.Enable(ctx, s, EnableRequest{Repo: spec, Settings: st})
		if err != nil {
			return fail("enable_failed", "server %s: %v (the servers before it are staged; run the switch-on again or switch backup off)", s, err)
		}
		n += len(rep.Instances)
		if err := t.saveCard(ctx, s, rep); err != nil {
			return fmt.Errorf("recording what waits for a restart on %s: %w", s, err)
		}
	}
	_ = env.SetDetail(ctx, fmt.Sprintf("the archive is staged on %d instances of %d servers", n, len(servers)))
	return nil
}

// saveCard records, for the card of the overview, what the instances of a server wait for.
func (t *Tasks) saveCard(ctx context.Context, server string, rep SwitchReply) error {
	items := make([]restartcard.Item, 0, len(rep.Instances))
	for _, i := range rep.Instances {
		pend := append([]string{}, i.Pending...)
		if i.RestartPending && !contains(pend, "archive_mode") {
			pend = append(pend, "archive_mode")
		}
		sort.Strings(pend)
		items = append(items, restartcard.Item{ServerID: server, Instance: i.ID, Group: int32(i.Group), Role: i.Role, ArchivePending: i.RestartPending, Pending: pend}) //nolint:gosec // a group number is small
	}
	return t.Sys(ctx, func(c *pgx.Conn) error { return catalog.SaveReading(ctx, c, server, t.now(), items) })
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// enableCardStep ends the task with the sentence the page shows: archiving works after the restart, which is offered and not taken.
func (t *Tasks) enableCardStep(ctx context.Context, env *task.Env) error {
	var waiting int
	err := t.Sys(ctx, func(c *pgx.Conn) error {
		r, err := catalog.LoadReadings(ctx, c)
		if err != nil {
			return err
		}
		for _, it := range catalog.CurrentItems(r, t.now()) {
			if it.ArchivePending {
				waiting++
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if waiting == 0 {
		_ = env.SetDetail(ctx, "backup is on; no instance waits for a restart")
		return nil
	}
	_ = env.SetDetail(ctx, fmt.Sprintf("backup is on; archiving works after the restart of %d instances, which is offered on the Backup page and not taken", waiting))
	return nil
}

// ---------------------------------------------------------------- backup.disable

func (t *Tasks) disableDefinition() task.Definition {
	return task.Definition{Kind: KindDisable, Steps: []task.Step{
		{Name: "Cancel the backup tasks that run", Run: t.disableCancelStep},
		{Name: "Switch the archive off on every server", Run: t.disableServersStep},
		{Name: "Record the switch-off", Run: t.disableRecordStep},
	}}
}

func (t *Tasks) disableCancelStep(ctx context.Context, env *task.Env) error {
	if t.CancelRunning == nil {
		return nil
	}
	n, err := t.CancelRunning(ctx, env.Task.ID)
	if err != nil {
		return fail("cancel_failed", "a backup task that runs could not be cancelled: %v", err)
	}
	if n > 0 {
		_ = env.SetDetail(ctx, fmt.Sprintf("%d backup tasks cancelled", n))
	}
	return nil
}

func (t *Tasks) disableServersStep(ctx context.Context, env *task.Env) error {
	p, err := t.switchPeers()
	if err != nil {
		return err
	}
	servers, err := t.Peers.Servers(ctx)
	if err != nil {
		return fmt.Errorf("reading the servers of the cluster: %w", err)
	}
	sort.Strings(servers)
	n := 0
	for _, s := range servers {
		rep, err := p.Disable(ctx, s)
		if err != nil {
			return fail("disable_failed", "server %s: %v (switch off again to finish it)", s, err)
		}
		n += len(rep.Instances)
	}
	_ = env.SetDetail(ctx, fmt.Sprintf("the archive is off on %d instances of %d servers", n, len(servers)))
	return nil
}

// disableRecordStep marks the chains broken, clears the card and switches the feature off in the catalogue. It comes after the servers: a failure before it leaves the
// feature on, which the next switch-off finishes.
func (t *Tasks) disableRecordStep(ctx context.Context, env *task.Env) error {
	servers, err := t.Peers.Servers(ctx)
	if err != nil {
		return fmt.Errorf("reading the servers of the cluster: %w", err)
	}
	return t.Sys(ctx, func(c *pgx.Conn) error {
		ls, err := catalog.ListLineages(ctx, c)
		if err != nil {
			return err
		}
		for _, l := range ls {
			if l.State != "retired" && l.State != "chain_broken" {
				if err := catalog.SetLineageState(ctx, c, l.ID, "chain_broken"); err != nil {
					return err
				}
			}
		}
		for _, s := range servers {
			if err := catalog.SaveReading(ctx, c, s, time.Now(), nil); err != nil {
				return err
			}
		}
		if err := catalog.SetState(ctx, c, failuresKey, 0); err != nil {
			return err
		}
		t.clearFailingAlert(ctx)
		return catalog.SetEnabled(ctx, c, false)
	})
}

// checkWalAllowance refuses while the shared WAL device of a server has not the room for the archive backlog (design 9.4a, rule 1): the settings in force are read now, because the
// administrator may have changed archive.walAllowanceSegments since the request was made.
func (t *Tasks) checkWalAllowance(ctx context.Context, checks []SwitchCheck) error {
	var segments int
	if err := t.Sys(ctx, func(c *pgx.Conn) error {
		st, err := catalog.LoadSettings(ctx, c)
		segments = st.Archive.WalAllowanceSegment
		return err
	}); err != nil {
		return err
	}
	if short := WalShortfalls(checks, segments); len(short) > 0 {
		return fail("wal_device_too_small", "nothing was written: %s", WalShortfallText(short))
	}
	return nil
}
