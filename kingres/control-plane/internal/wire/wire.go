// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package wire holds the request and answer types of the internal API calls
// that create, configure and remove a server's membership of a cluster
// (design control-plane-3.md, D2 to D5). It has no behavior: the leader's
// package membership and the server's package cluster both use it, and
// kingres/control-plane/internal-api.md specifies the calls.
//
// Nothing here carries a file path, a program name or SQL text; secrets are
// only password verifiers (never passwords) and certificate requests and
// certificates (never private keys).
package wire

import (
	"encoding/json"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
)

// PeerInfo is another server as the members know it. The server id is also
// the host that PostgreSQL clients and the sharding extension use for it.
type PeerInfo struct {
	ServerID        string `json:"serverId"`
	PGPort          int    `json:"pgPort"`
	InternalAddress string `json:"internalAddress"`
	// Ordinal is the server's number (see peers.Peer); 0 when not known.
	Ordinal int `json:"ordinal,omitempty"`
}

// PrepareResponse is the answer of the bootstrap call that asks an
// uninitialized server for its certificate request.
type PrepareResponse struct {
	ServerID        string `json:"serverId"`
	PGPort          int    `json:"pgPort"`
	InternalPort    int    `json:"internalPort"`
	CSR             string `json:"csr"`
	Version         string `json:"version"`
	NodeState       string `json:"nodeState"`
	InternalVersion string `json:"internalVersion"`
}

// InstallRequest hands a server its certificate and the CA certificate.
type InstallRequest struct {
	CACert     string `json:"caCert"`
	ServerCert string `json:"serverCert"`
}

// JoinRequest is what a joining server sends to a server of the cluster
// together with an administrator's credentials. Only the certificate request
// travels, never the key.
type JoinRequest struct {
	Username        string  `json:"username"`
	Password        string  `json:"password"`
	ServerID        string  `json:"serverId"`
	CSR             string  `json:"csr"`
	PGPort          int     `json:"pgPort"`
	InternalAddress string  `json:"internalAddress"`
	ServerGroup     *string `json:"serverGroup,omitempty"`
	MemoryMegabytes int     `json:"memoryMegabytes,omitempty"`
	// MemoryProfile and MemoryCustom are the memory profile the new server chose at the join (phase 20; balanced when empty).
	MemoryProfile string                  `json:"memoryProfile,omitempty"`
	MemoryCustom  *api.MemoryCustomRatios `json:"memoryCustom,omitempty"`
	// WalDirectory is /var/lib/kingres/wal when the new server chose to keep the WAL of its instances there (phase 20; omitted otherwise).
	WalDirectory string `json:"walDirectory,omitempty"`
}

// AddServerRequest is the call from the server that verified the
// administrator to the leader. Actor is that administrator's role name.
type AddServerRequest struct {
	Actor           string                  `json:"actor"`
	ServerID        string                  `json:"serverId"`
	CSR             string                  `json:"csr"`
	PGPort          int                     `json:"pgPort"`
	InternalAddress string                  `json:"internalAddress"`
	ServerGroup     *string                 `json:"serverGroup,omitempty"`
	MemoryMegabytes int                     `json:"memoryMegabytes,omitempty"`
	MemoryProfile   string                  `json:"memoryProfile,omitempty"`
	MemoryCustom    *api.MemoryCustomRatios `json:"memoryCustom,omitempty"`
	WalDirectory    string                  `json:"walDirectory,omitempty"`
	// Fingerprint is the SHA-256 fingerprint of the certificate the joining
	// server saw on first contact (hex); PinnedByCaller says whether the
	// administrator supplied it beforehand.
	Fingerprint    string `json:"fingerprint,omitempty"`
	PinnedByCaller bool   `json:"pinned"`
}

// JoinResponse is the answer to a join: the certificates and the task.
type JoinResponse struct {
	TaskID     int64  `json:"taskId"`
	CACert     string `json:"caCert"`
	ServerCert string `json:"serverCert"`
	ClusterID  string `json:"clusterId"`
	// ClusterName is the cluster's display name.
	ClusterName string `json:"clusterName"`
}

// CreateInstanceRequest asks a server to create and start its instance.
type CreateInstanceRequest struct {
	ClusterName     string                  `json:"clusterName"`
	MemoryMegabytes int                     `json:"memoryMegabytes"`
	MemoryProfile   string                  `json:"memoryProfile,omitempty"`
	MemoryCustom    *api.MemoryCustomRatios `json:"memoryCustom,omitempty"`
	Peers           []PeerInfo              `json:"peers"`
	Rules           []api.NetworkAccessRule `json:"rules"`
	TLSRequired     bool                    `json:"tlsRequired"`
	// PreloadExtra is the cluster's list of extra preload libraries (the record of the preload task), written before the instance is created so that it
	// starts with the same libraries as the others.
	PreloadExtra []string `json:"preloadExtra,omitempty"`
	// WalDirectory (the WAL root, when the server chose it at the join) and ClusterID (the id the markers of the root name) are omitted when empty, so that
	// a mixed-version pair does not see them.
	WalDirectory string `json:"walDirectory,omitempty"`
	ClusterID    string `json:"clusterId,omitempty"`
	// WalAllowanceBytes is the WAL allowance of other features (backup, live transfer) for the instance this call creates, read by the leader: the size check of the WAL root
	// at the join adds it to the size of the instance. Omitted when none.
	WalAllowanceBytes int64 `json:"walAllowanceBytes,omitempty"`
}

