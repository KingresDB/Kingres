// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/credstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/crypt"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/storeopen"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The repositories that live in a bucket, the keys of an encrypted repository and the check of the recovery sheet (design 8.5, 8.6 and 17).
//
// Where a secret is: the access keys come in the body of setBackupRepositoryCredentials and go straight into the sealed file of this server; the key of a shared-key
// repository is made here and goes into the same file, and into the recovery sheet that the answer of createBackupRepository carries once. None of them is written to the
// system database (only the generation, a salt and a short salted fingerprint), to a task input (the repository and the generation), to an audit entry, to a log or to
// the text of an error: an error that the store gives is cleaned of the secrets of the call before it is returned.

var (
	// ErrOlderGeneration is 409 older_generation.
	ErrOlderGeneration = credstore.ErrOlderGeneration
	// ErrCredentialsMissing is 409 credentials_missing: the server that takes the call holds no keys of the repository to build on.
	ErrCredentialsMissing = errors.New("this server holds no keys of the repository")
	// ErrKeyCheckFailed is 422 key_check_failed: the key does not open the canary or an object of the archive.
	ErrKeyCheckFailed = errors.New("the key does not open the repository")
	// ErrKeySheetUnchecked is 409 key_sheet_unchecked: the repository is encrypted and the recovery sheet of its key was never checked.
	ErrKeySheetUnchecked = errors.New("the recovery sheet of the repository was never checked")
)

// CreateRepositoryRequest is the body of createBackupRepository.
type CreateRepositoryRequest struct {
	Name                         string              `json:"name"`
	Kind                         string              `json:"kind"`
	Directory                    string              `json:"directory"`
	AcknowledgePlainDirectory    bool                `json:"acknowledgePlainDirectory"`
	S3                           *storeopen.S3Config `json:"s3"`
	AcknowledgeInsecureTransport bool                `json:"acknowledgeInsecureTransport"`
	Encryption                   string              `json:"encryption"`
	PublicKey                    string              `json:"publicKey"`
}

// CredentialsRequest is the body of setBackupRepositoryCredentials. It prints as a placeholder in every format.
type CredentialsRequest struct {
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey"`
	SessionToken    string `json:"sessionToken"`
}

// String implements fmt.Stringer.
func (CredentialsRequest) String() string { return "[credentials]" }

// GoString implements fmt.GoStringer.
func (CredentialsRequest) GoString() string { return "[credentials]" }

// Format implements fmt.Formatter: no verb prints a secret.
func (CredentialsRequest) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "[credentials]") }

var bucketRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

// creds is the sealed store of this server.
func (s *Service) creds() credstore.Store { return credstore.Store{Dir: s.DataDir} }

// checkS3 validates what says where the bucket is and returns the configuration as it is kept. The endpoint must be https unless it is a loopback address or the
// administrator acknowledged a plain one (design 8.6).
func checkS3(c *storeopen.S3Config, acknowledgeInsecure bool) (storeopen.S3Config, error) {
	if c == nil {
		return storeopen.S3Config{}, &ValidationError{"s3", "a repository of the kind s3 needs its endpoint, region and bucket"}
	}
	out := *c
	u, err := url.Parse(strings.TrimSpace(c.Endpoint))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return out, &ValidationError{"s3/endpoint", "the endpoint is an http or https URL with a host and no path, user or query"}
	}
	out.Endpoint = strings.TrimSuffix(u.String(), "/")
	if u.Scheme == "http" && !isLoopback(u.Hostname()) && !acknowledgeInsecure {
		return out, &ValidationError{"s3/endpoint", "the endpoint is not https: use https, or acknowledge the insecure transport (acknowledgeInsecureTransport) for a store on a network that you trust"}
	}
	out.AcknowledgeInsecureTransport = u.Scheme == "http" && !isLoopback(u.Hostname())
	if strings.TrimSpace(c.Region) == "" || strings.ContainsFunc(c.Region, unicode.IsSpace) {
		return out, &ValidationError{"s3/region", "the region is a name without spaces"}
	}
	if !bucketRE.MatchString(c.Bucket) {
		return out, &ValidationError{"s3/bucket", "the bucket is a name of 3 to 63 lower case letters, digits, dots and hyphens"}
	}
	if p := c.Prefix; p != "" && (strings.HasPrefix(p, "/") || strings.Contains(p, "..") || strings.Contains(p, "//") || len(p) > 512 || strings.ContainsFunc(p, unicode.IsControl)) {
		return out, &ValidationError{"s3/prefix", "the prefix is a relative key prefix without .. and without control characters"}
	}
	if c.CAPEM != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(c.CAPEM)) {
			return out, &ValidationError{"s3/caPem", "the CA bundle holds no certificate"}
		}
	}
	return out, nil
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// encryptionMode validates the mode and the public key that goes with it and returns the key material that the servers hold: the shared key made here, or the public key.
func encryptionMode(req CreateRepositoryRequest) (mode string, c credstore.Credentials, sheetKey []byte, err error) {
	mode = req.Encryption
	if mode == "" {
		mode = engine.EncryptionNone
	}
	switch mode {
	case engine.EncryptionNone:
		if req.PublicKey != "" {
			return mode, c, nil, &ValidationError{"publicKey", "a public key belongs to the mode public-key"}
		}
	case engine.EncryptionSharedKey:
		if req.PublicKey != "" {
			return mode, c, nil, &ValidationError{"publicKey", "a public key belongs to the mode public-key"}
		}
		k, kerr := crypt.NewSharedKey()
		if kerr != nil {
			return mode, c, nil, kerr
		}
		c.SharedKey, sheetKey = k, k
	case engine.EncryptionPublicKey:
		pub, perr := crypt.PublicKeyOf(req.PublicKey)
		if perr != nil {
			return mode, c, nil, &ValidationError{"publicKey", "the public key is not written in the format of kingres-cli backup key generate"}
		}
		c.PublicKey = pub.Bytes()
	default:
		return mode, c, nil, &ValidationError{"encryption", "the encryption is none, shared-key or public-key"}
	}
	return mode, c, sheetKey, nil
}

