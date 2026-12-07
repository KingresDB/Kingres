// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package repocreds is how the backup feature uses the shared credential store (ADR 0067, design credential-store-040.md 11.1 and 11.2): a repository keeps its object-store
// keys as a secret of the kind backup.s3 and its encryption key as a secret of the kind backup.repokey, each named by a random id that the catalogue row holds. This package
// builds the bindings from what the repository record says, opens a secret with its binding at every use, and gives the keys to the code that opens the repository. A value
// of this package prints as a placeholder in every format.
package repocreds

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// ErrMissing means this server holds no keys of the repository (no secret is named, or no file of it is here yet). A caller reports it as credentialsMissing.
var ErrMissing = errors.New("this server holds no credentials of the repository")

// ErrOpen means the secret does not open on this server: the key of the store, the file or its binding is not what the repository says.
var ErrOpen = errors.New("the credentials do not open on this server")

// The owner kind of the secrets of a repository in the records of the store.
const OwnerKind = "backupRepository"

// KeyID names the key of a repository in the binding of backup.repokey; the key of a repository is made once and never rotated in this release.
const KeyID = "1"

// Source opens a secret of the store with its binding. credsvc.Local (in kingresd) and StoreSource (in the archive helper, its own process) implement it.
type Source interface {
	Open(id string, kind secretstore.Kind, want secretstore.Binding) (secretstore.Doc, error)
}

// StoreSource opens a secret straight from a store of this process (the archive helper).
type StoreSource struct{ Store *secretstore.Store }

// Open implements Source.
func (s StoreSource) Open(id string, kind secretstore.Kind, want secretstore.Binding) (secretstore.Doc, error) {
	return s.Store.OpenActive(id, kind, want)
}

// Refs are the ids of the secrets of a repository (no secret in them; the ids are random names). An empty id means the repository has no such secret.
type Refs struct {
	S3  string `json:"s3SecretId,omitempty"`
	Key string `json:"keySecretId,omitempty"`
}

// S3Place says where a bucket is, for the binding: the fields of storeopen.S3Config that the binding authenticates.
type S3Place struct {
	Endpoint  string
	Region    string
	Bucket    string
	PathStyle bool
	// CADigest is the lower-case hex SHA-256 of the CA bundle, or empty.
	CADigest string
}

// S3Binding is the binding of backup.s3 for a place. An endpoint that is not https cannot hold keys in the store.
func S3Binding(p S3Place) (secretstore.S3Binding, error) {
	u, err := url.Parse(p.Endpoint)
	if err != nil || u.Hostname() == "" {
		return secretstore.S3Binding{}, errors.New("the endpoint of the repository has no host")
	}
	port := 0
	if ps := u.Port(); ps != "" {
		if port, err = strconv.Atoi(ps); err != nil {
			return secretstore.S3Binding{}, errors.New("the endpoint of the repository has no valid port")
		}
	}
	b := secretstore.S3Binding{Scheme: u.Scheme, Host: u.Hostname(), Port: port, Region: p.Region, Bucket: p.Bucket, PathStyle: p.PathStyle, CADigest: p.CADigest}
	if _, err := b.Canonical(); err != nil {
		return b, errors.New("the keys of an object store are kept only for an https endpoint of a plain host, region and bucket name")
	}
	return b, nil
}

// KeyBinding is the binding of backup.repokey.
func KeyBinding(repositoryID int64, mode string) secretstore.RepoKeyBinding {
	return secretstore.RepoKeyBinding{RepoID: strconv.FormatInt(repositoryID, 10), KeyID: KeyID, Mode: mode}
}

// Credentials are the secrets of a repository in memory. Every format of the value is a placeholder.
type Credentials struct {
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	// SharedKey is the 32-byte key of a repository in shared-key mode; PublicKey the 32-byte X25519 public key of one in public-key mode.
	PublicKey []byte
	SharedKey []byte
}

// String implements fmt.Stringer.
func (Credentials) String() string { return "[credentials]" }

// GoString implements fmt.GoStringer.
func (Credentials) GoString() string { return "[credentials]" }

