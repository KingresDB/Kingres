// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Which role kingresd uses for the ledger: the service role (a superuser) for
// every ledger function and for reading the records. The ledger functions
// and the digest and verification tables are not executable or readable by
// PUBLIC (kingres_ledger README, privilege model), and granting them to the
// administrators of a database would let the panel's roles write the chain.
// So nothing is granted at database creation; the cluster-role check
// (kingres_ops for digests and verifications) decides who may ask.

func ledgerDB(db string) (string, error) {
	if _, err := sqlx.NewIdent(db); err != nil {
		return "", problem.New(problem.NotFound, "No such database.")
	}
	return db, nil
}

// ledgerRecords reports whether the database has the 0.2 records.
func ledgerRecords(ctx context.Context, x execer) (installed, records bool, err error) {
	// The extension first (extguard): nothing of the schema kingres is read before it is known to be the extension's own.
	info, err := extPresent(ctx, x, extguard.Ledger)
	if err != nil || !info.Present {
		return false, false, err
	}
	err = x.QueryRow(ctx, `SELECT pg_catalog.to_regclass('kingres.ledger_blocks') IS NOT NULL,
		pg_catalog.to_regclass('kingres.ledger_digest') IS NOT NULL AND pg_catalog.to_regclass('kingres.ledger_verification') IS NOT NULL`).Scan(&installed, &records)
	return
}

func needRecords(ctx context.Context, x execer) error {
	inst, rec, err := ledgerRecords(ctx, x)
	if err != nil {
		return err
	}
	if !inst {
		return problem.New(problem.Conflict, "The ledger is not enabled on this database.")
	}
	if !rec {
		return problem.New(problem.UnsupportedOp, "Digest and verification records need kingres_ledger 0.2; this database has an older version (ALTER EXTENSION kingres_ledger UPDATE).")
	}
	return nil
}

// needCurrentLedger refuses a call that writes the ledger when the SQL of the
// extension in this database is not the version of the installed library.
// The library writes the ledger tables only through the functions of its own
// version (kingres_ledger README, "Upgrades"): with older SQL PostgreSQL
// answers "insufficient privilege", which would reach the caller as
// "forbidden" and say nothing of what to do. The capture triggers keep
// working in such a database; what waits for the update is everything that
// this file and EnableLedger call.
func needCurrentLedger(ctx context.Context, x execer) error {
	have, want, err := ledgerVersions(ctx, x)
	if err != nil {
		return err
	}
	if have == "" || want == "" || have == want {
		return nil
	}
	return problem.New(problem.UnsupportedOp, "This database has kingres_ledger "+have+" and the installed library is "+want+
		"; the ledger is written again after ALTER EXTENSION kingres_ledger UPDATE in this database.")
}

type digestRow struct {
	id          int64
	at          time.Time
	by          string
	height      int64
	hash        string
	hashVersion int
	doc         []byte
}

const digestCols = `digest_id, generated_at, generated_by::text, height, encode(block_hash, 'hex'),
	coalesce((digest->>'hash_version')::int, 1), digest`

// toDigest maps a digest row. A digest is made by the server that runs the
// request and holds one chain, that of its own shard group; uncovered lists
// the other shard groups of the database, whose chains it does not contain
// (CP2-08). Without all chains there is no aggregate hash either.
func toDigest(db string, r digestRow, group int32, uncovered []int32, actor string) api.LedgerDigest {
	by := actor
	switch {
	case by != "":
	case r.by == instance.ServiceRole:
		by = "system" // made by kingresd without a caller: the scheduled digest
	default:
		by = r.by
	}
	if uncovered == nil {
		uncovered = []int32{}
	}
	return api.LedgerDigest{ID: r.id, DatabaseName: db, GeneratedAt: r.at.UTC(), GeneratedBy: &by, HashVersion: r.hashVersion,
		Chains: []api.LedgerDigestChain{{ShardGroupID: group, BlockHeight: r.height, BlockHash: r.hash, Document: r.doc}}, Anchors: []api.DigestAnchor{},
		Complete: len(uncovered) == 0, UncoveredShardGroupIDs: uncovered}
}

