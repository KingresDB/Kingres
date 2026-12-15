// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/crypt"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/s3store"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/storeopen"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The repositories that live in a bucket, the keys of an encrypted repository and the check of the recovery sheet (design 8.5, 8.6 and 17).
//
// Where a secret is: the access keys come in the body of setBackupRepositoryCredentials and go straight into the sealed file of this server; the key of a shared-key
// repository is made here and goes into the same file, and into the recovery sheet that the answer of createBackupRepository carries once. None of them is written to the
// system database (only the number of changes and the ids of the two secrets), to a task input (the repository and the generation), to an audit entry, to a log or to
// the text of an error: an error that the store gives is cleaned of the secrets of the call before it is returned.

var (
	// ErrOlderGeneration is 409 older_generation.
	ErrOlderGeneration = errors.New("the credentials on this server are of a higher generation")
	// ErrCredentialsMissing is 409 credentials_missing: the server that takes the call holds no keys of the repository to build on.
	ErrCredentialsMissing = errors.New("this server holds no keys of the repository")
	// ErrKeyCheckFailed is 422 key_check_failed: the key does not open the canary or an object of the archive.
	ErrKeyCheckFailed = errors.New("the key does not open the repository")
	// ErrKeySheetUnchecked is 409 key_sheet_unchecked: the repository is encrypted and the recovery sheet of its key was never checked.
	ErrKeySheetUnchecked = errors.New("the recovery sheet of the repository was never checked")
)

// CreateRepositoryRequest is the body of createBackupRepository.
type CreateRepositoryRequest struct {
	Name                      string              `json:"name"`
	Kind                      string              `json:"kind"`
	Directory                 string              `json:"directory"`
	AcknowledgePlainDirectory bool                `json:"acknowledgePlainDirectory"`
	S3                        *storeopen.S3Config `json:"s3"`
	Encryption                string              `json:"encryption"`
	PublicKey                 string              `json:"publicKey"`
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

// repositoryNameRE is the pattern of the name of a repository (BackupRepositoryCreateRequest.name; the CHECK of kingres_cp.backup_repository).
var repositoryNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

var bucketRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

// The two fields of the Service that the store needs are Creds (the leader's writes) and Source (this server's reads, with the binding).
// Secrets is what this service needs of the shared credential store (credsvc.Service implements it): the leader writes a secret to every server of its audience.
type Secrets interface {
	Rotate(ctx context.Context, req credsvc.StageRequest, check credsvc.CheckFunc) (credsvc.Record, error)
	// Delete removes a secret that no owner references any more (a repository that could not be made).
	Delete(ctx context.Context, actor, id string) (credsvc.Deleted, error)
}

// checkS3 validates what says where the bucket is and returns the configuration as it is kept; it returns the first mistake. checkS3All returns them all.
func checkS3(c *storeopen.S3Config) (storeopen.S3Config, error) {
	out, bad := checkS3All(c)
	if len(bad) > 0 {
		return out, bad[0]
	}
	return out, nil
}

// checkS3All validates what says where the bucket is, field by field, and returns the configuration as it is kept and every mistake. The endpoint must be https: the keys of
// a bucket are kept only for an https endpoint (the binding of backup.s3, ADR 0067), so a repository on a plain endpoint could never receive them (review of 2026-12-08, M1).
func checkS3All(c *storeopen.S3Config) (storeopen.S3Config, []*ValidationError) {
	if c == nil {
		return storeopen.S3Config{}, []*ValidationError{{"s3", "a repository of the kind s3 needs its endpoint, region and bucket"}}
	}
	var bad []*ValidationError
	out := *c
	u, err := url.Parse(strings.TrimSpace(c.Endpoint))
	switch {
	case err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "":
		bad = append(bad, &ValidationError{"s3/endpoint", "the endpoint is a URL with a host and no path, user or query"})
	case s3store.CheckEndpointHost(u.Hostname()) != nil:
		bad = append(bad, &ValidationError{"s3/endpoint", "the endpoint is a link-local, multicast or unspecified address (169.254.0.0/16, fe80::/10, 224.0.0.0/4, ff00::/8, 0.0.0.0, ::); loopback and private addresses are allowed"})
	case u.Scheme != "https":
		out.Endpoint = strings.TrimSuffix(u.String(), "/")
		bad = append(bad, &ValidationError{"s3/endpoint", "the endpoint is not https: the access keys of a bucket are kept only for an https endpoint, so a bucket on a plain endpoint cannot be used"})
	default:
		out.Endpoint = strings.TrimSuffix(u.String(), "/")
	}
	if strings.TrimSpace(c.Region) == "" || strings.ContainsFunc(c.Region, unicode.IsSpace) {
		bad = append(bad, &ValidationError{"s3/region", "the region is a name without spaces"})
	}
	if !bucketRE.MatchString(c.Bucket) {
		bad = append(bad, &ValidationError{"s3/bucket", "the bucket is a name of 3 to 63 lower case letters, digits, dots and hyphens"})
	}
	if p := c.Prefix; p != "" && (strings.HasPrefix(p, "/") || strings.Contains(p, "..") || strings.Contains(p, "//") || len(p) > 512 || strings.ContainsFunc(p, unicode.IsControl)) {
		bad = append(bad, &ValidationError{"s3/prefix", "the prefix is a relative key prefix without .. and without control characters"})
	}
	if c.CAPEM != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(c.CAPEM)) {
			bad = append(bad, &ValidationError{"s3/caPem", "the CA bundle holds no certificate"})
		}
	}
	return out, bad
}