// Format implements fmt.Formatter: no verb prints a secret.
func (Credentials) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "[credentials]") }

// MarshalText implements encoding.TextMarshaler (JSON and YAML print the placeholder too).
func (Credentials) MarshalText() ([]byte, error) { return []byte("[credentials]"), nil }

func translate(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, secretstore.ErrNotFound):
		return ErrMissing
	}
	return fmt.Errorf("%w: %w", ErrOpen, err)
}

// OpenS3 opens the keys of a bucket with the binding of the place it is about to talk to.
func OpenS3(src Source, id string, place S3Place) (Credentials, error) {
	if id == "" || src == nil {
		return Credentials{}, ErrMissing
	}
	b, err := S3Binding(place)
	if err != nil {
		return Credentials{}, fmt.Errorf("%w: %w", ErrOpen, err)
	}
	d, err := src.Open(id, secretstore.KindBackupS3, b)
	if err != nil {
		return Credentials{}, translate(err)
	}
	defer d.Fields.Wipe()
	return Credentials{AccessKeyID: d.Fields[secretstore.FieldAccessKeyID].Reveal(), SecretAccessKey: d.Fields[secretstore.FieldSecretAccessKey].Reveal(),
		SessionToken: d.Fields[secretstore.FieldSessionToken].Reveal()}, nil
}

// OpenKey opens the key material of an encrypted repository (the shared key or the public key, by the mode).
func OpenKey(src Source, id string, repositoryID int64, mode string) (Credentials, error) {
	if id == "" || src == nil {
		return Credentials{}, ErrMissing
	}
	d, err := src.Open(id, secretstore.KindBackupRepoKey, KeyBinding(repositoryID, mode))
	if err != nil {
		return Credentials{}, translate(err)
	}
	defer d.Fields.Wipe()
	return Credentials{SharedKey: append([]byte(nil), d.Fields[secretstore.FieldSharedKey].Bytes()...), PublicKey: append([]byte(nil), d.Fields[secretstore.FieldPublicKey].Bytes()...)}, nil
}

// S3Fields makes the document of backup.s3 for a write.
func (c Credentials) S3Fields() secretstore.Fields {
	f := secretstore.Fields{secretstore.FieldAccessKeyID: secretstore.SecretString(c.AccessKeyID), secretstore.FieldSecretAccessKey: secretstore.SecretString(c.SecretAccessKey)}
	if c.SessionToken != "" {
		f[secretstore.FieldSessionToken] = secretstore.SecretString(c.SessionToken)
	}
	return f
}

// KeyFields makes the document of backup.repokey for a write.
func (c Credentials) KeyFields() secretstore.Fields {
	if len(c.SharedKey) > 0 {
		return secretstore.Fields{secretstore.FieldSharedKey: secretstore.NewSecret(c.SharedKey)}
	}
	return secretstore.Fields{secretstore.FieldPublicKey: secretstore.NewSecret(c.PublicKey)}
}

// Lazy is a Source whose real source is set after start-up (the store of kingresd is opened after the backup parts are built). Until it is set every open is ErrMissing.
type Lazy struct {
	src Source
}

// Set gives the real source (call it once, before the first use).
func (l *Lazy) Set(s Source) { l.src = s }

// Open implements Source.
func (l *Lazy) Open(id string, kind secretstore.Kind, want secretstore.Binding) (secretstore.Doc, error) {
	if l == nil || l.src == nil {
		return secretstore.Doc{}, secretstore.ErrNotFound
	}
	return l.src.Open(id, kind, want)
}

// PlaceOf makes the place of a bucket from its configuration; caPEM is the CA bundle of a private authority ("" for the system roots).
func PlaceOf(endpoint, region, bucket string, pathStyle bool, caPEM string) S3Place {
	p := S3Place{Endpoint: endpoint, Region: region, Bucket: bucket, PathStyle: pathStyle}
	if caPEM != "" {
		sum := sha256.Sum256([]byte(caPEM))
		p.CADigest = hex.EncodeToString(sum[:])
	}
	return p
}
