// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradestore

import "encoding/json"

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }
