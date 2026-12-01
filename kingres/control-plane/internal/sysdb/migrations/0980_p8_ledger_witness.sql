-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026 RooyeKhat Media Co
-- kingres_cp 980 (a placeholder: the file and the number are renamed to the next free migration when the ledger line lands): witnesses of the ledger (design phase8-multinode-ledger.md 3.3 and 5.1, ADR 0033; increment L-3).
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.
--
-- A witness is an independent service (kingres-witness, C2SP tlog-witness) that follows the aggregate log, checks that each new checkpoint extends
-- the one it holds, and cosigns it. The manager leader asks every enabled witness for a cosignature after each checkpoint, stores the cosignatures
-- here and serves them as extra signature lines of the checkpoint. The checkpoint in ledger_checkpoint is never changed: its note stays exactly as
-- it was signed (anchors, state files and a re-signing at a key rotation work on those bytes).

-- The witnesses the operator listed. Nothing secret is here: the key is the public verifier key of the witness.
CREATE TABLE kingres_cp.ledger_witness (
    id                          bigserial   PRIMARY KEY,
    -- a label for people, unique; the name that the signature lines carry is the one inside the verifier key
    name                        text        NOT NULL UNIQUE CHECK (length(name) BETWEEN 1 AND 63),
    submission_url              text        NOT NULL CHECK (length(submission_url) BETWEEN 8 AND 512),
    monitor_url                 text        CHECK (monitor_url IS NULL OR length(monitor_url) BETWEEN 8 AND 512),
    -- <cosigner name>+<hex key id>+<base64 of 0x04 and the Ed25519 key>
    vkey                        text        NOT NULL UNIQUE CHECK (length(vkey) BETWEEN 20 AND 600),
    operator                    text        NOT NULL DEFAULT '' CHECK (length(operator) <= 200),
    -- the operator's statement that the witness is run by a party other than the operator of the log (design 18); the verifier takes the
    -- auditor's statement, not this one
    independent_of_log_operator boolean     NOT NULL DEFAULT false,
    enabled                     boolean     NOT NULL DEFAULT false,
    enabled_since               timestamptz,
    -- raised at every change, so that a pass that read an older row writes nothing for it
    revision                    bigint      NOT NULL DEFAULT 1,
    created_by                  text        NOT NULL,
    created_at                  timestamptz NOT NULL DEFAULT now(),
    updated_at                  timestamptz NOT NULL DEFAULT now()
);

-- The cosignatures: the newest one of a witness for a size of a log. A later cosignature of the same size (a refresh) replaces it when its time is newer.
CREATE TABLE kingres_cp.ledger_cosignature (
    witness_id    bigint      NOT NULL REFERENCES kingres_cp.ledger_witness (id) ON DELETE CASCADE,
    log_id        bigint      NOT NULL,
    size          bigint      NOT NULL CHECK (size >= 0),
    cosigner_name text        NOT NULL,
    key_id        bigint      NOT NULL CHECK (key_id BETWEEN 0 AND 4294967295),
    -- the POSIX time inside the cosignature (it is signed), seconds
    cosigned_at   bigint      NOT NULL CHECK (cosigned_at >= 0),
    sig           bytea       NOT NULL CHECK (length(sig) = 64),
    stored_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (witness_id, log_id, size)
);
CREATE INDEX ledger_cosignature_log ON kingres_cp.ledger_cosignature (log_id, size DESC);

-- What the leader knows of each witness for each log: the size it last cosigned, when it last tried, why it failed, and whether it refused.
CREATE TABLE kingres_cp.ledger_witness_state (
    witness_id      bigint      NOT NULL REFERENCES kingres_cp.ledger_witness (id) ON DELETE CASCADE,
    log_id          bigint      NOT NULL,
    cosigned_size   bigint      NOT NULL DEFAULT 0 CHECK (cosigned_size >= 0),
    cosigned_at     bigint      NOT NULL DEFAULT 0 CHECK (cosigned_at >= 0),
    last_attempt_at timestamptz,
    last_error      text        NOT NULL DEFAULT '',
    -- the witness looked at the request and said the checkpoint is not an extension of what it holds (a fork or a rollback)
    refused         boolean     NOT NULL DEFAULT false,
    refusal         text        NOT NULL DEFAULT '',
    evidence        text        NOT NULL DEFAULT '' CHECK (evidence IN ('', 'fork', 'rollback')),
    PRIMARY KEY (witness_id, log_id)
);

-- The settings of the policy the operator publishes for auditors and that the alerts judge by. A threshold of 0 means no policy: the witnesses are
-- still asked, and no alert about the threshold is raised.
ALTER TABLE kingres_cp.ledger_cluster
    ADD COLUMN witness_threshold         integer NOT NULL DEFAULT 0 CHECK (witness_threshold BETWEEN 0 AND 28),
    ADD COLUMN witness_max_age_seconds   integer NOT NULL DEFAULT 86400 CHECK (witness_max_age_seconds BETWEEN 60 AND 31622400),
    ADD COLUMN witness_max_skew_seconds  integer NOT NULL DEFAULT 300 CHECK (witness_max_skew_seconds BETWEEN 1 AND 86400),
    ADD COLUMN witness_assumed_colluding integer NOT NULL DEFAULT 0 CHECK (witness_assumed_colluding BETWEEN 0 AND 28);
