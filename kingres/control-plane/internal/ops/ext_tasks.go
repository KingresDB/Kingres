// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The tasks extension.install, extension.update and extension.remove (phase 15, design "Cluster-wide install, upgrade and removal"). kingresd checks the
// registry, the bundled files and the requirements of every server, then asks the sharding extension to make the change on every node in one distributed
// transaction (clusterExt, the seam of the extension side), then reads every server back. The extension side does not exist yet: on a server that lacks it
// the request is 422 unsupported_operation before a task is made.

// Task kinds.
const (
	KindExtensionInstall = "extension.install"
	KindExtensionUpdate  = "extension.update"
	KindExtensionRemove  = "extension.remove"
)

// Kinds of ApplyLocal of the extension tasks.
const (
	// ApplyExtensionPackages: the bundled files and the package of the extension on this server are as the registry says.
	ApplyExtensionPackages = "extension.package-check"
	// ApplyExtensionRequirements: the libraries are loaded, the extensions it requires are installed.
	ApplyExtensionRequirements = "extension.requirements"
	// ApplyExtensionReadBack: the extension is (or is not) installed in the database at the version.
	ApplyExtensionReadBack = "extension.readback"
)

// clusterExt is the interface of the sharding extension of phase 15 (the extension side) that the tasks use through the map group primary. The functions
// are those of the design: kingres.switch_extension_on(name, version, schema) and kingres.switch_extension_off(name) (the ones the SQL hook calls too),
// kingres.update_extension(name, version) (an assumption of this code, the design names no function for the update) and kingres.create_restore_point(name)
// (phase 5). Available says whether the sharding extension of the cluster has them.
type clusterExt interface {
	Available(ctx context.Context, db string) (bool, error)
	// EnsureGrants checks the grants that the install of the extension makes (postInstallGrants) and makes the missing ones.
	EnsureGrants(ctx context.Context, db, name string) error
	SwitchOn(ctx context.Context, db, name, version, schema string) error
	Update(ctx context.Context, db, name, version string) error
	SwitchOff(ctx context.Context, db, name string) error
	RestorePoint(ctx context.Context, name string) (string, error)
}

type pgClusterExt struct{ o *Ops }

func (o *Ops) clusterExt() clusterExt {
	if o.clusterExtOverride != nil {
		return o.clusterExtOverride
	}
	return pgClusterExt{o: o}
}

func (p pgClusterExt) run(ctx context.Context, db, sql string, args ...any) error {
	if p.o.Service == nil {
		return problem.New(problem.UnsupportedOp, "This server has no managed instance.")
	}
	c, err := p.o.Service.ServiceConn(ctx, db)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	// The schema kingres of a database is the tenant's to spoof until it is checked: the functions are called, as the service role, only when the schema is the
	// extension's alone (extguard).
	if _, err := needExt(ctx, c, extguard.Shard, "The sharding extension is not installed in the database "+db+"; the extension functions of phase 15 are not there."); err != nil {
		return err
	}
	_, err = c.Exec(ctx, sql, args...)
	return keProblem(err)
}

// extensionCallProblem maps the errors of the extension functions that are not of the class KE (kingres_shard 0.10): the feature lock that could not be got within
// kingres_shard.feature_lock_timeout (55P03, an operation or an action holds it: try again), a call refused for its isolation level (25001, the role of the service has a
// default_transaction_isolation above read committed) and a caller that is refused (42501 from the checks of the extension; any other permission error is not this). Anything
// else is returned as it is.
func extensionCallProblem(err error, pe *pgconn.PgError) error {
	var code problem.Code
	switch {
	case pe.Code == "55P03" && strings.Contains(pe.Message, "feature lock"):
		code = problem.Conflict
	case pe.Code == "25001" && strings.Contains(pe.Message, "READ COMMITTED"):
		code = problem.ServerRequirementMissing
	case pe.Code == "42501" && (strings.Contains(pe.Message, "for function internal_ext_apply") || strings.Contains(pe.Message, "for function internal_feature_") ||
		strings.HasSuffix(pe.Message, "is for superusers")):
		code = problem.Forbidden
	default:
		return err
	}
	msg := pe.Message
	if pe.Detail != "" {
		msg += ": " + pe.Detail
	}
	switch code {
	case problem.Conflict:
		msg += " (retry the task later)"
	case problem.ServerRequirementMissing:
		msg += " (the service role must run in READ COMMITTED)"
	}
	return extErr(code, "%s (SQLSTATE %s)", clipText(msg), pe.Code)
}

// keProblem turns an error of the sharding extension of the class KE (design, "Refusals") into the problem code that the REST API and the task record:
// KE001 not listed, KE002 refused, KE003 the nodes disagree, KE004 and KE005 a prerequisite or a use that is refused, KE006 and KE007 a feature (in use
// at the switch-on, locked afterwards), KE008 dependents. Any other error is returned as it is.
func keProblem(err error) error {
	var pe *pgconn.PgError
	if err == nil || !errors.As(err, &pe) || len(pe.Code) != 5 {
		return err
	}
	if !strings.HasPrefix(pe.Code, "KE") {
		return extensionCallProblem(err, pe)
	}
	var code problem.Code
	switch pe.Code {
	case ke001:
		code = problem.ExtensionNotListed
	case ke002:
		code = problem.ExtensionRefused
	case ke003:
		code = problem.ExtensionVersionMismatch
	case ke004, "KE005":
		code = problem.ServerRequirementMissing
	case ke006, ke007:
		code = problem.FeatureLocked
	case ke008:
		code = problem.ExtensionHasDependents
	default:
		return err
	}
	msg := pe.Message
	if pe.Detail != "" {
		msg += ": " + pe.Detail
	}
	return extErr(code, "%s (SQLSTATE %s)", clipText(msg), pe.Code)
}

