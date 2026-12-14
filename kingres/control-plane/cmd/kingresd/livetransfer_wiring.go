// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ha"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store/pgstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

// wireLiveSecrets puts the live transfer on the shared credential store (ADR 0067): the owners of the two kinds of secret are registered with it, the kinds are
// opened, the switch asks it whether every server that can lead holds a readable key, and the store that the connections write through is returned. Without a store
// on this server (o.Creds nil) the kinds stay closed, the switch cannot go on and the store that is returned is never ready.
func wireLiveSecrets(o *ops.Ops, records livetransfer.Records) transferconn.SecretStore {
	if o.Creds == nil || o.CredOwners == nil {
		return transferconn.NoStore{}
	}
	cs := transferconn.NewCredStore(o.Creds)
	o.CredOwners.Register(transferconn.OwnerKind, transferconn.OwnerProvider{Records: records})
	o.CredOwners.Register(livetransfer.RoleOwnerKind, livetransfer.RoleOwner{Link: livetransfer.RecordsRoleLink{Records: records}})
	secretstore.SetKindAvailable(secretstore.KindTransferConnection, true)
	secretstore.SetKindAvailable(secretstore.KindTransferRole, true)
	o.LiveGate = livetransfer.RecordsGate{Records: records, Readable: func(ctx context.Context) (bool, error) {
		bad, err := cs.NotReady(ctx)
		return len(bad) == 0, err
	}}
	return cs
}

// liveKeeperEvery is the period of the keeper pass of the live transfer (design section 12).
const liveKeeperEvery = 30 * time.Second

