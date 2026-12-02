-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026 RooyeKhat Media Co
-- kingres_cp 981 (a placeholder next to 980: the file and the number are renamed to the next free migration when the ledger line lands): the notary of the ledger (design phase8-multinode-ledger.md 5.2 and 26; increment L-8).
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.
--
-- The submitter on the manager leader sends the signed aggregate checkpoints to the notary (kingres-notary) and keeps the newest registration proof it
-- got for each aggregate log. The publication serves the proof as the file notary-proof.json below the prefix of the log and a bundle carries it beside
-- the checkpoint. The proof is data of the notary; nothing here is trusted by the verifier, which checks the proof against its pinned validator set.

-- Whether the leader submits at all. Off by default: a cluster without a notary does nothing and shows nothing.
ALTER TABLE kingres_cp.ledger_cluster
    ADD COLUMN notary_enabled boolean NOT NULL DEFAULT false;

-- The newest registration proof of each aggregate log, as the notary returned it (JSON, kingres-notary-proof/v1). A log id that no longer exists
-- leaves a row that is never served (the checkpoint it belongs to is gone), and the next proof of a log replaces its row.
CREATE TABLE kingres_cp.ledger_notary_proof (
    log_id    bigint      NOT NULL PRIMARY KEY,
    size      bigint      NOT NULL CHECK (size >= 0),
    height    bigint      NOT NULL CHECK (height >= 0),
    proof     bytea       NOT NULL CHECK (length(proof) BETWEEN 2 AND 1048576),
    stored_at timestamptz NOT NULL DEFAULT now()
);
