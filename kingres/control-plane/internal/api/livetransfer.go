// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

import "time"

// LiveTransferSettings are the cluster settings of the live transfer of a database, in and out (contract 0.52.0). Every field is read
// from the system database at the moment of use and none needs a restart. The ranges and the defaults are those of the table in the
// design of phase 24 (section 7), and the code that validates them is internal/livetransfer.
type LiveTransferSettings struct {
	// Enabled is false until an administrator switches the feature on; while it is false every operation of the tag LiveTransfer
	// answers 403 live_transfer_disabled.
	Enabled bool `json:"enabled"`
	// Paused stops the receiver, the applier and the copiers at a transaction boundary; slots stay.
	Paused bool `json:"paused"`
	// MaxActive is the number of transfers in an active state, 1 to 8.
	MaxActive int `json:"maxActive"`
	// CopyWorkers is the number of tables copied at once, 1 to 16.
	CopyWorkers int `json:"copyWorkers"`
	// CopyMaxMBps limits the speed of a copy; 0 is no limit.
	CopyMaxMBps int `json:"copyMaxMBps"`
	// ApplyMaxTps limits the transactions a second that the applier writes; 0 is no limit.
	ApplyMaxTps int `json:"applyMaxTps"`
	// ApplyBatchRows is the number of rows of one statement of the applier, 1 to 10000.
	ApplyBatchRows int `json:"applyBatchRows"`
	// GiveWay makes the applier give way to the cluster's own operations.
	GiveWay bool `json:"giveWay"`
	// MaxRetainedWalBytes is the WAL that one slot may hold back before the keeper drops it, 1 GiB to 1 TiB.
	MaxRetainedWalBytes int64 `json:"maxRetainedWalBytes"`
	// MaxIdleSlotMinutes is how long a slot without a reader is kept, 5 to 10080.
	MaxIdleSlotMinutes int `json:"maxIdleSlotMinutes"`
	// MaxTransactionBytes is the largest source transaction that the applier accepts, 64 MiB to 64 GiB.
	MaxTransactionBytes int64 `json:"maxTransactionBytes"`
	// SpoolQuotaBytes is the quota of the spool of large transactions, 256 MiB to 1 TiB.
	SpoolQuotaBytes int64 `json:"spoolQuotaBytes"`
	// LagWarnSeconds is the lag above which the alert liveTransferBehind is raised, 10 to 86400.
	LagWarnSeconds int `json:"lagWarnSeconds"`
	// ConnectTimeoutSeconds is the timeout of a connection to another server, 2 to 120.
	ConnectTimeoutSeconds int `json:"connectTimeoutSeconds"`
	// RetentionDays is how long the record of an ended transfer is kept, 1 to 365.
	RetentionDays int `json:"retentionDays"`
	// CopyChunkBytes is the size of a chunk of the copy, 16 MiB to 2 GiB.
	CopyChunkBytes int64 `json:"copyChunkBytes"`
	// SlotWaitSeconds is how long the creation of a temporary slot may wait, 30 to 3600.
	SlotWaitSeconds int `json:"slotWaitSeconds"`
	// SpoolMemBytes is the size above which a transaction goes to the spool, 1 MiB to 4 GiB.
	SpoolMemBytes int64 `json:"spoolMemBytes"`
	// ApplyGroupTx is the number of source transactions that the applier joins into one cluster transaction, 1 to 1000.
	ApplyGroupTx int `json:"applyGroupTx"`
	// CutoverWaitMinutes is how long a cutover waits for the stream to be level, 1 to 1440.
	CutoverWaitMinutes int `json:"cutoverWaitMinutes"`
	// MaxOutDays is the life of the role of an outgoing transfer and the hard end of the transfer, 1 to 90.
	MaxOutDays int `json:"maxOutDays"`
	// WalFreeMinPercent is the free fraction of the WAL device below which the keeper drops the slots of transfers, 5 to 50.
	WalFreeMinPercent int `json:"walFreeMinPercent"`
	// SlotGraceSeconds is the time after a failover during which a missing slot is a warning, 0 to 3600.
	SlotGraceSeconds int `json:"slotGraceSeconds"`
	// ObserverTimeoutSeconds is the hard deadline of every call to a target, 2 to 120.
	ObserverTimeoutSeconds int `json:"observerTimeoutSeconds"`
	// BarrierWaitSeconds is how long a cutover waits for the commit barrier of the restore point, 5 to 600.
	BarrierWaitSeconds int `json:"barrierWaitSeconds"`
}