// TrustRequest sets the other servers an instance trusts and its managed
// network rules, then reloads the instance.
type TrustRequest struct {
	Peers       []PeerInfo              `json:"peers"`
	Rules       []api.NetworkAccessRule `json:"rules"`
	TLSRequired bool                    `json:"tlsRequired"`
}

// PKIRequest installs the revocation list (and, when ServerCert is set, a
// renewed server certificate) on a server.
type PKIRequest struct {
	CACert     string   `json:"caCert"`
	ServerCert string   `json:"serverCert,omitempty"`
	Revoked    []string `json:"revoked"`
	CRL        string   `json:"crl"`
}

// PeersRequest is the whole peer directory.
type PeersRequest struct {
	Peers []PeerInfo `json:"peers"`
}

// FinishRequest completes a join on the new server.
type FinishRequest struct {
	ClusterID   string `json:"clusterId"`
	ClusterName string `json:"clusterName"`
}

// InstanceStatus is the answer of the instance status call.
type InstanceStatus struct {
	Exists  bool `json:"exists"`
	Running bool `json:"running"`
	// NodeState is the node state of the server.
	NodeState string `json:"nodeState"`
}

// ApplyRequest asks a server to run one cluster-wide operation locally.
// Kind is one of a closed set (see package cluster); Params is the kind's
// own structure.
type ApplyRequest struct {
	Kind   string          `json:"kind"`
	Params json.RawMessage `json:"params"`
}

// PrepareRequest is the body of the bootstrap call /bootstrap/prepare. ServerNamesOnly is the explicit signal of a leader whose CA refused the request with the further certificate names:
// the passive server then answers with its server names only. Without it the server always asks for the full set.
type PrepareRequest struct {
	ServerNamesOnly bool `json:"serverNamesOnly,omitempty"`
}

// Empty is the answer of calls without a result.
type Empty struct{}

// RoleSpec is a role as copied between servers: its attributes and password
// verifier (never a password) and its memberships.
type RoleSpec struct {
	Name            string       `json:"name"`
	Super           bool         `json:"super"`
	Inherit         bool         `json:"inherit"`
	CreateRole      bool         `json:"createRole"`
	CreateDB        bool         `json:"createDb"`
	Login           bool         `json:"login"`
	Replication     bool         `json:"replication"`
	BypassRLS       bool         `json:"bypassRls"`
	ConnectionLimit int          `json:"connectionLimit"`
	ValidUntil      *time.Time   `json:"validUntil,omitempty"`
	Verifier        *string      `json:"verifier,omitempty"`
	MemberOf        []Membership `json:"memberOf"`
}

// Membership is membership of a role in a parent role.
type Membership struct {
	Role    string `json:"role"`
	Admin   bool   `json:"admin"`
	Inherit bool   `json:"inherit"`
	Set     bool   `json:"set"`
}

// DatabaseSpec is a database as copied between servers.
type DatabaseSpec struct {
	Name            string   `json:"name"`
	Owner           string   `json:"owner"`
	Encoding        string   `json:"encoding"`
	LcCollate       string   `json:"lcCollate"`
	LcCtype         string   `json:"lcCtype"`
	ConnectionLimit int      `json:"connectionLimit"`
	Settings        []string `json:"settings"` // name=value pairs of database-wide settings
	Extensions      []string `json:"extensions"`
	// ExtensionPlaces says in which schema, and owned by which role, each extension of Extensions is installed on the sender, so that the receiver
	// installs it in the same place (a service session has search_path = pg_catalog, so an extension without a schema of its own cannot be made without one).
	ExtensionPlaces map[string]ExtensionPlace `json:"extensionPlaces,omitempty"`
	// Sharded says the database uses kingres_shard; the extension is then
	// installed by kingres.add_node, not here.
	Sharded bool `json:"sharded"`
}

// Globals is the set of global objects of a cluster.
type Globals struct {
	Roles     []RoleSpec     `json:"roles"`
	Databases []DatabaseSpec `json:"databases"`
	// Exact says Roles is the complete set and roles of the receiver that
	// are not in it (other than its own service role) are left alone anyway;
	// reserved for later use, always false now.
	Exact bool `json:"exact,omitempty"`
}

// ExtensionPlace is the schema an extension is installed in, and the owner of that schema.
type ExtensionPlace struct {
	Schema string `json:"schema"`
	Owner  string `json:"owner"`
}

// EscrowOfferRequest asks a server for the public key of its escrow key (POST /pki/escrow/offer); Rotate makes a new one.
type EscrowOfferRequest struct {
	Rotate bool `json:"rotate"`
	// Epoch is the epoch of the leader that asks (a rotation from a leader older than the copy held is refused).
	Epoch int64 `json:"epoch"`
}

// EscrowDropRequest asks a server to delete its copy and escrow keys (POST /pki/escrow/drop); a leader older than the copy held is refused.
type EscrowDropRequest struct {
	Epoch int64 `json:"epoch"`
}

// EscrowOfferResponse is a server's escrow public key (X25519, base64) and its identifier.
type EscrowOfferResponse struct {
	KeyID     string `json:"keyId"`
	PublicKey string `json:"publicKey"`
	// HeldEpoch and HeldGeneration are the position of the copy the server holds (0 when none): a leader that finds a higher epoch
	// than its own takes one above it.
	HeldEpoch      int64 `json:"heldEpoch,omitempty"`
	HeldGeneration int64 `json:"heldGeneration,omitempty"`
}

// EscrowStoreRequest hands a server its sealed copy of the CA key (POST /pki/escrow/store).
type EscrowStoreRequest struct {
	Blob pki.EscrowBlob `json:"blob"`
}