// GenerateDigest builds a block if needed, records and returns the digest.
// actor is the role that asked for it: the extension attributes the digest to the
// role that ran the function, the service role, so the control plane remembers
// the caller itself (kingres_cp.ledger_digest_actor).
func (o *Ops) GenerateDigest(ctx context.Context, db, actor string) (api.LedgerDigest, error) {
	if _, err := ledgerDB(db); err != nil {
		return api.LedgerDigest{}, err
	}
	if o.LedgerDigest != nil {
		return o.LedgerDigest(ctx, db, actor)
	}
	var out api.LedgerDigest
	var chain string
	err := o.asService(ctx, db, func(tx pgx.Tx) error {
		if err := needRecords(ctx, tx); err != nil {
			return err
		}
		if err := needCurrentLedger(ctx, tx); err != nil {
			return err
		}
		var dig []byte
		if err := tx.QueryRow(ctx, "SELECT kingres.ledger_generate_digest()").Scan(&dig); err != nil {
			return err
		}
		if dig == nil {
			return problem.New(problem.Conflict, "The ledger is empty: there is nothing to build a digest of.")
		}
		var r digestRow
		if err := tx.QueryRow(ctx, "SELECT "+digestCols+" FROM kingres.ledger_digest ORDER BY digest_id DESC LIMIT 1").
			Scan(&r.id, &r.at, &r.by, &r.height, &r.hash, &r.hashVersion, &r.doc); err != nil {
			return err
		}
		ch, err := chainOf(ctx, tx)
		if err != nil {
			return err
		}
		chain = ch.id
		out = toDigest(db, r, ch.group, otherGroups(ctx, tx, ch.group), actor)
		return nil
	})
	if err != nil {
		return out, wrap(err)
	}
	if err := o.rememberDigestActor(ctx, db, chain, out.ID, actor); err != nil {
		return api.LedgerDigest{}, wrap(fmt.Errorf("recording who asked for digest %d: %w", out.ID, err))
	}
	return out, nil
}

// rememberDigestActor stores the caller of a digest.
func (o *Ops) rememberDigestActor(ctx context.Context, db, chain string, id int64, actor string) error {
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.ledger_digest_actor (database_name, chain_id, digest_id, actor)
			VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`, db, chain, id, actor)
		return err
	})
}

// digestActors returns the callers remembered for the digests ids of a chain.
func (o *Ops) digestActors(ctx context.Context, db, chain string, ids []int64) (map[int64]string, error) {
	out := map[int64]string{}
	if len(ids) == 0 {
		return out, nil
	}
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT digest_id, actor FROM kingres_cp.ledger_digest_actor
			WHERE database_name = $1 AND chain_id = $2 AND digest_id = ANY ($3)`, db, chain, ids)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var actor string
			if err := rows.Scan(&id, &actor); err != nil {
				return err
			}
			out[id] = actor
		}
		return rows.Err()
	})
	return out, err
}

// ListDigests lists recorded digests, newest first.
func (o *Ops) ListDigests(ctx context.Context, db string, p store.Page) (api.LedgerDigestPage, error) {
	page := api.LedgerDigestPage{Items: []api.LedgerDigest{}}
	if _, err := ledgerDB(db); err != nil {
		return page, err
	}
	if o.LedgerDigests != nil {
		return o.LedgerDigests(ctx, db, p)
	}
	before, bounded, err := store.DecodeKey(p.Cursor)
	if err != nil {
		return page, problem.Validation("The cursor is not valid.", field("cursor", "not a cursor issued by this server", "invalid_cursor"))
	}
	var (
		listed    []digestRow
		chain     string
		group     int32
		uncovered []int32
	)
	err = o.asService(ctx, db, func(tx pgx.Tx) error {
		inst, rec, err := ledgerRecords(ctx, tx)
		if err != nil || !inst || !rec {
			return err // without records the list is empty
		}
		var bound any
		if bounded {
			bound = before
		}
		rows, err := tx.Query(ctx, "SELECT "+digestCols+" FROM kingres.ledger_digest WHERE ($1::bigint IS NULL OR digest_id < $1) ORDER BY digest_id DESC LIMIT $2", bound, p.Limit+1)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (digestRow, error) {
			var d digestRow
			return d, r.Scan(&d.id, &d.at, &d.by, &d.height, &d.hash, &d.hashVersion, &d.doc)
		})
		if err != nil {
			return err
		}
		if len(list) > p.Limit {
			next := store.EncodeKey(list[p.Limit-1].id)
			page.NextCursor = &next
			list = list[:p.Limit]
		}
		ch, err := chainOf(ctx, tx)
		if err != nil {
			return err
		}
		chain, group, listed = ch.id, ch.group, list
		uncovered = otherGroups(ctx, tx, group)
		return nil
	})
	if err != nil || len(listed) == 0 {
		return page, wrap(err)
	}
	ids := make([]int64, len(listed))
	for i, d := range listed {
		ids[i] = d.id
	}
	actors, err := o.digestActors(ctx, db, chain, ids)
	if err != nil {
		return page, wrap(err)
	}
	for _, d := range listed {
		page.Items = append(page.Items, toDigest(db, d, group, uncovered, actors[d.id]))
	}
	return page, nil
}