// LiveTransferSettingsUpdate is a partial update of LiveTransferSettings (contract 0.52.0); a member that is absent is not changed.
type LiveTransferSettingsUpdate struct {
	Enabled                *bool  `json:"enabled,omitempty"`
	Paused                 *bool  `json:"paused,omitempty"`
	MaxActive              *int   `json:"maxActive,omitempty"`
	CopyWorkers            *int   `json:"copyWorkers,omitempty"`
	CopyMaxMBps            *int   `json:"copyMaxMBps,omitempty"`
	ApplyMaxTps            *int   `json:"applyMaxTps,omitempty"`
	ApplyBatchRows         *int   `json:"applyBatchRows,omitempty"`
	GiveWay                *bool  `json:"giveWay,omitempty"`
	MaxRetainedWalBytes    *int64 `json:"maxRetainedWalBytes,omitempty"`
	MaxIdleSlotMinutes     *int   `json:"maxIdleSlotMinutes,omitempty"`
	MaxTransactionBytes    *int64 `json:"maxTransactionBytes,omitempty"`
	SpoolQuotaBytes        *int64 `json:"spoolQuotaBytes,omitempty"`
	LagWarnSeconds         *int   `json:"lagWarnSeconds,omitempty"`
	ConnectTimeoutSeconds  *int   `json:"connectTimeoutSeconds,omitempty"`
	RetentionDays          *int   `json:"retentionDays,omitempty"`
	CopyChunkBytes         *int64 `json:"copyChunkBytes,omitempty"`
	SlotWaitSeconds        *int   `json:"slotWaitSeconds,omitempty"`
	SpoolMemBytes          *int64 `json:"spoolMemBytes,omitempty"`
	ApplyGroupTx           *int   `json:"applyGroupTx,omitempty"`
	CutoverWaitMinutes     *int   `json:"cutoverWaitMinutes,omitempty"`
	MaxOutDays             *int   `json:"maxOutDays,omitempty"`
	WalFreeMinPercent      *int   `json:"walFreeMinPercent,omitempty"`
	SlotGraceSeconds       *int   `json:"slotGraceSeconds,omitempty"`
	ObserverTimeoutSeconds *int   `json:"observerTimeoutSeconds,omitempty"`
	BarrierWaitSeconds     *int   `json:"barrierWaitSeconds,omitempty"`
}

// TransferConnection is a connection to another server (contract 0.52.0). No secret is a member of it.
type TransferConnection struct {
	ConnectionID          int64     `json:"connectionId"`
	Name                  string    `json:"name"`
	Purpose               string    `json:"purpose"`
	SingleUse             bool      `json:"singleUse"`
	Host                  string    `json:"host"`
	Port                  int       `json:"port"`
	DatabaseName          string    `json:"databaseName"`
	UserName              string    `json:"userName"`
	SSLMode               string    `json:"sslmode"`
	HasPassword           bool      `json:"hasPassword"`
	HasClientCertificate  bool      `json:"hasClientCertificate"`
	RootCertificateDigest *string   `json:"rootCertificateDigest"`
	CreatedBy             string    `json:"createdBy"`
	CreatedAt             time.Time `json:"createdAt"`
	LastTest              *struct {
		At            time.Time `json:"at"`
		Code          string    `json:"code"`
		ServerVersion *int      `json:"serverVersion"`
	} `json:"lastTest"`
}

// TransferConnectionList is the answer of listTransferConnections.
type TransferConnectionList struct {
	Items []TransferConnection `json:"items"`
}

