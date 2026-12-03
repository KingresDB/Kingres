// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package api

// Phase 15 (contract 0.35.0): extension management.

// ExtensionVersions are the versions an entry lists for one PostgreSQL major.
type ExtensionVersions struct {
	Major          int      `json:"major"`
	Versions       []string `json:"versions"`
	DefaultVersion string   `json:"defaultVersion"`
}

// ExtensionConflict is a line of the conflict matrix.
type ExtensionConflict struct {
	Feature string `json:"feature"`
	Text    string `json:"text"`
}

// OtherExtensionConflict is a conflict or overlap between two extensions of the registry, said from one side (contract 0.38.0).
type OtherExtensionConflict struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// ExtensionCompatibility is the static colour of an entry.
type ExtensionCompatibility struct {
	Colour    string              `json:"colour"`
	Limits    []string            `json:"limits"`
	Conflicts []ExtensionConflict `json:"conflicts"`
}

// ExtensionCatalogEntry is one entry of the registry.
type ExtensionCatalogEntry struct {
	Name               string                   `json:"name"`
	Summary            string                   `json:"summary"`
	Description        string                   `json:"description"`
	ExtensionConflicts []OtherExtensionConflict `json:"extensionConflicts"`
	Status             string                   `json:"status"`
	Classes            []string                 `json:"classes"`
	Placement          string                   `json:"placement"`
	Reason             *string                  `json:"reason"`
	SQLState           *string                  `json:"sqlState"`
	Overlaps           *string                  `json:"overlaps"`
	Versions           []ExtensionVersions      `json:"versions"`
	PreloadLibraries   []string                 `json:"preloadLibraries"`
	NeedsPreload       bool                     `json:"needsPreload"`
	PreloadRank        *int                     `json:"preloadRank,omitempty"`
	Schema             *string                  `json:"schema"`
	Requires           []string                 `json:"requires"`
	Locks              []string                 `json:"locks"`
	NeedsFree          []string                 `json:"needsFree"`
	Limits             []string                 `json:"limits"`
	Compatibility      ExtensionCompatibility   `json:"compatibility"`
	TrustedOK          bool                     `json:"trustedOk"`
	Network            bool                     `json:"network"`
	Bundled            bool                     `json:"bundled"`
	TestedVersion      *string                  `json:"testedVersion"`
	Notes              []string                 `json:"notes,omitempty"`
	// Package is the optional package that carries the files of the entry; UntrustedLanguage marks an untrusted procedural language and
	// UntrustedLanguageText names its confirmation text (contract 0.41.0).
	Package               *string `json:"package,omitempty"`
	UntrustedLanguage     bool    `json:"untrustedLanguage,omitempty"`
	UntrustedLanguageText *string `json:"untrustedLanguageText,omitempty"`
}

// ExtensionCatalog is the registry.
type ExtensionCatalog struct {
	Revision string                  `json:"revision"`
	Items    []ExtensionCatalogEntry `json:"items"`
}

// ExtensionPackageFiles is the files of one extension on one server.
type ExtensionPackageFiles struct {
	Name           string  `json:"name"`
	LibraryPresent *bool   `json:"libraryPresent"`
	DigestState    string  `json:"digestState"`
	Version        *string `json:"version"`
	LibraryDigest  *string `json:"libraryDigest"`
	Matches        *bool   `json:"matches"`
}

// ExtensionPackageServer is the extension files of one server.
type ExtensionPackageServer struct {
	ServerID   string                  `json:"serverId"`
	Extensions []ExtensionPackageFiles `json:"extensions"`
}

// ExtensionPackages is the extension files of every server.
type ExtensionPackages struct {
	Items          []ExtensionPackageServer `json:"items"`
	Partial        bool                     `json:"partial,omitempty"`
	MissingServers []MissingServer          `json:"missingServers,omitempty"`
}

// DatabaseExtensionNode is the state of an extension on one server.
type DatabaseExtensionNode struct {
	ServerID string  `json:"serverId"`
	Version  *string `json:"version"`
	Schema   *string `json:"schema"`
}

// DatabaseExtension is an extension installed in a database.
type DatabaseExtension struct {
	Name            string                  `json:"name"`
	Version         *string                 `json:"version"`
	Schema          *string                 `json:"schema"`
	State           string                  `json:"state"`
	TargetVersion   *string                 `json:"targetVersion"`
	UpdateAvailable bool                    `json:"updateAvailable"`
	Nodes           []DatabaseExtensionNode `json:"nodes"`
}

