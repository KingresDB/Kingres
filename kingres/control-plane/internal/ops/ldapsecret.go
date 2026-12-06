// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The stored LDAP bind password (phase 16, increment 9b, design 4.3 and 4.3a). The manager leader keeps one record per reference in the system database
// (the reference, the digest of the tuple, the activated and the staged generation, who and when): never the password. Every server keeps the password in its own
// sealed store (internal/secretstore); the leader moves it between the servers over the mutual-TLS server-to-server API and never puts it in a task input, a step,
// an audit record, a log line or an answer. The password reaches the steps of the task in memory only (the secrets of the task engine, as the password of the
// first administrator does).

// The kinds of the tasks and of the alerts of the stored bind password (contract 0.40.0).
const (
	KindLdapSecretStage    = "ldapSecret.stage"
	KindLdapSecretActivate = "ldapSecret.activate"
	KindLdapSecretDelete   = "ldapSecret.delete"
	// SubjectLdapSecret is the subject type of those tasks: one unfinished task per reference (ErrSubjectBusy, the exclusion of design 4.3a A.3 (c)).
	SubjectLdapSecret = "ldapSecret"

	AlertLdapBindSecretStale       = "ldapBindSecretStale"
	AlertLdapBindPasswordChangeDue = "ldapBindPasswordChangeDue"
	AlertLdapRoleNameUnsafe        = "ldapRoleNameUnsafe"

	secretSettingPrefix = "ldapSecret:"
	secretPasswordName  = "password"
	maxSecretPassword   = 256
)

// secretRecord is what the leader keeps of a reference.
type secretRecord struct {
	ID           string            `json:"id"`
	Tuple        secretstore.Tuple `json:"tuple"`
	TupleDigest  string            `json:"tupleDigest"`
	ActiveGen    int64             `json:"activeGen"`
	StagedGen    int64             `json:"stagedGen"`
	MaxGen       int64             `json:"maxGen"`
	SetBy        string            `json:"setBy"`
	SetAt        time.Time         `json:"setAt"`
	Deleted      bool              `json:"deleted,omitempty"`
	TombstoneGen int64             `json:"tombstoneGen,omitempty"`
}

type secretRecords interface {
	get(ctx context.Context, id string) (secretRecord, bool, error)
	put(ctx context.Context, r secretRecord) error
	list(ctx context.Context) ([]secretRecord, error)
}

// pgSecretRecords keeps the records in the generic settings table of the system database (no migration: the table holds a JSON value per key).
type pgSecretRecords struct{ o *Ops }

func (p pgSecretRecords) get(ctx context.Context, id string) (secretRecord, bool, error) {
	var raw []byte
	err := p.o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT value FROM kingres_cp.cluster_setting WHERE key = $1", secretSettingPrefix+id).Scan(&raw)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return secretRecord{}, false, nil
	}
	if err != nil {
		return secretRecord{}, false, err
	}
	var r secretRecord
	if err := json.Unmarshal(raw, &r); err != nil {
		return secretRecord{}, false, err
	}
	return r, true, nil
}

