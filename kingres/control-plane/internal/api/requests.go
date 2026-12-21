// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

import (
	"encoding/json"
	"time"
)

// DatabaseCreateRequest is the body of POST /databases.
type DatabaseCreateRequest struct {
	Name        string                `json:"name"`
	General     *DatabaseGeneralInput `json:"general,omitempty"`
	Sharding    *ShardingInput        `json:"sharding,omitempty"`
	Replication *ReplicationInput     `json:"replication,omitempty"`
	Ledger      *LedgerInput          `json:"ledger,omitempty"`
}

// DatabaseGeneralInput are the general settings of a new database.
type DatabaseGeneralInput struct {
	Owner           string `json:"owner,omitempty"`
	Encoding        string `json:"encoding,omitempty"`
	LcCollate       string `json:"lcCollate,omitempty"`
	LcCtype         string `json:"lcCtype,omitempty"`
	ConnectionLimit *int   `json:"connectionLimit,omitempty"`
}

// ShardingInput are the sharding settings of a new database.
type ShardingInput struct {
	Enabled bool `json:"enabled"`
	// BucketCount is a pointer so that an explicit 0 is told from a member that is left out: 0 is below the contract's minimum of 1.
	BucketCount *int `json:"bucketCount,omitempty"`
	// Mode is row (the default), schema or both (contract 0.15.0).
	Mode string `json:"mode,omitempty"`
	// DistributeNewSchemas places every new schema on a shard group; only with mode schema or both.
	DistributeNewSchemas *bool `json:"distributeNewSchemas,omitempty"`
}

// ReplicationInput are the replication settings of a new database.
type ReplicationInput struct {
	Durability string `json:"durability"`
}

// LedgerInput are the ledger settings of a new database.
type LedgerInput struct {
	Mode string `json:"mode"`
	// DigestIntervalSeconds is a pointer so that an explicit 0 is told from a member that is left out: 0 is below the contract's minimum of 60.
	DigestIntervalSeconds *int `json:"digestIntervalSeconds,omitempty"`
}

// DatabaseUpdateRequest is the body of PATCH /databases/{databaseName}.
type DatabaseUpdateRequest struct {
	General *struct {
		Owner           string `json:"owner,omitempty"`
		ConnectionLimit *int   `json:"connectionLimit,omitempty"`
	} `json:"general,omitempty"`
	Sharding    *DatabaseShardingUpdate `json:"sharding,omitempty"`
	Replication *ReplicationInput       `json:"replication,omitempty"`
	Ledger      *LedgerInput            `json:"ledger,omitempty"`
}

// DatabaseShardingUpdate is the "sharding" member of updateDatabase: every member is optional, one is needed (contract 0.15.0).
type DatabaseShardingUpdate struct {
	Enabled              *bool   `json:"enabled,omitempty"`
	Mode                 *string `json:"mode,omitempty"`
	DistributeNewSchemas *bool   `json:"distributeNewSchemas,omitempty"`
}

// DistributeTableRequest is the body of PUT .../distribution.
type DistributeTableRequest struct {
	Method             string    `json:"method"`
	DistributionColumn string    `json:"distributionColumn,omitempty"`
	ColocateWith       *TableRef `json:"colocateWith,omitempty"`
	// Added in contract 0.14.0: the bucket count of a new colocation group, how the rows are copied (auto, online, blocking) and what to do with
	// the plain views that use the table (refuse, recreate).
	BucketCount    *int   `json:"bucketCount,omitempty"`
	Mode           string `json:"mode,omitempty"`
	DependentViews string `json:"dependentViews,omitempty"`
	// RelatedTables (contract 0.32.0, optional) are the tables linked by foreign keys that are distributed together with the table.
	RelatedTables []RelatedTableChoice `json:"relatedTables,omitempty"`
	// DeleteSnapshots (contract 0.50.0, optional) deletes the snapshots of the table first; without it the request is refused while the table has one (phase 23, 14.5).
	DeleteSnapshots bool `json:"deleteSnapshots,omitempty"`
}

// RelatedTableChoice is a table that is distributed together with the table of the request (contract 0.32.0).
type RelatedTableChoice struct {
	Schema             string `json:"schema"`
	Table              string `json:"table"`
	DistributionColumn string `json:"distributionColumn,omitempty"`
}

// TableRef names a table.
type TableRef struct {
	Schema string `json:"schema"`
	Table  string `json:"table"`
}

// EnableTableLedgerRequest is the body of PUT .../ledger.
type EnableTableLedgerRequest struct {
	Mode string `json:"mode"`
}