// TransferConnectionCreate is the body of createTransferConnection. The four secret members are write-only.
type TransferConnectionCreate struct {
	Name              string `json:"name"`
	Purpose           string `json:"purpose"`
	SingleUse         bool   `json:"singleUse"`
	Host              string `json:"host"`
	Port              int    `json:"port"`
	DatabaseName      string `json:"databaseName"`
	UserName          string `json:"userName"`
	SSLMode           string `json:"sslmode"`
	Password          string `json:"password"`
	ClientKey         string `json:"clientKey"`
	ClientCertificate string `json:"clientCertificate"`
	RootCertificate   string `json:"rootCertificate"`
}

// TransferConnectionUpdate is the body of updateTransferConnection; a member that is absent is not changed.
type TransferConnectionUpdate struct {
	Host              *string `json:"host"`
	Port              *int    `json:"port"`
	DatabaseName      *string `json:"databaseName"`
	UserName          *string `json:"userName"`
	SSLMode           *string `json:"sslmode"`
	Password          *string `json:"password"`
	ClientKey         *string `json:"clientKey"`
	ClientCertificate *string `json:"clientCertificate"`
	RootCertificate   *string `json:"rootCertificate"`
}

// ConnectionTest is the result of testTransferConnection: a code and the checks made, never a text of the other server.
type ConnectionTest struct {
	Code          string `json:"code"`
	ServerVersion *int   `json:"serverVersion"`
	Checks        []struct {
		Name string `json:"name"`
		OK   bool   `json:"ok"`
	} `json:"checks"`
}

// LiveTransfer is a live transfer of a database (contract 0.52.0).
type LiveTransfer struct {
	TransferID   int64      `json:"transferId"`
	Direction    string     `json:"direction"`
	Mode         *string    `json:"mode"`
	DatabaseName string     `json:"databaseName"`
	ConnectionID *int64     `json:"connectionId"`
	State        string     `json:"state"`
	StateDetail  *string    `json:"stateDetail"`
	CreatedBy    string     `json:"createdBy"`
	CreatedAt    time.Time  `json:"createdAt"`
	UpdatedAt    time.Time  `json:"updatedAt"`
	ExpiresAt    *time.Time `json:"expiresAt"`
	// SequencesSetAt and SequencesResult are the last setting of the sequences of the target of a push (null before the first).
	SequencesSetAt  *time.Time `json:"sequencesSetAt"`
	SequencesResult *string    `json:"sequencesResult"`
}

// LiveTransferList is the answer of listLiveTransfers.
type LiveTransferList struct {
	Items []LiveTransfer `json:"items"`
}

// LiveTransferStart is the body of startLiveTransfer.
type LiveTransferStart struct {
	DatabaseName string   `json:"databaseName"`
	Mode         string   `json:"mode"`
	ConnectionID int64    `json:"connectionId"`
	AdoptTables  []string `json:"adoptTables,omitempty"`
	// TargetAddresses are the addresses or networks (CIDR) that the target connects from; the role of the transfer is admitted from them only.
	TargetAddresses []string `json:"targetAddresses,omitempty"`
	Acknowledge     []string `json:"acknowledge"`
	PreflightDigest string   `json:"preflightDigest,omitempty"`
}

// LiveTransferAbandon is the body of abandonLiveTransfer.
type LiveTransferAbandon struct {
	RemoveTargetTables bool     `json:"removeTargetTables,omitempty"`
	DropUntrackedSlots []string `json:"dropUntrackedSlots,omitempty"`
	TargetGone         bool     `json:"targetGone,omitempty"`
}

// LiveTransferSequences is the answer of setLiveTransferSequences: the result of the setting, per sequence.
type LiveTransferSequences struct {
	TransferID int64                        `json:"transferId"`
	SetAt      time.Time                    `json:"setAt"`
	OK         bool                         `json:"ok"`
	Results    []LiveTransferSequenceResult `json:"results"`
}