// encryptionMode validates the mode and the public key that goes with it and returns the key material that the servers hold: the shared key made here, or the public key.
func encryptionMode(req CreateRepositoryRequest) (mode string, c repocreds.Credentials, sheetKey []byte, err error) {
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
	// Every mistake of the request that can be found without writing anything is named in one answer: the encryption, and what belongs to the kind.
	var bad []*ValidationError
	// The name is the contract's pattern. The table has the same CHECK, but a name that only the table refuses comes back as an error of PostgreSQL (a 500) after the
	// directory was checked and the identity file written, so the pattern is the first thing looked at.
	if !repositoryNameRE.MatchString(req.Name) {
		bad = append(bad, &ValidationError{"name", "the name of a repository is 1 to 63 letters, digits, dot, dash or underscore, and starts with a letter or a digit"})
	}
	mode, keys, sheetKey, err := encryptionMode(req)
	if err != nil {
		if items, ok := asValidation(err); ok {
			bad = append(bad, items...)
		} else {
			return nil, err
		}
	}
	var cfgDoc map[string]any
	var dir string
	var warnings []string
	var diskErr error
	switch req.Kind {
	case "directory":
		if req.S3 != nil {
			bad = append(bad, &ValidationError{"s3", "the settings of a bucket belong to the kind s3"})
		}
		dir = filepath.Clean(req.Directory)
		switch rel, rerr := filepath.Rel(filepath.Clean(s.DataDir), dir); {
		case !filepath.IsAbs(dir) || strings.Contains(req.Directory, ".."):
			bad = append(bad, &ValidationError{"directory", "the directory is not an absolute path without .."})
		case (rerr != nil || rel == "." || strings.HasPrefix(rel, "..")) && !repo.UnderExtraBase(dir):
			bad = append(bad, &ValidationError{"directory", "the directory must lie below the data directory of kingresd, the only place the service may write"})
		case repo.OverlapsHelperDir(s.DataDir, dir):
			bad = append(bad, &ValidationError{"directory", "repository_overlaps_helper_directory: " + dir + " is, lies below or contains " + filepath.Join(filepath.Clean(s.DataDir), repo.HelperDirName) + ", where each server keeps the state of its own instances; use another directory below the data directory"})
		default:
			rep, cerr := repo.CheckDirectory(repo.DirCheck{Path: dir, Base: filepath.Clean(s.DataDir), DataPaths: []string{filepath.Join(s.DataDir, "instances")}, AcknowledgePlainDirectory: req.AcknowledgePlainDirectory})
			if cerr != nil {
				bad = append(bad, &ValidationError{"directory", cerr.Error()})
				break
			}
			warnings, err = DataDiskRule(rep.Warnings, req.AcknowledgePlainDirectory)
			if err != nil {
				if items, ok := asValidation(err); ok {
					bad = append(bad, items...)
				} else {
					diskErr = err // the refusal for the data disk is answered when nothing else is wrong with the request
				}
				break
			}
			cfgDoc = map[string]any{"directory": dir, "base": filepath.Clean(s.DataDir), "warnings": warnings, "acknowledgePlainDirectory": req.AcknowledgePlainDirectory}
		}
	case "s3":
		if req.Directory != "" {
			bad = append(bad, &ValidationError{"directory", "a directory belongs to the kind directory"})
		}
		s3c, cerrs := checkS3All(req.S3)
		bad = append(bad, cerrs...)
		cfgDoc = map[string]any{"s3": s3c}
	default:
		bad = append(bad, &ValidationError{"kind", "the kind of a repository is directory or s3"})
	}
	if len(bad) > 0 {
		return nil, validationOf(bad)
	}
	if diskErr != nil {
		return nil, diskErr
	}
	cfg, _ := json.Marshal(cfgDoc)
	encDoc, _ := json.Marshal(map[string]any{"mode": mode})

	var out map[string]any
	var created catalog.Repository
	var keyed bool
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
		keyed = mode != engine.EncryptionNone
		if keyed {
			sid, err := secretstore.NewID()
			if err != nil {
				return err
			}
			if err := catalog.SetSecretRefs(ctx, tx, r.ID, "", sid); err != nil {
				return err
			}
		}
		if req.Kind == "directory" && !keyed {
			// a directory takes its identity file now: nothing else is needed to write to it (an encrypted one needs its key first, below)
			r2, err := catalog.GetRepository(ctx, tx, r.ID)
			if err != nil {
				return err
			}
			eng, err := s.engineRepo(r2)
			if err != nil {
				return err
			}
			eng.AcknowledgePlainDirectory = req.AcknowledgePlainDirectory
			if err := s.adopt(ctx, eng); err != nil {
				if errors.Is(err, repo.ErrBelongsToAnotherCluster) {
					return err
				}
				return &ValidationError{"directory", err.Error()}
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		created, err = catalog.GetRepository(ctx, c, r.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if keyed {
		// The key is staged on every server and activated through the store (its owner record, the repository, is committed now). A failure removes the repository that has no
		// key: the key was in memory only, so nothing can read what would be written to it.
		if err := s.putKey(ctx, created, keys, actor); err != nil {
			s.dropNewRepository(ctx, created, actor)
			return nil, err
		}
		if err := s.Sys(ctx, func(c *pgx.Conn) error {
			created, err = catalog.GetRepository(ctx, c, created.ID)
			if err != nil {
				return err
			}
			if err := s.recordHolders(ctx, c, created.ID, created.CredGeneration); err != nil {
				return err
			}
			if req.Kind == "directory" {
				eng, err := s.engineRepo(created)
				if err != nil {
					return err
				}
				eng.AcknowledgePlainDirectory = req.AcknowledgePlainDirectory
				if err := s.adopt(ctx, eng); err != nil {
					if errors.Is(err, repo.ErrBelongsToAnotherCluster) {
						return err
					}
					return &ValidationError{"directory", err.Error()}
				}
			}
			return nil
		}); err != nil {
			s.dropNewRepository(ctx, created, actor)
			return nil, err
		}
	}
	out = repositoryJSON(created)
	if mode == engine.EncryptionSharedKey {
		out["recoverySheet"] = map[string]any{"key": crypt.EncodeKey(crypt.KindShared, sheetKey), "clusterId": s.ClusterID(), "repositoryId": created.ID, "repository": created.Name, "mode": mode}
	}
	if keyed && s.Tasks != nil && s.Topology != nil {
		// the check that every server holds the key runs now; a refusal (the task engine is not running yet) leaves the servers as missing, which the repository shows
		_, _ = s.Tasks.Start(ctx, jobs.KindCredentials, jobs.SubjectCredentials, fmt.Sprint(created.ID), jobs.CredentialsInput{RepositoryID: created.ID, Generation: created.CredGeneration}, actor)
	}
	return out, nil
}

// putKey stages and activates the key of an encrypted repository (kind backup.repokey) on every server, then counts the change and records who made it.
func (s *Service) putKey(ctx context.Context, r catalog.Repository, keys repocreds.Credentials, actor string) error {
	if err := s.needStore(); err != nil {
		return err
	}
	mode := modeOf(r)
	if err := retryServers(ctx, keyPushAttempts, keyPushWait, func() error {
		_, err := s.Creds.Rotate(ctx, credsvc.StageRequest{ID: r.KeySecretID, Kind: secretstore.KindBackupRepoKey, Owner: credsvc.OwnerRef{Kind: repocreds.OwnerKind, ID: fmt.Sprint(r.ID)},
			Binding: repocreds.KeyBinding(r.ID, mode), Fields: keys.KeyFields(), Actor: actor}, nil)
		return err
	}); err != nil {
		return storeProblem(err)
	}
	return s.Sys(ctx, func(c *pgx.Conn) error {
		if _, err := catalog.ReserveGeneration(ctx, c, r.ID); err != nil {
			return err
		}
		return catalog.RecordCredentials(ctx, c, r.ID, actor)
	})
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

// SetCredentials puts the access keys of a bucket into the shared credential store (kind backup.s3) and starts the task that checks that every server holds them. The keys
// are tried at once against the bucket (its identity file and its key canary are written with them), so that a key that the store refuses is told here and is not left to a
// probe; only then are they staged on every server and activated (credsvc.Service.Rotate). They are in memory for this call and in the sealed files, nowhere else.
func (s *Service) SetCredentials(ctx context.Context, id int64, req CredentialsRequest, actor string) (task.Task, error) {
	if err := s.needTasks(); err != nil {
		return task.Task{}, err
	}
	if err := s.needStore(); err != nil {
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
	var row catalog.Repository
	err := s.Sys(ctx, func(c *pgx.Conn) error {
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
		if row.S3SecretID == "" {
			sid, err := secretstore.NewID()
			if err != nil {
				return err
			}
			// the id is recorded before anything is staged: a secret that a failed write left staged is then still named by its repository
			if err := catalog.SetSecretRefs(ctx, c, id, sid, ""); err != nil {
				return err
			}
			row.S3SecretID = sid
		}
		return nil
	})
	if err != nil {
		return task.Task{}, err
	}
	spec, err := jobs.SpecOf(row, s.ClusterID())
	if err != nil {
		return task.Task{}, err
	}
	place := repocreds.PlaceOf(spec.S3.Endpoint, spec.S3.Region, spec.S3.Bucket, spec.S3.PathStyle, spec.S3.CAPEM)
	binding, err := repocreds.S3Binding(place)
	if err != nil {
		return task.Task{}, &ValidationError{"s3/endpoint", err.Error()}
	}
	next := repocreds.Credentials{AccessKeyID: req.AccessKeyID, SecretAccessKey: req.SecretAccessKey, SessionToken: req.SessionToken}
	eng := spec.Repository(filepath.Clean(s.DataDir), []string{filepath.Join(s.DataDir, "instances")})
	var checkErr error
	// The new keys are tried before anything is staged or counted: keys that the store refuses must not replace the keys that work (every server archives with them).
	check := func(ctx context.Context, _ credsvc.Record, _ secretstore.Fields) error {
		if mode := modeOf(row); mode != engine.EncryptionNone {
			// the key of the repository is its own secret: this server must hold it to try the bucket through the sealed store
			k, kerr := repocreds.OpenKey(s.Source, row.KeySecretID, id, mode)
			if kerr != nil {
				checkErr = fmt.Errorf("%w: the key of the encrypted repository is not on this server", ErrCredentialsMissing)
				return checkErr
			}
			next.SharedKey, next.PublicKey = k.SharedKey, k.PublicKey
		}
		if err := s.tryKeys(ctx, eng, next); err != nil {
			checkErr = err
			return err
		}
		return nil
	}
	_, err = s.Creds.Rotate(ctx, credsvc.StageRequest{ID: row.S3SecretID, Kind: secretstore.KindBackupS3, Owner: credsvc.OwnerRef{Kind: repocreds.OwnerKind, ID: fmt.Sprint(id)},
		Binding: binding, Fields: next.S3Fields(), Actor: actor}, check)
	if err != nil {
		if checkErr != nil {
			if errors.Is(checkErr, ErrCredentialsMissing) || errors.Is(checkErr, repo.ErrBelongsToAnotherCluster) {
				return task.Task{}, checkErr
			}
			return task.Task{}, fmt.Errorf("%w: %w", ErrUnreachable, redact(checkErr, secrets...))
		}
		return task.Task{}, storeProblem(err)
	}
	var gen int64
	err = s.Sys(ctx, func(c *pgx.Conn) error {
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if gen, err = catalog.ReserveGeneration(ctx, tx, id); err != nil {
			return err
		}
		if err := catalog.RecordCredentials(ctx, tx, id, actor); err != nil {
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
	// the secret is read back the way every server reads it, with its binding, before the task is started
	if err := s.adopt(ctx, eng); err != nil {
		if errors.Is(err, repo.ErrBelongsToAnotherCluster) {
			return task.Task{}, err
		}
		return task.Task{}, fmt.Errorf("%w: %w", ErrUnreachable, redact(err, secrets...))
	}
	return s.Tasks.Start(ctx, jobs.KindCredentials, jobs.SubjectCredentials, fmt.Sprint(id), jobs.CredentialsInput{RepositoryID: id, Generation: gen}, actor)
}

// tryKeys opens the store of the repository from keys that are held in memory only and makes the repository ready through it (the identity file, the key canary), so that a
// key that the store refuses is found before it is staged anywhere.
func (s *Service) tryKeys(ctx context.Context, eng engine.Repository, c repocreds.Credentials) error {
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
	st, err := storeopen.Open(storeopen.Params{Kind: row.Kind, Directory: spec.Directory, Base: filepath.Clean(s.DataDir), S3: spec.S3, RepositoryID: id, Encryption: engine.EncryptionNone, Creds: s.Source, Refs: spec.Refs})
	if err != nil {
		if errors.Is(err, repocreds.ErrMissing) {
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

// dropNewRepository removes a repository that could not be given its key, and the key secret that may be staged or active on some servers: with no owner record the store would
// keep it and send it again at every reconcile (review LOW 5 of 2026-12-08). Both are best effort; the secret goes after the row, because the store refuses to delete a secret
// that an owner still references.
func (s *Service) dropNewRepository(ctx context.Context, r catalog.Repository, actor string) {
	ctx = context.WithoutCancel(ctx)
	_ = s.Sys(ctx, func(c *pgx.Conn) error { return catalog.DeleteNewRepository(ctx, c, r.ID) })
	if s.Creds != nil && r.KeySecretID != "" {
		_, _ = s.Creds.Delete(ctx, actor, r.KeySecretID)
	}
}

// DeleteRepository removes a repository from the cluster when nothing needs it: a refusal is a *catalog.InUseError that names every reason (catalog.RepositoryUse). It works while the
// feature is off, as reading a repository does. The files of the repository are not touched; its secrets are released from the credential store after the row has gone (best
// effort: the store refuses to delete a secret that an owner still references, so the row goes first).
func (s *Service) DeleteRepository(ctx context.Context, id int64, actor string) error {
	var gone catalog.Repository
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if gone, err = catalog.DeleteRepository(ctx, tx, id); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	if errors.Is(err, catalog.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if s.Creds != nil {
		ctx = context.WithoutCancel(ctx)
		for _, secret := range []string{gone.S3SecretID, gone.KeySecretID} {
			if secret != "" {
				_, _ = s.Creds.Delete(ctx, actor, secret)
			}
		}
	}
	return nil
}