// QueryRequest is the body of POST /query.
type QueryRequest struct {
	Database  string `json:"database"`
	SQL       string `json:"sql"`
	RowLimit  *int   `json:"rowLimit,omitempty"`
	TimeoutMs *int   `json:"timeoutMs,omitempty"`
	// StatementID names the statement so that cancelStatement can end it (contract
	// 0.7.0, optional): 1 to 64 characters of A-Z, a-z, 0-9, _ and -.
	StatementID string `json:"statementId,omitempty"`
}

// QueryColumn describes a result column.
type QueryColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// QueryResult is the response of POST /query.
type QueryResult struct {
	Columns    []QueryColumn `json:"columns"`
	Rows       [][]any       `json:"rows"`
	RowCount   int           `json:"rowCount"`
	Truncated  bool          `json:"truncated"`
	CommandTag string        `json:"commandTag"`
	DurationMs float64       `json:"durationMs"`
	// Notices are the non-error messages PostgreSQL sent while the statement ran; [] when none.
	Notices []QueryNotice `json:"notices"`
	// NoticesDropped counts the notices beyond the cap that are not in Notices.
	NoticesDropped int `json:"noticesDropped"`
}

// QueryNotice is one notice or warning of PostgreSQL.
type QueryNotice struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Code     string `json:"code,omitempty"`
	Detail   string `json:"detail,omitempty"`
	Hint     string `json:"hint,omitempty"`
}

// LedgerDigestChain is the head of one chain in a digest.
type LedgerDigestChain struct {
	ShardGroupID int32  `json:"shardGroupId"`
	BlockHeight  int64  `json:"blockHeight"`
	BlockHash    string `json:"blockHash"`
	// Document is the digest of the chain exactly as the extension made it.
	Document JSONDocument `json:"document"`
}

// DigestAnchor is an external anchoring target (none exist yet).
type DigestAnchor map[string]any

// LedgerDigest is a recorded digest.
type LedgerDigest struct {
	ID            int64               `json:"id"`
	DatabaseName  string              `json:"databaseName"`
	GeneratedAt   Time                `json:"generatedAt"`
	GeneratedBy   *string             `json:"generatedBy"`
	HashVersion   int                 `json:"hashVersion"`
	Chains        []LedgerDigestChain `json:"chains"`
	AggregateHash *string             `json:"aggregateHash"`
	// AggregateSize is the size of the aggregate log the digest belongs to (contract 0.11.0); null until the aggregate exists.
	AggregateSize *int64         `json:"aggregateSize"`
	Anchors       []DigestAnchor `json:"anchors"`
	// Complete and UncoveredShardGroupIDs (contract 0.6.0): the digest covers
	// only the chain of the server that made it; the other shard groups of the
	// database are named here instead of being silently left out.
	Complete               bool    `json:"complete"`
	UncoveredShardGroupIDs []int32 `json:"uncoveredShardGroupIds"`
}

// LedgerDigestPage is a page of digests.
type LedgerDigestPage struct {
	Items      []LedgerDigest `json:"items"`
	NextCursor *string        `json:"nextCursor"`
}

// LedgerVerifyRequest is the body of POST .../ledger/verifications.
type LedgerVerifyRequest struct {
	Scope    string `json:"scope,omitempty"`
	DigestID *int64 `json:"digestId,omitempty"`
	// Checks (contract 0.11.0): chain (the default), publication, anchors.
	Checks []string `json:"checks,omitempty"`
}

// RebalanceSettingsUpdate is the "rebalance" member of a settings update; every member is optional but one is
// needed (contract 0.15.0 added all but the first).
type RebalanceSettingsUpdate struct {
	MaxConcurrentMoves  *int     `json:"maxConcurrentMoves,omitempty"`
	Strategy            *string  `json:"strategy,omitempty"`
	Threshold           *float64 `json:"threshold,omitempty"`
	ThresholdSet        bool     `json:"-"`
	MaxMovesPerServer   *int     `json:"maxMovesPerServer,omitempty"`
	MaxMoveAttempts     *int     `json:"maxMoveAttempts,omitempty"`
	MaxDiskUsedFraction *float64 `json:"maxDiskUsedFraction,omitempty"`
	MaxStandbyLagBytes  *int64   `json:"maxStandbyLagBytes,omitempty"`
	// Automatic is the automatic mode (contract 0.15.0).
	Automatic *AutomaticSettingsUpdate `json:"automatic,omitempty"`
}