func (p pgClusterExt) Available(ctx context.Context, db string) (bool, error) {
	if p.o.Service == nil {
		return false, nil
	}
	c, err := p.o.Service.ServiceConn(ctx, db)
	if err != nil {
		return false, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	info, err := extPresent(ctx, c, extguard.Shard)
	if err != nil || !info.Present {
		return false, err
	}
	var ok bool
	err = c.QueryRow(ctx, `SELECT to_regprocedure('kingres.switch_extension_on(text,text,text)') IS NOT NULL
		AND to_regprocedure('kingres.switch_extension_off(text)') IS NOT NULL
		AND to_regprocedure('kingres.update_extension(text,text)') IS NOT NULL`).Scan(&ok)
	return ok, err
}

// postInstallGrants are the statements that follow the creation of an extension, in the same transaction, because the extension makes a schema that no role but
// its owner (the service role, a superuser) can use: pg_cron makes the schema cron and gives USAGE on it to nobody, so without this the cluster administrator
// role could not schedule a job. They are fixed text, one entry for each extension, and they are undone by dropping the extension (the schema goes with its grants),
// so switching off needs nothing. What the grant lets a member of kingres_admin do is in the limits of the registry entry and in the guide.
var postInstallGrants = map[string][]postGrant{
	"pg_cron": {{check: "SELECT has_schema_privilege('kingres_admin', 'cron', 'USAGE')", stmt: "GRANT USAGE ON SCHEMA cron TO kingres_admin"}},
}

// postGrant is one grant: the statement, and the query that says (true) that it holds.
type postGrant struct{ check, stmt string }

// EnsureGrants checks the grants of an extension and makes the ones that are missing (a grant is idempotent). switch_extension_on on an extension that exists at the
// same version is itself a no-op that makes the other nodes follow (the sharding extension, kingres.switch_extension_on, "repeating what a node has already done"), so
// a retried SwitchOn runs the grants again; this is the check after it.
func (p pgClusterExt) EnsureGrants(ctx context.Context, db, name string) error {
	grants := postInstallGrants[name]
	if len(grants) == 0 {
		return nil
	}
	if p.o.Service == nil {
		return problem.New(problem.UnsupportedOp, "This server has no managed instance.")
	}
	c, err := p.o.Service.ServiceConn(ctx, db)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	for _, g := range grants {
		var ok bool
		if err := c.QueryRow(ctx, g.check).Scan(&ok); err != nil {
			return extErr(problem.ServerRequirementMissing, "the grant of %s cannot be checked: %s (SQLSTATE KE004)", name, clipText(err.Error()))
		}
		if ok {
			continue
		}
		if _, err := c.Exec(ctx, g.stmt); err != nil {
			return extErr(problem.ServerRequirementMissing, "the grant of %s is missing and cannot be made: %s (SQLSTATE KE004)", name, clipText(err.Error()))
		}
		if err := c.QueryRow(ctx, g.check).Scan(&ok); err != nil || !ok {
			return extErr(problem.ServerRequirementMissing, "the grant of %s is still missing after it was made (SQLSTATE KE004)", name)
		}
	}
	return nil
}

func (p pgClusterExt) SwitchOn(ctx context.Context, db, name, version, schema string) error {
	const call = `SELECT kingres.switch_extension_on($1, NULLIF($2, ''), NULLIF($3, ''))`
	grants := postInstallGrants[name]
	if len(grants) == 0 {
		return p.run(ctx, db, call, name, version, schema)
	}
	if p.o.Service == nil {
		return problem.New(problem.UnsupportedOp, "This server has no managed instance.")
	}
	c, err := p.o.Service.ServiceConn(ctx, db)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	if _, err := needExt(ctx, c, extguard.Shard, "The sharding extension is not installed in the database "+db+"; the extension functions of phase 15 are not there."); err != nil {
		return err
	}
	tx, err := c.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, call, name, version, schema); err != nil {
		return keProblem(err)
	}
	for _, g := range grants {
		if _, err := tx.Exec(ctx, g.stmt); err != nil {
			return keProblem(err)
		}
	}
	return keProblem(tx.Commit(ctx))
}

func (p pgClusterExt) Update(ctx context.Context, db, name, version string) error {
	return p.run(ctx, db, `SELECT kingres.update_extension($1, $2)`, name, version)
}

func (p pgClusterExt) SwitchOff(ctx context.Context, db, name string) error {
	return p.run(ctx, db, `SELECT kingres.switch_extension_off($1)`, name)
}

func (p pgClusterExt) RestorePoint(ctx context.Context, name string) (string, error) {
	if err := p.run(ctx, "postgres", `SELECT kingres.create_restore_point($1)`, name); err != nil {
		return "", err
	}
	return name, nil
}

// extTaskParams is the input of the three tasks.
type extTaskParams struct {
	Database string   `json:"database"`
	Name     string   `json:"name"`
	Version  string   `json:"version"`
	Schema   string   `json:"schema"`
	Servers  []string `json:"servers"`
	Major    int      `json:"major"`
	Actor    string   `json:"actor"`
	// Unsupported is true when the extension is not in the registry and the escape hatch let the request through.
	Unsupported bool `json:"unsupported"`
	// Current is the installed version (update, remove).
	Current string `json:"current"`
	// Reason is the reason that the administrator gave for an untrusted language (audited), and RevokePublic says that the install revokes USAGE of the
	// language from PUBLIC on every server (the trusted plperl).
	Reason       string `json:"reason,omitempty"`
	RevokePublic bool   `json:"revokePublic,omitempty"`
	// Own marks the update of an extension of KingresDB itself (kingres_shard, ...) to the version of the package on every server (issue 90).
	Own bool `json:"own,omitempty"`
}

const (
	stepExtRegistry = "Check the registry"
	stepExtPackages = "Check the packages on server %s"
	stepExtRequire  = "Check the requirements on server %s"
	stepExtCreate   = "Create the extension on every node"
	stepExtUpdate   = "Update the extension on every node"
	stepExtRestore  = "Take a restore point"
	stepExtVersion  = "Check the version path"
	stepExtRead     = "Read back on server %s"
	stepExtRecord   = "Record the extension"
	stepExtDepends  = "Check the dependents"
	stepExtDrop     = "Drop the extension on every node"
	stepExtRecordRm = "Record the removal"
)