// wireLiveTransfer connects the live transfer (phase 24) to the manager leader: the keeper job in the scheduler, the audit events, the metrics, and the driver
// of the task kinds. The keeper job is gated: it is dormant (no goroutine, no timer, no pass) while the switch liveTransfer.enabled reads off and no transfer
// is active; a write of the settings reconciles it through the same OnLiveTransferChange that the other gated jobs use. It runs in the term of the leader and
// ends with it, like every job of the scheduler, so a leader that is deposed stops dropping slots at once.
//
// The logins of the connections and the password of the replication role live in the shared credential store (ADR 0067, design section 27 of phase 24): this
// function registers the owners with the store, opens the two kinds, gives the switch its question (every server that can lead holds a readable key) and returns the
// store that the REST operations of the connections write through. A process that runs no store (nil o.Creds) gets the store that is never ready, so the switch stays
// off and nothing is kept.
func wireLiveTransfer(sched *scheduler.Scheduler, o *ops.Ops, sys func(ctx context.Context, f func(c *pgx.Conn) error) error, pg *pgstore.Store, reg *ha.Registry, pkiDir string, container bool, log *slog.Logger) (transferconn.SecretStore, livetransfer.OutService, livetransfer.InService, error) {
	records := livetransfer.Records{Run: o.SystemTx}
	secrets := wireLiveSecrets(o, records)
	conns, vault := wireLiveSweepers(o, secrets, records, log)
	readers := &liveReaders{
		topology: cachedTopology(pg.ReplicationTopology, 5*time.Second),
		standbys: reg.Standbys().List,
		dial:     pg.ConnectGroupPrimary,
		unsealed: func(ctx context.Context) ([]string, error) { return secrets.NotReady(ctx) },
	}
	world := newClusterWorld(o, pg, readers, pkiDir, records)
	readers.baselines = &baselineReader{read: readBaseline(records), world: world, ttl: liveBaselineTTL}
	guard := &transferconn.Guard{ClusterAddrs: func(ctx context.Context) ([]netip.Addr, error) { return transferconn.ClusterAddrs(ctx, pg.Servers) }}
	factory := liveFactory{records: records, read: readLiveRecord(records), conns: conns, vault: vaultOrNil(vault), world: world,
		guard:    guard,
		settings: livetransfer.KeeperRecords{Records: records}.Settings,
		rotState: livetransfer.RecordsRotation{Records: records}.State}
	if vault != nil {
		factory.rotation = func(id int64, params func(gen int) livetransfer.RoleParams) livetransfer.Rotator {
			return livetransfer.Rotation{Vault: vault, ID: id, Params: params}
		}
	}
	feed := liveFeed{world: world, conns: conns, guard: guard, dial: world.dial, settings: factory.settings,
		container: func() bool { return container }, rebalance: o.LiveRebalanceRunning,
		turnedAway: o.TransferAddressesTurnedAway}
	if err := feed.validate(); err != nil {
		return secrets, nil, nil, err
	}
	svc := &liveOutService{store: liveOutRecords{records: records, now: time.Now}, world: world, feed: feed, settings: factory.settings, open: factory.Open, sequences: livetransfer.RecordsSequences{Records: records},
		log:           log,
		unmarkRotated: func(ctx context.Context, id int64) error { return livetransfer.ClearRotatedAfterCopy(ctx, records, id) },
		submit: func(ctx context.Context, kind string, id int64, in livetransfer.TaskInput, actor string) error {
			_, err := o.StartTask(ctx, kind, "transfer", strconv.FormatInt(id, 10), in, actor)
			if errors.Is(err, task.ErrSubjectBusy) {
				return livetransfer.ErrBusy
			}
			return err
		},
		changed: func() {
			if o.OnLiveTransferChange != nil {
				o.OnLiveTransferChange(context.WithoutCancel(context.Background()))
			}
		}}
	access := liveAccess{store: livetransfer.AccessStore{Records: records}, apply: o.ApplyTransferAccess, log: log, st: newAccessState()}
	hooks := liveHooks{records: records, recheck: svc.Recheck, access: access}
	pauses := livetransfer.RecordsCredentialPauses{Records: records}
	driver := &livetransfer.RunDriver{Factory: factory, Hooks: hooks, OnCredential: func(ctx context.Context, id int64, detail string) {
		if _, err := pauses.Pause(ctx, id, detail); err != nil {
			log.Warn("a transfer could not be paused for its secret", "transfer", id, "error", err)
		}
	},
		OnPrepareFailed: svc.PrepareFailed,
		OnEnded: func(ctx context.Context, id int64) error {
			if vault == nil {
				return nil
			}
			return vault.Remove(ctx, id)
		},
	}
	installLiveStepHook()
	inRec := liveInRecords{liveOutRecords: liveOutRecords{records: records, now: time.Now}}
	inSrc := liveInSource{conns: conns, guard: guard, settings: factory.settings, ops: o}
	inRT := &liveInRuntime{rec: inRec, src: inSrc, o: o, settings: factory.settings, submit: svc.submit, log: log, base: context.Background()}
	inSteps := liveInSteps{rec: inRec, records: records, src: inSrc, o: o, log: log, rt: inRT, settings: factory.settings}
	inRT.steps = inSteps
	inDrv := livetransfer.InDriver{Steps: inSteps}
	router := livetransfer.Router{Out: driver, In: inDrv, Direction: inRec.Direction, InRecover: inDrv.Recover, OutRecover: livetransfer.RunRecover(factory)}
	o.LiveDriver = router
	o.LiveRecover = router.Recover
	inSvc := &liveInService{rec: inRec, src: inSrc, o: o, rt: inRT, settings: factory.settings, submit: svc.submit, changed: svc.changed}

	store := livetransfer.KeeperRecords{Records: records}
	watch := &pauseWatch{}
	keeper := &livetransfer.Keeper{
		Store: store, Groups: readers, Needs: readers, Servers: readers,
		Janitor: livetransfer.RunJanitor{Factory: factory, Finished: func(ctx context.Context, id int64) (bool, error) { return transferFinished(ctx, records, id) }},
		Sink:    liveAlerts{sysAlerts{sys: sys}},
		Extra:   inRT.Facts,
	}
	keeper.Audit = func(ctx context.Context, action string, details map[string]any) {
		if o.Audit != nil {
			o.Audit(ctx, audit.Event{Actor: "system", Source: "system", Action: action, ResourceType: "liveTransfer", ResourceID: "keeper", Outcome: audit.OutcomeSuccess, Details: details})
		}
	}
	reconciler := &accessReconciler{liveAccess: access, records: records, audit: keeper.Audit}
	o.LiveMetrics = keeper.Metrics.WriteText
	o.OnLiveTransferChange = sched.Reconcile
	// The sweep of the pending secret ids runs whether or not the switch is on and a transfer is active: a login that was being written when the switch went off, or when
	// the leader died, is still removed.
	if err := sched.Add(scheduler.Job{Name: "livetransfer.secretsweep", Every: liveSecretSweepEvery, Jitter: 0.1,
		Run: func(ctx context.Context, _ scheduler.Term) error {
			sweepLiveSecrets(ctx, o, conns, records, log)
			return nil
		}}); err != nil {
		return secrets, nil, nil, err
	}
	if err := sched.Add(scheduler.Job{Name: "livetransfer.incoming", Every: liveKeeperEvery, Jitter: 0.1,
		Gate: func(ctx context.Context) (bool, error) { return liveKeeperWanted(ctx, store) },
		Run:  func(ctx context.Context, _ scheduler.Term) error { return inRT.Reconcile(ctx) }}); err != nil {
		return secrets, nil, nil, err
	}
	seqSync := &livetransfer.SequenceSyncer{Every: livetransfer.SequenceSyncMinutes * time.Minute, Record: livetransfer.RecordsSequences{Records: records}}
	err := sched.Add(scheduler.Job{
		Name: "livetransfer.keeper", Every: liveKeeperEvery, Jitter: 0.1,
		Gate: func(ctx context.Context) (bool, error) {
			if ok, err := liveKeeperWanted(ctx, store); ok || err != nil {
				return ok, err
			}
			// the switch is off and no transfer is active: the access rules of a transfer that ended may still be on a server
			return reconciler.Needed(ctx)
		},
		Run: func(ctx context.Context, _ scheduler.Term) error {
			if err := reconciler.Pass(ctx); err != nil {
				log.Warn("the access rules of the live transfers could not be applied everywhere; the next pass tries again", "error", err)
			}
			resumeLiveTransfers(ctx, pauses, factory, watch, log)
			redriveLivePrepares(ctx, pauses, func(ctx context.Context, id int64) error {
				return svc.submit(ctx, livetransfer.KindOutPrepare, id, livetransfer.TaskInput{TransferID: id}, "system")
			}, log)
			streamLiveCopies(ctx, store, factory, livetransfer.RecordsStateMove{Records: records}, log)
			rotateLiveCopies(ctx, store, factory, livetransfer.RecordsRotation{Records: records}, log)
			res, err := keeper.Pass(ctx)
			// the retention check of the pass comes first: a slot that holds too much WAL ends its transfer before anything else is asked of its groups (review F12)
			syncLiveSequences(ctx, store, factory, seqSync, log)
			if err != nil {
				log.Warn("a pass of the keeper of the live transfer failed", "error", err)
				return err
			}
			if len(res.Dropped) > 0 || len(res.Broken) > 0 {
				log.Warn("the keeper of the live transfer ended transfers", "dropped", len(res.Dropped), "broken", len(res.Broken))
			}
			return nil
		},
	})
	return secrets, svc, inSvc, err
}