type verifyParams struct {
	Database string   `json:"database"`
	Scope    string   `json:"scope"`
	Checks   []string `json:"checks,omitempty"`
	// DigestID is the digest, by the id the API shows for it (the stored digests of the cluster; with none kept, the number in kingres.ledger_digest), that the chain is
	// checked against, or nil for a run against none.
	DigestID *int64 `json:"digestId,omitempty"`
}

// CodeDigestCheck is the code of a verification task that failed because the chain does not match the digest it was asked to be checked
// against (or the digest could not be read). The run's record then says failed, with one inconsistency that names the digest.
const CodeDigestCheck = "ledger_digest_check_failed"

// digestFailure is the failure of the check against a recorded digest. It keeps its code through the other findings of the run.
type digestFailure struct{ msg string }

func (e *digestFailure) Error() string       { return e.msg }
func (e *digestFailure) TaskCode() string    { return CodeDigestCheck }
func (e *digestFailure) TaskRetryable() bool { return false }

// PrepareVerification validates a verification request.
func (o *Ops) PrepareVerification(ctx context.Context, db string, req api.LedgerVerifyRequest) (any, error) {
	if _, err := ledgerDB(db); err != nil {
		return nil, err
	}
	scope := req.Scope
	switch scope {
	case "":
		scope = "sinceLastVerified"
	case "full", "sinceLastVerified":
	default:
		return nil, problem.Validation("The request is invalid.", field("/scope", "must be full or sinceLastVerified", "enum"))
	}
	if req.DigestID != nil && *req.DigestID < 1 {
		return nil, problem.Validation("The request is invalid.", field("/digestId", "must be the id of a recorded digest (1 or more), or absent", "min"))
	}
	seen := map[string]bool{}
	for _, ck := range req.Checks {
		switch {
		case ck != "chain" && ck != "publication" && ck != "anchors":
			return nil, problem.Validation("The request is invalid.", field("/checks", "each check is chain, publication or anchors", "enum"))
		case seen[ck]:
			return nil, problem.Validation("The request is invalid.", field("/checks", "a check is named once", "unique"))
		}
		seen[ck] = true
	}
	if seen["anchors"] && (o.LedgerAnchors == nil || o.LedgerReports == nil) {
		return nil, problem.New(problem.UnsupportedOp, "This server does not anchor the ledger, so there are no anchors to check.")
	}
	if seen["publication"] && o.LedgerAudit == nil {
		return nil, problem.New(problem.UnsupportedOp, "This server does not publish the ledger, so there is no publication to audit.")
	}
	err := o.asService(ctx, db, func(tx pgx.Tx) error {
		if err := needRecords(ctx, tx); err != nil {
			return err
		}
		if err := needCurrentLedger(ctx, tx); err != nil {
			return err
		}
		// An empty ledger has nothing to verify and no record can be made of it (CP2-08): it is refused here, as the digest of an empty ledger is, and not started as a task that fails
		var top *int64
		if err := tx.QueryRow(ctx, "SELECT max(height) FROM kingres.ledger_blocks").Scan(&top); err != nil {
			return err
		}
		if top == nil {
			return problem.New(problem.Conflict, "The ledger is empty: there is nothing to verify.")
		}
		if req.DigestID == nil {
			return nil
		}
		// The digest must be a record of this database: the row is read now, so that an id that does not exist is refused before a task starts.
		group := localGroup(ctx, tx)
		cd, found, covered, err := o.resolveDigest(ctx, tx, db, *req.DigestID, group)
		switch {
		case err != nil:
			return err
		case !found:
			return problem.Validation("The request is invalid.", field("/digestId", "no digest with this id is recorded for this database", "unknown_digest"))
		case !covered:
			return problem.Validation("The request is invalid.", field("/digestId", "this digest holds no chain of the shard group of this server (it holds the groups "+groupList(cd.groups)+")", "digest_not_covering"))
		}
		return nil
	})
	if err != nil {
		return nil, wrap(err)
	}
	return verifyParams{Database: db, Scope: scope, Checks: req.Checks, DigestID: req.DigestID}, nil
}