func (o *Ops) extDefinitions() []task.Definition {
	perServer := func(p extTaskParams, format string, f func(ctx context.Context, env *task.Env, server string) error) []task.Step {
		var steps []task.Step
		for _, s := range p.Servers {
			steps = append(steps, task.Step{Name: fmt.Sprintf(format, s), Interruptible: true, Run: func(ctx context.Context, env *task.Env) error { return f(ctx, env, s) }})
		}
		return steps
	}
	common := func(p extTaskParams) []task.Step {
		steps := []task.Step{{Name: stepExtRegistry, Interruptible: true, Run: o.stepExtRegistry}}
		steps = append(steps, perServer(p, stepExtPackages, o.stepExtPackages)...)
		return append(steps, perServer(p, stepExtRequire, o.stepExtRequirements)...)
	}
	return []task.Definition{
		{Kind: KindExtensionInstall, Dynamic: func(in json.RawMessage) ([]task.Step, error) {
			p, err := rawInput[extTaskParams](in)
			if err != nil {
				return nil, err
			}
			steps := append(common(p), task.Step{Name: stepExtCreate, Run: o.stepExtCreate})
			steps = append(steps, perServer(p, stepExtRead, o.stepExtReadBack)...)
			return append(steps, task.Step{Name: stepExtRecord, Run: o.stepExtRecord}), nil
		}},
		{Kind: KindExtensionUpdate, Dynamic: func(in json.RawMessage) ([]task.Step, error) {
			p, err := rawInput[extTaskParams](in)
			if err != nil {
				return nil, err
			}
			if p.Own {
				steps := []task.Step{{Name: stepExtUpdate, Run: o.stepExtUpdateOwn}}
				steps = append(steps, perServer(p, stepExtRead, o.stepExtReadBack)...)
				return append(steps, task.Step{Name: stepExtRecord, Run: o.stepExtRecord}), nil
			}
			steps := append(common(p), task.Step{Name: stepExtVersion, Interruptible: true, Run: o.stepExtVersionPath}, task.Step{Name: stepExtRestore, Run: o.stepExtRestorePoint},
				task.Step{Name: stepExtUpdate, Run: o.stepExtUpdate})
			steps = append(steps, perServer(p, stepExtRead, o.stepExtReadBack)...)
			return append(steps, task.Step{Name: stepExtRecord, Run: o.stepExtRecord}), nil
		}},
		{Kind: KindExtensionRemove, Dynamic: func(in json.RawMessage) ([]task.Step, error) {
			p, err := rawInput[extTaskParams](in)
			if err != nil {
				return nil, err
			}
			steps := []task.Step{{Name: stepExtDepends, Interruptible: true, Run: o.stepExtDependents}, {Name: stepExtDrop, Run: o.stepExtDrop}}
			steps = append(steps, perServer(p, stepExtRead, o.stepExtReadBack)...)
			return append(steps, task.Step{Name: stepExtRecordRm, Run: o.stepExtRecord}), nil
		}},
	}
}

// ---------------------------------------------------------------- the local side (ApplyLocal)

type extCheckOp struct {
	Database string `json:"database"`
	Name     string `json:"name"`
	Version  string `json:"version,omitempty"`
	// Present says, for the read back, whether the extension must be installed (false after a removal).
	Present     bool `json:"present"`
	Unsupported bool `json:"unsupported,omitempty"`
	// Grants asks the read back to check the grants that the install makes (postInstallGrants) on the server that answers, and to make the missing ones there. The
	// server that holds the extension makes them through its own service connection, so the task needs no leader that is the primary of the map group.
	Grants bool `json:"grants,omitempty"`
	// RevokePublic asks the read back to revoke USAGE of the language from PUBLIC on the server that answers (idempotent).
	RevokePublic bool `json:"revokePublic,omitempty"`
}

// packagesLocal is ApplyExtensionPackages on this server: the package has the extension and its bundled files match the registry. A missing file or
// package is KE004, another digest is KE003.
func (o *Ops) packagesLocal(ctx context.Context, p extCheckOp) error {
	e, listed := o.registry().Lookup(p.Name)
	if !listed {
		if r, ok := o.registry().RefusedBy(p.Name); ok {
			return extErr(problem.ExtensionRefused, "the extension %s belongs to the refused extension %s (SQLSTATE KE002)", p.Name, r.Name)
		}
		if p.Unsupported && o.ExtAllowUnlisted {
			return nil // the escape hatch: nothing is known about its files
		}
		return extErr(problem.ExtensionNotListed, "the extension %s is not in the registry (SQLSTATE KE001)", p.Name)
	}
	if !e.Installable() {
		return extErr(problem.ExtensionRefused, "the extension %s is refused: %s (SQLSTATE KE002)", p.Name, e.Reason)
	}
	st, err := o.extReaderOrDefault().ServerState(ctx, o.ServerHost, p.Database, e.FilePaths())
	if err != nil {
		return extErr(problem.ServerRequirementMissing, "server %s cannot be read: %s (SQLSTATE KE004)", o.ServerHost, problemText(err))
	}
	if !e.Bundled {
		return extErr(problem.ExtensionNotListed, "the extension %s is not bundled in this package of KingresDB (SQLSTATE KE001)", p.Name)
	}
	if _, ok := st.Available[p.Name]; !ok {
		return extErr(problem.ServerRequirementMissing, "the package of server %s does not contain %s%s (SQLSTATE KE004)", o.ServerHost, p.Name, inPackage(e))
	}
	if p.Version != "" && !e.HasVersion(st.Major, p.Version) {
		return extErr(problem.ExtensionNotListed, "version %s of %s is not tested for PostgreSQL %d (SQLSTATE KE001)", p.Version, p.Name, st.Major)
	}
	switch state, detail := e.CheckFilesPlatform(st.Major, st.platform(), st.Digests); {
	case len(e.FilesForPlatform(st.Major, st.platform())) > 0 && st.DigestsErr != "":
		return extErr(problem.ServerRequirementMissing, "the files of %s on server %s could not be read (SQLSTATE KE004)", p.Name, o.ServerHost)
	case state == extregistry.DigestMissing:
		return extErr(problem.ServerRequirementMissing, "server %s: %s (SQLSTATE KE004)", o.ServerHost, detail)
	case state == extregistry.DigestMismatch:
		return extErr(problem.ExtensionVersionMismatch, "server %s: %s (SQLSTATE KE003)", o.ServerHost, detail)
	}
	return nil
}