// DatabaseExtensionList is the extensions installed in a database.
type DatabaseExtensionList struct {
	Items          []DatabaseExtension `json:"items"`
	Partial        bool                `json:"partial,omitempty"`
	MissingServers []MissingServer     `json:"missingServers,omitempty"`
}

// SwitchBlocker says why a switch cannot be turned on or off now.
type SwitchBlocker struct {
	Code     string   `json:"code"`
	Reason   string   `json:"reason"`
	Remedy   string   `json:"remedy"`
	Count    int      `json:"count"`
	Objects  []string `json:"objects"`
	SQLState *string  `json:"sqlState,omitempty"`
	Basis    string   `json:"basis,omitempty"`
}

// ExtensionSwitch is whether a switch can be turned on or off.
type ExtensionSwitch struct {
	CanTurnOn  bool            `json:"canTurnOn"`
	CanTurnOff bool            `json:"canTurnOff"`
	Blockers   []SwitchBlocker `json:"blockers"`
}

// ExtensionServerState is what a server has of an extension.
type ExtensionServerState struct {
	ServerID         string  `json:"serverId"`
	DigestState      string  `json:"digestState"`
	Available        bool    `json:"available"`
	InstalledVersion *string `json:"installedVersion"`
	PackageMatches   *bool   `json:"packageMatches"`
}

// DatabaseExtensionCatalogueEntry is one switch of the catalogue of a database.
type DatabaseExtensionCatalogueEntry struct {
	Name               string                   `json:"name"`
	Summary            string                   `json:"summary"`
	Description        string                   `json:"description"`
	ExtensionConflicts []OtherExtensionConflict `json:"extensionConflicts"`
	Status             string                   `json:"status"`
	Reason             *string                  `json:"reason"`
	SQLState           *string                  `json:"sqlState"`
	Overlaps           *string                  `json:"overlaps"`
	PreloadLibraries   []string                 `json:"preloadLibraries"`
	Installed          bool                     `json:"installed"`
	Bundled            bool                     `json:"bundled"`
	DigestState        string                   `json:"digestState"`
	Version            *string                  `json:"version"`
	TargetVersion      *string                  `json:"targetVersion"`
	Servers            []ExtensionServerState   `json:"servers"`
	Compatibility      ExtensionCompatibility   `json:"compatibility"`
	Scope              string                   `json:"scope"`
	Switch             ExtensionSwitch          `json:"switch"`
}

// DatabaseExtensionCatalogue is the catalogue of switches of a database.
type DatabaseExtensionCatalogue struct {
	DatabaseName   string                            `json:"databaseName"`
	Revision       string                            `json:"revision"`
	Items          []DatabaseExtensionCatalogueEntry `json:"items"`
	Partial        bool                              `json:"partial,omitempty"`
	MissingServers []MissingServer                   `json:"missingServers,omitempty"`
}

// InstallExtensionRequest is the body of installDatabaseExtension.
type InstallExtensionRequest struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Schema  string `json:"schema,omitempty"`
	// AcknowledgeUntrustedLanguage and Reason are required for an untrusted language (contract 0.41.0).
	AcknowledgeUntrustedLanguage string `json:"acknowledgeUntrustedLanguage,omitempty"`
	Reason                       string `json:"reason,omitempty"`
}

// UpdateExtensionRequest is the body of updateDatabaseExtension.
type UpdateExtensionRequest struct {
	Version string `json:"version"`
}

// ExtensionDependent is an object that depends on an extension.
type ExtensionDependent struct {
	Kind     string  `json:"kind"`
	Name     string  `json:"name"`
	ServerID *string `json:"serverId"`
}

// ExtensionRemovalPlan is what removeDatabaseExtension with dryRun found.
type ExtensionRemovalPlan struct {
	ExtensionName string               `json:"extensionName"`
	CanRemove     bool                 `json:"canRemove"`
	Count         int                  `json:"count"`
	Dependents    []ExtensionDependent `json:"dependents"`
}

// ExtensionSwitchPlanRequest is the body of planDatabaseExtensionSwitch.
type ExtensionSwitchPlanRequest struct {
	State   string `json:"state"`
	Version string `json:"version,omitempty"`
	Schema  string `json:"schema,omitempty"`
}

