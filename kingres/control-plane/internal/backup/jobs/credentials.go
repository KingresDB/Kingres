// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/credstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The credentials of a repository (design 8.5 and 17): the access keys of an S3 bucket and the key of an encrypted repository are a sealed file on every server. The server
// that takes the keys from the administrator seals them under its own key at a new generation and the task backup.repository.credentials sends them to every other server,
// which seals them under its own key. A secret is in memory for a call and in a sealed file; it is never in the input of a task, in the system database, in a log, in an
// audit entry or in an error.

// The task kind and its subject.
const (
	KindCredentials    = "backup.repository.credentials"
	SubjectCredentials = "repository-credentials"
)

// The internal calls of the credentials. Both are made by the leader and are repeatable: the same generation written again changes nothing.
const (
	CallCredentialsPut        = "POST /backup/credentials/put"
	CallCredentialsGeneration = "POST /backup/credentials/generation"

	PathCredentialsPut        = "/backup/credentials/put"
	PathCredentialsGeneration = "/backup/credentials/generation"
)

// CredentialsWire is the secret document on the wire between servers (mutual TLS). It prints as a placeholder in every format, so that a log line, an error and a %v of a
// request never show it.
type CredentialsWire struct {
	AccessKeyID     string `json:"accessKeyId,omitempty"`
	SecretAccessKey string `json:"secretAccessKey,omitempty"`
	SessionToken    string `json:"sessionToken,omitempty"`
	SharedKey       []byte `json:"sharedKey,omitempty"`
	PublicKey       []byte `json:"publicKey,omitempty"`
}

// String implements fmt.Stringer.
func (CredentialsWire) String() string { return "[credentials]" }

// GoString implements fmt.GoStringer.
func (CredentialsWire) GoString() string { return "[credentials]" }

// Format implements fmt.Formatter: no verb prints a secret.
func (CredentialsWire) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "[credentials]") }

// WireOf makes the wire document of credentials.
func WireOf(c credstore.Credentials) CredentialsWire {
	return CredentialsWire{AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken, SharedKey: c.SharedKey, PublicKey: c.PublicKey}
}

// Credentials returns the credentials of the wire document.
func (w CredentialsWire) Credentials() credstore.Credentials {
	return credstore.Credentials{AccessKeyID: w.AccessKeyID, SecretAccessKey: w.SecretAccessKey, SessionToken: w.SessionToken, SharedKey: w.SharedKey, PublicKey: w.PublicKey}
}

// CredentialsPutRequest is the body of CallCredentialsPut: the one place where a server receives a secret.
type CredentialsPutRequest struct {
	RepositoryID int64           `json:"repositoryId"`
	Generation   int64           `json:"generation"`
	Credentials  CredentialsWire `json:"credentials"`
}

// String implements fmt.Stringer (a request is never printed with its secret).
func (r CredentialsPutRequest) String() string {
	return fmt.Sprintf("credentials of repository %d at generation %d", r.RepositoryID, r.Generation)
}

// CredentialsPutReply is the answer of CallCredentialsPut.
type CredentialsPutReply struct {
	Server     string `json:"server"`
	Generation int64  `json:"generation"`
}

// CredentialsGenerationRequest is the body of CallCredentialsGeneration.
type CredentialsGenerationRequest struct {
	RepositoryID int64 `json:"repositoryId"`
}

// CredentialsGenerationReply says which generation of the credentials a server holds; Missing is true when it holds no file.
type CredentialsGenerationReply struct {
	Server     string `json:"server"`
	Generation int64  `json:"generation"`
	Missing    bool   `json:"missing,omitempty"`
}

// CredentialPeers is what the task needs of the servers (Dispatcher implements it).
type CredentialPeers interface {
	PutCredentials(ctx context.Context, server string, req CredentialsPutRequest) error
	CredentialGeneration(ctx context.Context, server string, repositoryID int64) (CredentialsGenerationReply, error)
}

var _ CredentialPeers = (*Dispatcher)(nil)

func (w *Worker) creds() credstore.Store { return credstore.Store{Dir: w.DataDir} }