// requirementsLocal is ApplyExtensionRequirements on this server.
func (o *Ops) requirementsLocal(ctx context.Context, p extCheckOp) error {
	e, listed := o.registry().Lookup(p.Name)
	if !listed {
		return nil
	}
	st, err := o.extReaderOrDefault().ServerState(ctx, o.ServerHost, p.Database, nil)
	if err != nil {
		return extErr(problem.ServerRequirementMissing, "server %s cannot be read (SQLSTATE KE004)", o.ServerHost)
	}
	if e.NeedsPreload {
		for _, l := range e.Preload {
			if !hasLib(st.Preload, l) {
				return extErr(problem.ServerRequirementMissing, "the library %s is not loaded on server %s: add it on the Preload page and restart the servers (SQLSTATE KE004)", l, o.ServerHost)
			}
		}
	}
	for _, r := range e.Requires {
		if _, ok := st.Installed[r]; !ok {
			return extErr(problem.ServerRequirementMissing, "server %s: %s needs %s installed first (SQLSTATE KE004)", o.ServerHost, p.Name, r)
		}
	}
	return nil
}

// readBackLocal is ApplyExtensionReadBack on this server.
func (o *Ops) readBackLocal(ctx context.Context, p extCheckOp) error {
	st, err := o.extReaderOrDefault().ServerState(ctx, o.ServerHost, p.Database, nil)
	if err != nil {
		return err
	}
	in, ok := st.Installed[p.Name]
	switch {
	case p.Present && !ok:
		return extErr(problem.ExtensionMissing, "%s is not installed on server %s", p.Name, o.ServerHost)
	case p.Present && p.Version != "" && in.Version != p.Version:
		return extErr(problem.ExtensionVersionMismatch, "server %s has %s %s, expected %s (SQLSTATE KE003)", o.ServerHost, p.Name, in.Version, p.Version)
	case !p.Present && ok:
		return extErr(problem.ExtensionHasDependents, "%s is still installed on server %s", p.Name, o.ServerHost)
	}
	if p.Grants && p.Present && len(postInstallGrants[p.Name]) > 0 {
		if err := o.clusterExt().EnsureGrants(ctx, p.Database, p.Name); err != nil {
			return err
		}
	}
	if p.RevokePublic && p.Present {
		if err := o.revokePublicUsage(ctx, p.Database, p.Name); err != nil {
			return err
		}
	}
	return nil
}

func (o *Ops) applyExtTaskKind(ctx context.Context, kind string, raw []byte) (bool, error) {
	switch kind {
	case ApplyExtensionPackages, ApplyExtensionRequirements, ApplyExtensionReadBack:
	default:
		return false, nil
	}
	var p extCheckOp
	if err := strictJSON(raw, &p); err != nil {
		return true, err
	}
	if !dbNameRE.MatchString(p.Database) || protectedDB[p.Database] && p.Database != "postgres" || !extNameRE.MatchString(p.Name) {
		return true, errors.New("this database or extension cannot be handled")
	}
	var err error
	switch kind {
	case ApplyExtensionPackages:
		err = o.packagesLocal(ctx, p)
	case ApplyExtensionRequirements:
		err = o.requirementsLocal(ctx, p)
	default:
		err = o.readBackLocal(ctx, p)
	}
	var ee *extError
	if errors.As(err, &ee) {
		return true, ee.callError()
	}
	return true, err
}

// ---------------------------------------------------------------- the steps

func (o *Ops) stepExtRegistry(ctx context.Context, env *task.Env) error {
	p, err := inputOf[extTaskParams](env.Task)
	if err != nil {
		return err
	}
	e, listed := o.registry().Lookup(p.Name)
	if r, ok := o.registry().RefusedBy(p.Name); !listed && ok {
		return extErr(problem.ExtensionRefused, "the extension %s belongs to the refused extension %s (SQLSTATE KE002)", p.Name, r.Name)
	}
	switch {
	case !listed && p.Unsupported && o.ExtAllowUnlisted:
		_ = env.SetDetail(ctx, "not in the registry: accepted as unsupported by the escape hatch of the configuration file")
		return nil
	case !listed:
		return extErr(problem.ExtensionNotListed, "the extension %s is not in the registry (SQLSTATE KE001)", p.Name)
	case !e.Installable():
		return extErr(problem.ExtensionRefused, "the extension %s is refused: %s (SQLSTATE KE002)", p.Name, e.Reason)
	}
	return nil
}

func (o *Ops) extCheckOpOf(p extTaskParams, present bool) extCheckOp {
	return extCheckOp{Database: p.Database, Name: p.Name, Version: p.Version, Present: present, Unsupported: p.Unsupported, RevokePublic: present && p.RevokePublic}
}

func (o *Ops) stepExtPackages(ctx context.Context, env *task.Env, server string) error {
	p, err := inputOf[extTaskParams](env.Task)
	if err != nil {
		return err
	}
	op := o.extCheckOpOf(p, true)
	return o.onEveryServer(ctx, env, []string{server}, "check the packages",
		func() error { return o.packagesLocal(ctx, op) },
		func(s string) error { return o.Fanout.Apply(ctx, s, ApplyExtensionPackages, op) })
}

