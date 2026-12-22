-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp 0065: redundancy episodes of the shard groups (issue 118, ADR 0089). An episode is the time during which fewer standbys streamed than were
-- requested; the leader's standby check opens and closes it, so its resolution is the check interval.
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.

CREATE TABLE kingres_cp.redundancy_episode (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    group_id       integer     NOT NULL,
    started_at     timestamptz NOT NULL,
    ended_at       timestamptz,
    requested      integer     NOT NULL CHECK (requested > 0),
    min_streaming  integer     NOT NULL CHECK (min_streaming >= 0),
    last_streaming integer     NOT NULL CHECK (last_streaming >= 0),
    last_seen_at   timestamptz NOT NULL,
    -- why it ended: whole (the standbys streamed again), notRequested (no standby is requested any more) or groupGone (the group left the cluster)
    end_reason     text CHECK (end_reason IN ('whole', 'notRequested', 'groupGone')),
    -- true when the first check that saw the group whole came after a gap (a leader change): the end is an upper bound
    end_uncertain  boolean NOT NULL DEFAULT false,
    CHECK (ended_at IS NULL OR ended_at >= started_at)
);

-- at most one open episode per group
CREATE UNIQUE INDEX redundancy_episode_open ON kingres_cp.redundancy_episode (group_id) WHERE ended_at IS NULL;
CREATE INDEX redundancy_episode_started ON kingres_cp.redundancy_episode (group_id, started_at DESC);