func (p pgSecretRecords) put(ctx context.Context, r secretRecord) error {
	j, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return p.o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value, updated_at) VALUES ($1, $2, now())
			ON CONFLICT (key) DO UPDATE SET value = $2, updated_at = now()`, secretSettingPrefix+r.ID, j)
		return err
	})
}

func (p pgSecretRecords) list(ctx context.Context) ([]secretRecord, error) {
	var out []secretRecord
	err := p.o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "SELECT value FROM kingres_cp.cluster_setting WHERE key LIKE $1 ORDER BY key", secretSettingPrefix+"%")
		if err != nil {
			return err
		}
		raws, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
		if err != nil {
			return err
		}
		for _, raw := range raws {
			var r secretRecord
			if json.Unmarshal(raw, &r) == nil && r.ID != "" {
				out = append(out, r)
			}
		}
		return nil
	})
	return out, err
}

func (o *Ops) secretRecs() secretRecords {
	if o.secretRecordsOverride != nil {
		return o.secretRecordsOverride
	}
	return pgSecretRecords{o}
}

// ------------------------------------------------------------------ the servers

// SecretLocalState is what one server holds of a reference: generations only, never a value. -1 is an unreadable slot.
type SecretLocalState struct {
	ServerID          string `json:"serverId"`
	ActiveGen         int64  `json:"activeGen"`
	StagedGen         int64  `json:"stagedGen"`
	TombstoneGen      int64  `json:"tombstoneGen"`
	ActiveTupleDigest string `json:"activeTupleDigest,omitempty"`
	StagedTupleDigest string `json:"stagedTupleDigest,omitempty"`
}

type wirePassword string

func (wirePassword) String() string   { return "[redacted]" }
func (wirePassword) GoString() string { return "[redacted]" }

// SecretWire is a slot as it travels over the mutual-TLS server-to-server API: the one place where a password leaves a store, and only to a certificate of the
// cluster. The body of a call is never logged by the internal API.
type SecretWire struct {
	ID       string            `json:"id"`
	Kind     string            `json:"kind"`
	Gen      int64             `json:"gen"`
	Tuple    secretstore.Tuple `json:"tuple"`
	Password wirePassword      `json:"password"`
}

// String and GoString print no password.
func (w SecretWire) String() string {
	return fmt.Sprintf("slot %s %s generation %d", w.ID, w.Kind, w.Gen)
}
func (w SecretWire) GoString() string { return w.String() }

// SecretPeers is what the leader needs from the other servers: the calls of the sealed store. membership.Manager implements it with the internal calls
// POST /secret/state, /secret/install, /secret/promote, /secret/delete and /secret/fetch.
type SecretPeers interface {
	SecretState(ctx context.Context, server, id string) (SecretLocalState, error)
	SecretInstall(ctx context.Context, server string, w SecretWire) error
	SecretPromote(ctx context.Context, server, id string, gen int64) error
	SecretDelete(ctx context.Context, server, id string, gen int64) error
	SecretFetch(ctx context.Context, server, id, kind string) (SecretWire, error)
}

// secretNode is one server's store as the leader sees it.
type secretNode interface {
	State(ctx context.Context, id string) (SecretLocalState, error)
	Install(ctx context.Context, w SecretWire) error
	Promote(ctx context.Context, id string, gen int64) error
	Delete(ctx context.Context, id string, gen int64) error
	Fetch(ctx context.Context, id, kind string) (SecretWire, error)
}

type localSecretNode struct{ o *Ops }

func (n localSecretNode) State(_ context.Context, id string) (SecretLocalState, error) {
	return n.o.SecretStateLocal(id)
}
func (n localSecretNode) Install(_ context.Context, w SecretWire) error {
	return n.o.SecretInstallLocal(w)
}
func (n localSecretNode) Promote(_ context.Context, id string, gen int64) error {
	return n.o.SecretPromoteLocal(id, gen)
}
func (n localSecretNode) Delete(_ context.Context, id string, gen int64) error {
	return n.o.SecretDeleteLocal(id, gen)
}
func (n localSecretNode) Fetch(_ context.Context, id, kind string) (SecretWire, error) {
	return n.o.SecretFetchLocal(id, kind)
}

type peerSecretNode struct {
	p      SecretPeers
	server string
}

func (n peerSecretNode) State(ctx context.Context, id string) (SecretLocalState, error) {
	return n.p.SecretState(ctx, n.server, id)
}
func (n peerSecretNode) Install(ctx context.Context, w SecretWire) error {
	return n.p.SecretInstall(ctx, n.server, w)
}
func (n peerSecretNode) Promote(ctx context.Context, id string, gen int64) error {
	return n.p.SecretPromote(ctx, n.server, id, gen)
}
func (n peerSecretNode) Delete(ctx context.Context, id string, gen int64) error {
	return n.p.SecretDelete(ctx, n.server, id, gen)
}
func (n peerSecretNode) Fetch(ctx context.Context, id, kind string) (SecretWire, error) {
	return n.p.SecretFetch(ctx, n.server, id, kind)
}

type noSecretNode struct{ server string }

var errNoSecretPeers = errors.New("this server cannot ask the other servers for their sealed secrets")

func (n noSecretNode) State(context.Context, string) (SecretLocalState, error) {
	return SecretLocalState{}, errNoSecretPeers
}
func (n noSecretNode) Install(context.Context, SecretWire) error    { return errNoSecretPeers }
func (n noSecretNode) Promote(context.Context, string, int64) error { return errNoSecretPeers }
func (n noSecretNode) Delete(context.Context, string, int64) error  { return errNoSecretPeers }
func (n noSecretNode) Fetch(context.Context, string, string) (SecretWire, error) {
	return SecretWire{}, errNoSecretPeers
}

func (o *Ops) secretNodeOf(server string) secretNode {
	if o.secretNodeOverride != nil {
		return o.secretNodeOverride(server)
	}
	if server == o.ServerHost || server == "" {
		return localSecretNode{o}
	}
	if p, ok := o.Fanout.(SecretPeers); ok && p != nil {
		return peerSecretNode{p, server}
	}
	return noSecretNode{server}
}

// secretMembers are the servers of the cluster as the leader sees them now: this one first, the others in order.
func (o *Ops) secretMembers(ctx context.Context) []string {
	if o.secretMembersOverride != nil {
		return o.secretMembersOverride(ctx)
	}
	rest := ids(o.others(ctx))
	sort.Strings(rest)
	return append([]string{o.ServerHost}, rest...)
}

// ------------------------------------------------------------------ the local store (this server)

var errNoSecretStore = errors.New("this server has no store for secrets")

// SecretStateLocal reads the generations of a reference in the store of this server (the internal call POST /secret/state).
func (o *Ops) SecretStateLocal(id string) (SecretLocalState, error) {
	st := SecretLocalState{ServerID: o.ServerHost}
	if o.SecretStore == nil {
		return st, errNoSecretStore
	}
	s, err := o.SecretStore.Status(id)
	if err != nil {
		return st, err
	}
	st.ActiveGen, st.StagedGen, st.TombstoneGen = s.ActiveGen, s.StagedGen, s.TombstoneGen
	if s.ActiveTuple != "" {
		st.ActiveTupleDigest = secretstore.TupleDigest(s.ActiveTuple)
	}
	if s.StagedTuple != "" {
		st.StagedTupleDigest = secretstore.TupleDigest(s.StagedTuple)
	}
	return st, nil
}

// SecretInstallLocal writes a slot into the store of this server (the stage of a new generation, or the install of a fetched slot).
func (o *Ops) SecretInstallLocal(w SecretWire) error {
	if o.SecretStore == nil {
		return errNoSecretStore
	}
	if w.Tuple.SecretID != w.ID {
		return secretstore.ErrBadTuple
	}
	return o.SecretStore.Install(secretstore.Slot{Kind: w.Kind, Gen: w.Gen, Tuple: w.Tuple, Password: secretstore.NewPassword(string(w.Password))})
}

// SecretPromoteLocal promotes the staged slot of the generation (idempotent).
func (o *Ops) SecretPromoteLocal(id string, gen int64) error {
	if o.SecretStore == nil {
		return errNoSecretStore
	}
	return o.SecretStore.Promote(id, gen)
}

// SecretDeleteLocal removes both slots and writes the tombstone.
func (o *Ops) SecretDeleteLocal(id string, gen int64) error {
	if o.SecretStore == nil {
		return errNoSecretStore
	}
	return o.SecretStore.Delete(id, gen)
}

// SecretFetchLocal gives a slot to a server that asks for it (the internal call POST /secret/fetch).
func (o *Ops) SecretFetchLocal(id, kind string) (SecretWire, error) {
	if o.SecretStore == nil {
		return SecretWire{}, errNoSecretStore
	}
	sl, err := o.SecretStore.Export(id, kind)
	if err != nil {
		return SecretWire{}, err
	}
	return SecretWire{ID: id, Kind: kind, Gen: sl.Gen, Tuple: sl.Tuple, Password: wirePassword(sl.Password.Reveal())}, nil
}

// SecretResolver is the resolver of the render of this server: the canonical tuple and the password of the ACTIVE slot, from the authenticated file. A server whose
// active generation is behind the record the leader keeps renders reject through the catch-up and the alert; the render itself needs no database (design A.2).
func (o *Ops) SecretResolver() instance.SecretResolver {
	return func(ref string) (string, string, error) {
		if o.SecretStore == nil {
			return "", "", errNoSecretStore
		}
		_, tuple, pw, err := o.SecretStore.Active(ref)
		if err != nil {
			return "", "", err
		}
		return tuple, pw.Reveal(), nil
	}
}

// ------------------------------------------------------------------ validation (the validator never repeats any part of a value: A.8)

func validatePassword(pw string) *problem.FieldError {
	switch {
	case pw == "":
		return &problem.FieldError{Field: "/password", Message: "is required", Code: "required"}
	case len(pw) > maxSecretPassword:
		return &problem.FieldError{Field: "/password", Message: "is too long", Code: "too_long"}
	}
	// The same rules as the access file (instance.HBAValueAllowed): also invalid UTF-8, the C1 controls and U+2028 and U+2029, so that no write can turn the rules into reject.
	if !instance.HBAValueAllowed(pw) {
		return &problem.FieldError{Field: "/password", Message: "contains a character that is not allowed", Code: "invalid"}
	}
	return nil
}

// tupleOf builds the tuple of a write request and refuses a request that no rule could use. The texts are fixed.
func tupleOf(id string, req api.LdapBindSecretWriteRequest) (secretstore.Tuple, error) {
	t := secretstore.Tuple{SecretID: id, Servers: req.Servers, Scheme: req.Scheme, Port: req.Port, StartTLS: req.StartTLS, BindDN: req.BindDN, BaseDN: req.BaseDN}
	if t.Scheme == "" {
		t.Scheme = "ldaps"
		if t.StartTLS {
			t.Scheme = "ldap"
		}
	}
	switch {
	case t.Scheme == "ldap" && !t.StartTLS:
		return t, unprocessable("The request is invalid.", field("/scheme", "ldap needs startTls: a stored password is never sent over a connection without TLS", "invalid"))
	case t.Scheme == "ldaps" && t.StartTLS:
		return t, unprocessable("The request is invalid.", field("/startTls", "ldaps and startTls cannot be used together", "invalid"))
	}
	if _, err := t.Canonical(); err != nil {
		return t, unprocessable("The request is invalid.", field("/servers", "the servers, the port or the bind DN are not valid", "invalid"))
	}
	// the options of the rule are validated by the renderer, so that the same values are accepted here and in a rule (quotes, characters, lengths)
	probe := instance.HBARule{Type: "hostssl", Databases: []string{"all"}, Users: []string{"all"}, Address: "all", Method: "ldap",
		Options: &instance.HBAOptions{Scheme: t.Scheme, Servers: t.Servers, Port: t.Port, StartTLS: t.StartTLS, BaseDN: nonEmpty(t.BaseDN, "dc=example"), SearchAttribute: "uid", BindDN: t.BindDN, BindPasswordRef: id}}
	if _, err := instance.RenderHBA([]instance.HBARule{probe}, false); err != nil {
		return t, unprocessable("The request is invalid.", field("/", "a server, the port, the bind DN or the base DN cannot be written to the access file", "invalid"))
	}
	return t, nil
}

func nonEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func apiTuple(t secretstore.Tuple) api.LdapBindSecretTuple {
	scheme, port := t.Scheme, t.Port
	if scheme == "" {
		scheme = "ldaps"
		if t.StartTLS {
			scheme = "ldap"
		}
	}
	if port == 0 {
		port = 636
		if scheme == "ldap" {
			port = 389
		}
	}
	servers := make([]string, len(t.Servers))
	for i, s := range t.Servers {
		servers[i] = strings.ToLower(s)
	}
	return api.LdapBindSecretTuple{Servers: servers, Scheme: scheme, Port: port, StartTLS: t.StartTLS, BindDN: t.BindDN, BaseDN: t.BaseDN}
}

func fromAPITuple(id string, t api.LdapBindSecretTuple) secretstore.Tuple {
	return secretstore.Tuple{SecretID: id, Servers: t.Servers, Scheme: t.Scheme, Port: t.Port, StartTLS: t.StartTLS, BindDN: t.BindDN, BaseDN: t.BaseDN}
}

// ------------------------------------------------------------------ reading the servers

type secretServers struct {
	members []string
	state   map[string]SecretLocalState
	down    map[string]error
}

func (s secretServers) downList() []string {
	var out []string
	for _, m := range s.members {
		if s.down[m] != nil {
			out = append(out, m)
		}
	}
	return out
}

// readSecretServers asks every member for the state of the reference.
func (o *Ops) readSecretServers(ctx context.Context, id string) secretServers {
	out := secretServers{members: o.secretMembers(ctx), state: map[string]SecretLocalState{}, down: map[string]error{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, m := range out.members {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := o.secretNodeOf(m).State(ctx, id)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				o.Log.Warn("the state of a stored password could not be read from a server", "server", m, "error", err.Error())
				out.down[m] = err
				return
			}
			out.state[m] = st
		}()
	}
	wg.Wait()
	return out
}

func unavailable(msg string, servers []string) error {
	return problem.New(problem.SecretServersUnavailable, msg+" "+strings.Join(servers, ", ")+".")
}

// tlsRefusal checks that the LDAP client library of every server verifies the certificate of the directory (design A.9: a refusal at the request, and a reject at
// the render). A server that cannot be read is named as unavailable.
func (o *Ops) tlsRefusal(ctx context.Context, members []string) error {
	var unread, bad []string
	for _, m := range members {
		st, err := o.serverHostFacts(ctx, m)
		switch {
		case err != nil:
			unread = append(unread, m)
		case !st.LdapTLS.Verified:
			bad = append(bad, m)
		}
	}
	if len(unread) > 0 {
		return unavailable("A server could not be asked about the LDAP TLS setting:", unread)
	}
	if len(bad) > 0 {
		return problem.New(problem.Unprocessable, "The LDAP client library of "+strings.Join(bad, ", ")+" does not verify the certificate of the directory (TLS_REQCERT never, allow or try); a stored bind password is not sent over such a connection. Set TLS_REQCERT demand in the ldap.conf of the server and install the CA of the directory.")
	}
	return nil
}

// ------------------------------------------------------------------ stage (setLdapBindSecret)

type ldapSecretParams struct {
	ID         string            `json:"id"`
	Generation int64             `json:"generation"`
	Tuple      secretstore.Tuple `json:"tuple"`
	// Members are all the servers when the task was made (this one first); Others the servers that have a step.
	Members []string `json:"members"`
	Others  []string `json:"others"`
	Actor   string   `json:"actor"`
	// Tombstone is the generation of the deletion (the delete task only).
	Tombstone int64 `json:"tombstone,omitempty"`
}

// StageLdapBindSecret is setLdapBindSecret: it validates the request, takes the next generation under the lock of the leader, and starts the task that stores
// the staged slot on every server. The password goes to the task in memory only.
func (o *Ops) StageLdapBindSecret(ctx context.Context, actor, id string, req api.LdapBindSecretWriteRequest) (task.Task, error) {
	if !secretstore.StoredPasswordAvailable() {
		return task.Task{}, heldOut()
	}
	if !secretstore.ValidID(id) {
		return task.Task{}, problem.Validation("The reference is invalid.", field("/secretId", "must be 1 to 64 letters, digits, - and _", "invalid"))
	}
	var fields []problem.FieldError
	if !req.AcknowledgeClearPassword {
		fields = append(fields, field("/acknowledgeClearPassword", "must be true: the administrator has read that the bind password is sealed in the store of every server (the access file carries only a reference) and that code that runs as the server user can read it", "required"))
	}
	if f := validatePassword(req.Password.Reveal()); f != nil {
		fields = append(fields, *f)
	}
	if len(fields) > 0 {
		return task.Task{}, unprocessable("The request is invalid.", fields...)
	}
	tuple, err := tupleOf(id, req)
	if err != nil {
		return task.Task{}, err
	}
	canon, _ := tuple.Canonical()
	tuple, _ = secretstore.ParseCanonical(canon) // the tuple in its one form, the port and the scheme explicit

	o.secretMu.Lock()
	defer o.secretMu.Unlock()
	rec, have, err := o.secretRecs().get(ctx, id)
	if err != nil {
		return task.Task{}, wrap(err)
	}
	if have && !rec.Deleted && rec.TupleDigest != secretstore.TupleDigest(canon) {
		return task.Task{}, unprocessable("The request is invalid.", field("/", "this reference holds a password for another directory, bind DN or base DN: use a new reference name (a reference never changes where its password may be sent)", "invalid"))
	}
	srv := o.readSecretServers(ctx, id)
	if d := srv.downList(); len(d) > 0 {
		return task.Task{}, unavailable("A server cannot be reached, so the new password cannot be stored on every server:", d)
	}
	if err := o.tlsRefusal(ctx, srv.members); err != nil {
		return task.Task{}, err
	}
	// The generation is re-derived from the servers: above every generation that any of them holds, above the tombstone and above what the record says.
	gen := rec.MaxGen
	for _, st := range srv.state {
		gen = max(gen, st.ActiveGen, st.StagedGen, st.TombstoneGen)
	}
	gen = max(gen, rec.TombstoneGen) + 1
	// A server that already holds an active slot of another tuple refuses (the store checks again): say it here by name.
	for m, st := range srv.state {
		if st.ActiveTupleDigest != "" && st.ActiveTupleDigest != secretstore.TupleDigest(canon) && (!have || !rec.Deleted) {
			return task.Task{}, unprocessable("The request is invalid.", field("/", "server "+m+" holds an active password for another tuple under this reference: use a new reference name", "invalid"))
		}
	}
	p := ldapSecretParams{ID: id, Generation: gen, Tuple: tuple, Members: srv.members, Others: srv.members[1:], Actor: actor}
	return o.startSecretTask(ctx, KindLdapSecretStage, id, p, actor, map[string]string{secretPasswordName: req.Password.Reveal()})
}

// startSecretTask submits the task of a reference, claims it for this server and runs it in the background with the secrets in memory only. A second task of the
// same reference is refused by the exclusion of the subject.
func (o *Ops) startSecretTask(ctx context.Context, kind, id string, p ldapSecretParams, actor string, secrets map[string]string) (task.Task, error) {
	eng := o.Engine()
	if eng == nil {
		return task.Task{}, problem.New(problem.ServiceUnavailable, "The task engine is not running yet.").WithRetryAfter(5)
	}
	t, run, err := eng.SubmitHeld(ctx, kind, task.Subject{Type: SubjectLdapSecret, ID: id}, p, actor)
	if err != nil {
		return t, err
	}
	o.wg.Add(1)
	go func() { //nolint:contextcheck // the run outlives the request
		defer o.wg.Done()
		if err := run(o.bg(), secrets); err != nil && o.bg().Err() == nil {
			o.Log.Error("task ended with an error", "task", t.ID, "kind", kind)
		}
	}()
	return t, nil
}

func (o *Ops) secretDefinitions() []task.Definition {
	return []task.Definition{
		{Kind: KindLdapSecretStage, Dynamic: func(in json.RawMessage) ([]task.Step, error) {
			p, err := rawInput[ldapSecretParams](in)
			if err != nil {
				return nil, err
			}
			steps := []task.Step{
				{Name: "Check the servers", Run: o.stepSecretCheck},
				{Name: "Store the staged generation on this server", NeedsSecret: secretPasswordName, Run: func(ctx context.Context, env *task.Env) error {
					return o.stepSecretStage(ctx, env, o.ServerHost)
				}},
			}
			for _, s := range p.Others {
				steps = append(steps, task.Step{Name: fmt.Sprintf("Store the staged generation on server %s", s), NeedsSecret: secretPasswordName, Run: func(ctx context.Context, env *task.Env) error {
					return o.onServer(ctx, env, s, "storing the staged generation on server "+s, func() error { return o.stepSecretStage(ctx, env, s) })
				}})
			}
			return append(steps, task.Step{Name: "Record the generation", Run: o.stepSecretRecordStage}), nil
		}},
		{Kind: KindLdapSecretActivate, Dynamic: func(in json.RawMessage) ([]task.Step, error) {
			p, err := rawInput[ldapSecretParams](in)
			if err != nil {
				return nil, err
			}
			steps := []task.Step{
				{Name: "Check the servers", Run: o.stepSecretCheckActivate},
				{Name: "Promote the staged generation on this server", Run: func(ctx context.Context, env *task.Env) error {
					return o.stepSecretPromote(ctx, env, o.ServerHost)
				}},
			}
			for _, s := range p.Others {
				steps = append(steps, task.Step{Name: fmt.Sprintf("Promote the staged generation on server %s", s), Run: func(ctx context.Context, env *task.Env) error {
					return o.onServer(ctx, env, s, "promoting the staged generation on server "+s, func() error { return o.stepSecretPromote(ctx, env, s) })
				}})
			}
			// The record is written after every server holds the active slot and before any server renders: a server that re-rendered before its own promotion
			// would render reject (design A.3 (e)).
			steps = append(steps, task.Step{Name: "Record the activated generation", Run: o.stepSecretRecordActivate})
			steps = append(steps, task.Step{Name: "Write pg_hba.conf and reload on this server", Run: o.stepSecretRenderLocal})
			for _, s := range p.Others {
				steps = append(steps, task.Step{Name: fmt.Sprintf("Write pg_hba.conf and reload on server %s", s), Run: func(ctx context.Context, env *task.Env) error {
					return o.onServer(ctx, env, s, "rendering the rules on server "+s, func() error { return o.stepSecretRenderOn(ctx, env, s) })
				}})
			}
			return steps, nil
		}},
		{Kind: KindLdapSecretDelete, Dynamic: func(in json.RawMessage) ([]task.Step, error) {
			p, err := rawInput[ldapSecretParams](in)
			if err != nil {
				return nil, err
			}
			steps := []task.Step{
				{Name: "Check the rules", Run: o.stepSecretCheckDelete},
				{Name: "Record the deletion", Run: o.stepSecretRecordDelete},
				{Name: "Delete on this server", Run: func(ctx context.Context, env *task.Env) error { return o.stepSecretDeleteOn(ctx, env, o.ServerHost) }},
			}
			for _, s := range p.Others {
				// One try: a server that is down gets the tombstone from its own reconcile loop, by generation (design A.5); the delete does not wait for it.
				steps = append(steps, task.Step{Name: fmt.Sprintf("Delete on server %s", s), Run: func(ctx context.Context, env *task.Env) error {
					if err := o.stepSecretDeleteOn(ctx, env, s); err != nil {
						_ = env.SetDetail(ctx, "server "+s+" did not answer; it removes its file by itself when it is back")
					}
					return nil
				}})
			}
			return append(steps, task.Step{Name: "Leave the reminders", Run: o.stepSecretReminders}), nil
		}},
	}
}

// stepSecretCheck: the servers are the ones the task was made for and all of them answer.
func (o *Ops) stepSecretCheck(ctx context.Context, env *task.Env) error {
	p, err := inputOf[ldapSecretParams](env.Task)
	if err != nil {
		return err
	}
	return o.checkMembers(ctx, p)
}

func (o *Ops) checkMembers(ctx context.Context, p ldapSecretParams) error {
	now := o.secretMembers(ctx)
	if d := diffServers(p.Members, now); len(d) > 0 {
		return fmt.Errorf("the servers of the cluster changed (%s); repeat the call", strings.Join(d, ", "))
	}
	return nil
}

// diffServers names the servers that are in one list and not in the other.
func diffServers(a, b []string) []string {
	in := func(l []string, s string) bool {
		for _, x := range l {
			if x == s {
				return true
			}
		}
		return false
	}
	var out []string
	for _, s := range a {
		if !in(b, s) {
			out = append(out, s)
		}
	}
	for _, s := range b {
		if !in(a, s) {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func (o *Ops) stepSecretStage(ctx context.Context, env *task.Env, server string) error {
	p, err := inputOf[ldapSecretParams](env.Task)
	if err != nil {
		return err
	}
	pw, ok := env.Secret(secretPasswordName)
	if !ok || pw == "" {
		return errors.New("the password is not available to this run (the leader changed); repeat the call")
	}
	err = o.secretNodeOf(server).Install(ctx, SecretWire{ID: p.ID, Kind: secretstore.KindStaged, Gen: p.Generation, Tuple: p.Tuple, Password: wirePassword(pw)})
	return scrubSecret(err, pw)
}

// scrubSecret makes sure that an error that came from another layer cannot carry the password (credRedactor of the design: the text is checked and replaced).
func scrubSecret(err error, pw string) error {
	if err == nil {
		return nil
	}
	if pw != "" && strings.Contains(err.Error(), pw) {
		var ae *peerclient.APIError
		if errors.As(err, &ae) {
			return &peerclient.APIError{Status: ae.Status, Code: ae.Code, Message: "the store of the server refused the password (the text of its error was removed)"}
		}
		return errors.New("the store of the server refused the password (the text of its error was removed)")
	}
	return err
}

func (o *Ops) stepSecretRecordStage(ctx context.Context, env *task.Env) error {
	p, err := inputOf[ldapSecretParams](env.Task)
	if err != nil {
		return err
	}
	canon, _ := p.Tuple.Canonical()
	o.secretMu.Lock()
	defer o.secretMu.Unlock()
	rec, have, err := o.secretRecs().get(ctx, p.ID)
	if err != nil {
		return err
	}
	if have && !rec.Deleted && rec.StagedGen >= p.Generation {
		return nil // an earlier run of this step
	}
	if !have || rec.Deleted {
		rec = secretRecord{ID: p.ID, TombstoneGen: rec.TombstoneGen, MaxGen: rec.MaxGen}
	}
	rec.Tuple, rec.TupleDigest = p.Tuple, secretstore.TupleDigest(canon)
	rec.StagedGen, rec.MaxGen = p.Generation, max(rec.MaxGen, p.Generation)
	rec.SetBy, rec.SetAt, rec.Deleted = p.Actor, time.Now().UTC(), false
	return o.secretRecs().put(ctx, rec)
}

// ------------------------------------------------------------------ activation (activateLdapBindSecret)

// ActivateLdapBindSecret is activateLdapBindSecret: the staged generation that the administrator changed the directory for becomes the active one on every
// server. It is refused (409) when a server is down or lacks it, or holds another staged generation.
func (o *Ops) ActivateLdapBindSecret(ctx context.Context, actor, id string, gen int64) (task.Task, error) {
	if !secretstore.StoredPasswordAvailable() {
		return task.Task{}, heldOut()
	}
	if !secretstore.ValidID(id) {
		return task.Task{}, problem.Validation("The reference is invalid.", field("/secretId", "must be 1 to 64 letters, digits, - and _", "invalid"))
	}
	if gen < 1 {
		return task.Task{}, unprocessable("The request is invalid.", field("/generation", "must be the staged generation", "invalid"))
	}
	o.secretMu.Lock()
	defer o.secretMu.Unlock()
	rec, have, err := o.secretRecs().get(ctx, id)
	if err != nil {
		return task.Task{}, wrap(err)
	}
	if !have || rec.Deleted {
		return task.Task{}, problem.New(problem.NotFound, "No stored bind password has this reference.")
	}
	srv := o.readSecretServers(ctx, id)
	if d := srv.downList(); len(d) > 0 {
		return task.Task{}, unavailable("A server cannot be reached, so the activation is refused:", d)
	}
	if err := activationRefusal(rec, srv, gen); err != nil {
		return task.Task{}, err
	}
	p := ldapSecretParams{ID: id, Generation: gen, Tuple: rec.Tuple, Members: srv.members, Others: srv.members[1:], Actor: actor}
	return o.startSecretTask(ctx, KindLdapSecretActivate, id, p, actor, nil)
}

// activationRefusal checks every server: it must hold the named generation as the staged slot, or already as the active one (a half-done activation that the
// repeated call completes), with the tuple of the record. The refusal names the servers.
func activationRefusal(rec secretRecord, srv secretServers, gen int64) error {
	var missing, other []string
	var seen []string
	for _, m := range srv.members {
		st := srv.state[m]
		switch {
		case st.StagedGen == gen && (st.StagedTupleDigest == rec.TupleDigest || st.StagedTupleDigest == ""):
		case st.ActiveGen == gen && st.StagedGen <= 0 && st.ActiveTupleDigest == rec.TupleDigest:
		case st.StagedGen > 0 && st.StagedGen != gen:
			other = append(other, m)
			seen = append(seen, fmt.Sprintf("%s holds %d", m, st.StagedGen))
		default:
			missing = append(missing, m)
		}
	}
	if len(other) > 0 {
		return problem.New(problem.SecretGenerationMismatch, fmt.Sprintf("The staged generation is not %d (%s). Name the generation that was staged last.", gen, strings.Join(seen, ", ")))
	}
	if len(missing) > 0 {
		return unavailable(fmt.Sprintf("These servers do not hold the staged generation %d:", gen), missing)
	}
	return nil
}

func (o *Ops) stepSecretCheckActivate(ctx context.Context, env *task.Env) error {
	p, err := inputOf[ldapSecretParams](env.Task)
	if err != nil {
		return err
	}
	// The member list was fixed when the call began and is read again before the first promotion (design A.3 (b)): a server added meanwhile has neither slot.
	if err := o.checkMembers(ctx, p); err != nil {
		return err
	}
	rec, have, err := o.secretRecs().get(ctx, p.ID)
	if err != nil {
		return err
	}
	if !have || rec.Deleted {
		return errors.New("the reference was deleted meanwhile")
	}
	srv := o.readSecretServers(ctx, p.ID)
	if d := srv.downList(); len(d) > 0 {
		return fmt.Errorf("a server cannot be reached (%s); repeat the call", strings.Join(d, ", "))
	}
	return activationRefusal(rec, srv, p.Generation)
}

func (o *Ops) stepSecretPromote(ctx context.Context, env *task.Env, server string) error {
	p, err := inputOf[ldapSecretParams](env.Task)
	if err != nil {
		return err
	}
	return o.secretNodeOf(server).Promote(ctx, p.ID, p.Generation)
}

func (o *Ops) stepSecretRecordActivate(ctx context.Context, env *task.Env) error {
	p, err := inputOf[ldapSecretParams](env.Task)
	if err != nil {
		return err
	}
	o.secretMu.Lock()
	defer o.secretMu.Unlock()
	rec, have, err := o.secretRecs().get(ctx, p.ID)
	if err != nil {
		return err
	}
	if !have || rec.Deleted {
		return errors.New("the reference was deleted meanwhile")
	}
	if rec.ActiveGen >= p.Generation {
		return nil
	}
	rec.ActiveGen = p.Generation
	if rec.StagedGen <= p.Generation {
		rec.StagedGen = 0
	}
	return o.secretRecs().put(ctx, rec)
}

// storedRulesForRender are the rules and the TLS requirement in force, as the next render must write them.
func (o *Ops) stepSecretRenderLocal(ctx context.Context, _ *task.Env) error {
	cur, err := o.currentRules(ctx)
	if err != nil {
		return err
	}
	g := o.ruleGuard()
	if g == nil {
		return errors.New("this server has no instance")
	}
	return g.ApplyRules(ctx, cur.Rules, cur.TLSRequired)
}

func (o *Ops) stepSecretRenderOn(ctx context.Context, _ *task.Env, server string) error {
	cur, err := o.currentRules(ctx)
	if err != nil {
		return err
	}
	return o.Fanout.Apply(ctx, server, ApplyNetwork, networkApply{Rules: cur.Rules, TLSRequired: cur.TLSRequired})
}

// ------------------------------------------------------------------ delete (deleteLdapBindSecret)

// referencesOf counts the rules of the current revision that name the reference.
func referencesOf(rules []api.NetworkAccessRule, id string) int {
	n := 0
	for _, r := range rules {
		if r.Options != nil && r.Options.BindPasswordRef == id {
			n++
		}
	}
	return n
}

// DeleteLdapBindSecret is deleteLdapBindSecret: refused while a rule names the reference; it writes a tombstone to every server and leaves the reminder.
func (o *Ops) DeleteLdapBindSecret(ctx context.Context, actor, id string) (task.Task, error) {
	if !secretstore.StoredPasswordAvailable() {
		return task.Task{}, heldOut()
	}
	if !secretstore.ValidID(id) {
		return task.Task{}, problem.Validation("The reference is invalid.", field("/secretId", "must be 1 to 64 letters, digits, - and _", "invalid"))
	}
	o.secretMu.Lock()
	defer o.secretMu.Unlock()
	rec, have, err := o.secretRecs().get(ctx, id)
	if err != nil {
		return task.Task{}, wrap(err)
	}
	if !have || rec.Deleted {
		return task.Task{}, problem.New(problem.NotFound, "No stored bind password has this reference.")
	}
	rules, err := o.storedRules(ctx)
	if err != nil {
		return task.Task{}, wrap(err)
	}
	if n := referencesOf(rules, id); n > 0 {
		return task.Task{}, problem.New(problem.SecretInUse, fmt.Sprintf("%d rule(s) of the network access name this reference; change them first.", n))
	}
	members := o.secretMembers(ctx)
	srv := o.readSecretServers(ctx, id)
	top := rec.MaxGen
	for _, st := range srv.state {
		top = max(top, st.ActiveGen, st.StagedGen, st.TombstoneGen)
	}
	p := ldapSecretParams{ID: id, Tuple: rec.Tuple, Members: members, Others: members[1:], Actor: actor, Tombstone: max(top, rec.TombstoneGen) + 1}
	return o.startSecretTask(ctx, KindLdapSecretDelete, id, p, actor, nil)
}

func (o *Ops) stepSecretCheckDelete(ctx context.Context, env *task.Env) error {
	p, err := inputOf[ldapSecretParams](env.Task)
	if err != nil {
		return err
	}
	rules, err := o.storedRules(ctx)
	if err != nil {
		return err
	}
	if n := referencesOf(rules, p.ID); n > 0 {
		return fmt.Errorf("%d rule(s) of the network access name this reference now", n)
	}
	return nil
}

func (o *Ops) stepSecretRecordDelete(ctx context.Context, env *task.Env) error {
	p, err := inputOf[ldapSecretParams](env.Task)
	if err != nil {
		return err
	}
	o.secretMu.Lock()
	defer o.secretMu.Unlock()
	rec, have, err := o.secretRecs().get(ctx, p.ID)
	if err != nil {
		return err
	}
	if !have {
		return nil
	}
	if rec.Deleted && rec.TombstoneGen >= p.Tombstone {
		return nil
	}
	rec.Deleted, rec.TombstoneGen = true, p.Tombstone
	rec.MaxGen = max(rec.MaxGen, p.Tombstone)
	rec.ActiveGen, rec.StagedGen = 0, 0
	rec.SetBy, rec.SetAt = p.Actor, time.Now().UTC()
	return o.secretRecs().put(ctx, rec)
}

func (o *Ops) stepSecretDeleteOn(ctx context.Context, env *task.Env, server string) error {
	p, err := inputOf[ldapSecretParams](env.Task)
	if err != nil {
		return err
	}
	return o.secretNodeOf(server).Delete(ctx, p.ID, p.Tombstone)
}

// secretReminderSubject is the subject of the reminder: the reference and the server, so that the confirmation can tell which reference it clears.
func secretReminderSubject(id, server string) string {
	return "secret:" + api.SubjectEscape(id) + "|server:" + api.SubjectEscape(server)
}

func (o *Ops) stepSecretReminders(ctx context.Context, env *task.Env) error {
	p, err := inputOf[ldapSecretParams](env.Task)
	if err != nil {
		return err
	}
	for _, m := range p.Members {
		if err := o.raiseChangeDue(ctx, p.ID, m, "The bind password "+p.ID+" was deleted: change the password of the service account in the directory. The sealed files are removed, but a removed server, base backups and earlier copies of the access file still hold the old password."); err != nil {
			return err
		}
	}
	return nil
}

func (o *Ops) raiseChangeDue(ctx context.Context, id, server, msg string) error {
	if o.Alerts == nil {
		return nil
	}
	return o.Alerts.Raise(ctx, AlertLdapBindPasswordChangeDue, "warning", secretReminderSubject(id, server), msg)
}

// NoteServerGone leaves the reminder of A.5 for every stored bind password after a server was removed or left the cluster: nothing is removed from that server
// and the password of the directory has to be changed. The reminder is not the control; it stays until the administrator confirms.
func (o *Ops) NoteServerGone(ctx context.Context, server string) {
	o.CredNoteServerGone(ctx, server) // the shared credential store (0.4.0): the wipe of the removed server and the reminders to rotate
	recs, err := o.secretRecs().list(ctx)
	if err != nil {
		o.Log.Warn("the stored bind passwords could not be listed for the reminder of a removed server", "server", server)
		return
	}
	for _, r := range recs {
		if r.Deleted {
			continue
		}
		if err := o.raiseChangeDue(ctx, r.ID, server, "Server "+server+" held the bind password "+r.ID+" and was removed: nothing is removed from it. Change the password of the service account in the directory."); err != nil {
			o.Log.Warn("the reminder of a removed server could not be raised", "server", server)
		}
	}
}

// ------------------------------------------------------------------ confirmation, status, list

// ConfirmLdapBindPasswordChanged clears the reminders of a reference (one server, or every server). The reference need not exist.
func (o *Ops) ConfirmLdapBindPasswordChanged(ctx context.Context, id, server string) (api.LdapBindPasswordConfirmationResult, error) {
	if !secretstore.StoredPasswordAvailable() {
		return api.LdapBindPasswordConfirmationResult{}, heldOut()
	}
	out := api.LdapBindPasswordConfirmationResult{Cleared: []string{}}
	if !secretstore.ValidID(id) {
		return out, problem.Validation("The reference is invalid.", field("/secretId", "must be 1 to 64 letters, digits, - and _", "invalid"))
	}
	if o.Alerts == nil {
		return out, nil
	}
	open, err := o.Alerts.Open(ctx, []string{AlertLdapBindPasswordChangeDue})
	if err != nil {
		return out, wrap(err)
	}
	prefix := "secret:" + api.SubjectEscape(id) + "|server:"
	for _, a := range open {
		srv, ok := strings.CutPrefix(a.Subject, prefix)
		if !ok {
			continue
		}
		srv = api.SubjectUnescape(srv)
		if server != "" && srv != server {
			continue
		}
		if err := o.Alerts.Clear(ctx, a.Kind, a.Subject); err != nil {
			return out, wrap(err)
		}
		out.Cleared = append(out.Cleared, srv)
	}
	sort.Strings(out.Cleared)
	if server != "" && len(out.Cleared) == 0 {
		return out, problem.New(problem.NotFound, "No reminder is open for this reference and server.")
	}
	return out, nil
}

// serverSecretState names what a server holds, against the record.
func serverSecretState(rec secretRecord, st SecretLocalState, err error) string {
	switch {
	case err != nil:
		return api.SecretUnknown
	case rec.Deleted && st.ActiveGen == 0 && st.StagedGen == 0:
		return api.SecretTombstoned
	case st.ActiveGen < 0 || st.StagedGen < 0:
		return api.SecretUnreadable
	case st.ActiveGen == 0 && st.StagedGen > 0:
		return api.SecretStagedOnly
	case st.ActiveGen == 0:
		return api.SecretMissing
	case st.ActiveGen < rec.ActiveGen || (st.ActiveGen == rec.ActiveGen && st.ActiveTupleDigest != rec.TupleDigest):
		return api.SecretBehind
	}
	return api.SecretCurrent
}

func (o *Ops) secretView(ctx context.Context, rec secretRecord, rules []api.NetworkAccessRule, reminders map[string][]string) api.LdapBindSecret {
	srv := o.readSecretServers(ctx, rec.ID)
	out := api.LdapBindSecret{SecretID: rec.ID, ActiveGeneration: rec.ActiveGen, StagedGeneration: rec.StagedGen, Tuple: apiTuple(rec.Tuple), TupleDigest: rec.TupleDigest,
		ReferencedBy: referencesOf(rules, rec.ID), SetBy: rec.SetBy, SetAt: rec.SetAt, Servers: []api.LdapBindSecretServerState{}, PendingReminders: reminders[rec.ID]}
	for _, m := range srv.members {
		st, down := srv.state[m], srv.down[m]
		out.Servers = append(out.Servers, api.LdapBindSecretServerState{ServerID: m, State: serverSecretState(rec, st, down), ActiveGeneration: st.ActiveGen, StagedGeneration: st.StagedGen})
	}
	return out
}

func (o *Ops) pendingReminders(ctx context.Context) map[string][]string {
	out := map[string][]string{}
	if o.Alerts == nil {
		return out
	}
	open, err := o.Alerts.Open(ctx, []string{AlertLdapBindPasswordChangeDue})
	if err != nil {
		return out
	}
	for _, a := range open {
		parts := strings.Split(a.Subject, "|")
		if len(parts) != 2 {
			continue
		}
		id, ok1 := strings.CutPrefix(parts[0], "secret:")
		srv, ok2 := strings.CutPrefix(parts[1], "server:")
		if ok1 && ok2 {
			id = api.SubjectUnescape(id)
			out[id] = append(out[id], api.SubjectUnescape(srv))
		}
	}
	return out
}

// GetLdapBindSecretStatus is getLdapBindSecretStatus: metadata only.
func (o *Ops) GetLdapBindSecretStatus(ctx context.Context, id string) (api.LdapBindSecret, error) {
	if !secretstore.ValidID(id) {
		return api.LdapBindSecret{}, problem.Validation("The reference is invalid.", field("/secretId", "must be 1 to 64 letters, digits, - and _", "invalid"))
	}
	rec, have, err := o.secretRecs().get(ctx, id)
	if err != nil {
		return api.LdapBindSecret{}, wrap(err)
	}
	if !have || rec.Deleted {
		return api.LdapBindSecret{}, problem.New(problem.NotFound, "No stored bind password has this reference.")
	}
	rules, _ := o.storedRules(ctx)
	return o.secretView(ctx, rec, rules, o.pendingReminders(ctx)), nil
}

// ListLdapBindSecrets is listLdapBindSecrets.
func (o *Ops) ListLdapBindSecrets(ctx context.Context) (api.LdapBindSecretList, error) {
	out := api.LdapBindSecretList{Items: []api.LdapBindSecret{}}
	recs, err := o.secretRecs().list(ctx)
	if err != nil {
		return out, wrap(err)
	}
	rules, _ := o.storedRules(ctx)
	rem := o.pendingReminders(ctx)
	for _, r := range recs {
		if !r.Deleted {
			out.Items = append(out.Items, o.secretView(ctx, r, rules, rem))
		}
	}
	return out, nil
}

// ------------------------------------------------------------------ the alert of a stale server (design A.4)

// CheckSecretAlerts raises ldapBindSecretStale (critical) for every server whose file of a reference is missing, unreadable, behind the record, of another tuple or
// only staged, and clears it when the server is current. A server that cannot be read leaves what is open as it is.
func (o *Ops) CheckSecretAlerts(ctx context.Context, sink partsched.Alerts) error {
	if !secretstore.StoredPasswordAvailable() {
		return nil // held out of the release: no record, no alert (secretstore/gate.go)
	}
	recs, err := o.secretRecs().list(ctx)
	if err != nil {
		return err
	}
	want := map[partsched.OpenAlert]string{}
	unread := map[string]bool{}
	for _, r := range recs {
		if r.Deleted {
			continue
		}
		srv := o.readSecretServers(ctx, r.ID)
		for _, m := range srv.members {
			sub := serverSubject(m) + "|secret:" + api.SubjectEscape(r.ID)
			if srv.down[m] != nil {
				unread[sub] = true
				continue
			}
			if r.ActiveGen == 0 {
				continue // nothing was activated yet: no rule can render this secret
			}
			switch st := serverSecretState(r, srv.state[m], nil); st {
			case api.SecretBehind, api.SecretMissing, api.SecretUnreadable, api.SecretStagedOnly:
				want[partsched.OpenAlert{Kind: AlertLdapBindSecretStale, Subject: sub}] = fmt.Sprintf("Server %s holds the bind password %s as %s (the record says generation %d): the rules that use it are written as reject there until it is brought up to date.", m, r.ID, st, r.ActiveGen)
			}
		}
	}
	open, err := sink.Open(ctx, []string{AlertLdapBindSecretStale})
	if err != nil {
		return err
	}
	var first error
	keys := make([]partsched.OpenAlert, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Subject < keys[j].Subject })
	for _, k := range keys {
		if err := sink.Raise(ctx, k.Kind, "critical", k.Subject, want[k]); err != nil && first == nil {
			first = err
		}
	}
	for _, a := range open {
		if _, ok := want[a]; ok || unread[a.Subject] {
			continue
		}
		if err := sink.Clear(ctx, a.Kind, a.Subject); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// currentRules are the rules and the TLS requirement in force (tests replace the read of the system database).
func (o *Ops) currentRules(ctx context.Context) (api.NetworkAccess, error) {
	if o.rulesOverride != nil {
		r, err := o.rulesOverride(ctx)
		return api.NetworkAccess{Rules: r}, err
	}
	return o.GetNetworkAccess(ctx)
}

// unprocessable is a 422 with the field that broke the rule (the text never repeats a value).
func unprocessable(detail string, errs ...problem.FieldError) *problem.Problem {
	p := problem.New(problem.Unprocessable, detail)
	p.Errors = errs
	return p
}

// SecretTupleDigest is the digest of the tuple of a write request, for the audit record (the tuple is where the password may be sent, not a secret).
func (o *Ops) SecretTupleDigest(req api.LdapBindSecretWriteRequest, id string) string {
	tp, err := tupleOf(id, req)
	if err != nil {
		return ""
	}
	c, err := tp.Canonical()
	if err != nil {
		return ""
	}
	return secretstore.TupleDigest(c)
}

// TaskGeneration reads the generation that a task of the stored bind password works on (the task input holds the reference and the generation, never the value).
func TaskGeneration(t task.Task) int64 {
	var p ldapSecretParams
	if json.Unmarshal(t.Input, &p) != nil {
		return 0
	}
	if p.Generation == 0 {
		return p.Tombstone
	}
	return p.Generation
}

// heldOut is the refusal of every operation of the stored bind password while it is held out of the release (secretstore/gate.go): the existing problem code
// unsupported_operation, 422, with the sentence of the release.
func heldOut() error {
	return problem.New(problem.UnsupportedOp, secretstore.HeldOutMessage)
}