func (o *Ops) stepExtRequirements(ctx context.Context, env *task.Env, server string) error {
	p, err := inputOf[extTaskParams](env.Task)
	if err != nil {
		return err
	}
	op := o.extCheckOpOf(p, true)
	return o.onEveryServer(ctx, env, []string{server}, "check the requirements",
		func() error { return o.requirementsLocal(ctx, op) },
		func(s string) error { return o.Fanout.Apply(ctx, s, ApplyExtensionRequirements, op) })
}

func (o *Ops) stepExtCreate(ctx context.Context, env *task.Env) error {
	p, err := inputOf[extTaskParams](env.Task)
	if err != nil {
		return err
	}
	ce := o.clusterExt()
	if ok, err := ce.Available(ctx, p.Database); err != nil || !ok {
		return unsupportedExt()
	}
	if err := ce.SwitchOn(ctx, p.Database, p.Name, p.Version, p.Schema); err != nil {
		return err
	}
	// The extension follows to the nodes that the catalogue of the database lists. A server that the catalogue lacks (a group primary that was never registered, issue 90)
	// would stay without it while this step said done: register the primaries, ask again, and fail here, by the name of the server, when one still lacks it.
	lack := o.serversLackingExt(ctx, p)
	reason := ""
	if len(lack) > 0 && o.EnsureCatalogPrimaries != nil {
		if err := o.EnsureCatalogPrimaries(ctx, p.Database); err != nil {
			reason = " (registering the group primaries failed: " + clipText(err.Error()) + ")"
		} else {
			if err := ce.SwitchOn(ctx, p.Database, p.Name, p.Version, p.Schema); err != nil {
				return err
			}
			lack = o.serversLackingExt(ctx, p)
		}
	}
	if len(lack) > 0 {
		return extErr(problem.ServerRequirementMissing, "%s was not made on server %s: the catalogue of the sharding extension in database %s does not list it as a node%s (SQLSTATE KE004)", p.Name, strings.Join(lack, ", "), p.Database, reason)
	}
	return nil
}

func (o *Ops) stepExtUpdate(ctx context.Context, env *task.Env) error {
	p, err := inputOf[extTaskParams](env.Task)
	if err != nil {
		return err
	}
	ce := o.clusterExt()
	if ok, err := ce.Available(ctx, p.Database); err != nil || !ok {
		return unsupportedExt()
	}
	return ce.Update(ctx, p.Database, p.Name, p.Version)
}

func (o *Ops) stepExtDrop(ctx context.Context, env *task.Env) error {
	p, err := inputOf[extTaskParams](env.Task)
	if err != nil {
		return err
	}
	ce := o.clusterExt()
	if ok, err := ce.Available(ctx, p.Database); err != nil || !ok {
		return unsupportedExt()
	}
	return ce.SwitchOff(ctx, p.Database, p.Name)
}

func (o *Ops) stepExtRestorePoint(ctx context.Context, env *task.Env) error {
	p, err := inputOf[extTaskParams](env.Task)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("ext-%s-%d", strings.ReplaceAll(p.Name, "-", "_"), env.Task.ID)
	got, err := o.clusterExt().RestorePoint(ctx, name)
	if err != nil {
		return err
	}
	_ = env.SetDetail(ctx, "restore point "+got)
	return nil
}

// stepExtVersionPath: the target version must be one the registry lists and above the installed one (a downgrade has no tested path).
func (o *Ops) stepExtVersionPath(ctx context.Context, env *task.Env) error {
	p, err := inputOf[extTaskParams](env.Task)
	if err != nil {
		return err
	}
	return o.versionPath(p)
}

func (o *Ops) versionPath(p extTaskParams) error {
	e, listed := o.registry().Lookup(p.Name)
	if !listed {
		if p.Unsupported {
			return nil
		}
		return extErr(problem.ExtensionNotListed, "the extension %s is not in the registry (SQLSTATE KE001)", p.Name)
	}
	if !e.HasVersion(p.Major, p.Version) {
		return extErr(problem.ExtensionNotListed, "version %s of %s is not tested for PostgreSQL %d (SQLSTATE KE001)", p.Version, p.Name, p.Major)
	}
	if compareVersions(p.Version, p.Current) <= 0 {
		return extErr(problem.ExtensionVersionMismatch, "the registry has no tested path from %s %s to %s (SQLSTATE KE003)", p.Name, p.Current, p.Version)
	}
	return nil
}

func (o *Ops) stepExtReadBack(ctx context.Context, env *task.Env, server string) error {
	p, err := inputOf[extTaskParams](env.Task)
	if err != nil {
		return err
	}
	present := env.Task.Kind != KindExtensionRemove
	// An extension with the placement map group exists on the primary of the map group only (the other servers get it through the replication of the map group
	// itself, when they hold a standby of it): the server that holds the primary of the map group is read back (it must have the extension, or lack it after a
	// removal), the others are not asked to hold it or to lack it.
	if e, listed := o.registry().Lookup(p.Name); listed && e.Placement == extregistry.PlacementMapGroup {
		ms, merr := o.mapGroupServer(ctx, p.Servers)
		if merr != nil {
			return extErr(problem.ServerRequirementMissing, "%s: the read back cannot say where the extension must be, so it says nothing (SQLSTATE KE004)", clipText(merr.Error()))
		}
		if server != ms {
			_ = env.SetDetail(ctx, "placement map group: the extension is on the primary of the map group only, read back on server "+ms)
			return nil
		}
	}
	op := o.extCheckOpOf(p, present)
	if present && p.Version == "" {
		op.Version = ""
	}
	// The grants that the install makes (USAGE on the schema cron for kingres_admin) are checked on the server that holds the extension, and made again when one is
	// missing: an install that a retry found already created, or an extension that was made another way, would otherwise stay without the grant. When that server is
	// not the one that runs the task (a failover or a switchover moved the map group), the check goes to it through the same call as the read back, and a server that
	// cannot be reached fails the step by its name.
	op.Grants = present && len(postInstallGrants[p.Name]) > 0
	if !op.Grants || server == o.ServerHost {
		return o.onEveryServer(ctx, env, []string{server}, "read the extension back",
			func() error { return o.readBackLocal(ctx, op) },
			func(s string) error { return o.Fanout.Apply(ctx, s, ApplyExtensionReadBack, op) })
	}
	if o.Fanout == nil {
		return errNoInternalAPI(server)
	}
	err = o.onServerWithin(ctx, env, server, "read the extension back", grantServerWait,
		func() error { return o.Fanout.Apply(ctx, server, ApplyExtensionReadBack, op) })
	var wl *serverWaitError
	if errors.As(err, &wl) {
		return extErr(problem.ServerRequirementMissing, "the grants of %s cannot be checked: server %s, which holds the extension, did not answer for %s (%s) (SQLSTATE KE004)", p.Name, server, grantServerWait.Round(time.Second), clipText(wl.err.Error()))
	}
	return asExtError(server, err)
}

