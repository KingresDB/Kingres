-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- W3 (design 8.2): W2a with a share :p of transactions whose account belongs to a branch of another group than the branch and the teller.
-- bid_pick(n, bid, grp) lists the branches by position n with their group; the same table and the same extra read on every system (a plain table on S1
-- and S2, with grp = bid mod 3). A transaction draws its home branch (bid, group hg); if the draw is under :p percent, the account's branch (rbid) is a branch
-- of another group, else rbid = bid. The two reads cost the same for p = 0 and p = 100, so the report subtracts the p = 0 figure.
\set bid random(1, :scale)
\set pick random(1, 100)
\set rn random(1, :scale)
\set tid (:bid - 1) * 10 + random(1, 10)
\set delta random(-5000, 5000)
SELECT grp AS hg FROM bid_pick WHERE bid = :bid \gset
SELECT CASE WHEN :pick <= :p THEN (SELECT bid FROM bid_pick WHERE grp <> :hg ORDER BY (bid * 7919 + :rn) % 1000003 LIMIT 1) ELSE :bid END AS rbid \gset
\set aid (:rbid - 1) * 100000 + random(1, 100000)
BEGIN;
UPDATE pgbench_accounts SET abalance = abalance + :delta WHERE aid = :aid AND bid = :rbid;
SELECT abalance FROM pgbench_accounts WHERE aid = :aid AND bid = :rbid;
UPDATE pgbench_tellers SET tbalance = tbalance + :delta WHERE tid = :tid AND bid = :bid;
UPDATE pgbench_branches SET bbalance = bbalance + :delta WHERE bid = :bid;
INSERT INTO pgbench_history (tid, bid, aid, delta, mtime) VALUES (:tid, :bid, :aid, :delta, CURRENT_TIMESTAMP);
END;
