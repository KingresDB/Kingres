// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The source of a backup (design 10.1). A full backup is taken from a ready standby of the group when the setting backup.source says so and there is one, so that the primary's
// I/O is not touched; an incremental backup is always taken from the primary, because the WAL summaries live there only (9.1a), whatever the setting says: a cluster that
// takes its full backups from standbys still takes its incremental ones from the primaries, and the console says so. A group whose standbys are all gone gets its full backup from
// the primary under standbyPreferred, and no backup under standbyOnly.
const (
	sourcePrimary = "primary"
	sourceStandby = "standby"
)

// chooseSources lists the sources to try for a group, in order, as (server, role) pairs.
type sourceChoice struct{ server, role string }

func (t *Tasks) chooseSources(ctx context.Context, group int, kind, setting string, primaries map[int]string) ([]sourceChoice, string, error) {
	primary, havePrimary := primaries[group]
	if kind != string(engine.Full) || setting == settings.SourcePrimaryOnly {
		if !havePrimary {
			return nil, "no_primary", fmt.Errorf("group %d has no active primary", group)
		}
		return []sourceChoice{{primary, sourcePrimary}}, "", nil
	}
	// a full backup, standbyPreferred or standbyOnly
	var standbys []string
	if st, ok := t.Peers.(StandbyTopology); ok {
		all, err := st.Standbys(ctx)
		if err != nil {
			return nil, "", fmt.Errorf("reading where the standbys run: %w", err)
		}
		standbys = all[group]
	}
	var out []sourceChoice
	for _, s := range standbys {
		out = append(out, sourceChoice{s, sourceStandby})
	}
	if setting == settings.SourceStandbyOnly {
		if len(out) == 0 {
			return nil, "no_standby", fmt.Errorf("group %d has no ready standby, and backup.source is standbyOnly (a standby is created in the console; the primary is never used for a full backup under this setting)", group)
		}
		return out, "", nil
	}
	if havePrimary {
		out = append(out, sourceChoice{primary, sourcePrimary})
	}
	if len(out) == 0 {
		return nil, "no_primary", fmt.Errorf("group %d has no active primary", group)
	}
	return out, "", nil
}

// fellBack says whether a failed attempt on a standby is one that the primary can still serve: the standby was not there any more, was promoted, or could not be asked. A backup
// that failed for its own reasons (the end segment never came, the repository) is not retried on the primary: it would fail the same way, and it would load the primary for nothing.
func fellBack(out groupOutcome) bool {
	if out.err == nil || out.source != sourceStandby {
		return false
	}
	if out.code == "no_standby_here" || out.code == engine.CodeInstanceRoleChanged {
		return true
	}
	return strings.Contains(out.err.Error(), "no_standby_here") || errors.Is(out.err, ErrNoStandbyHere)
}

// runGroup takes the backup of one group from the source that the setting and the kind allow, and follows it to its end.
func (t *Tasks) runGroup(ctx context.Context, env *task.Env, spec RepoSpec, in RunInput, group int, kind string, opts RunOptions, setting string) groupOutcome {
	primaries, err := t.Peers.Primaries(ctx)
	if err != nil {
		return groupOutcome{err: fmt.Errorf("reading where the primaries run: %w", err)}
	}
	choices, code, err := t.chooseSources(ctx, group, kind, setting, primaries)
	if err != nil {
		return groupOutcome{code: code, err: err}
	}
	var last groupOutcome
	for i, c := range choices {
		key := fmt.Sprintf("t%d-g%d", env.Task.ID, group)
		if c.role == sourceStandby {
			key += "-" + c.server
		}
		out := t.runOn(ctx, env, spec, group, kind, opts, c.server, c.role, primaries[group], key)
		if ctx.Err() != nil || out.err == nil {
			if i > 0 && out.err == nil {
				out.note = "taken from the primary: " + last.err.Error()
			}
			return out
		}
		last = out
		if !fellBack(out) {
			return out
		}
	}
	return last
}
