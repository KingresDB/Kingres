-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
--
-- Spike of phase 8 (P8-S): the snapshot swap in ExecutorStart_hook, a report that is
-- computed inside a snapshot, and the lookup of a transaction by xid with the latest
-- snapshot. Research only.

\echo Use "CREATE EXTENSION av_spike" to load this file. \quit

-- Keep a copy of the latest snapshot, registered with the transaction's resource owner.
CREATE FUNCTION av_capture() RETURNS text
	AS 'MODULE_PATHNAME', 'av_capture' LANGUAGE C VOLATILE;

-- Forget the candidate (a second use of the same snapshot is an error).
CREATE FUNCTION av_release() RETURNS void
	AS 'MODULE_PATHNAME', 'av_release' LANGUAGE C VOLATILE;

-- How many statements the hook swapped in this session.
CREATE FUNCTION av_swaps() RETURNS bigint
	AS 'MODULE_PATHNAME', 'av_swaps' LANGUAGE C VOLATILE;

-- Run a query read-only through SPI with the candidate pushed as the active snapshot
-- (the local group's report). Returns the single text value of the query.
CREATE FUNCTION av_local_query(sql text) RETURNS text
	AS 'MODULE_PATHNAME', 'av_local_query' LANGUAGE C VOLATILE;

-- Look up the member row of a transaction by xid with GetLatestSnapshot() (the "gap" case).
CREATE FUNCTION av_latest_lookup(x xid8) RETURNS text
	AS 'MODULE_PATHNAME', 'av_latest_lookup' LANGUAGE C VOLATILE;

-- The member table of the spike: what dtx_member would hold.
CREATE TABLE av_member (
	dtx_id text PRIMARY KEY,
	xid    xid8 NOT NULL
);
CREATE INDEX av_member_xid ON av_member (xid);

-- The report of the spike, computed inside the caller's snapshot: the snapshot itself,
-- the rows visible, the xids in xip, and the prepared transactions that are INVISIBLE in the
-- snapshot (xip is not enough: an xid at or above the snapshot xmax is invisible and is not in
-- xip; found by the spike). Prepared ones are mapped by
-- the gid prefix, no row needed. (The epoch is taken as 0 here; the product converts the xid.)
CREATE FUNCTION av_report()
RETURNS TABLE (snap text, members text, xip xid8[], prepared text)
LANGUAGE sql STABLE AS $$
	SELECT pg_current_snapshot()::text,
	       (SELECT coalesce(string_agg(dtx_id, ',' ORDER BY dtx_id), '') FROM av_member),
	       ARRAY(SELECT pg_snapshot_xip(pg_current_snapshot())),
	       (SELECT coalesce(string_agg(split_part(p.gid, '_t', 1), ',' ORDER BY p.gid), '')
	          FROM pg_prepared_xacts p
	         WHERE NOT pg_visible_in_snapshot(p.transaction::text::xid8, pg_current_snapshot()))
$$;