func (o *Ops) stepVerifyChain(ctx context.Context, env *task.Env) error {
	p, err := inputOf[verifyParams](env.Task)
	if err != nil {
		return err
	}
	c, err := o.Service.ServiceConn(ctx, p.Database)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	// The extension is checked before anything of its schema is read or called (extguard).
	if err := needRecords(ctx, c); err != nil {
		return err
	}
	from := int64(0)
	if p.Scope == "sinceLastVerified" {
		// Continue after the last clean verification, not counting a run whose check against a digest failed: the extension's record of it says clean (it
		// is the chain alone), but the run did not pass, so what it covered is looked at again.
		skip, err := o.digestFailedRuns(ctx, p.Database, c)
		if err != nil {
			return err
		}
		var to *int64
		if err := c.QueryRow(ctx, "SELECT max(to_height) FROM kingres.ledger_verification WHERE state = 'clean' AND verification_id <> ALL ($1::bigint[])", skip).Scan(&to); err != nil {
			return err
		}
		if to != nil {
			from = *to + 1
		}
	}
	var top *int64
	if err := c.QueryRow(ctx, "SELECT max(height) FROM kingres.ledger_blocks").Scan(&top); err != nil {
		return err
	}
	if top == nil {
		// Nothing to verify. A task that ends successfully must have made a record
		// (CP2-08), so an empty ledger is a failure the operator can read.
		return errors.New("the ledger is empty: there is nothing to verify")
	}
	if from > *top {
		// Nothing is new since the last clean run: check the head block again, so
		// that the task that is reported done has a record of what it checked.
		from = *top
	}
	// The record of a verification is a write: say what to run, not
	// "insufficient privilege", when the SQL of the extension is older than
	// the library.
	if err := needCurrentLedger(ctx, c); err != nil {
		return err
	}
	// Against a recorded digest: ledger_verify_digest recomputes the chain up to the height of the digest and compares its block hash. A call that
	// cannot be made fails the task here, before any record is written; a digest that does not match is told after the record is made, so that the
	// run is on the list and says failed.
	var digestErr error
	if p.DigestID != nil {
		var cd chainDigest
		if cd, digestErr, err = o.checkAgainstDigest(ctx, c, p.Database, *p.DigestID); err != nil {
			return err
		}
		if digestErr == nil {
			_ = env.SetDetail(ctx, fmt.Sprintf("Checked against digest %d for shard group %d; the digest holds the groups %s, and this run checks the chain of this server only.", *p.DigestID, localGroup(ctx, c), groupList(cd.groups)))
		}
	}
	var id int64
	if err := c.QueryRow(ctx, "SELECT kingres.ledger_verify_recorded($1, NULL)", from).Scan(&id); err != nil {
		return err
	}
	if err := o.recordVerificationTask(ctx, p.Database, c, id, env.Task.ID); err != nil {
		return err
	}
	var state string
	var problems int
	if err := c.QueryRow(ctx, "SELECT state, coalesce(problem_count, 0) FROM kingres.ledger_verification WHERE verification_id = $1", id).Scan(&state, &problems); err != nil {
		return err
	}
	if state != "clean" {
		perr := fmt.Errorf("the verification found %d problem(s); see kingres.ledger_verification %d", problems, id)
		if digestErr != nil {
			return &digestFailure{msg: perr.Error() + "; " + digestErr.Error()}
		}
		return perr
	}
	return digestErr
}