// engineRepo is the repository as this server's engine opens it.
func (s *Service) engineRepo(r catalog.Repository) (engine.Repository, error) {
	spec, err := jobs.SpecOf(r, s.ClusterID())
	if err != nil {
		return engine.Repository{}, err
	}
	return spec.Repository(filepath.Clean(s.DataDir), []string{filepath.Join(s.DataDir, "instances")}), nil
}

// canaryText is what the key canary of a repository holds: a text that only a right key reads back.
func canaryText(id int64) []byte {
	return []byte(fmt.Sprintf("kingres-key-canary-v1 repository=%d", id))
}

// adopt makes the repository ready to be written: the identity file, and the key canary of an encrypted repository (sealed with the key of the repository, so that the
// check of the recovery sheet has something that only the right key opens). Both are written once and left alone when they are there.
func (s *Service) adopt(ctx context.Context, r engine.Repository) error {
	if err := s.Engine.RepositoryInit(ctx, r, engine.Identity{ClusterID: s.ClusterID()}); err != nil {
		return err
	}
	if r.Encryption == "" || r.Encryption == engine.EncryptionNone {
		return nil
	}
	st, err := s.Engine.Store(r)
	if err != nil {
		return err
	}
	return writeCanary(ctx, st, r.ID)
}

// adoptWith is adopt through a store that was opened from keys that are not sealed anywhere yet: the identity file, and the key canary of an encrypted repository.
func (s *Service) adoptWith(ctx context.Context, st repo.Store, r engine.Repository) error {
	if _, err := repo.Adopt(ctx, st, s.ClusterID(), ""); err != nil {
		return err
	}
	if r.Encryption == "" || r.Encryption == engine.EncryptionNone {
		return nil
	}
	return writeCanary(ctx, st, r.ID)
}

func writeCanary(ctx context.Context, st repo.Store, id int64) error {
	_, err := st.Put(ctx, repo.CanaryKey, bytes.NewReader(canaryText(id)), repo.PutOptions{IfAbsent: true})
	if errors.Is(err, repo.ErrExist) {
		return nil
	}
	return err
}

// redact removes every secret of a call from the text of an error that something else made (a store may name what it was asked for).
func redact(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	for _, sec := range secrets {
		if len(sec) >= 4 {
			msg = strings.ReplaceAll(msg, sec, "[redacted]")
		}
	}
	if msg == err.Error() {
		return err
	}
	return &redacted{msg: msg, cause: err}
}

// redacted is an error whose text is cleaned of the secrets of the call; it still answers errors.Is and errors.As for what it wraps.
type redacted struct {
	msg   string
	cause error
}

func (e *redacted) Error() string { return e.msg }
func (e *redacted) Unwrap() error { return e.cause }

