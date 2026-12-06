-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026 RooyeKhat Media Co
-- kingres_cp 0097 (PLACEHOLDER number, taken at merge): the records of the shared credential store (0.4.0, ADR 0067, design credential-store-040.md section 4).
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.
--
-- One row per secret that KingresDB keeps for another system. The row holds ids, the kind, the owner that references the secret, the generations, the digest of the
-- binding and RANDOM version tokens. It never holds a value, a sealed value, or any number derived from a value (no fingerprint, no hash of a secret): a restored
-- or copied system database cannot disclose a secret and cannot make one valid. The files are in the store of each server (internal/secretstore).

CREATE TABLE kingres_cp.secret_ref (
    secret_id            text PRIMARY KEY CHECK (secret_id ~ '^[A-Za-z0-9_-]{1,64}$'),
    kind                 text NOT NULL CHECK (kind IN ('ldap.bind', 'backup.s3', 'backup.repokey', 'transfer.connection', 'transfer.role')),
    owner_kind           text NOT NULL DEFAULT '',
    owner_id             text NOT NULL DEFAULT '',
    audience             text NOT NULL CHECK (audience IN ('all', 'mapgroup')),
    active_generation    bigint NOT NULL DEFAULT 0 CHECK (active_generation >= 0),
    staged_generation    bigint NOT NULL DEFAULT 0 CHECK (staged_generation >= 0),
    max_generation       bigint NOT NULL DEFAULT 0 CHECK (max_generation >= 0),
    binding_digest       text NOT NULL CHECK (binding_digest ~ '^[0-9a-f]{64}$'),        -- SHA-256 of the canonical binding: where the secret may be sent, not a secret
    version_token        text NOT NULL DEFAULT '' CHECK (version_token ~ '^[0-9a-f]{0,64}$'),         -- random, made at each write, never derived from a value
    staged_version_token text NOT NULL DEFAULT '' CHECK (staged_version_token ~ '^[0-9a-f]{0,64}$'),
    updated_at           timestamptz NOT NULL DEFAULT now(),
    updated_by           text NOT NULL DEFAULT '',
    last_used_at         timestamptz,
    version              bigint NOT NULL DEFAULT 1 CHECK (version >= 1),                                -- optimistic check: a write names the version it read (a second leader cannot overwrite the first)
    deleted              boolean NOT NULL DEFAULT false,
    tombstone_generation bigint NOT NULL DEFAULT 0 CHECK (tombstone_generation >= 0),
    CHECK (active_generation <= max_generation AND staged_generation <= max_generation),
    CHECK (NOT deleted OR (active_generation = 0 AND staged_generation = 0 AND tombstone_generation > 0 AND tombstone_generation <= max_generation))
);

CREATE INDEX secret_ref_owner ON kingres_cp.secret_ref (owner_kind, owner_id);