// PutCredentials writes the credentials of a repository on this server. A generation below the one that is held is refused with ErrOlderGeneration.
func (w *Worker) PutCredentials(req CredentialsPutRequest) (CredentialsPutReply, error) {
	if err := w.creds().Put(req.RepositoryID, req.Generation, req.Credentials.Credentials()); err != nil {
		return CredentialsPutReply{}, err
	}
	return CredentialsPutReply{Server: w.Self, Generation: req.Generation}, nil
}

// CredentialGeneration says which generation this server holds.
func (w *Worker) CredentialGeneration(id int64) (CredentialsGenerationReply, error) {
	g, err := w.creds().Generation(id)
	switch {
	case errors.Is(err, credstore.ErrMissing):
		return CredentialsGenerationReply{Server: w.Self, Missing: true}, nil
	case err != nil:
		return CredentialsGenerationReply{}, err
	}
	return CredentialsGenerationReply{Server: w.Self, Generation: g}, nil
}

func (w *Worker) handleCredentials(key string, body []byte) (any, error) {
	bad := &internalapi.CallError{Status: http.StatusBadRequest, Code: "bad_request", Message: errBadBody.Error()}
	switch key {
	case CallCredentialsPut:
		var req CredentialsPutRequest
		if err := strict(body, &req); err != nil || req.RepositoryID <= 0 || req.Generation <= 0 {
			return nil, bad
		}
		out, err := w.PutCredentials(req)
		if errors.Is(err, credstore.ErrOlderGeneration) {
			return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "older_generation", Message: err.Error()}
		}
		if err != nil {
			// the text of the error never holds a secret (the store prints none), but the call says only what it did
			return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "credentials_failed", Message: "this server could not write the credentials"}
		}
		return out, nil
	default:
		var req CredentialsGenerationRequest
		if err := strict(body, &req); err != nil || req.RepositoryID <= 0 {
			return nil, bad
		}
		return w.CredentialGeneration(req.RepositoryID)
	}
}

// PutCredentials sends the credentials to a server.
func (d *Dispatcher) PutCredentials(ctx context.Context, server string, req CredentialsPutRequest) error {
	if server == d.Self {
		_, err := d.Worker.PutCredentials(req)
		return err
	}
	if err := d.remote(server); err != nil {
		return err
	}
	var out CredentialsPutReply
	return d.Call(ctx, server, "POST", PathCredentialsPut, req, &out)
}

// CredentialGeneration asks a server which generation it holds.
func (d *Dispatcher) CredentialGeneration(ctx context.Context, server string, id int64) (CredentialsGenerationReply, error) {
	if server == d.Self {
		return d.Worker.CredentialGeneration(id)
	}
	var out CredentialsGenerationReply
	if err := d.remote(server); err != nil {
		return out, err
	}
	err := d.Call(ctx, server, "POST", PathCredentialsGeneration, CredentialsGenerationRequest{RepositoryID: id}, &out)
	return out, err
}

// ---------------------------------------------------------------- backup.repository.credentials

// CredentialsInput is the input of backup.repository.credentials: the repository and the generation to send, never a key.
type CredentialsInput struct {
	RepositoryID int64 `json:"repositoryId"`
	Generation   int64 `json:"generation"`
}

// CredentialServer is what the task found on one server; state is ok, missing or older.
type CredentialServer struct {
	ServerID   string `json:"serverId"`
	State      string `json:"state"`
	Generation int64  `json:"generation,omitempty"`
	Error      string `json:"error,omitempty"`
}

func (t *Tasks) credentialsDefinition() task.Definition {
	return task.Definition{Kind: KindCredentials, Steps: []task.Step{{Name: "Send the credentials to every server", Interruptible: true, Run: t.credentialsStep}}}
}

