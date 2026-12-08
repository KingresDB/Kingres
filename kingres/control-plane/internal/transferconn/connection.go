// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package transferconn

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The purposes of a connection.
const (
	// PurposeSource is read by an incoming transfer.
	PurposeSource = "source"
	// PurposeTarget is written to by an outgoing push.
	PurposeTarget = "target"
)

// The modes of TLS that a connection may name. Every connection of this feature carries a password, and a mode that does not check who
// answers lets whoever stands in between collect it, so `require` and below are not offered.
const (
	SSLVerifyFull = "verify-full"
	SSLVerifyCA   = "verify-ca"
)

var (
	nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	hostRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,251}[A-Za-z0-9])?$`)
)

// The names of the secret fields of a connection, in the shared credential store and in the request.
const (
	SecretPassword          = "password"
	SecretClientKey         = "clientKey"
	SecretClientCertificate = "clientCertificate"
	SecretRootCertificate   = "rootCertificate"
)

// MaxSecretBytes is the largest value of one secret field (a PEM bundle of a few certificates is well below it).
const MaxSecretBytes = 64 << 10

// Secrets are the secret values of a connection. They are written and read only through a SecretStore, never printed (every way that
// fmt, a logger or encoding/json can print them gives a fixed word) and never part of a record or a response.
type Secrets map[string][]byte

// Redacted is what a secret prints as.
const Redacted = "[redacted]"

// String implements fmt.Stringer.
func (Secrets) String() string { return Redacted }

// GoString implements fmt.GoStringer.
func (Secrets) GoString() string { return Redacted }

// Format implements fmt.Formatter: whatever the verb, the word.
func (Secrets) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(Redacted)) }

// MarshalJSON implements json.Marshaler.
func (Secrets) MarshalJSON() ([]byte, error) { return json.Marshal(Redacted) }

// Values returns the non-empty values, longest first, for Redact.
func (s Secrets) Values() [][]byte {
	var out [][]byte
	for _, v := range s {
		if len(v) > 0 {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// Redact replaces every secret value that occurs in text, and every line of a PEM value (a message may carry one line of a key), by a
// fixed word. A message that can carry a connection error passes through it before it is stored, logged or shown (rule R4).
func (s Secrets) Redact(text string) string {
	for _, v := range s.Values() {
		text = strings.ReplaceAll(text, string(v), Redacted)
		for _, line := range strings.Split(string(v), "\n") {
			if line = strings.TrimSpace(line); len(line) >= 8 && !strings.HasPrefix(line, "-----") {
				text = strings.ReplaceAll(text, line, Redacted)
			}
		}
	}
	return text
}

// Input is a request to make or change a connection. The secret fields are write-only.
type Input struct {
	Name      string
	Purpose   string
	SingleUse bool
	Host      string
	Port      int
	Database  string
	User      string
	SSLMode   string
	// Secrets carries the password, the client key and certificate and the root certificate, each only when given.
	Secrets Secrets
	// Actor is the name of the person who makes the change, for the audit of the credential store. It is not a member of a request.
	Actor string
}

// Connection is the record of a connection as the contract shows it: no secret, only whether one is held.
type Connection struct {
	ID                    int64
	Name                  string
	Purpose               string
	SingleUse             bool
	Host                  string
	Port                  int
	Database              string
	User                  string
	SSLMode               string
	HasPassword           bool
	HasClientCertificate  bool
	RootCertificateDigest string
	CreatedBy             string
	CreatedAt             time.Time
	UpdatedAt             time.Time
	LastTestAt            *time.Time
	LastTestCode          *string
	LastTestVersion       *int
	LastUsedAt            *time.Time
}

func fieldErr(field, msg, code string) problem.FieldError {
	return problem.FieldError{Field: field, Message: msg, Code: code}
}

func plainText(s string, max int) bool {
	return s != "" && len(s) <= max && utf8.ValidString(s) && !strings.ContainsAny(s, "\x00\r\n")
}

// Validate checks the fields of a request. A create needs the whole record and a login (a password, or a client certificate with its
// key); an update checks what is given and leaves the rest. It does not check the address: that is the Guard's, at every use.
func (in Input) Validate(create bool) []problem.FieldError {
	var errs []problem.FieldError
	if create || in.Name != "" {
		if !nameRE.MatchString(in.Name) {
			errs = append(errs, fieldErr("/name", "must be 1 to 63 lower-case letters, digits, hyphens and underscores, starting with a letter or digit", "pattern"))
		}
	}
	if create || in.Purpose != "" {
		if in.Purpose != PurposeSource && in.Purpose != PurposeTarget {
			errs = append(errs, fieldErr("/purpose", "must be source or target", "enum"))
		}
	}
	if create || in.Host != "" {
		if _, err := netip.ParseAddr(in.Host); err != nil && !hostRE.MatchString(in.Host) {
			errs = append(errs, fieldErr("/host", "must be a host name or an IP address", "pattern"))
		}
	}
	if create || in.Port != 0 {
		if in.Port < 1 || in.Port > 65535 {
			errs = append(errs, fieldErr("/port", "must be 1 to 65535", "out_of_range"))
		}
	}
	if create || in.Database != "" {
		if !plainText(in.Database, 63) {
			errs = append(errs, fieldErr("/databaseName", "must be 1 to 63 characters", "length"))
		}
	}
	if create || in.User != "" {
		if !plainText(in.User, 63) {
			errs = append(errs, fieldErr("/userName", "must be 1 to 63 characters", "length"))
		}
	}
	if create || in.SSLMode != "" {
		if in.SSLMode != SSLVerifyFull && in.SSLMode != SSLVerifyCA {
			errs = append(errs, fieldErr("/sslmode", "must be verify-full or verify-ca: a mode that does not check who answers would give the password to whoever stands in between", "enum"))
		}
	}
	for name, v := range in.Secrets {
		switch name {
		case SecretPassword:
			if len(v) == 0 || len(v) > 1024 || !utf8.Valid(v) || bytes.IndexByte(v, 0) >= 0 {
				errs = append(errs, fieldErr("/password", "must be 1 to 1024 characters", "length"))
			}
		case SecretClientKey, SecretClientCertificate, SecretRootCertificate:
			if len(v) > MaxSecretBytes {
				errs = append(errs, fieldErr("/"+name, "is too large", "length"))
			} else if err := checkPEM(name, v); err != nil {
				errs = append(errs, fieldErr("/"+name, err.Error(), "pem"))
			}
		default:
			errs = append(errs, fieldErr("/"+name, "is not a secret of a connection", "unknown"))
		}
	}
	if create {
		if c, k := in.Secrets[SecretClientCertificate], in.Secrets[SecretClientKey]; len(c) > 0 && len(k) > 0 {
			if _, err := tls.X509KeyPair(c, k); err != nil {
				errs = append(errs, fieldErr("/clientCertificate", "the certificate does not match the key", "mismatch"))
			}
		}
		_, pw := in.Secrets[SecretPassword]
		_, cert := in.Secrets[SecretClientCertificate]
		_, key := in.Secrets[SecretClientKey]
		if !pw && !(cert && key) {
			errs = append(errs, fieldErr("/password", "a password, or a client certificate with its key, is required", "required"))
		}
	}
	cert, key := false, false
	if create {
		_, cert = in.Secrets[SecretClientCertificate]
		_, key = in.Secrets[SecretClientKey]
	}
	if create && cert != key {
		errs = append(errs, fieldErr("/clientCertificate", "the certificate and the key are given together", "required"))
	}
	return errs
}

// checkPEM refuses a value that is not PEM of the kind of its field, without echoing any of it.
func checkPEM(name string, v []byte) error {
	blocks := 0
	rest := v
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		blocks++
		switch name {
		case SecretRootCertificate, SecretClientCertificate:
			if b.Type != "CERTIFICATE" {
				return fmt.Errorf("must hold certificates only")
			}
			if _, err := x509.ParseCertificate(b.Bytes); err != nil {
				return fmt.Errorf("holds a certificate that cannot be read")
			}
		case SecretClientKey:
			if b.Type == "EC PARAMETERS" {
				// openssl writes the curve before an EC key; it is not a second key.
				blocks--
				continue
			}
			if b.Type == "ENCRYPTED PRIVATE KEY" {
				return fmt.Errorf("must not be encrypted with a passphrase")
			}
			if !strings.HasSuffix(b.Type, "PRIVATE KEY") {
				return fmt.Errorf("must hold a private key")
			}
			if x509.IsEncryptedPEMBlock(b) { //nolint:staticcheck // an encrypted key is refused, not decrypted
				return fmt.Errorf("must not be encrypted with a passphrase")
			}
		}
	}
	if blocks == 0 || len(bytes.TrimSpace(rest)) > 0 {
		return fmt.Errorf("must be PEM")
	}
	return nil
}

// RootDigest is the sha-256 of the certificates of a root-certificate bundle (the DER of each, in order), as lower-case hex: the pin that
// the record keeps while the certificate itself is a sealed secret. It is empty for an empty value.
func RootDigest(pemBundle []byte) string {
	h := sha256.New()
	rest := pemBundle
	n := 0
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		h.Write(b.Bytes)
		n++
	}
	if n == 0 {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}
