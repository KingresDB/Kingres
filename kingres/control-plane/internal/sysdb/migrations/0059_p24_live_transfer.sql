-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp 0059: the live transfer of a database, in and out (phase 24).
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.
--
-- Names are prefixed live_ (and transfer_connection) because kingres_cp.data_transfer of migration 0042 is the table of the staged
-- files of the file export and import and stays what it is. No secret is in any of these rows: a connection holds only the id and the
-- generation of its sealed file in the shared credential store (rule R4 of the design). The migration adds no exclusion trigger: the
-- refusals of other operations while a transfer record exists are rows of the shared exclusion matrix, added by their own migration.

-- The other server, as an administrator described it.
CREATE TABLE kingres_cp.transfer_connection (
    connection_id     bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name              text   NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9][a-z0-9_-]{0,62}$'),
    -- source: an incoming transfer reads it. target: an outgoing push writes to it.
    purpose           text   NOT NULL CHECK (purpose IN ('source', 'target')),
    -- Removed with its sealed secret when the transfer that uses it ends.
    single_use        boolean NOT NULL DEFAULT false,
    -- A name or an address; the egress rule checks it at every use.
    host              text   NOT NULL CHECK (host <> '' AND length(host) <= 253),
    port              int    NOT NULL CHECK (port BETWEEN 1 AND 65535),
    database_name     text   NOT NULL CHECK (database_name <> '' AND length(database_name) <= 63),
    user_name         text   NOT NULL CHECK (user_name <> '' AND length(user_name) <= 63),
    -- Every connection of this feature carries a password, so a mode that does not check who answers is not offered.
    sslmode           text   NOT NULL CHECK (sslmode IN ('verify-full', 'verify-ca')),
    -- The sha-256 of the root certificate that is pinned for it (the certificate itself is a sealed secret).
    ca_digest         text   CHECK (ca_digest IS NULL OR ca_digest ~ '^[0-9a-f]{64}$'),
    -- The id of the sealed file of the shared credential store, and its generation.
    secret_id         text,
    secret_generation bigint NOT NULL DEFAULT 0 CHECK (secret_generation >= 0),
    -- Which secrets the sealed file holds (the record never holds a secret, only whether one exists).
    has_password      boolean NOT NULL DEFAULT false,
    has_client_cert   boolean NOT NULL DEFAULT false,
    created_by        text   NOT NULL,
    created_by_oid    bigint NOT NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    last_test_at      timestamptz,
    -- A code of the contract, never a text of the other server.
    last_test_code    text,
    last_test_version int,
    -- The last time a transfer used it; an unused target login raises liveTransferUnusedLogin.
    last_used_at      timestamptz
);

CREATE TABLE kingres_cp.live_transfer (
    transfer_id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    direction            text   NOT NULL CHECK (direction IN ('in', 'out')),
    -- in: the final name of the new database. out: the database that is poured out.
    database_name        text   NOT NULL CHECK (database_name <> '' AND length(database_name) <= 63),
    state                text   NOT NULL CHECK (state IN ('draft', 'preflight', 'ready', 'preparing', 'copying', 'streaming', 'waiting_target',
                                                         'cutover', 'finishing', 'finished', 'paused', 'broken', 'expired', 'abandoning', 'abandoned', 'failed')),
    -- A code and a short sentence, never a text of the other server.
    state_detail         text,
    -- out only; 'pull' is refused (mode_not_available) until pull is built.
    mode                 text   CHECK (mode IN ('pull', 'push')),
    -- in: the source. out, push: the target. out, pull: null.
    connection_id        bigint REFERENCES kingres_cp.transfer_connection (connection_id),
    -- in: kingres_transfer_<id>, recorded before the database is made.
    private_name         text,
    -- Eight random hex characters, part of every name and marker that reaches another server, so two clusters that push to one target,
    -- or a restored system database whose identity restarted, never act on each other's objects.
    name_hex             text   NOT NULL CHECK (name_hex ~ '^[0-9a-f]{8}$'),
    -- The identity of this cluster, in the markers on the target.
    cluster_id           text   NOT NULL,
    -- The restore epoch at the start and at the last pass: a difference ends the transfer loudly.
    restore_epoch        bigint NOT NULL DEFAULT 0,
    -- out: the end of the transfer role's life.
    expires_at           timestamptz,
    -- out, push: the id of the secret of the kind transfer.role in the shared credential store that holds the password of the transfer role (never the password). The
    -- store refuses to delete a secret that a row names, so this column is cleared in the same step that deletes it.
    role_secret_id       text,
    -- The request: tables, distribution, acknowledgements, limits. No secret.
    options              jsonb  NOT NULL,
    preflight            jsonb,
    progress             jsonb,
    created_by           text   NOT NULL,
    created_by_oid       bigint NOT NULL,
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now(),
    cutover_requested_at timestamptz,
    finished_at          timestamptz,
    CONSTRAINT live_transfer_mode_only_out CHECK (mode IS NULL OR direction = 'out'),
    -- A push has its target; an ended transfer may have lost the name when its connection was deleted.
    CONSTRAINT live_transfer_push_has_connection CHECK (mode IS DISTINCT FROM 'push' OR connection_id IS NOT NULL OR state IN ('finished', 'abandoned', 'failed', 'expired'))
);
-- One active transfer per database name (rule R12).
CREATE UNIQUE INDEX live_transfer_one_active ON kingres_cp.live_transfer (database_name)
    WHERE state NOT IN ('finished', 'abandoned', 'failed', 'expired');