// stepLedgerRetire is the first step of dropDatabase: the publication of the chains of the database ends with a final round, the
// chain-retired events and one aggregate leaf in which every member is retired (design 5.5). It is idempotent, and does nothing when the
// database has no published chain.
func (o *Ops) stepLedgerRetire(ctx context.Context, env *task.Env) error {
	if o.LedgerRetireDatabase == nil {
		return task.Skip("this server does not publish the ledger")
	}
	p, err := inputOf[dropParams](env.Task)
	if err != nil {
		return err
	}
	return o.LedgerRetireDatabase(ctx, p.Name)
}

// stepVerifyLedger runs the checks of a verification: the chain (always: the task that is done leaves the extension's record), then the
// audit of the stored publication when it was asked for. Both are run, so the operator reads every finding at once; the task fails when
// either found something.
func (o *Ops) stepVerifyLedger(ctx context.Context, env *task.Env) error {
	p, err := inputOf[verifyParams](env.Task)
	if err != nil {
		return err
	}
	chainErr := o.stepVerifyChain(ctx, env)
	var anchorFindings, runErrs []string
	var findings []string
	for _, ck := range p.Checks {
		if ck == "anchors" {
			f, err := o.stepAnchorsCheck(ctx, env, p)
			if err != nil {
				runErrs = append(runErrs, fmt.Sprintf("the check of the anchors could not run: %v", err))
				continue
			}
			anchorFindings = append(anchorFindings, f...)
			continue
		}
		if ck != "publication" {
			continue
		}
		f, err := o.LedgerAudit(ctx, p.Database)
		if err != nil {
			runErrs = append(runErrs, fmt.Sprintf("the audit of the publication could not run: %v", err))
			continue
		}
		findings = append(findings, f...)
	}
	var parts []string
	// what could not run is told with what was found, never instead of it
	if chainErr != nil {
		parts = append(parts, chainErr.Error())
	}
	parts = append(parts, runErrs...)
	if len(findings) > 0 {
		parts = append(parts, fmt.Sprintf("the audit of the publication found %d problem(s): %s", len(findings), strings.Join(findings, "; ")))
	}
	if len(anchorFindings) > 0 {
		parts = append(parts, fmt.Sprintf("the check of the anchors found %d problem(s): %s", len(anchorFindings), strings.Join(anchorFindings, "; ")))
	}
	var df *digestFailure
	switch {
	case len(parts) == 0:
		return nil
	case chainErr != nil && len(parts) == 1:
		return chainErr
	case chainErr != nil && errors.As(chainErr, &df):
		return &digestFailure{msg: chainErr.Error() + "; " + strings.Join(parts[1:], "; ")}
	case chainErr != nil:
		return fmt.Errorf("%w; %s", chainErr, strings.Join(parts[1:], "; "))
	}
	return errors.New(strings.Join(parts, "; "))
}

// chainDigest is a recorded digest as far as one chain is concerned: the document of the entry of the chain's shard group.
type chainDigest struct {
	doc    []byte
	height int64
	groups []int32 // the shard groups the digest holds a chain of
}

// resolveDigest finds the recorded digest id of db the way the API shows it: through the stored digests of the cluster (LedgerDigestByID: one entry per
// shard group, ids of the cluster), or, when this server keeps none, in kingres.ledger_digest of the chain it holds. found is false for an id that
// is not recorded; covered is false when the digest holds no chain of group (the chain of this server was then not checked, and must not be
// reported as checked).
func (o *Ops) resolveDigest(ctx context.Context, c execer, db string, id int64, group int32) (cd chainDigest, found, covered bool, err error) {
	if o.LedgerDigestByID != nil {
		d, ok, err := o.LedgerDigestByID(ctx, db, id)
		if err != nil || !ok {
			return cd, false, false, err
		}
		for _, ch := range d.Chains {
			cd.groups = append(cd.groups, ch.ShardGroupID)
			// an entry with no document is no chain to check against: not covered, never a pass
			if ch.ShardGroupID == group && len(ch.Document) > 0 {
				cd.doc, cd.height, covered = ch.Document, ch.BlockHeight, true
			}
		}
		return cd, true, covered, nil
	}
	switch err := c.QueryRow(ctx, "SELECT digest, height FROM kingres.ledger_digest WHERE digest_id = $1", id).Scan(&cd.doc, &cd.height); {
	case errors.Is(err, pgx.ErrNoRows):
		return cd, false, false, nil
	case err != nil:
		return cd, false, false, err
	}
	cd.groups = []int32{group}
	return cd, true, true, nil
}