// LiveTransferSequenceResult is what happened to one sequence: outcome is set, unchanged, skipped or failed.
type LiveTransferSequenceResult struct {
	Name    string `json:"name"`
	Outcome string `json:"outcome"`
	Value   int64  `json:"value,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// LiveTransferIncomingDistribution, LiveTransferIncomingChoice and LiveTransferIncomingStart are the body of previewIncomingTransfer and
// startIncomingTransfer (contract 0.55.0).
type LiveTransferIncomingDistribution struct {
	Column       string `json:"column,omitempty"`
	ColocateWith string `json:"colocateWith,omitempty"`
	BucketCount  int    `json:"bucketCount,omitempty"`
}

// LiveTransferIncomingChoice is the choice for one table of the source.
type LiveTransferIncomingChoice struct {
	Schema       string                            `json:"schema"`
	Name         string                            `json:"name"`
	Kind         string                            `json:"kind,omitempty"`
	Distribution *LiveTransferIncomingDistribution `json:"distribution,omitempty"`
	Excluded     bool                              `json:"excluded,omitempty"`
	Ledger       string                            `json:"ledger,omitempty"`
}

// LiveTransferIncomingStart is the body of previewIncomingTransfer and startIncomingTransfer.
type LiveTransferIncomingStart struct {
	DatabaseName      string                       `json:"databaseName"`
	ConnectionID      int64                        `json:"connectionId"`
	SourceDatabase    string                       `json:"sourceDatabase,omitempty"`
	Tables            []LiveTransferIncomingChoice `json:"tables,omitempty"`
	Acknowledge       []string                     `json:"acknowledge,omitempty"`
	SourcePublication string                       `json:"sourcePublication,omitempty"`
	PreflightDigest   string                       `json:"preflightDigest,omitempty"`
}

// LiveTransferIncomingTable is one table in the preview and in the report.
type LiveTransferIncomingTable struct {
	Schema      string                      `json:"schema"`
	Name        string                      `json:"name"`
	Kind        string                      `json:"kind"`
	SizeBytes   int64                       `json:"sizeBytes"`
	HasKey      bool                        `json:"hasKey"`
	KeyColumns  []string                    `json:"keyColumns,omitempty"`
	Proposal    *LiveTransferIncomingChoice `json:"proposal,omitempty"`
	Path        string                      `json:"path,omitempty"`
	PathReason  string                      `json:"pathReason,omitempty"`
	State       string                      `json:"state,omitempty"`
	RowsCopied  int64                       `json:"rowsCopied,omitempty"`
	RowsApplied int64                       `json:"rowsApplied,omitempty"`
	LastCode    string                      `json:"lastCode,omitempty"`
}

// LiveTransferIncomingReportItem is one item of the preflight report.
type LiveTransferIncomingReportItem struct {
	ID        string `json:"id"`
	Severity  string `json:"severity"`
	Subject   string `json:"subject,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Statement string `json:"statement,omitempty"`
	Given     bool   `json:"given,omitempty"`
}

// LiveTransferIncomingPreflight is the report of the preflight.
type LiveTransferIncomingPreflight struct {
	Digest   string                           `json:"digest"`
	Items    []LiveTransferIncomingReportItem `json:"items"`
	CanStart bool                             `json:"canStart"`
}

// LiveTransferIncomingPreview is the answer of previewIncomingTransfer.
type LiveTransferIncomingPreview struct {
	Report        LiveTransferIncomingPreflight `json:"report"`
	SourceVersion int                           `json:"sourceVersion"`
	Tables        []LiveTransferIncomingTable   `json:"tables"`
}

// LiveTransferIncomingReport is the answer of getIncomingTransferReport.
type LiveTransferIncomingReport struct {
	Summary       LiveTransfer                  `json:"summary"`
	Report        LiveTransferIncomingPreflight `json:"report"`
	Tables        []LiveTransferIncomingTable   `json:"tables"`
	LagBytes      *int64                        `json:"lagBytes,omitempty"`
	LagSeconds    *int64                        `json:"lagSeconds,omitempty"`
	RetainedBytes *int64                        `json:"retainedBytes,omitempty"`
	Level         bool                          `json:"level"`
	Verification  string                        `json:"verification,omitempty"`
	Differing     []string                      `json:"differing,omitempty"`
	At            time.Time                     `json:"at"`
}

// LiveTransferIncomingCutover is the body of cutoverIncomingTransfer.
type LiveTransferIncomingCutover struct {
	Confirm                  string   `json:"confirm"`
	Verification             string   `json:"verification,omitempty"`
	AcknowledgeLedgerRestart bool     `json:"acknowledgeLedgerRestart,omitempty"`
	Acknowledge              []string `json:"acknowledge,omitempty"`
}