// grantServerWait is how long the check of the grants waits for the server that holds the extension when that is not the server that runs the task.
var grantServerWait = 2 * time.Minute

// stepExtRecord: the record is kept by the sharding extension (kingres.extension_registry) in the same transaction as the change; this step names it.
func (o *Ops) stepExtRecord(ctx context.Context, env *task.Env) error {
	if o.RefreshExtensionAlerts != nil {
		// the alert text names the servers: it must not stay as it was before the task; it reads every server, so it is bounded and never holds the end of the task
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		o.RefreshExtensionAlerts(rctx)
		cancel()
	}
	_ = env.SetDetail(ctx, "recorded by the sharding extension in kingres.extension_registry")
	return nil
}

func (o *Ops) stepExtDependents(ctx context.Context, env *task.Env) error {
	p, err := inputOf[extTaskParams](env.Task)
	if err != nil {
		return err
	}
	g := o.gather(ctx, p.Database, nil)
	total, items, err := o.dependentsAll(ctx, p.Database, p.Name, g)
	if err != nil {
		return extErr(problem.ServerRequirementMissing, "the dependents of %s cannot be read on every server: %s (SQLSTATE KE004)", p.Name, clipText(err.Error()))
	}
	if total > 0 {
		names := make([]string, 0, len(items))
		for _, d := range items[:min(len(items), 5)] {
			names = append(names, d.Name)
		}
		return extErr(problem.ExtensionHasDependents, "%s is used by %d objects, for example %s (SQLSTATE KE008)", p.Name, total, strings.Join(names, ", "))
	}
	return nil
}

func unsupportedExt() error {
	return problem.New(problem.UnsupportedOp, "The sharding extension of this cluster has no cluster-wide install of extensions yet (phase 15, extension side).")
}

// ---------------------------------------------------------------- the requests

// blockerProblem turns the first blocker of a plan into the problem of the contract.
// reasonsOf turns blockers into the entries of Problem.reasons (the shape of Problem.blockers: code, object, message): one entry for each object of a blocker, and
// one with the name of the extension for a blocker that has none.
func reasonsOf(name string, bl []api.SwitchBlocker) []api.TableBlocker {
	out := []api.TableBlocker{}
	for _, b := range bl {
		if len(b.Objects) == 0 {
			out = append(out, api.TableBlocker{Code: b.Code, Object: name, Message: b.Reason})
		}
		for _, o := range b.Objects {
			out = append(out, api.TableBlocker{Code: b.Code, Object: o, Message: b.Reason})
		}
	}
	return out
}

func blockerProblem(name string, bl []api.SwitchBlocker) error {
	if len(bl) == 0 {
		return nil
	}
	b := bl[0]
	detail := b.Reason
	if b.SQLState != nil {
		detail += " (SQLSTATE " + *b.SQLState + ")"
	}
	var p *problem.Problem
	switch b.Code {
	case blkNotListed, blkNotBundled:
		p = problem.New(problem.ExtensionNotListed, detail)
	case blkRefused:
		p = problem.New(problem.ExtensionRefused, detail)
	case blkFeatureInUse, blkFeatureLocked:
		p = problem.New(problem.FeatureLocked, detail)
	case blkFilesDiffer, blkVersionDiffer:
		p = problem.New(problem.ExtensionVersionMismatch, detail)
	case blkDependents:
		p = problem.New(problem.ExtensionHasDependents, detail)
	case blkUnsupported:
		p = problem.New(problem.UnsupportedOp, detail)
	case blkInstalled:
		p = problem.New(problem.AlreadyExists, detail)
	case blkNotInstalled:
		p = problem.New(problem.NotFound, detail)
	default:
		p = problem.New(problem.ServerRequirementMissing, detail)
	}
	p.Reasons = reasonsOf(name, bl)
	return p
}

// extBusy refuses a second extension task on the same extension of the database.
func (o *Ops) extBusy(ctx context.Context, db, name string) error {
	if eng := o.Engine(); eng != nil {
		for _, k := range []string{KindExtensionInstall, KindExtensionUpdate, KindExtensionRemove} {
			if yes, _ := eng.ActiveFor(ctx, k, "extension", ExtensionSubject(db, name)); yes {
				return problem.New(problem.OperationInProgress, "Another extension task runs on this extension; wait until it has finished.")
			}
		}
	}
	return nil
}