// PlanCheck is one check of a plan.
type PlanCheck struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Detail string `json:"detail"`
}

// PreloadRestartStep is one restart of a restart order.
type PreloadRestartStep struct {
	ServerID     string `json:"serverId"`
	InstanceID   int32  `json:"instanceId"`
	Role         string `json:"role"`
	ShardGroupID int32  `json:"shardGroupId"`
	Outage       bool   `json:"outage"`
}

// PreloadRestartPlan is the order in which the instances restart.
type PreloadRestartPlan struct {
	Direction string               `json:"direction"`
	Steps     []PreloadRestartStep `json:"steps"`
}

// ExtensionSwitchPlan is what turning an extension on or off would do now.
type ExtensionSwitchPlan struct {
	ExtensionName string              `json:"extensionName"`
	State         string              `json:"state"`
	Allowed       bool                `json:"allowed"`
	Version       *string             `json:"version,omitempty"`
	Checks        []PlanCheck         `json:"checks"`
	LocksApplied  []string            `json:"locksApplied"`
	Blockers      []SwitchBlocker     `json:"blockers"`
	RestartPlan   *PreloadRestartPlan `json:"restartPlan"`
}

// FeatureState is one feature of a database.
type FeatureState struct {
	Feature      string   `json:"feature"`
	State        string   `json:"state"`
	Known        bool     `json:"known"`
	InUseCount   *int     `json:"inUseCount"`
	InUseObjects []string `json:"inUseObjects"`
	LockedBy     *string  `json:"lockedBy"`
	LockReason   *string  `json:"lockReason"`
	Basis        string   `json:"basis"`
}

// DatabaseFeatureSet is the feature set of a database.
type DatabaseFeatureSet struct {
	DatabaseName   string          `json:"databaseName"`
	Source         string          `json:"source"`
	Features       []FeatureState  `json:"features"`
	Partial        bool            `json:"partial,omitempty"`
	MissingServers []MissingServer `json:"missingServers,omitempty"`
}

// PreloadServerState is the preload list of one server.
type PreloadServerState struct {
	ServerID       string   `json:"serverId"`
	Configured     []string `json:"configured"`
	Running        []string `json:"running"`
	PendingRestart bool     `json:"pendingRestart"`
	Differs        bool     `json:"differs"`
	// Instances are the instances of the server (contract 0.37.0): the ones that are behind first.
	Instances []PreloadInstanceState `json:"instances"`
}

// PreloadInstanceState is the preload list of one instance of a server (contract 0.37.0).
type PreloadInstanceState struct {
	InstanceID   int32  `json:"instanceId"`
	Role         string `json:"role"`
	ShardGroupID int32  `json:"shardGroupId"`
	State        string `json:"state"`
	// Configured is the list in the managed file of the instance (empty while it is being copied).
	Configured []string `json:"configured"`
	// Running is shared_preload_libraries as the instance runs it; null when it does not run or cannot be read.
	Running        []string `json:"running"`
	PendingRestart bool     `json:"pendingRestart"`
}

// PreloadLibraries is the cluster-wide preload list.
type PreloadLibraries struct {
	Fixed          []string             `json:"fixed"`
	Extra          []string             `json:"extra"`
	Effective      []string             `json:"effective"`
	Servers        []PreloadServerState `json:"servers"`
	Partial        bool                 `json:"partial,omitempty"`
	MissingServers []MissingServer      `json:"missingServers,omitempty"`
}

// PreloadPlan is the answer of planPreloadLibraries.
type PreloadPlan struct {
	Direction   string              `json:"direction"`
	Added       []string            `json:"added"`
	Removed     []string            `json:"removed"`
	Effective   []string            `json:"effective"`
	Allowed     bool                `json:"allowed"`
	Blockers    []SwitchBlocker     `json:"blockers"`
	RestartPlan *PreloadRestartPlan `json:"restartPlan"`
}

// PreloadUpdateRequest is the body of setPreloadLibraries.
type PreloadUpdateRequest struct {
	Libraries           []string `json:"libraries"`
	Restart             bool     `json:"restart"`
	AcknowledgeDowntime bool     `json:"acknowledgeDowntime"`
}

// PreloadCheckRequest is the body of checkPreloadLibraries.
type PreloadCheckRequest struct {
	Libraries []string `json:"libraries"`
}
