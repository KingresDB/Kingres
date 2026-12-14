// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// The shared credential store of 0.4.0 (design credential-store-040.md, ADR 0067). Every secret that KingresDB keeps for another system is one record of a kind. A
// kind fixes the fields, the binding (where the secret may be sent, authenticated with the file), the audience and the gate.

// Kind names a kind of secret.
type Kind string

// The kinds of the store (design section 4).
const (
	KindLDAPBind           Kind = "ldap.bind"
	KindBackupS3           Kind = "backup.s3"
	KindBackupRepoKey      Kind = "backup.repokey"
	KindTransferConnection Kind = "transfer.connection"
	KindTransferRole       Kind = "transfer.role"
	// KindCDCSource is the login of a source of a mirror (phase 25, design F4 and C12): the password, the client key and certificate and the root certificate of one source.
	KindCDCSource Kind = "cdc-source"
)

// Audience says which servers hold a secret (design 7.3).
type Audience string

// The two audiences.
const (
	// AudienceAll is every server of the cluster.
	AudienceAll Audience = "all"
	// AudienceMapGroup is the servers that host an instance of the map group (the ones that can become the manager leader).
	AudienceMapGroup Audience = "mapgroup"
)

// Kinds lists every kind in a fixed order.
func Kinds() []Kind {
	return []Kind{KindLDAPBind, KindBackupS3, KindBackupRepoKey, KindTransferConnection, KindTransferRole, KindCDCSource}
}

// AudienceOf is the audience of a kind.
func AudienceOf(k Kind) Audience {
	switch k {
	case KindTransferConnection, KindTransferRole, KindCDCSource:
		return AudienceMapGroup
	}
	return AudienceAll
}

// ValidKind reports whether k is a kind of this store.
func ValidKind(k Kind) bool {
	for _, x := range Kinds() {
		if x == k {
			return true
		}
	}
	return false
}

// ------------------------------------------------------------------ the typed secret

// Secret is one secret value as bytes. It prints as [redacted] with every verb and in every text format, so a request or a result that holds one cannot leak it
// through a log call (design 6.2).
type Secret struct{ b []byte }

// NewSecret copies the bytes.
func NewSecret(b []byte) Secret { return Secret{b: append([]byte(nil), b...)} }

// SecretString wraps a text value.
func SecretString(s string) Secret { return Secret{b: []byte(s)} }

// Bytes returns the value for the one place that needs it. The caller must not keep the slice longer than it needs it.
func (s Secret) Bytes() []byte { return s.b }

// Reveal returns the value as text.
func (s Secret) Reveal() string { return string(s.b) }

// Len is the length of the value.
func (s Secret) Len() int { return len(s.b) }

// Equal compares two values.
func (s Secret) Equal(o Secret) bool { return string(s.b) == string(o.b) }

// Wipe overwrites the bytes.
func (s Secret) Wipe() {
	for i := range s.b {
		s.b[i] = 0
	}
}

// String, GoString, Format, MarshalText and MarshalJSON hide the value.
func (Secret) String() string               { return "[redacted]" }
func (Secret) GoString() string             { return "[redacted]" }
func (Secret) MarshalText() ([]byte, error) { return []byte("[redacted]"), nil }
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"[redacted]"`), nil }

// Format prints [redacted] for every verb (%v, %+v, %#v, %s, %q, %x, %d ...).
func (Secret) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte("[redacted]")) }

// UnmarshalJSON reads a JSON string; a decode error never repeats the value.
func (s *Secret) UnmarshalJSON(b []byte) error {
	var v string
	if err := json.Unmarshal(b, &v); err != nil {
		return errors.New("a secret must be a string")
	}
	s.b = []byte(v)
	return nil
}

// Fields is the document of a secret: field name to value. Its printing never shows a value (each member is a Secret).
type Fields map[string]Secret

// Names lists the field names in order.
func (f Fields) Names() []string {
	out := make([]string, 0, len(f))
	for n := range f {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Equal reports whether two documents hold the same names and values.
func (f Fields) Equal(o Fields) bool {
	if len(f) != len(o) {
		return false
	}
	for n, v := range f {
		w, ok := o[n]
		if !ok || !v.Equal(w) {
			return false
		}
	}
	return true
}

// Wipe overwrites every value.
func (f Fields) Wipe() {
	for _, v := range f {
		v.Wipe()
	}
}

// ------------------------------------------------------------------ the bindings

// Binding says where a secret may be sent (design 6.3): host, port, database, user, TLS mode and CA digest for a connection; endpoint, region and bucket for an
// object store; the directory and the DNs for LDAP. Canonical is the one text that is authenticated with the file and compared at every use.
type Binding interface {
	SecretKind() Kind
	Canonical() (string, error)
}

// ErrBindingMismatch is the answer to a use whose binding is not the binding of the file (design 6.3, the code `binding_mismatch`).
var ErrBindingMismatch = errors.New("secretstore: the binding of the secret is not the one that is about to be used")

// ErrBadFields is a document that does not fit its kind.
var ErrBadFields = errors.New("secretstore: the fields do not fit the kind")

// ErrKindUnavailable is a kind that the gate keeps closed.
var ErrKindUnavailable = errors.New("secretstore: this kind of secret is not available yet")

// ErrWrongKind is a request that names another kind than the secret has.
var ErrWrongKind = errors.New("secretstore: the secret is of another kind")

// SecretKind of the LDAP tuple (phase 16).
func (Tuple) SecretKind() Kind { return KindLDAPBind }

// canon builds a length-prefixed text, so that no member can shift into the next one.
func canon(k Kind, parts ...string) string {
	var b strings.Builder
	put := func(s string) { b.WriteString(strconv.Itoa(len(s))); b.WriteByte(':'); b.WriteString(s) }
	put(string(k))
	for _, p := range parts {
		put(p)
	}
	return b.String()
}

// splitCanon reads what canon made.
func splitCanon(c string) ([]string, error) {
	var parts []string
	for len(c) > 0 {
		i := strings.IndexByte(c, ':')
		if i <= 0 {
			return nil, ErrBadTuple
		}
		n, err := strconv.Atoi(c[:i])
		if err != nil || n < 0 || i+1+n > len(c) {
			return nil, ErrBadTuple
		}
		parts = append(parts, c[i+1:i+1+n])
		c = c[i+1+n:]
	}
	return parts, nil
}

func cleanText(s string) bool {
	return s != "" && !strings.ContainsAny(s, "\x00\r\n\t ")
}

func cleanHost(h string) bool {
	return cleanText(h) && !strings.ContainsAny(h, "\"'/\\@,")
}

func validPort(p int) bool { return p >= 1 && p <= 65535 }

func validDigest(d string) bool {
	if d == "" {
		return true // no pinned CA: the system roots decide
	}
	if len(d) != 64 {
		return false
	}
	_, err := hex.DecodeString(d)
	return err == nil
}

// S3Binding is the binding of backup.s3: the endpoint (scheme, host, port), the region, the bucket, the addressing style and the digest of a private CA.
type S3Binding struct {
	Scheme    string // https only
	Host      string
	Port      int // 0 takes 443
	Region    string
	Bucket    string
	PathStyle bool
	CADigest  string // lower-case hex SHA-256 of the CA bundle that verifies the endpoint, or empty
}

// SecretKind of an object-store credential.
func (S3Binding) SecretKind() Kind { return KindBackupS3 }

// Canonical is the authenticated text.
func (b S3Binding) Canonical() (string, error) {
	scheme := b.Scheme
	if scheme == "" {
		scheme = "https"
	}
	port := b.Port
	if port == 0 {
		port = 443
	}
	if scheme != "https" || !cleanHost(b.Host) || !validPort(port) || !cleanText(b.Region) || !cleanText(b.Bucket) || !validDigest(b.CADigest) {
		return "", ErrBadTuple
	}
	return canon(KindBackupS3, scheme, strings.ToLower(b.Host), strconv.Itoa(port), b.Region, b.Bucket, strconv.FormatBool(b.PathStyle), strings.ToLower(b.CADigest)), nil
}

// RepoKeyBinding is the binding of backup.repokey.
type RepoKeyBinding struct {
	RepoID string
	KeyID  string
	Mode   string // shared-key or public-key
}

// SecretKind of a repository key.
func (RepoKeyBinding) SecretKind() Kind { return KindBackupRepoKey }

// Canonical is the authenticated text.
func (b RepoKeyBinding) Canonical() (string, error) {
	if !cleanText(b.RepoID) || !cleanText(b.KeyID) || (b.Mode != "shared-key" && b.Mode != "public-key") {
		return "", ErrBadTuple
	}
	return canon(KindBackupRepoKey, b.RepoID, b.KeyID, b.Mode), nil
}

// ConnectionBinding is the binding of transfer.connection: the purpose, the host, the port, the database, the user, the TLS mode and the digest of the root certificate.
type ConnectionBinding struct {
	Purpose        string // source or target
	Host           string
	Port           int // 0 takes 5432
	Database       string
	User           string
	SSLMode        string // verify-full or verify-ca
	RootCertDigest string
}

// SecretKind of a transfer connection.
func (ConnectionBinding) SecretKind() Kind { return KindTransferConnection }

// Canonical is the authenticated text.
func (b ConnectionBinding) Canonical() (string, error) {
	port := b.Port
	if port == 0 {
		port = 5432
	}
	if (b.Purpose != "source" && b.Purpose != "target") || !cleanHost(b.Host) || !validPort(port) || b.Database == "" || b.User == "" ||
		strings.ContainsAny(b.Database+b.User, "\x00\r\n") || (b.SSLMode != "verify-full" && b.SSLMode != "verify-ca") || !validDigest(b.RootCertDigest) || b.RootCertDigest == "" {
		return "", ErrBadTuple
	}
	return canon(KindTransferConnection, b.Purpose, strings.ToLower(b.Host), strconv.Itoa(port), b.Database, b.User, b.SSLMode, strings.ToLower(b.RootCertDigest)), nil
}

// SourceBinding is the binding of cdc-source: the engine, the host, the port, the database (or service name), the Oracle container and the SQL Server instance (empty when
// the kind has none), the user, the TLS mode and the digest of the root certificate. A change of any of them is a new secret (decision C12).
type SourceBinding struct {
	Engine         string // postgres, mysql, mariadb, sqlserver, oracle or db2
	Host           string
	Port           int
	Database       string
	Container      string
	Instance       string
	User           string
	SSLMode        string // verify-full or verify-ca
	RootCertDigest string
}

// SecretKind of a source.
func (SourceBinding) SecretKind() Kind { return KindCDCSource }

var cdcEngines = map[string]bool{"postgres": true, "mysql": true, "mariadb": true, "sqlserver": true, "oracle": true, "db2": true}

// Canonical is the authenticated text.
func (b SourceBinding) Canonical() (string, error) {
	if !cdcEngines[b.Engine] || !cleanHost(b.Host) || !validPort(b.Port) || b.Database == "" || b.User == "" ||
		strings.ContainsAny(b.Database+b.Container+b.Instance+b.User, "\x00\r\n") || (b.SSLMode != "verify-full" && b.SSLMode != "verify-ca") || !validDigest(b.RootCertDigest) || b.RootCertDigest == "" {
		return "", ErrBadTuple
	}
	return canon(KindCDCSource, b.Engine, strings.ToLower(b.Host), strconv.Itoa(b.Port), b.Database, b.Container, b.Instance, b.User, b.SSLMode, strings.ToLower(b.RootCertDigest)), nil
}

// RoleBinding is the binding of transfer.role: the transfer, the role name, the host list of the groups, the TLS mode and the digest of the cluster root.
type RoleBinding struct {
	TransferID  string
	Role        string
	Hosts       []string
	SSLMode     string
	ClusterRoot string
}

// SecretKind of a replication role.
func (RoleBinding) SecretKind() Kind { return KindTransferRole }

// Canonical is the authenticated text; the hosts are sorted so that their order does not matter.
func (b RoleBinding) Canonical() (string, error) {
	if !cleanText(b.TransferID) || !cleanText(b.Role) || len(b.Hosts) == 0 || len(b.Hosts) > 64 || (b.SSLMode != "verify-full" && b.SSLMode != "verify-ca") || !validDigest(b.ClusterRoot) || b.ClusterRoot == "" {
		return "", ErrBadTuple
	}
	hs := make([]string, len(b.Hosts))
	for i, h := range b.Hosts {
		if !cleanHost(h) {
			return "", ErrBadTuple
		}
		hs[i] = strings.ToLower(h)
	}
	sort.Strings(hs)
	return canon(KindTransferRole, b.TransferID, b.Role, strings.Join(hs, ","), b.SSLMode, strings.ToLower(b.ClusterRoot)), nil
}

// BindingDigest is the SHA-256 of a canonical binding in lower-case hex: what the leader keeps in the system database in place of the binding.
func BindingDigest(canonical string) string { return TupleDigest(canonical) }

// ParseBinding reads the text that a Canonical made back into its typed binding and refuses a text that is not exactly the canonical form of what it says. An
// LDAP binding is the tuple of phase 16 (its own canonical form).
func ParseBinding(k Kind, canonical string) (Binding, error) {
	if k == KindLDAPBind {
		return ParseCanonical(canonical)
	}
	parts, err := splitCanon(canonical)
	if err != nil || len(parts) == 0 || parts[0] != string(k) {
		return nil, ErrBadTuple
	}
	var b Binding
	atoi := func(s string) int { n, _ := strconv.Atoi(s); return n }
	switch k {
	case KindBackupS3:
		if len(parts) != 8 {
			return nil, ErrBadTuple
		}
		b = S3Binding{Scheme: parts[1], Host: parts[2], Port: atoi(parts[3]), Region: parts[4], Bucket: parts[5], PathStyle: parts[6] == "true", CADigest: parts[7]}
	case KindBackupRepoKey:
		if len(parts) != 4 {
			return nil, ErrBadTuple
		}
		b = RepoKeyBinding{RepoID: parts[1], KeyID: parts[2], Mode: parts[3]}
	case KindTransferConnection:
		if len(parts) != 8 {
			return nil, ErrBadTuple
		}
		b = ConnectionBinding{Purpose: parts[1], Host: parts[2], Port: atoi(parts[3]), Database: parts[4], User: parts[5], SSLMode: parts[6], RootCertDigest: parts[7]}
	case KindCDCSource:
		if len(parts) != 10 {
			return nil, ErrBadTuple
		}
		b = SourceBinding{Engine: parts[1], Host: parts[2], Port: atoi(parts[3]), Database: parts[4], Container: parts[5], Instance: parts[6], User: parts[7], SSLMode: parts[8], RootCertDigest: parts[9]}
	case KindTransferRole:
		if len(parts) != 6 {
			return nil, ErrBadTuple
		}
		b = RoleBinding{TransferID: parts[1], Role: parts[2], Hosts: strings.Split(parts[3], ","), SSLMode: parts[4], ClusterRoot: parts[5]}
	default:
		return nil, ErrBadTuple
	}
	if got, err := b.Canonical(); err != nil || got != canonical {
		return nil, ErrBadTuple
	}
	return b, nil
}

// SameBinding reports whether the binding about to be used is the binding of the file. Both are compared as canonical text.
func SameBinding(want Binding, fileCanonical string) error {
	c, err := want.Canonical()
	if err != nil || c != fileCanonical {
		return ErrBindingMismatch
	}
	return nil
}

// ------------------------------------------------------------------ the fields of each kind

const (
	maxFieldBytes = 64 << 10
	maxDocBytes   = 256 << 10
)

// Field names.
const (
	FieldPassword        = "password"
	FieldAccessKeyID     = "accessKeyId"
	FieldSecretAccessKey = "secretAccessKey"
	FieldSessionToken    = "sessionToken"
	FieldSharedKey       = "sharedKey"
	FieldPublicKey       = "publicKey"
	FieldClientKey       = "clientKey"
	FieldClientCert      = "clientCertificate"
	FieldRootCertificate = "rootCertificate"
)

func allowed(f Fields, names ...string) error {
	ok := map[string]bool{}
	for _, n := range names {
		ok[n] = true
	}
	total := 0
	for n, v := range f {
		if !ok[n] || v.Len() > maxFieldBytes {
			return ErrBadFields
		}
		total += v.Len()
	}
	if total > maxDocBytes {
		return ErrBadFields
	}
	return nil
}

func has(f Fields, n string) bool { return f[n].Len() > 0 }

// ValidateFields checks a document against its kind and binding: unknown fields are refused, the required ones must be present and not empty. It never repeats a
// value.
func ValidateFields(k Kind, b Binding, f Fields) error {
	if !ValidKind(k) {
		return ErrWrongKind
	}
	if b != nil && b.SecretKind() != k {
		return ErrWrongKind
	}
	switch k {
	case KindLDAPBind:
		if err := allowed(f, FieldPassword); err != nil || !has(f, FieldPassword) {
			return ErrBadFields
		}
	case KindBackupS3:
		if err := allowed(f, FieldAccessKeyID, FieldSecretAccessKey, FieldSessionToken); err != nil || !has(f, FieldAccessKeyID) || !has(f, FieldSecretAccessKey) {
			return ErrBadFields
		}
	case KindBackupRepoKey:
		if err := allowed(f, FieldSharedKey, FieldPublicKey); err != nil {
			return err
		}
		rb, ok := b.(RepoKeyBinding)
		if !ok {
			return ErrBadFields
		}
		// a private key is never stored (design section 4); the mode decides which one field is there
		switch rb.Mode {
		case "shared-key":
			if !has(f, FieldSharedKey) || has(f, FieldPublicKey) {
				return ErrBadFields
			}
		case "public-key":
			if !has(f, FieldPublicKey) || has(f, FieldSharedKey) {
				return ErrBadFields
			}
		default:
			return ErrBadFields
		}
	case KindTransferConnection:
		if err := allowed(f, FieldPassword, FieldClientKey, FieldClientCert, FieldRootCertificate); err != nil {
			return err
		}
		if !has(f, FieldPassword) && !(has(f, FieldClientKey) && has(f, FieldClientCert)) {
			return ErrBadFields
		}
		if has(f, FieldClientKey) != has(f, FieldClientCert) {
			return ErrBadFields
		}
	case KindCDCSource:
		if err := allowed(f, FieldPassword, FieldClientKey, FieldClientCert, FieldRootCertificate); err != nil {
			return err
		}
		if !has(f, FieldPassword) && !(has(f, FieldClientKey) && has(f, FieldClientCert)) {
			return ErrBadFields
		}
		if has(f, FieldClientKey) != has(f, FieldClientCert) {
			return ErrBadFields
		}
	case KindTransferRole:
		if err := allowed(f, FieldPassword); err != nil || !has(f, FieldPassword) {
			return ErrBadFields
		}
	}
	return nil
}

// ------------------------------------------------------------------ the gates

// A kind that is not available answers 422 unsupported_operation at its own write call (design 6.5). ldap.bind follows the gate of ADR 0062
// (StoredPasswordAvailable); the kinds of phases 22 and 24 open with their phases.
var kindGate struct {
	mu sync.Mutex
	on map[Kind]bool
}

// KindAvailable tells whether a kind may be written and used.
func KindAvailable(k Kind) bool {
	if k == KindLDAPBind {
		return StoredPasswordAvailable()
	}
	kindGate.mu.Lock()
	defer kindGate.mu.Unlock()
	return kindGate.on[k]
}

// SetKindAvailable opens or closes the gate of a kind other than ldap.bind (that one is the gate of ADR 0062) and returns a function that restores it. Phase 22
// opens backup.s3 and backup.repokey, phase 24 transfer.connection and transfer.role, each in its own start-up code.
func SetKindAvailable(k Kind, on bool) (restore func()) {
	kindGate.mu.Lock()
	defer kindGate.mu.Unlock()
	if kindGate.on == nil {
		kindGate.on = map[Kind]bool{}
	}
	old := kindGate.on[k]
	kindGate.on[k] = on
	return func() {
		kindGate.mu.Lock()
		defer kindGate.mu.Unlock()
		kindGate.on[k] = old
	}
}

// NewID makes the id of a secret: s-<random>, so that the id names nothing (design R-L4).
func NewID() (string, error) {
	b, err := randomBytes(12)
	if err != nil {
		return "", err
	}
	return "s-" + hex.EncodeToString(b), nil
}

// VersionToken is a random 128-bit value made at each write and never derived from a secret (design section 4).
func VersionToken() (string, error) {
	b, err := randomBytes(16)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