// liveKeeperWanted is the gate of the keeper job: the switch reads on, or a transfer is still active (a switch that was turned off with a transfer running
// is refused, but a record that outlives it is still looked after). A gate that cannot be read starts the job, as every gate does.
func liveKeeperWanted(ctx context.Context, s livetransfer.KeeperStore) (bool, error) {
	set, err := s.Settings(ctx)
	if err != nil {
		return false, err
	}
	if set.Enabled {
		return true, nil
	}
	rows, err := s.Transfers(ctx)
	return len(rows) > 0, err
}

// cachedTopology reads the topology once per period: a pass asks for it several times (the slots, the standbys, the headroom, the lag of every transfer),
// and one reading connects to every group primary.
func cachedTopology(read func(ctx context.Context) (api.ReplicationTopology, error), ttl time.Duration) func(ctx context.Context) (api.ReplicationTopology, error) {
	var mu sync.Mutex
	var at time.Time
	var cached api.ReplicationTopology
	return func(ctx context.Context) (api.ReplicationTopology, error) {
		mu.Lock()
		defer mu.Unlock()
		if !at.IsZero() && time.Since(at) < ttl {
			return cached, nil
		}
		t, err := read(ctx)
		if err != nil {
			return api.ReplicationTopology{}, err
		}
		cached, at = t, time.Now()
		return cached, nil
	}
}

// transferFinished says whether a transfer ended as finished (a finish never removes the tables of the target).
func transferFinished(ctx context.Context, r livetransfer.Records, id int64) (bool, error) {
	var state string
	err := r.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT state FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id).Scan(&state)
	})
	return state == livetransfer.StateFinished, err
}

// liveAlerts adapts the alert table of the leader to the sink of the keeper.
type liveAlerts struct{ sysAlerts }

func (a liveAlerts) Open(ctx context.Context, kinds []string) ([]livetransfer.OpenAlert, error) {
	open, err := a.sysAlerts.Open(ctx, kinds)
	if err != nil {
		return nil, err
	}
	out := make([]livetransfer.OpenAlert, len(open))
	for i, o := range open {
		out[i] = livetransfer.OpenAlert{Kind: o.Kind, Subject: o.Subject}
	}
	return out, nil
}

// liveHooks are the steps that are not an OutRun call. prepare.recheck is the start service's recheck (design section 27.14, S4). The other steps that Check serves
// belong to operations that are not in the 0.4.0 contract (a preflight of its own, cutover, finish, the failover-slot setting) and keep the refusal, with the reason.
// The access rules (S5, design section 14): the role of a transfer is admitted from the target addresses of the request only (liveAccess); the steps that remove them delete
// the row of the transfer and never fail, so that an abandon is never held up by them. The cut positions are kept in the progress of the record, so that the step that waits for the
// level can run on another leader.
type liveHooks struct {
	records livetransfer.Records
	// recheck is the step prepare.recheck (nil: the step is refused).
	recheck func(ctx context.Context, id int64) error
	// access writes and removes the access rules of the role of a transfer (nil: no rule is written).
	access liveAccess
}

func (h liveHooks) Check(ctx context.Context, step livetransfer.StepID, in livetransfer.TaskInput) error {
	if step == livetransfer.StepPrepareRecheck && h.recheck != nil {
		return h.recheck(ctx, in.TransferID)
	}
	return problem.New(problem.UnsupportedOp, "The step "+string(step)+" belongs to an operation that this version does not offer (a preflight of its own, cutover, finish and the failover-slot setting are not in the contract).")
}

func (h liveHooks) Rules(ctx context.Context, in livetransfer.TaskInput, apply bool) error {
	if h.records.Run == nil {
		return nil
	}
	if h.access.apply == nil {
		// no way to reach the instances (a build of the tests): nothing is written and removing is the delete of the row
		if apply {
			return nil
		}
		return livetransfer.AccessStore{Records: h.records}.Delete(ctx, in.TransferID)
	}
	if apply {
		return h.access.Put(ctx, h.records, in.TransferID)
	}
	return h.access.Remove(ctx, in.TransferID)
}