CREATE INDEX live_transfer_connection ON kingres_cp.live_transfer (connection_id);
CREATE INDEX live_transfer_state ON kingres_cp.live_transfer (state, updated_at);

CREATE TABLE kingres_cp.live_transfer_table (
    transfer_id  bigint NOT NULL REFERENCES kingres_cp.live_transfer ON DELETE CASCADE,
    schema_name  text   NOT NULL,
    table_name   text   NOT NULL,
    kind         text   NOT NULL CHECK (kind IN ('local', 'reference', 'distributed', 'schema')),
    -- in: the column, the colocation, the bucket count the administrator chose.
    distribution jsonb,
    state        text   NOT NULL CHECK (state IN ('pending', 'copying', 'copied', 'excluded', 'failed')),
    -- out, push: the table existed on the target, empty, and the administrator let the transfer fill it; it has no marker, so a confirmed
    -- restart empties it (never drops it) and an abandon never touches it.
    adopted      boolean NOT NULL DEFAULT false,
    -- in: the consistent point of the copy of the table.
    copy_lsn     pg_lsn,
    rows_copied  bigint NOT NULL DEFAULT 0 CHECK (rows_copied >= 0),
    rows_applied bigint NOT NULL DEFAULT 0 CHECK (rows_applied >= 0),
    last_code    text,
    PRIMARY KEY (transfer_id, schema_name, table_name)
);

-- Everything a transfer creates, written before it is created (rule R13).
CREATE TABLE kingres_cp.live_transfer_object (
    object_id   bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    transfer_id bigint NOT NULL REFERENCES kingres_cp.live_transfer ON DELETE CASCADE,
    side        text   NOT NULL CHECK (side IN ('source', 'cluster', 'target')),
    kind        text   NOT NULL CHECK (kind IN ('publication', 'slot', 'subscription', 'database', 'schema', 'table', 'sequence', 'type', 'domain', 'role', 'access_rule', 'setting')),
    name        text   NOT NULL,
    -- The shard group, for an object on a group (a role, a publication, a slot, a subscription): the same role and publication names are made on every group,
    -- so the group is part of the identity of the object.
    group_id    int,
    -- The instance (node id) of the group's primary at the time the object was made: the slots of an instance are what the WAL allowance of the device counts.
    node_id     int,
    -- A subscription on the target: its OID, read in the step that made it; it names the permanent tablesync slots
    -- (pg_<oid>_sync_<relid>_<system id>) that the abandon must find on every group.
    remote_oid  bigint,
    state       text   NOT NULL CHECK (state IN ('planned', 'created', 'dropped', 'left')),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX live_transfer_object_name ON kingres_cp.live_transfer_object (transfer_id, side, kind, name, COALESCE(group_id, -1));

-- out: one row per shard group of the database.
CREATE TABLE kingres_cp.live_transfer_group (
    transfer_id    bigint NOT NULL REFERENCES kingres_cp.live_transfer ON DELETE CASCADE,
    group_id       int    NOT NULL,
    slot_name      text   NOT NULL,
    publication    text   NOT NULL,
    -- The restore LSN of the cut.
    cut_lsn        pg_lsn,
    -- What the slot has confirmed at the last pass.
    confirmed_lsn  pg_lsn,
    retained_bytes bigint CHECK (retained_bytes IS NULL OR retained_bytes >= 0),
    last_seen_at   timestamptz,
    PRIMARY KEY (transfer_id, group_id)
);

-- out: the rules of pg_hba.conf of the transfer role, rendered by the instance manager.
CREATE TABLE kingres_cp.live_transfer_access (
    transfer_id bigint PRIMARY KEY REFERENCES kingres_cp.live_transfer ON DELETE CASCADE,
    role_name   text   NOT NULL CHECK (role_name ~ '^kingres_xfer_[0-9]+$'),
    -- [{type, database, address, method}], the shape of the network access rules.
    rules       jsonb  NOT NULL,
    revision    bigint NOT NULL
);

-- The revision of the transfer rules as a whole: one counter per cluster, like the revision of the network settings.
CREATE TABLE kingres_cp.live_transfer_access_revision (
    only_row boolean PRIMARY KEY DEFAULT true CHECK (only_row),
    revision bigint  NOT NULL DEFAULT 0 CHECK (revision >= 0)
);
INSERT INTO kingres_cp.live_transfer_access_revision DEFAULT VALUES;

-- The ids of secrets of the credential store that are about to be written for a connection or a transfer role and that no row names yet. An id is entered (and committed)
-- before the secret is written and leaves the table when the row names it and the write is done, or when the secret is removed again; a crash, a failed commit or a
-- failed removal leaves the id here, and the sweep of the keeper removes the secret when no row names it after the delay. No value is in it.
CREATE TABLE kingres_cp.live_transfer_secret_pending (
    secret_id  text PRIMARY KEY,
    kind       text NOT NULL CHECK (kind IN ('transfer.connection', 'transfer.role')),
    created_at timestamptz NOT NULL DEFAULT now()
);