// ClusterSettingsUpdateRequest is the body of PATCH /settings/cluster.
type ClusterSettingsUpdateRequest struct {
	DefaultReplicaCount *int    `json:"defaultReplicaCount,omitempty"`
	DefaultDurability   *string `json:"defaultDurability,omitempty"`
	AutoFailover        *struct {
		Enabled        *bool `json:"enabled,omitempty"`
		TimeoutSeconds *int  `json:"timeoutSeconds,omitempty"`
		MaxCount       *int  `json:"maxCount,omitempty"`
	} `json:"autoFailover,omitempty"`
	Rebalance *RebalanceSettingsUpdate `json:"rebalance,omitempty"`
	Features  *struct {
		Sharding *bool `json:"sharding,omitempty"`
		Ledger   *bool `json:"ledger,omitempty"`
	} `json:"features,omitempty"`
	// Clock is added in contract 0.8.0.
	Clock *struct {
		MaxDifferenceMs *int `json:"maxDifferenceMs,omitempty"`
	} `json:"clock,omitempty"`
	// Analytics is added in contract 0.17.0.
	Analytics *AnalyticsSettingsUpdate `json:"analytics,omitempty"`
	// DataTransfer is added in contract 0.19.0.
	DataTransfer *DataTransferSettingsUpdate `json:"dataTransfer,omitempty"`
	// LiveTransfer is added in contract 0.52.0.
	LiveTransfer *LiveTransferSettingsUpdate `json:"liveTransfer,omitempty"`
	// Cdc is added in contract 0.55.0; the members are checked against the table of internal/cdcsettings.
	Cdc map[string]json.RawMessage `json:"cdc,omitempty"`
}

// DataTransferSettingsUpdate is a partial update of DataTransferSettings (contract 0.19.0).
type DataTransferSettingsUpdate struct {
	Enabled           *bool  `json:"enabled,omitempty"`
	RetentionHours    *int   `json:"retentionHours,omitempty"`
	MaxFileBytes      *int64 `json:"maxFileBytes,omitempty"`
	StagingQuotaBytes *int64 `json:"stagingQuotaBytes,omitempty"`
	MaxConcurrent     *int   `json:"maxConcurrent,omitempty"`
}

// LedgerClientKey is a registered client key of the ledger (contract 0.11.0).
type LedgerClientKey struct {
	KeyID            string     `json:"keyId"`
	PublicKey        string     `json:"publicKey"`
	RoleName         *string    `json:"roleName"`
	Label            string     `json:"label"`
	RegisteredBy     string     `json:"registeredBy"`
	RegisteredAt     time.Time  `json:"registeredAt"`
	RevokedAt        *time.Time `json:"revokedAt"`
	RevocationReason *string    `json:"revocationReason"`
}

// LedgerClientKeyList is the answer of listLedgerClientKeys.
type LedgerClientKeyList struct {
	Items []LedgerClientKey `json:"items"`
}

// RegisterLedgerClientKeyRequest is the body of POST .../ledger/client-keys.
type RegisterLedgerClientKeyRequest struct {
	PublicKey string `json:"publicKey"`
	RoleName  string `json:"roleName,omitempty"`
	Label     string `json:"label"`
}

// RevokeLedgerClientKeyRequest is the body of POST .../client-keys/{keyId}/revoke.
type RevokeLedgerClientKeyRequest struct {
	Reason string `json:"reason"`
}

// SignaturePolicyRequest is the body of PUT .../ledger/signature-policy.
type SignaturePolicyRequest struct {
	Policy string `json:"policy"`
}

// LedgerBundleRequest is the body of POST .../ledger/bundles.
type LedgerBundleRequest struct {
	Logs           []string                `json:"logs,omitempty"`
	SinceSize      *int64                  `json:"sinceSize,omitempty"`
	IncludeAnchors *bool                   `json:"includeAnchors"`
	Proofs         []InclusionProofRequest `json:"proofs,omitempty"`
}

// AcknowledgeLedgerDivergenceRequest is the body of POST .../ledger/chains/{shardGroupId}/acknowledge.
type AcknowledgeLedgerDivergenceRequest struct {
	Kind    string `json:"kind"`
	Reason  string `json:"reason"`
	Confirm string `json:"confirm"`
}

// RepairRestoredTableLedgerRequest is the body of POST .../ledger/repair-restored (added after contract 0.60.0).
type RepairRestoredTableLedgerRequest struct {
	Mode string `json:"mode"`
	// History is what happens to the restored history table of an updatable table: rename (the default) or drop.
	History string `json:"history,omitempty"`
	// AcknowledgeLedgerRestart must be true: the table starts a new chain and the restored copy is not the original ledger.
	AcknowledgeLedgerRestart bool `json:"acknowledgeLedgerRestart"`
}
