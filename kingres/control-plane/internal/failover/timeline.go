// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

// StandbyTimelineSQL is an expression for the timeline a standby is on (bigint). No single source is enough. The row of the walreceiver is gone as soon as the
// primary is, which is when a failover asks. The control file keeps the timeline of the last restartpoint, so for minutes (checkpoint_timeout) after a standby
// followed its primary to a new timeline it still says the old one, and the standby that holds the most would be ruled out as one of an older timeline. The WAL
// file that holds the last position received or replayed has the timeline in its name: the walreceiver writes each file under the timeline it streams. The
// largest is the answer, because each of them can be late and none is early.
const StandbyTimelineSQL = `greatest(
	(SELECT received_tli::bigint FROM pg_catalog.pg_stat_wal_receiver LIMIT 1),
	(SELECT timeline_id::bigint FROM pg_catalog.pg_control_checkpoint()),
	(SELECT min_recovery_end_timeline::bigint FROM pg_catalog.pg_control_recovery()),
	(SELECT max(('x' || substr(w.name, 1, 8))::bit(32)::bigint)
		FROM (SELECT greatest(pg_catalog.pg_last_wal_receive_lsn(), pg_catalog.pg_last_wal_replay_lsn()) - '0/0'::pg_catalog.pg_lsn - 1 AS at,
			(SELECT setting::numeric FROM pg_catalog.pg_settings WHERE name = 'wal_segment_size') AS size) AS p,
			pg_catalog.pg_ls_waldir() AS w
		WHERE substr(w.name, 9) = upper(lpad(to_hex(div(p.at, 4294967296)::bigint), 8, '0') || lpad(to_hex(div(mod(p.at, 4294967296), p.size)::bigint), 8, '0'))))`