func groupList(g []int32) string {
	s := make([]string, len(g))
	for i, x := range g {
		s[i] = strconv.Itoa(int(x))
	}
	return strings.Join(s, ", ")
}

// checkAgainstDigest checks the chain of this server against the recorded digest id (what the API calls digest id). The first result is the finding
// (the digest is gone, holds no chain of this server's group, or does not match); the second is an error that kept the check from running at all.
func (o *Ops) checkAgainstDigest(ctx context.Context, c execer, db string, id int64) (cd chainDigest, finding error, err error) {
	return o.checkAgainstDigestOfGroup(ctx, c, db, id, localGroup(ctx, c))
}

// checkAgainstDigestOfGroup is checkAgainstDigest for the chain of the given shard group.
func (o *Ops) checkAgainstDigestOfGroup(ctx context.Context, c execer, db string, id int64, group int32) (cd chainDigest, finding error, err error) {
	cd, found, covered, err := o.resolveDigest(ctx, c, db, id, group)
	switch {
	case err != nil:
		return cd, nil, err
	case !found:
		return cd, &digestFailure{msg: fmt.Sprintf("digest %d is no longer recorded, so the chain was not checked against it", id)}, nil
	case !covered:
		return cd, &digestFailure{msg: fmt.Sprintf("digest %d holds no usable chain of shard group %d (it holds the groups %s): the chain of this server was not checked against it", id, group, groupList(cd.groups))}, nil
	}
	finding, err = verifyDigestDoc(ctx, c, id, cd.height, cd.doc)
	return cd, finding, err
}

// verifyDigestDoc calls ledger_verify_digest with the document of a digest.
func verifyDigestDoc(ctx context.Context, c execer, id, height int64, doc []byte) (finding error, err error) {
	var ok bool
	if err := c.QueryRow(ctx, "SELECT kingres.ledger_verify_digest($1::jsonb)", string(doc)).Scan(&ok); err != nil {
		return nil, err
	}
	if !ok {
		return &digestFailure{msg: fmt.Sprintf("the chain does not match digest %d (height %d): the block hash of that height differs, a block up to it does not verify, or the chain is shorter than the digest", id, height)}, nil
	}
	return nil, nil
}

// digestFailedRuns lists the records of the extension (kingres.ledger_verification of the user database) whose task failed its check against a digest
// (CodeDigestCheck). The extension cannot be told to record such a run as failed without a new extension version, so the control plane remembers it.
func (o *Ops) digestFailedRuns(ctx context.Context, db string, c execer) ([]int64, error) {
	ch, err := chainOf(ctx, c)
	if err != nil {
		return nil, err
	}
	out := []int64{}
	err = o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT v.extension_id FROM `+verifyTable+` v JOIN kingres_cp.task t ON t.id = v.task_id
			WHERE v.database_name = $1 AND v.chain_id = $2 AND v.shard_group_id = $3 AND t.error->>'code' = $4`, db, ch.id, ch.group, CodeDigestCheck)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		return err
	})
	return out, err
}

// CheckLedgerDigestWiring fails when exactly one of LedgerDigests and LedgerDigestByID is set: the list would show the ids of the stored digests of the cluster and a
// verification would look them up in the extension's table of one group (or the other way round), and the two kinds of id differ.
func (o *Ops) CheckLedgerDigestWiring() error {
	if (o.LedgerDigests == nil) != (o.LedgerDigestByID == nil) {
		return errors.New("ops: LedgerDigests and LedgerDigestByID must be set together")
	}
	return nil
}