// recordHolders says, in the catalogue, that this server holds the keys at the generation and that no other server is known to: the task that sends them finds the rest. A
// repository whose keys are on one server of two is shown with credentialsMissing until that task has run.
func (s *Service) recordHolders(ctx context.Context, db catalog.DB, id, gen int64) error {
	if s.ServerID == "" {
		return nil
	}
	held := []jobs.CredentialServer{{ServerID: s.ServerID, State: "ok", Generation: gen}}
	if s.Topology != nil {
		servers, err := s.Topology.Servers(ctx)
		if err != nil {
			return fmt.Errorf("reading the servers of the cluster: %w", err)
		}
		sort.Strings(servers)
		for _, sv := range servers {
			if sv != s.ServerID {
				held = append(held, jobs.CredentialServer{ServerID: sv, State: "missing"})
			}
		}
	}
	return catalog.RecordCredentialServers(ctx, db, id, held)
}

// CreateRepository adds a repository: a directory below the data directory of kingresd (the only place the service may write, K5), or a bucket. The directory is checked
// as a directory (design 8.3) and gets its identity file, which names this cluster (R5); a bucket gets its identity file with the first keys, because nothing can be written
// to it before. An encrypted repository gets its key here (shared-key: made by this server, the sheet is in the answer once; public-key: the public key of the administrator),
// kept sealed on this server and sent to the others by the task backup.repository.credentials. The repository is `new` until it has been probed.
func (s *Service) CreateRepository(ctx context.Context, req CreateRepositoryRequest, actor string) (map[string]any, error) {
	mode, keys, sheetKey, err := encryptionMode(req)
	if err != nil {
		return nil, err
	}
	var cfgDoc map[string]any
	var dir string
	var warnings []string
	switch req.Kind {
	case "directory":
		if req.S3 != nil {
			return nil, &ValidationError{"s3", "the settings of a bucket belong to the kind s3"}
		}
		dir = filepath.Clean(req.Directory)
		if !filepath.IsAbs(dir) || strings.Contains(req.Directory, "..") {
			return nil, &ValidationError{"directory", "the directory is not an absolute path without .."}
		}
		rel, rerr := filepath.Rel(filepath.Clean(s.DataDir), dir)
		if (rerr != nil || rel == "." || strings.HasPrefix(rel, "..")) && !repo.UnderExtraBase(dir) {
			return nil, &ValidationError{"directory", "the directory must lie below the data directory of kingresd, the only place the service may write"}
		}
		rep, cerr := repo.CheckDirectory(repo.DirCheck{Path: dir, Base: filepath.Clean(s.DataDir), DataPaths: []string{filepath.Join(s.DataDir, "instances")}, AcknowledgePlainDirectory: req.AcknowledgePlainDirectory})
		if cerr != nil {
			return nil, &ValidationError{"directory", cerr.Error()}
		}
		warnings, err = DataDiskRule(rep.Warnings, req.AcknowledgePlainDirectory)
		if err != nil {
			return nil, err
		}
		cfgDoc = map[string]any{"directory": dir, "base": filepath.Clean(s.DataDir), "warnings": warnings, "acknowledgePlainDirectory": req.AcknowledgePlainDirectory}
	case "s3":
		if req.Directory != "" {
			return nil, &ValidationError{"directory", "a directory belongs to the kind directory"}
		}
		s3c, cerr := checkS3(req.S3, req.AcknowledgeInsecureTransport)
		if cerr != nil {
			return nil, cerr
		}
		cfgDoc = map[string]any{"s3": s3c}
	default:
		return nil, &ValidationError{"kind", "the kind of a repository is directory or s3"}
	}
	cfg, _ := json.Marshal(cfgDoc)
	encDoc, _ := json.Marshal(map[string]any{"mode": mode})

	var out map[string]any
	var created catalog.Repository
	var startSync bool
	var sealedID int64 // the key file sealed in this call, until the row that it belongs to is committed
	err = s.Sys(ctx, func(c *pgx.Conn) error {
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		r, err := catalog.CreateRepository(ctx, tx, req.Name, req.Kind, cfg, encDoc, s.ClusterID(), actor)
		if err != nil {
			if strings.Contains(err.Error(), "backup_repository_name") || strings.Contains(err.Error(), "23505") {
				return fmt.Errorf("%w: a repository is called %s", ErrConflict, req.Name)
			}
			return err
		}
		keepKeys := mode != engine.EncryptionNone
		if keepKeys {
			gen, err := catalog.ReserveGeneration(ctx, tx, r.ID)
			if err != nil {
				return err
			}
			if err := s.creds().Put(r.ID, gen, keys); err != nil {
				return fmt.Errorf("sealing the key of the repository on this server: %w", err)
			}
			sealedID = r.ID
			salt := make([]byte, 16)
			if _, err := io.ReadFull(rand.Reader, salt); err != nil {
				return err
			}
			if err := catalog.RecordCredentials(ctx, tx, r.ID, salt, credstore.Fingerprint(keys, salt), actor); err != nil {
				return err
			}
			if err := s.recordHolders(ctx, tx, r.ID, gen); err != nil {
				return err
			}
			startSync = true
		}
		fail := func(err error) error {
			if keepKeys {
				_ = s.creds().Remove(r.ID)
			}
			return err
		}
		if req.Kind == "directory" {
			// a directory takes its identity file and its canary now: nothing else is needed to write to it
			r2, err := catalog.GetRepository(ctx, tx, r.ID)
			if err != nil {
				return fail(err)
			}
			eng, err := s.engineRepo(r2)
			if err != nil {
				return fail(err)
			}
			eng.AcknowledgePlainDirectory = req.AcknowledgePlainDirectory
			if err := s.adopt(ctx, eng); err != nil {
				if errors.Is(err, repo.ErrBelongsToAnotherCluster) {
					return fail(err)
				}
				return fail(&ValidationError{"directory", err.Error()})
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return fail(err)
		}
		sealedID = 0 // the row is there: the file is its key
		created, err = catalog.GetRepository(ctx, c, r.ID)
		return err
	})
	if err != nil {
		if sealedID != 0 {
			// the transaction did not commit (whatever the way it failed): no row names this key file, and the only copy of a key that nothing can use is not kept
			_ = s.creds().Remove(sealedID)
		}
		return nil, err
	}
	out = repositoryJSON(created)
	if mode == engine.EncryptionSharedKey {
		out["recoverySheet"] = map[string]any{"key": crypt.EncodeKey(crypt.KindShared, sheetKey), "clusterId": s.ClusterID(), "repositoryId": created.ID, "repository": created.Name, "mode": mode}
	}
	if startSync && s.Tasks != nil && s.Topology != nil {
		// the other servers get the key now; a refusal (the task engine is not running yet) leaves them as missing, which the repository shows
		_, _ = s.Tasks.Start(ctx, jobs.KindCredentials, jobs.SubjectCredentials, fmt.Sprint(created.ID), jobs.CredentialsInput{RepositoryID: created.ID, Generation: created.CredGeneration}, actor)
	}
	return out, nil
}

func validSecret(field, v string, max int, required bool) error {
	if v == "" {
		if required {
			return &ValidationError{field, "it is required"}
		}
		return nil
	}
	if len(v) > max || strings.ContainsFunc(v, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return &ValidationError{field, "it is a string without spaces or control characters, of at most " + fmt.Sprint(max) + " bytes"}
	}
	return nil
}

// SetCredentials seals the access keys of a bucket on this server at the next generation and starts the task that sends them to every server. The keys are used at once to
// make the repository ready (its identity file and its key canary are written with them), so that a key that the store refuses is told here and is not left to a probe.
func (s *Service) SetCredentials(ctx context.Context, id int64, req CredentialsRequest, actor string) (task.Task, error) {
	if err := s.needTasks(); err != nil {
		return task.Task{}, err
	}
	if err := validSecret("accessKeyId", req.AccessKeyID, 256, true); err != nil {
		return task.Task{}, err
	}
	if err := validSecret("secretAccessKey", req.SecretAccessKey, 1024, true); err != nil {
		return task.Task{}, err
	}
	if err := validSecret("sessionToken", req.SessionToken, 4096, false); err != nil {
		return task.Task{}, err
	}
	secrets := []string{req.AccessKeyID, req.SecretAccessKey, req.SessionToken}
	var gen int64
	var row catalog.Repository
	err := s.Sys(ctx, func(c *pgx.Conn) (retErr error) {
		var err error
		row, err = catalog.GetRepository(ctx, c, id)
		if errors.Is(err, catalog.ErrNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if row.Kind != "s3" {
			return &ValidationError{"repositoryId", "only a repository of the kind s3 has access keys"}
		}
		if row.State == "retired" {
			return &ValidationError{"repositoryId", "the repository is retired"}
		}
		next := credstore.Credentials{AccessKeyID: req.AccessKeyID, SecretAccessKey: req.SecretAccessKey, SessionToken: req.SessionToken}
		if mode := modeOf(row); mode != engine.EncryptionNone {
			// the key of the repository is kept in the same file: the new file must carry it, so this server must hold the current one
			cur, held, gerr := s.creds().Get(id)
			if gerr != nil || held < row.CredGeneration {
				return fmt.Errorf("%w: the key of the encrypted repository is on the servers that hold generation %d, and this one does not", ErrCredentialsMissing, row.CredGeneration)
			}
			next.SharedKey, next.PublicKey = cur.SharedKey, cur.PublicKey
		}
		// The new keys are tried before anything is sealed or counted: keys that the store refuses must not replace the keys that work (every server archives with the file).
		eng, err := s.engineRepo(row)
		if err != nil {
			return err
		}
		if err := s.tryKeys(ctx, eng, next); err != nil {
			if errors.Is(err, repo.ErrBelongsToAnotherCluster) {
				return err
			}
			return fmt.Errorf("%w: %w", ErrUnreachable, redact(err, secrets...))
		}
		prev, _, gerr := s.creds().Get(id)
		hadPrev := gerr == nil
		gen, err = catalog.ReserveGeneration(ctx, c, id)
		if err != nil {
			return err
		}
		if err := s.creds().Put(id, gen, next); err != nil {
			return redact(err, secrets...)
		}
		// whatever fails from here on puts the keys that worked back, under the generation that was counted
		defer func() {
			if retErr != nil && hadPrev {
				_ = s.creds().Put(id, gen, prev)
			}
		}()
		salt := row.CredSalt
		if len(salt) == 0 {
			salt = make([]byte, 16)
			if _, err := io.ReadFull(rand.Reader, salt); err != nil {
				return err
			}
		}
		// the sealed file is read back the way every server reads it, before the catalogue says anything of the new keys
		if err := s.adopt(ctx, eng); err != nil {
			if errors.Is(err, repo.ErrBelongsToAnotherCluster) {
				return err
			}
			return fmt.Errorf("%w: %w", ErrUnreachable, redact(err, secrets...))
		}
		// the fingerprint and the holders are one step: both or neither, so that the keys that are put back are the ones that the catalogue shows
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := catalog.RecordCredentials(ctx, tx, id, salt, credstore.Fingerprint(next, salt), actor); err != nil {
			return err
		}
		if err := s.recordHolders(ctx, tx, id, gen); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	if err != nil {
		return task.Task{}, err
	}
	return s.Tasks.Start(ctx, jobs.KindCredentials, jobs.SubjectCredentials, fmt.Sprint(id), jobs.CredentialsInput{RepositoryID: id, Generation: gen}, actor)
}

// tryKeys opens the store of the repository from keys that are held in memory only and makes the repository ready through it (the identity file, the key canary), so that a
// key that the store refuses is found before it is sealed anywhere.
func (s *Service) tryKeys(ctx context.Context, eng engine.Repository, c credstore.Credentials) error {
	st, err := storeopen.Open(storeopen.Params{Kind: eng.Kind, Directory: eng.Directory, Base: eng.Base, S3: eng.S3, RepositoryID: eng.ID, Encryption: eng.Encryption, Override: &c})
	if err != nil {
		return err
	}
	return s.adoptWith(ctx, st, eng)
}

// publicKeyNotice is what a repository that is encrypted to a public key says of itself (a warning of its answer), and the text of the refusals: no server holds the private key,
// and this release has no way to give it to the task of an expiry, a verification or a restore, which read the backups.
const publicKeyNotice = "encrypted to a public key: the servers can write and never read, and this release cannot give the private key to a task, so the expiry of backups, their verification, the planning of a restore and every restore are refused for this repository (known limit; the repository is written to and its key can be checked)"

// publicKeyRefusal refuses, before anything changes, an operation that must read the backups of a repository that is encrypted to a public key: no server holds the private key.
// It is 409 credentials_missing.
func publicKeyRefusal(r catalog.Repository, op string) error {
	if modeOf(r) != engine.EncryptionPublicKey {
		return nil
	}
	return fmt.Errorf("%w: %s needs to read the backups of repository %q, which is %s", ErrCredentialsMissing, op, r.Name, publicKeyNotice)
}

// modeOf reads the encryption mode of a repository row.
func modeOf(r catalog.Repository) string {
	var enc struct {
		Mode string `json:"mode"`
	}
	if json.Unmarshal(r.Encryption, &enc) == nil && enc.Mode != "" {
		return enc.Mode
	}
	return engine.EncryptionNone
}

// CheckKey opens the key canary of an encrypted repository, and one object of its archive when it holds one, with the key as it is written on the recovery sheet. It
// stores nothing of the key. A key that is not in the format of the sheet is a ValidationError that does not repeat it; a key that does not open the repository is
// ErrKeyCheckFailed.
func (s *Service) CheckKey(ctx context.Context, id int64, text string) (map[string]any, error) {
	var row catalog.Repository
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		var err error
		row, err = catalog.GetRepository(ctx, c, id)
		if errors.Is(err, catalog.ErrNotFound) {
			return ErrNotFound
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	mode := modeOf(row)
	if mode == engine.EncryptionNone {
		return nil, &ValidationError{"repositoryId", "the repository is not encrypted: it has no key"}
	}
	var keys crypt.Keys
	switch mode {
	case engine.EncryptionSharedKey:
		k, kerr := crypt.DecodeKey(crypt.KindShared, text)
		if kerr != nil {
			return nil, &ValidationError{"key", kerr.Error()}
		}
		keys.Shared = k
	default:
		priv, kerr := crypt.PrivateKeyOf(text)
		if kerr != nil {
			return nil, &ValidationError{"key", kerr.Error()}
		}
		keys.Private, keys.Public = priv, priv.PublicKey()
	}
	spec, err := jobs.SpecOf(row, s.ClusterID())
	if err != nil {
		return nil, err
	}
	// the plain store: the repository is read through the key that was typed and not through the key this server holds
	st, err := storeopen.Open(storeopen.Params{Kind: row.Kind, Directory: spec.Directory, Base: filepath.Clean(s.DataDir), S3: spec.S3, RepositoryID: id, Encryption: engine.EncryptionNone, Creds: s.creds()})
	if err != nil {
		if errors.Is(err, credstore.ErrMissing) {
			return nil, fmt.Errorf("%w: the keys of the bucket are not on this server", ErrCredentialsMissing)
		}
		return nil, err
	}
	sealed := &crypt.Store{Inner: st, Mode: mode, Keys: keys, RepositoryID: fmt.Sprint(id)}
	opened := []string{}
	rc, _, err := sealed.Get(ctx, repo.CanaryKey)
	if err != nil {
		if errors.Is(err, crypt.ErrOpen) || errors.Is(err, crypt.ErrKeyNeeded) || errors.Is(err, crypt.ErrNotSealed) || errors.Is(err, repo.ErrNotExist) {
			return nil, ErrKeyCheckFailed
		}
		return nil, err
	}
	got, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil {
		if errors.Is(rerr, crypt.ErrOpen) || errors.Is(rerr, crypt.ErrKeyNeeded) {
			return nil, ErrKeyCheckFailed
		}
		return nil, rerr
	}
	if !bytes.Equal(got, canaryText(id)) {
		return nil, ErrKeyCheckFailed
	}
	opened = append(opened, "canary")
	if key, found, err := firstArchiveObject(ctx, st); err != nil {
		return nil, err
	} else if found {
		rc, _, err := sealed.Get(ctx, key)
		if err != nil {
			return nil, ErrKeyCheckFailed
		}
		_, cerr := io.Copy(io.Discard, io.LimitReader(rc, 4<<20))
		_ = rc.Close()
		if cerr != nil {
			if errors.Is(cerr, crypt.ErrOpen) || errors.Is(cerr, crypt.ErrKeyNeeded) {
				return nil, ErrKeyCheckFailed
			}
			return nil, cerr
		}
		opened = append(opened, key)
	}
	var at time.Time
	err = s.Sys(ctx, func(c *pgx.Conn) error {
		var err error
		at, err = catalog.MarkKeySheetChecked(ctx, c, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "opened": opened, "keySheetCheckedAt": at.UTC().Format(time.RFC3339)}, nil
}

// firstArchiveObject finds one object of the archive of any lineage, walking down three levels (lineage, timeline, object); a repository whose archive is empty has none.
func firstArchiveObject(ctx context.Context, st repo.Store) (string, bool, error) {
	prefix := repo.ArchiveDir + "/"
	for depth := 0; depth < 3; depth++ {
		names, err := st.Children(ctx, prefix)
		if err != nil {
			return "", false, err
		}
		if len(names) == 0 {
			return "", false, nil
		}
		next := prefix + names[0]
		if !strings.HasSuffix(names[0], "/") {
			return next, true, nil
		}
		prefix = next
	}
	return "", false, nil
}