func (o *Ops) extTaskPrepare(ctx context.Context, actor, db, name, version, schema string, on, update bool) (extTaskParams, []api.SwitchBlocker, error) {
	p := extTaskParams{Database: db, Name: name, Version: version, Schema: schema, Actor: actor}
	if err := o.checkDatabase(ctx, db); err != nil {
		return p, nil, err
	}
	if !extNameRE.MatchString(name) {
		return p, nil, problem.Validation("The request is invalid.", field("/name", "is not a valid extension name", "pattern"))
	}
	if err := checkExtensionArgs(version, schema); err != nil {
		return p, nil, err
	}
	e, listed := o.registry().Lookup(name)
	p.Unsupported = !listed && on && o.ExtAllowUnlisted
	f, err := o.facts(ctx, db, name, e, listed, on, version)
	if err != nil {
		return p, nil, err
	}
	f.schema, f.updating = schema, update
	p.Major = f.major
	p.Current = installedVersion(f.g, name)
	p.Servers = []string{o.ServerHost}
	for _, s := range f.g.states[1:] {
		p.Servers = append(p.Servers, s.Server)
	}
	if on {
		bl := o.onBlockers(name, e, listed, f)
		// An extension that exists on some servers only is completed: made on the others at the version and in the schema that exist, never at another one.
		if sp := spreadOf(f.g, name, e, listed); len(bl) == 0 && !update && sp.partial() && sp.consistent() {
			p.Version, p.Schema = sp.versions[0], sp.schemas[0]
		}
		return p, bl, nil
	}
	return p, o.offBlockers(name, f), nil
}

// PrepareInstallExtension validates installDatabaseExtension and returns the task input. A refusal comes before anything else; a cluster without the extension
// side of phase 15 is 422 unsupported_operation after every other check has passed, so a refused request always says why it is refused.
func (o *Ops) PrepareInstallExtension(ctx context.Context, actor, db string, req api.InstallExtensionRequest) (any, error) {
	name := req.Name
	// The escape hatch for unlisted extensions does not reach the untrusted languages: they need the confirmation and the reason of languageGate (review L2).
	_, listedName := o.registry().Lookup(name)
	if err := refuseUnlistedUntrustedLanguage(name, listedName); err != nil {
		return nil, err
	}
	p, bl, err := o.extTaskPrepare(ctx, actor, db, name, req.Version, req.Schema, true, false)
	if err != nil {
		return nil, err
	}
	if err := blockerProblem(name, bl); err != nil {
		return nil, err
	}
	// A language needs the confirmation and the reason of the request, checked here and not only in the console (phase 16, section 4.4 item 2).
	entry, listed := o.registry().Lookup(name)
	if listed {
		if err := languageGate(entry, req.AcknowledgeUntrustedLanguage, req.Reason); err != nil {
			return nil, err
		}
		p.RevokePublic = entry.RevokePublicUsage
		if entry.NeedsLanguageConfirmation() != "" {
			p.Reason = strings.TrimSpace(req.Reason)
		}
	}
	if err := o.extBusy(ctx, db, name); err != nil {
		return nil, err
	}
	if ok, err := o.clusterExt().Available(ctx, db); err != nil || !ok {
		return nil, unsupportedExt()
	}
	if p.Unsupported {
		o.Log.Warn("an extension that the registry does not list is installed through the escape hatch", "extension", req.Name, "database", db, "actor", actor, "unsupported", true)
	}
	if listed && entry.UntrustedLanguage {
		o.auditAs(ctx, actor, "language.untrusted.enable", map[string]any{"language": name, "database": db, "reason": p.Reason, "servers": p.Servers})
	}
	return p, nil
}

// PrepareUpdateExtension validates updateDatabaseExtension.
func (o *Ops) PrepareUpdateExtension(ctx context.Context, actor, db, name string, req api.UpdateExtensionRequest) (any, error) {
	if req.Version == "" {
		return nil, problem.Validation("The request is invalid.", field("/version", "is required", "required"))
	}
	if _, listed := o.registry().Lookup(name); !listed && ownExtensions[name] {
		return o.ownExtensionUpdate(ctx, actor, db, name, req.Version)
	}
	// An update is checked like an install (the registry, the packages, the servers, the version), and the extension must be installed. What depends on it
	// is no obstacle: an update keeps the objects, it is the removal that is refused while there are dependents.
	p, bl, err := o.extTaskPrepare(ctx, actor, db, name, req.Version, "", true, true)
	if err != nil {
		return nil, err
	}
	if p.Current == "" {
		return nil, problem.New(problem.NotFound, fmt.Sprintf("The extension %s is not installed in database %s.", name, db))
	}
	var on []api.SwitchBlocker
	for _, b := range bl {
		if b.Code != blkInstalled {
			on = append(on, b)
		}
	}
	if err := blockerProblem(name, on); err != nil {
		return nil, err
	}
	if err := o.versionPath(p); err != nil {
		var ee *extError
		if errors.As(err, &ee) {
			return nil, problem.New(ee.code, ee.msg)
		}
		return nil, err
	}
	if err := o.extBusy(ctx, db, name); err != nil {
		return nil, err
	}
	if ok, err := o.clusterExt().Available(ctx, db); err != nil || !ok {
		return nil, unsupportedExt()
	}
	return p, nil
}

// PrepareRemoveExtension validates removeDatabaseExtension without dryRun.
func (o *Ops) PrepareRemoveExtension(ctx context.Context, actor, db, name string) (any, error) {
	return o.PrepareRemoveExtensionWithReason(ctx, actor, db, name, "")
}

// PrepareRemoveExtensionWithReason is PrepareRemoveExtension with the reason that the administrator gave (audited for an untrusted language).
func (o *Ops) PrepareRemoveExtensionWithReason(ctx context.Context, actor, db, name, reason string) (any, error) {
	p, bl, err := o.extTaskPrepare(ctx, actor, db, name, "", "", false, false)
	if err != nil {
		return nil, err
	}
	if err := blockerProblem(name, bl); err != nil {
		return nil, err
	}
	reason = strings.TrimSpace(reason)
	if len(reason) > languageReasonMax {
		return nil, problem.Validation("The request is invalid.", field("/reason", fmt.Sprintf("must be at most %d characters", languageReasonMax), "out_of_range"))
	}
	entry, listed := o.registry().Lookup(name)
	if listed && entry.UntrustedLanguage {
		p.Reason = reason
	}
	if err := o.extBusy(ctx, db, name); err != nil {
		return nil, err
	}
	if ok, err := o.clusterExt().Available(ctx, db); err != nil || !ok {
		return nil, unsupportedExt()
	}
	if listed && entry.UntrustedLanguage {
		o.auditAs(ctx, actor, "language.untrusted.disable", map[string]any{"language": name, "database": db, "reason": reason, "servers": p.Servers})
	}
	return p, nil
}

