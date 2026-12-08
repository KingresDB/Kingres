// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"errors"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// logLiveRows logs the rows of the live transfer settings that are ignored, once for each change of the set: the settings are read for
// every request of the console, and a row that stays damaged must not fill the log. A row that is not a setting (a newer or an older
// version wrote it) is called unknown; the others are damaged. The messages name the setting and never its value.
func (s *Store) logLiveRows(problems []error) {
	var damaged, unknown []string
	for _, err := range problems {
		if errors.Is(err, livetransfer.ErrUnknownSetting) {
			unknown = append(unknown, err.Error())
		} else {
			damaged = append(damaged, err.Error())
		}
	}
	sort.Strings(damaged)
	sort.Strings(unknown)
	sig := strings.Join(damaged, "|") + "#" + strings.Join(unknown, "|")
	s.liveLogMu.Lock()
	same := sig == s.liveLogged
	s.liveLogged = sig
	s.liveLogMu.Unlock()
	if same {
		return
	}
	for _, m := range damaged {
		s.opts.Logger.Warn("a row of kingres_cp.cluster_setting is damaged and is ignored", "problem", m)
	}
	for _, m := range unknown {
		s.opts.Logger.Warn("a row of kingres_cp.cluster_setting is not a setting of the live transfer and is ignored", "problem", m)
	}
}
