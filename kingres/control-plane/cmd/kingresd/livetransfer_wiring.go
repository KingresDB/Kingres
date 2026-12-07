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
func wireLiveTransfer(sched *scheduler.Scheduler, o *ops.Ops, sys func(ctx context.Context, f func(c *pgx.Conn) error) error, pg *pgstore.Store, reg *ha.Registry, pkiDir string, log *slog.Logger) (transferconn.SecretStore, error) {
	records := livetransfer.Records{Run: o.SystemTx}
	secrets := wireLiveSecrets(o, records)
	conns, vault := wireLiveSweepers(o, secrets, records, log)
	readers := &liveReaders{
		topology: cachedTopology(pg.ReplicationTopology, 5*time.Second),
		standbys: reg.Standbys().List,
		dial:     pg.ConnectGroupPrimary,
		unsealed: func(ctx context.Context) ([]string, error) { return secrets.NotReady(ctx) },
	}
	factory := liveFactory{records: records, read: readLiveRecord(records), conns: conns, vault: vaultOrNil(vault), world: newClusterWorld(o, pg, readers, pkiDir, records),
		guard:    &transferconn.Guard{ClusterAddrs: func(ctx context.Context) ([]netip.Addr, error) { return transferconn.ClusterAddrs(ctx, pg.Servers) }},
		settings: livetransfer.KeeperRecords{Records: records}.Settings,
		rotState: livetransfer.RecordsRotation{Records: records}.State}
	if vault != nil {
		factory.rotation = func(id int64, params func(gen int) livetransfer.RoleParams) livetransfer.Rotator {
			return livetransfer.Rotation{Vault: vault, ID: id, Params: params}
		}
	}
	pauses := livetransfer.RecordsCredentialPauses{Records: records}
	driver := &livetransfer.RunDriver{Factory: factory, Hooks: liveHooks{records: records}, OnCredential: func(ctx context.Context, id int64, detail string) {
		if _, err := pauses.Pause(ctx, id, detail); err != nil {
			log.Warn("a transfer could not be paused for its secret", "transfer", id, "error", err)
		}
	},
		OnEnded: func(ctx context.Context, id int64) error {
			if vault == nil {
				return nil
			}
			return vault.Remove(ctx, id)
		},
	}
	o.LiveDriver = driver
	o.LiveRecover = livetransfer.RunRecover(factory)

	store := livetransfer.KeeperRecords{Records: records}
	keeper := &livetransfer.Keeper{
		Store: store, Groups: readers, Needs: readers, Servers: readers,
		Janitor: livetransfer.RunJanitor{Factory: factory, Finished: func(ctx context.Context, id int64) (bool, error) { return transferFinished(ctx, records, id) }},
		Sink:    liveAlerts{sysAlerts{sys: sys}},
	}
	keeper.Audit = func(ctx context.Context, action string, details map[string]any) {
		if o.Audit != nil {
			o.Audit(ctx, audit.Event{Actor: "system", Source: "system", Action: action, ResourceType: "liveTransfer", ResourceID: "keeper", Outcome: audit.OutcomeSuccess, Details: details})
		}
	}
	o.LiveMetrics = keeper.Metrics.WriteText
	o.OnLiveTransferChange = sched.Reconcile
	// The sweep of the pending secret ids runs whether or not the switch is on and a transfer is active: a login that was being written when the switch went off, or when
	// the leader died, is still removed.
	if err := sched.Add(scheduler.Job{Name: "livetransfer.secretsweep", Every: liveSecretSweepEvery, Jitter: 0.1,
		Run: func(ctx context.Context, _ scheduler.Term) error {
			sweepLiveSecrets(ctx, o, conns, records, log)
			return nil
		}}); err != nil {
		return secrets, err
	}
	return secrets, sched.Add(scheduler.Job{
		Name: "livetransfer.keeper", Every: liveKeeperEvery, Jitter: 0.1,
		Gate: func(ctx context.Context) (bool, error) { return liveKeeperWanted(ctx, store) },
		Run: func(ctx context.Context, _ scheduler.Term) error {
			resumeLiveTransfers(ctx, pauses, factory, log)
			rotateLiveCopies(ctx, store, factory, livetransfer.RecordsRotation{Records: records}, log)
			res, err := keeper.Pass(ctx)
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

// liveHooks are the steps that are not an OutRun call. The checks and the writing of the access rules are not built (the rules reach every instance of every
// server through the internal API); removing rules succeeds, because none can have been written, so that an abandon is never held up by it. The cut positions
// are kept in the progress of the record, so that the step that waits for the level can run on another leader.
type liveHooks struct{ records livetransfer.Records }

func (liveHooks) Check(context.Context, livetransfer.StepID, livetransfer.TaskInput) error {
	return problem.New(problem.UnsupportedOp, "This step of a live transfer is not built yet.")
}

func (liveHooks) Rules(_ context.Context, _ livetransfer.TaskInput, apply bool) error {
	if apply {
		return problem.New(problem.UnsupportedOp, "The access rules of a live transfer are not built yet.")
	}
	return nil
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
func resumeLiveTransfers(ctx context.Context, p livetransfer.CredentialPauses, f liveFactory, log *slog.Logger) {
	ids, err := livetransfer.ResumeOpened(ctx, p, func(ctx context.Context, id int64) error {
		return f.Credentials(ctx, id)
	})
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