// PlanRemoveExtension is removeDatabaseExtension with dryRun.
func (o *Ops) PlanRemoveExtension(ctx context.Context, db, name string) (api.ExtensionRemovalPlan, error) {
	out := api.ExtensionRemovalPlan{ExtensionName: name, Dependents: []api.ExtensionDependent{}}
	if err := o.checkDatabase(ctx, db); err != nil {
		return out, err
	}
	if !extNameRE.MatchString(name) {
		return out, problem.New(problem.NotFound, "No such extension name.")
	}
	g := o.gather(ctx, db, nil)
	if !installedAnywhere(g, name) {
		return out, problem.New(problem.NotFound, fmt.Sprintf("The extension %s is not installed in database %s.", name, db))
	}
	if ownExtensions[name] {
		return out, problem.New(problem.ExtensionRefused, name+" is a part of KingresDB and is not removed here (SQLSTATE KE002).")
	}
	n, items, err := o.dependentsAll(ctx, db, name, g)
	if err != nil {
		return out, problem.New(problem.ServerRequirementMissing, fmt.Sprintf("The dependents of %s cannot be read on every server: %s (SQLSTATE KE004)", name, clipText(err.Error())))
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	out.Count, out.Dependents, out.CanRemove = n, items, n == 0
	if out.Dependents == nil {
		out.Dependents = []api.ExtensionDependent{}
	}
	return out, nil
}

// ExtensionSubject is the subject id of an extension task.
func ExtensionSubject(db, name string) string { return db + "/" + name }

// UnsupportedExtensionTask says whether the input that PrepareInstallExtension returned is for an extension that the registry does not list and that the
// escape hatch of the configuration file let through: the handler puts the flag into the audit event.
func UnsupportedExtensionTask(in any) bool {
	p, ok := in.(extTaskParams)
	return ok && p.Unsupported
}

// asProblem turns the error of a step (an extError) into the problem of a request that meets it before a task exists; any other error is left as it is.
func asProblem(err error) error {
	var ee *extError
	if errors.As(err, &ee) {
		return problem.New(ee.code, ee.text())
	}
	return err
}

// ownExtensionUpdate validates the update of an extension of KingresDB itself to the version of the package on the servers (issue 90): no registry, no
// version path; the version must be the default version of the newest package, and the extension must exist in the database.
func (o *Ops) ownExtensionUpdate(ctx context.Context, actor, db, name, version string) (any, error) {
	p := extTaskParams{Database: db, Name: name, Version: version, Actor: actor, Own: true}
	if err := o.checkDatabase(ctx, db); err != nil {
		return nil, err
	}
	g := o.gather(ctx, db, nil)
	if len(g.missing) > 0 {
		ids := make([]string, 0, len(g.missing))
		for _, m := range g.missing {
			ids = append(ids, m.ServerID)
		}
		return nil, problem.New(problem.ExtensionRefused, fmt.Sprintf("A server could not be read (%s), so the update is not started (SQLSTATE KE004).", strings.Join(ids, ", ")))
	}
	if !installedAnywhere(g, name) {
		return nil, problem.New(problem.NotFound, fmt.Sprintf("The extension %s is not installed in database %s.", name, db))
	}
	target := ownTargetVersion(g, name)
	if target == "" || version != target {
		return nil, problem.New(problem.ExtensionVersionMismatch, fmt.Sprintf("%s is a part of KingresDB and is updated to the version of the installed package, %s, not to %q (SQLSTATE KE003).", name, target, version))
	}
	if srv, offered, skew := ownVersionSkew(g, name, target); skew {
		if offered == "" {
			offered = "none"
		}
		return nil, problem.New(problem.ExtensionVersionMismatch, fmt.Sprintf("Server %s offers %s version %s, not %s: the servers run different packages, so the update waits until every server has the same package (SQLSTATE KE003).", srv, name, offered, target))
	}
	p.Major = majorOf(g.states)
	p.Current = installedVersion(g, name)
	p.Servers = []string{o.ServerHost}
	for _, s := range g.states[1:] {
		p.Servers = append(p.Servers, s.Server)
	}
	if err := o.extBusy(ctx, db, name); err != nil {
		return nil, err
	}
	return p, nil
}

// stepExtUpdateOwn updates the extension of KingresDB on every server through the update path of the upgrade (ALTER EXTENSION ... UPDATE as the service role).
func (o *Ops) stepExtUpdateOwn(ctx context.Context, env *task.Env) error {
	p, err := inputOf[extTaskParams](env.Task)
	if err != nil {
		return err
	}
	// Not UpgradeExtensions: it skips the extension when this server lacks it, while the update was accepted because it is installed on some server. The
	// per-server path updates every server that has it and skips each one that does not.
	if bad := o.upgradeExtensionEverywhere(ctx, p.Database, p.Name); len(bad) > 0 {
		return extErr(problem.ServerRequirementMissing, "updating %s in database %s: %s (SQLSTATE KE004)", p.Name, p.Database, clipText(strings.Join(bad, "; ")))
	}
	return nil
}

// serversLackingExt lists the servers of the task that cannot be read or do not have the extension. An extension with the placement map group is on the primary of
// the map group only and is not asked of the others.
func (o *Ops) serversLackingExt(ctx context.Context, p extTaskParams) []string {
	if e, listed := o.registry().Lookup(p.Name); listed && e.Placement == extregistry.PlacementMapGroup {
		return nil
	}
	var out []string
	for _, s := range p.Servers {
		st, err := o.extReaderOrDefault().ServerState(ctx, s, p.Database, nil)
		if err != nil || !st.Reachable {
			out = append(out, s)
			continue
		}
		if _, ok := st.Installed[p.Name]; !ok {
			out = append(out, s)
		}
	}
	return out
}