func (h liveHooks) SaveCuts(ctx context.Context, id int64, cuts map[int]livetransfer.LSN) error {
	m := make(map[string]string, len(cuts))
	for g, l := range cuts {
		m[itoa(g)] = l.String()
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return h.records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET progress = jsonb_set(coalesce(progress, '{}'::jsonb), '{cuts}', $2::jsonb), updated_at = now() WHERE transfer_id = $1`, id, string(raw))
		return err
	})
}

func (h liveHooks) LoadCuts(ctx context.Context, id int64) (map[int]livetransfer.LSN, error) {
	var raw []byte
	err := h.records.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT progress -> 'cuts' FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id).Scan(&raw)
	})
	if err != nil {
		return nil, err
	}
	return parseCuts(raw)
}

func itoa(n int) string { return strconv.Itoa(n) }

// parseCuts reads the cut positions that SaveCuts wrote: a JSON object of group to position. A missing or empty value is an error: a wait for the level
// without a cut would wait for nothing.
func parseCuts(raw []byte) (map[int]livetransfer.LSN, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, errors.New("the transfer has no cut position")
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	out := make(map[int]livetransfer.LSN, len(m))
	for k, v := range m {
		g, err := strconv.Atoi(k)
		if err != nil {
			return nil, err
		}
		l, err := livetransfer.ParseLSN(v)
		if err != nil {
			return nil, err
		}
		out[g] = l
	}
	if len(out) == 0 {
		return nil, errors.New("the transfer has no cut position")
	}
	return out, nil
}

// liveSecretSweepAge is how long a secret stays on the list before the sweep removes it when no row names it: longer than any write of a login or a password takes.
const liveSecretSweepAge = 10 * time.Minute

// liveSecretSweepEvery is the period of the sweep; the age above is more than three times the limit of a write (transferconn.WriteLimit), so an id that a write that is still
// going has put on the list is never swept.
const liveSecretSweepEvery = 5 * time.Minute

// wireLiveSweepers builds the service of the connections and the vault of the roles with the list of pending secret ids, so that a write that did not end leaves
// nothing that nobody finds. The service is the one the sweep uses; the REST operations build their own over the same store and the same list.
func wireLiveSweepers(o *ops.Ops, secrets transferconn.SecretStore, records livetransfer.Records, log *slog.Logger) (*transferconn.Service, *livetransfer.RoleVault) {
	pending := livetransfer.SecretPending{Records: records}
	conns := &transferconn.Service{Records: records, Store: secrets, Pending: pending, Warn: func(msg, id string) { log.Warn(msg, "secret", id) }}
	if o.Creds == nil {
		return conns, nil
	}
	vault := &livetransfer.RoleVault{Link: livetransfer.RecordsRoleLink{Records: records}, Store: o.Creds, Local: o.Creds.Local,
		Rot: livetransfer.RecordsRotationLink{Records: records}, Pending: pending,
		Leak: func(ctx context.Context, id string) {
			if err := pending.Mark(ctx, id, secretstore.KindTransferRole); err != nil {
				log.Warn("a role secret that could not be removed could not be put on the list", "secret", id)
			}
		}}
	return conns, vault
}

// sweepLiveSecrets removes the secrets that were put on the list and that no row names (the keeper's pass calls it); what cannot be removed stays for the next pass.
func sweepLiveSecrets(ctx context.Context, o *ops.Ops, conns *transferconn.Service, records livetransfer.Records, log *slog.Logger) {
	if conns == nil || o.Creds == nil {
		return
	}
	removed, failed, err := livetransfer.SweepSecrets(ctx, conns.Pending, liveSecretSweepAge, func(ctx context.Context, e livetransfer.PendingSecret) error {
		if e.Kind == secretstore.KindTransferRole {
			if _, err := o.Creds.Delete(ctx, "system", e.ID); err != nil && !errors.Is(err, credsvc.ErrNotFound) && !errors.Is(err, credsvc.ErrDeleted) {
				return err
			}
			return nil
		}
		return conns.Store.Remove(ctx, e.ID)
	})
	if err != nil {
		log.Warn("the sweep of the secrets of the live transfer failed", "error", err)
		return
	}
	if removed > 0 || len(failed) > 0 {
		log.Info("the sweep of the secrets of the live transfer", "removed", removed, "left", len(failed))
	}
}

// vaultOrNil keeps a nil vault a nil interface (a typed nil in an interface is not nil).
func vaultOrNil(v *livetransfer.RoleVault) liveRoleVault {
	if v == nil {
		return nil
	}
	return v
}

// resumeLiveTransfers takes back the transfers that a secret paused and whose secrets open again (the key is back, or the login was entered again).
func resumeLiveTransfers(ctx context.Context, p livetransfer.CredentialPauses, f liveFactory, w *pauseWatch, log *slog.Logger) {
	w.begin()
	ids, err := livetransfer.ResumeOpened(ctx, p, func(ctx context.Context, id int64) error {
		return f.Credentials(ctx, id)
	}, func(id int64, err error) { w.notOpen(log, id, err) })
	w.forget(ids)
	if err == nil {
		w.prune()
	}
	if err != nil {
		log.Warn("the transfers that a secret paused could not be looked at", "error", err)
		return
	}
	if len(ids) > 0 {
		log.Info("transfers that a secret paused go on", "transfers", ids)
	}
}

// newClusterWorld makes the live world of this server: the tables from the store, the groups from the replication topology, the structure from the export
// machinery and the source adapter over the group primaries.
func newClusterWorld(o *ops.Ops, pg *pgstore.Store, readers *liveReaders, pkiDir string, records livetransfer.Records) clusterWorld {
	dial := dialLiveSQL(pg.ConnectGroupPrimary)
	return clusterWorld{
		tables: allTables(func(ctx context.Context, db, cursor string) (api.TablePage, error) {
			return pg.Tables(ctx, db, store.TableFilter{}, store.Page{Limit: 500, Cursor: cursor})
		}),
		topology:  readers.topology,
		major:     readGroupMajor(dial),
		structure: o.LiveStructure,
		rootPEM:   func() ([]byte, error) { return pki.ReadFile(pkiDir, pki.CACertFile) },
		dial:      dial,
		oids: func(ctx context.Context, id int64) ([]uint32, error) {
			objs, err := livetransfer.KeeperRecords{Records: records}.Objects(ctx, id)
			var out []uint32
			for _, ob := range objs {
				if ob.Side == livetransfer.SideTarget && ob.Kind == livetransfer.KindSubscription && ob.OID != 0 {
					out = append(out, ob.OID)
				}
			}
			return out, err
		},
	}
}

// rotateLiveCopies rotates the replication password of the transfers whose initial copy is over (design section 27.6): once per transfer, after the copy phase.
func rotateLiveCopies(ctx context.Context, s livetransfer.KeeperStore, f liveFactory, recs livetransfer.RotationRecords, log *slog.Logger) {
	rows, err := s.Transfers(ctx)
	if err != nil {
		log.Warn("the transfers could not be listed for the rotation after the copy", "error", err)
		return
	}
	done, err := livetransfer.RotateFinishedCopies(ctx, rows, recs, f)
	if err != nil {
		log.Warn("a rotation after the copy phase failed and is tried again at the next pass", "error", err.Error())
	}
	if len(done) > 0 {
		log.Info("the replication password was rotated after the copy phase", "transfers", done)
	}
}

// syncLiveSequences sets the sequences of the transfers that stream (design section 27.16): at most every few minutes for each, so the target is ahead of the cluster
// whenever the application is switched over. A failure is logged and tried again at the next pass.
func syncLiveSequences(ctx context.Context, s livetransfer.KeeperStore, f liveFactory, sy *livetransfer.SequenceSyncer, log *slog.Logger) {
	rows, err := s.Transfers(ctx)
	if err != nil {
		log.Warn("the transfers could not be listed for the sequence values", "error", err)
		return
	}
	done, err := sy.Pass(ctx, rows, f)
	if err != nil {
		log.Warn("the sequences of a transfer could not be set and are tried again at the next pass", "error", err.Error())
	}
	if len(done) > 0 {
		log.Info("sequence values set", "transfers", done)
	}
}

// liveBaselineTTL is how long the structure and the instances of the cluster are read once for a transfer (design section 27.15, N5): the reading runs the dump of the schema.
const liveBaselineTTL = time.Hour

// streamLiveCopies is the observer of design section 12 (R6): a transfer that is copying and whose copy is over (every table of every subscription is ready on the target)
// moves to streaming by a conditional write. A failure is logged and tried again at the next pass.
func streamLiveCopies(ctx context.Context, s livetransfer.KeeperStore, f liveFactory, mv livetransfer.StateMover, log *slog.Logger) {
	rows, err := s.Transfers(ctx)
	if err != nil {
		log.Warn("the transfers could not be listed for the observer of the copy", "error", err)
		return
	}
	done, err := livetransfer.StreamFinishedCopies(ctx, rows, mv, f)
	if err != nil {
		log.Warn("the copy of a transfer could not be observed and is tried again at the next pass", "error", err.Error())
	}
	if len(done) > 0 {
		log.Info("the copy of a transfer is over, it streams now", "transfers", done)
	}
}

// pauseWatch remembers why each paused transfer does not open, so that a secret that still does not open after a pause is shown once per change of the reason and
// not at every pass of the keeper.
type pauseWatch struct {
	mu   sync.Mutex
	seen map[int64]string
	// touched are the transfers that a pass found paused and not opening; what is in seen and not in touched at the end of a pass is gone (abandoned while paused)
	touched map[int64]bool
}

func (w *pauseWatch) notOpen(log *slog.Logger, id int64, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.seen == nil {
		w.seen = map[int64]string{}
	}
	if w.touched == nil {
		w.touched = map[int64]bool{}
	}
	w.touched[id] = true
	why := err.Error()
	if w.seen[id] == why {
		return
	}
	w.seen[id] = why
	log.Warn("a transfer that a secret paused stays paused: its secrets do not open yet", "transfer", id, "reason", why)
}

// forget drops the transfers that were taken back.
func (w *pauseWatch) forget(ids []int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, id := range ids {
		delete(w.seen, id)
	}
}

// redriveLivePrepares submits the prepare task again for the transfers that a resume put back to ready or preparing (ADR 0077). The submit is the one of the start of a
// transfer: the task engine allows one unfinished task per transfer, so two passes cannot submit twice, and the mark is kept in the record, so a new leader goes on.
func redriveLivePrepares(ctx context.Context, r livetransfer.Redrives, submit func(ctx context.Context, id int64) error, log *slog.Logger) {
	ids, err := livetransfer.RedrivePrepare(ctx, r, submit)
	if err != nil {
		log.Warn("the prepare of a transfer that a secret paused could not be started again", "error", err)
	}
	if len(ids) > 0 {
		log.Info("the prepare of transfers that a secret paused is started again", "transfers", ids)
	}
}

// begin starts a pass: nothing is touched yet.
func (w *pauseWatch) begin() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.touched = map[int64]bool{}
}

// prune ends a pass that read the paused transfers: the reasons of the transfers that the pass did not find paused and not opening (abandoned or taken back some other
// way) are dropped, so the map does not grow with transfers that are gone. A pass that failed to read the list must not call it.
func (w *pauseWatch) prune() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for id := range w.seen {
		if !w.touched[id] {
			delete(w.seen, id)
		}
	}
}