func (t *Tasks) credentialsStep(ctx context.Context, env *task.Env) error {
	var in CredentialsInput
	if err := decode(env, &in); err != nil {
		return err
	}
	peers, ok := t.Peers.(CredentialPeers)
	if !ok {
		return fail("unsupported_operation", "this server cannot send the credentials of a repository")
	}
	if _, _, err := t.loadRepository(ctx, in.RepositoryID); err != nil {
		return err
	}
	local := credstore.Store{Dir: t.DataDir}
	creds, held, err := local.Get(in.RepositoryID)
	switch {
	case errors.Is(err, credstore.ErrMissing), err == nil && held < in.Generation:
		return fail("credentials_missing", "the server that runs the task does not hold the credentials of generation %d: set them again", in.Generation)
	case err != nil:
		return fail("credentials_missing", "the credentials of the repository cannot be opened on the server that runs the task: set them again")
	}
	servers, err := t.Peers.Servers(ctx)
	if err != nil {
		return fmt.Errorf("reading the servers of the cluster: %w", err)
	}
	sort.Strings(servers)
	states := make([]CredentialServer, len(servers))
	req := CredentialsPutRequest{RepositoryID: in.RepositoryID, Generation: held, Credentials: WireOf(creds)}
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			states[i] = sendCredentials(ctx, peers, s, req)
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := t.Sys(ctx, func(c *pgx.Conn) error { return catalog.RecordCredentialServers(ctx, c, in.RepositoryID, states) }); err != nil {
		return fmt.Errorf("recording which servers hold the credentials: %w", err)
	}
	var bad []string
	for _, s := range states {
		if s.State != "ok" {
			bad = append(bad, s.ServerID+" ("+s.State+")")
		}
	}
	if len(bad) > 0 {
		_ = env.SetDetail(ctx, fmt.Sprintf("generation %d is not on every server: %v", held, bad))
		return fail("credentials_missing", "the credentials of generation %d did not reach %v: set them again when those servers are back", held, bad)
	}
	_ = env.SetDetail(ctx, fmt.Sprintf("generation %d is on %d servers", held, len(servers)))
	return nil
}

// sendCredentials makes one server hold the credentials at the generation: a server that already holds that generation or a higher one is left alone (the write is not
// repeated), one that holds none or an older one gets the file.
func sendCredentials(ctx context.Context, p CredentialPeers, server string, req CredentialsPutRequest) CredentialServer {
	out := CredentialServer{ServerID: server}
	g, err := p.CredentialGeneration(ctx, server, req.RepositoryID)
	if err == nil && !g.Missing && g.Generation >= req.Generation {
		out.State, out.Generation = "ok", g.Generation // a server that holds a newer file than the task's is current: the task's own copy is the older
		return out
	}
	had := err == nil && !g.Missing
	// a server of an older package set does not know the call: it is told as missing with the reason, never as a failure of the task alone
	if err := p.PutCredentials(ctx, server, req); err != nil {
		out.State, out.Error = "missing", "the server could not be given the credentials"
		if had {
			out.State = "older"
		}
		return out
	}
	out.State, out.Generation = "ok", req.Generation
	return out
}

// PutCredentialsToJoiner gives the server that joins the keys of every repository that has them, from the files of this server (the leader holds the newest generation of
// each), before its first instance is made: an instance there would otherwise run an archive command that cannot open its repository. A repository for which this server
// holds no file is left to the task that sends the keys (the repository shows the new server as missing until then).
func PutCredentialsToJoiner(ctx context.Context, p CredentialPeers, dataDir, server string, repositories func(ctx context.Context) ([]int64, error)) error {
	ids, err := repositories(ctx)
	if err != nil {
		return fmt.Errorf("reading the repositories: %w", err)
	}
	local := credstore.Store{Dir: dataDir}
	for _, id := range ids {
		c, gen, err := local.Get(id)
		if errors.Is(err, credstore.ErrMissing) {
			continue
		}
		if err != nil {
			return fmt.Errorf("opening the keys of repository %d on this server: %w", id, err)
		}
		if err := p.PutCredentials(ctx, server, CredentialsPutRequest{RepositoryID: id, Generation: gen, Credentials: WireOf(c)}); err != nil {
			return fmt.Errorf("giving the new server the keys of repository %d: %w", id, err)
		}
	}
	return nil
}
