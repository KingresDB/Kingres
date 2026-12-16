// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// A request struct holds a required boolean or number as a plain value, so a body that leaves the member out reads as false or 0, and for these requests that is an answer
// that does something (an `enabled` that is required and left out switched the feature off, a `targetShardGroupId` that is left out named the map group). The members below
// are required by the contract and refused with 400 validation_failed, named, when the body does not carry them (or carries null). A path with a slash is a member of an
// object member; an object member that is left out has no required members to check.
//
// The members of the requests that bodyWith already guards (the retention, the network access, the upgrade settings) are not listed again.
var requiredScalars = map[string][]string{
	"configureApproximateAggregates": {"enabled"},
	"setCaEscrow":                    {"enabled"},
	"setWarmupDatabase":              {"enabled"},
	"updateLedgerNotarySettings":     {"enabled"},
	"createLedgerBundle":             {"includeAnchors"},
	"initCluster":                    {"memoryQuota/totalMegabytes", "features/sharding", "features/ledger"},
	"joinCluster":                    {"memoryQuota/totalMegabytes"},
	"updateThisServerSettings":       {"memoryQuota/totalMegabytes"},
	"moveSchema":                     {"targetShardGroupId"},
	"pauseAllWarming":                {"minutes"},
	"activateLdapBindSecret":         {"generation"},
}

// requiredScalarsExcused are the required booleans and numbers of the contract that are not in requiredScalars, each with the reason that leaving it out is harmless: the zero
// value is refused by the service in any case. TestEveryRequiredScalarIsGuardedOrExcused keeps this list and the contract together.
var requiredScalarsExcused = map[string]string{
	"enableBackup":             "acknowledgeReload: false is refused as an unconfirmed reload",
	"disableBackup":            "acknowledgeChainBreak: false is refused as an unconfirmed break",
	"setBackupRetention":       "guarded by bodyWith",
	"createTransferConnection": "port: 0 is not a port and is refused by the validation of the connection",
	"startLiveTransfer":        "connectionId: 0 names no connection",
	"previewIncomingTransfer":  "connectionId: 0 names no connection",
	"startIncomingTransfer":    "connectionId: 0 names no connection",
	"cloneDatabase":            "acknowledgeClosure false and expectedClosedSecondsMax 0 are refused against the plan",
	"createDatabaseSnapshot":   "acknowledgeClosure false and expectedClosedSecondsMax 0 are refused against the plan",
	"adoptWarmPolicy":          "expectedTableOid and expectedDatabaseOid: 0 never matches the table",
	"putWarmPolicy":            "the options that are absent keep the defaults of a new policy (warmup.ParsePolicyRequest); the spec gives each a default",
	"previewWarmPolicy":        "the options that are absent keep the defaults of a new policy (warmup.ParsePolicyRequest); the spec gives each a default",
	"applyMemoryAdvice":        "acknowledgeLowering: false is refused when the advice lowers",
	"stopAutoPrewarm":          "confirm: false is refused",
	"moveWalDirectory":         "acknowledgeDowntime: false is refused",
	"replaceNetworkAccess":     "guarded by bodyWith",
	"setLdapBindSecret":        "acknowledgeClearPassword: false is refused on a connection without TLS",
	"restartPendingInstances":  "acknowledgeDowntime: false is refused",
	"updateUpgradeSettings":    "guarded by bodyWith",
	"startUpgrade":             "confirmBackup: false is refused",
	"createDataUpload":         "sizeBytes: 0 is refused by the validation of the upload",
	"createUpgradeUpload":      "sizeBytes: 0 is refused by the validation of the upload",
	"createCdcSource":          "port: 0 is not a port and is refused by the validation of the source",
	"createCdcMirror":          "sourceId: 0 names no source",
}

// checkRequiredScalars refuses a body that leaves out one of the required booleans and numbers of its operation.
func checkRequiredScalars(r *http.Request, raw []byte) *problem.Problem {
	names := requiredScalars[stateOf(r).operation]
	if len(names) == 0 {
		return nil
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil {
		return nil // the decoder refuses what is not an object
	}
	var missing []string
	for _, path := range names {
		if !hasScalar(body, strings.Split(path, "/")) {
			missing = append(missing, path)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	errs := make([]problem.FieldError, len(missing))
	for i, p := range missing {
		errs[i] = problem.FieldError{Field: "/" + p, Message: "is required: a request that leaves it out does not mean its zero value", Code: "required"}
	}
	return problem.Validation("The request is missing members that it must have.", errs...)
}

// hasScalar says whether the member at the path is in the object and is not null. A nested object that is not there, or is not an object, has no required member to check
// (the contract makes the object itself required where it must be, and the decoder refuses the wrong type): true.
func hasScalar(body map[string]json.RawMessage, path []string) bool {
	for i, k := range path {
		v, ok := rawMember(body, k)
		if !ok {
			return i < len(path)-1
		}
		if i == len(path)-1 {
			return string(bytes.TrimSpace(v)) != "null"
		}
		var next map[string]json.RawMessage
		if json.Unmarshal(v, &next) != nil || next == nil {
			return true
		}
		body = next
	}
	return true
}

// rawMember finds a member the way encoding/json does: spelled exactly, else in another case.
func rawMember(m map[string]json.RawMessage, name string) (json.RawMessage, bool) {
	if v, ok := m[name]; ok {
		return v, true
	}
	for k, v := range m {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}
	return nil, false
}
