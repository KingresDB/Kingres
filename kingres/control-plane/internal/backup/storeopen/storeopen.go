// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package storeopen opens the store of a repository from what is known of it: its kind, where it is, how it is encrypted, and the credentials that this server holds in its
// secrets of the shared credential store (internal/backup/repocreds). The engine, the helper of the archive and the tasks all open a repository through it, so that a directory, an S3 bucket and an
// encrypted repository are one thing to every one of them (design 8 and 17).
package storeopen

import (
	"crypto/ecdh"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor/sigv4"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/crypt"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/s3store"
)

// S3Config is where an S3 bucket is and how it is addressed. It holds no secret: the keys are in the sealed file.
type S3Config struct {
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix,omitempty"`
	PathStyle bool   `json:"pathStyle,omitempty"`
	// AcknowledgeInsecureTransport lets a plain http endpoint that is not a loopback address be used (it is in the audit log).
	AcknowledgeInsecureTransport bool `json:"acknowledgeInsecureTransport,omitempty"`
	// CAPEM is a CA bundle for a store with a private authority.
	CAPEM string `json:"caPem,omitempty"`
}

// Params say which repository to open.
type Params struct {
	// Kind is "directory" or "s3".
	Kind string
	// Directory and Base are those of a directory repository (Base is the place it must lie below once its links are resolved).
	Directory, Base string
	S3              *S3Config
	// RepositoryID binds the sealed objects and names the credentials.
	RepositoryID int64
	// Encryption is none, shared-key or public-key. PrivateKey is the administrator's private key of a public-key repository, given by a restore that has it.
	Encryption string
	PrivateKey *ecdh.PrivateKey
	// Override gives the credentials directly: keys that are held in memory and not sealed anywhere yet (a check of new keys before they replace the ones that work). Creds is not read then.
	Override *repocreds.Credentials
	// Creds is where this server opens the credentials.
	Creds repocreds.Source
	// Refs are the ids of the secrets of the repository in that store.
	Refs repocreds.Refs
	// CallTimeout bounds the calls of a directory repository that do not stream (design 8.7).
	CallTimeout time.Duration
	// Parallelism is how many parts of a multipart upload to a bucket are in flight at once (archive.pushParallelism; 0 and 1 mean one at a time).
	Parallelism int
}

// Open opens the store. An S3 repository, and an encrypted one, need the credentials of this server: a server that does not hold them fails with repocreds.ErrMissing,
// which a caller reports as "credentialsMissing" and never as a missing object. The keys are opened with the binding of the place they are about to be used for.
func Open(p Params) (repo.Store, error) {
	var creds repocreds.Credentials
	needS3 := p.Kind == "s3"
	needKey := p.Encryption != "" && p.Encryption != crypt.ModeNone
	if (needS3 || needKey) && p.Override != nil {
		creds = *p.Override
	} else {
		if needS3 {
			if p.S3 == nil {
				return nil, errors.New("an S3 repository needs its endpoint, region and bucket")
			}
			c, err := repocreds.OpenS3(p.Creds, p.Refs.S3, repocreds.PlaceOf(p.S3.Endpoint, p.S3.Region, p.S3.Bucket, p.S3.PathStyle, p.S3.CAPEM))
			if err != nil {
				return nil, fmt.Errorf("repository %d: %w", p.RepositoryID, err)
			}
			creds.AccessKeyID, creds.SecretAccessKey, creds.SessionToken = c.AccessKeyID, c.SecretAccessKey, c.SessionToken
		}
		if needKey {
			c, err := repocreds.OpenKey(p.Creds, p.Refs.Key, p.RepositoryID, p.Encryption)
			if err != nil {
				return nil, fmt.Errorf("repository %d: %w", p.RepositoryID, err)
			}
			creds.SharedKey, creds.PublicKey = c.SharedKey, c.PublicKey
		}
	}
	var st repo.Store
	switch p.Kind {
	case "directory":
		d, err := repo.NewDirStore(p.Directory, repo.DirOptions{Base: p.Base})
		if err != nil {
			return nil, err
		}
		st = repo.Bounded(d, p.CallTimeout)
	case "s3":
		if p.S3 == nil {
			return nil, errors.New("an S3 repository needs its endpoint, region and bucket")
		}
		cfg := s3store.Config{Endpoint: p.S3.Endpoint, Region: p.S3.Region, Bucket: p.S3.Bucket, Prefix: p.S3.Prefix, PathStyle: p.S3.PathStyle, AllowInsecure: p.S3.AcknowledgeInsecureTransport,
			Credentials: sigv4.Credentials{AccessKeyID: anchor.Secret(creds.AccessKeyID), SecretAccessKey: anchor.Secret(creds.SecretAccessKey), SessionToken: anchor.Secret(creds.SessionToken)},
			Parallelism: p.Parallelism}
		if p.S3.CAPEM != "" {
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM([]byte(p.S3.CAPEM)) {
				return nil, errors.New("the CA bundle of the repository holds no certificate")
			}
			cfg.Client = &http.Client{Timeout: 120 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
		}
		s, err := s3store.New(cfg)
		if err != nil {
			return nil, err
		}
		st = s
	default:
		return nil, fmt.Errorf("unknown repository kind %q", p.Kind)
	}
	switch p.Encryption {
	case "", crypt.ModeNone:
		return st, nil
	case crypt.ModeSharedKey:
		if len(creds.SharedKey) != 32 {
			return nil, errors.New("the repository is encrypted with a shared key that this server does not hold")
		}
		return &crypt.Store{Inner: st, Mode: crypt.ModeSharedKey, Keys: crypt.Keys{Shared: creds.SharedKey}, RepositoryID: strconv.FormatInt(p.RepositoryID, 10)}, nil
	case crypt.ModePublicKey:
		pub, err := ecdh.X25519().NewPublicKey(creds.PublicKey)
		if err != nil {
			return nil, errors.New("the repository is encrypted to a public key that this server does not hold")
		}
		return &crypt.Store{Inner: st, Mode: crypt.ModePublicKey, Keys: crypt.Keys{Public: pub, Private: p.PrivateKey}, RepositoryID: strconv.FormatInt(p.RepositoryID, 10)}, nil
	}
	return nil, fmt.Errorf("the encryption mode %q is not known", p.Encryption)
}
