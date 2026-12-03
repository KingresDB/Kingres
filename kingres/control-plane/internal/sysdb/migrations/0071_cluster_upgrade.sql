-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp 71 (placeholder number of phase 19; renumbered when merged): the upgrade of a cluster from the console (contract 0.39.0, design cluster-upgrade-phase19.md).
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.
--
-- Five things: the durable state of the cluster (none or mixed) that the exclusion reads, the settings of the check for a newer release, the releases that were found or
-- uploaded, the release keys that the control plane knows (their state on each server is the helper's), and the exclusion itself.

CREATE TABLE kingres_cp.cluster_upgrade_state (
    singleton   boolean     PRIMARY KEY DEFAULT true CHECK (singleton),
    state       text        NOT NULL DEFAULT 'none' CHECK (state IN ('none', 'mixed')),
    target      text        CHECK (target ~ '^[0-9]+\.[0-9]+\.[0-9]+$'),
    started_at  timestamptz,
    pause_requested boolean   NOT NULL DEFAULT false,
    -- the run whose start was written to the audit log (once per run, kept in the state so that a leader that restarts or changes does not write it again)
    start_audited_task bigint,
    updated_at  timestamptz NOT NULL DEFAULT now(),
    CHECK ((state = 'mixed') = (target IS NOT NULL AND started_at IS NOT NULL))
);
INSERT INTO kingres_cp.cluster_upgrade_state DEFAULT VALUES;

-- The pre-upgrade routing settings, recorded once and outside the task: first writer wins, each value tagged as set by the upgrade (design section 9, step 4).
CREATE TABLE kingres_cp.upgrade_routing_record (
    name        text        PRIMARY KEY,
    old_value   text        NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE kingres_cp.upgrade_setting (
    singleton              boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    check_enabled          boolean NOT NULL DEFAULT false,
    check_interval_seconds integer NOT NULL DEFAULT 86400 CHECK (check_interval_seconds BETWEEN 3600 AND 2592000),
    fetch_enabled          boolean NOT NULL DEFAULT false,
    checked_at             timestamptz,
    etag                   text
);
INSERT INTO kingres_cp.upgrade_setting DEFAULT VALUES;

CREATE TABLE kingres_cp.upgrade_release (
    version      text        PRIMARY KEY CHECK (version ~ '^[0-9]+\.[0-9]+\.[0-9]+$'),
    source       text        NOT NULL CHECK (source IN ('github', 'upload')),
    published_at timestamptz,
    notes        text        NOT NULL DEFAULT '' CHECK (length(notes) <= 65536),
    stored       boolean     NOT NULL DEFAULT false,
    verified     boolean     NOT NULL DEFAULT false,
    signed_by    text,
    found_at     timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE kingres_cp.upgrade_key (
    fingerprint text        PRIMARY KEY CHECK (fingerprint ~ '^[0-9a-f]{64}$'),
    key_string  text        NOT NULL CHECK (length(key_string) <= 512),
    endorsed    boolean     NOT NULL DEFAULT false,
    state       text        NOT NULL CHECK (state IN ('pending', 'trusted', 'retired')),
    added_at    timestamptz NOT NULL DEFAULT now(),
    added_by    text        NOT NULL
);

-- The exclusion by the state of the cluster, not by the state of the task (design H3): while the state is mixed, a task of a kind that changes the layout, the
-- tables, the extensions, the configuration that needs a restart or the membership by an addition is refused, whether the run is running, paused, failed or cancelled.
--
--   KX010: a task of one of the kinds below is refused while the state is mixed.
--   KX011: a task cluster.upgrade is refused while the state is mixed and its input names another version than the target (a run for the same target is the way to finish
--          an upgrade: a run is idempotent by target version). One run at a time is task_one_active_per_subject.
--
-- server.add is refused outright while the state is mixed: the design lets a server be added once it runs the target, which is a check the database cannot make, so the
-- administrator adds a replacement after the state is cleared. database.create is refused too: it would make the extensions of the new database at the version of the servers
-- that have not been upgraded yet.
-- Allowed while the state is mixed (the allow-list of the design): server.failover (automatic and the operator's), replication.restorePreferredPrimaries,
-- server.remove and server.leave, config.apply, the read-only ledger tasks, the certificates, the standby reconcile, instance start, stop and restart, and the
-- upgrade tasks themselves. Whether a server that is removed or leaves is one that is not at the target version is a check of the control plane.
CREATE FUNCTION kingres_cp.task_exclusion_upgrade() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    st  text;
    tgt text;
BEGIN
    IF NEW.state NOT IN ('pending', 'running', 'paused') THEN
        RETURN NEW;
    END IF;
    IF TG_OP = 'UPDATE' AND NOT (OLD.state = 'paused' AND NEW.state IN ('pending', 'running')) THEN
        RETURN NEW;
    END IF;
    IF NEW.kind = 'cluster.upgrade' THEN
        PERFORM kingres_cp.lock_operations();
        SELECT state, target INTO st, tgt FROM kingres_cp.cluster_upgrade_state;
        IF st = 'mixed' AND COALESCE(NEW.input ->> 'version', '') <> tgt THEN
            RAISE EXCEPTION 'an upgrade to % cannot start while the cluster is mixed after an upgrade to %', NEW.input ->> 'version', tgt
                USING ERRCODE = 'KX011', DETAIL = tgt;
        END IF;
    ELSIF NEW.kind IN ('rebalance', 'bucket.split', 'schema.distribute', 'schema.move', 'schema.undistribute', 'table.distribute', 'table.undistribute',
                       'table.alter', 'table.partition', 'table.setStorage', 'partition.maintain', 'database.approximateAggregates', 'table.export', 'table.import',
                       'database.export', 'database.import', 'database.create', 'server.add', 'config.restart', 'preload.update', 'preload.check', 'extension.install',
                       'extension.update', 'extension.remove', 'ledger.upgrade') THEN
        PERFORM kingres_cp.lock_operations();
        SELECT state, target INTO st, tgt FROM kingres_cp.cluster_upgrade_state;
        IF st = 'mixed' THEN
            RAISE EXCEPTION 'a task of kind % cannot start while the cluster is mixed after an upgrade to %', NEW.kind, tgt
                USING ERRCODE = 'KX010', DETAIL = tgt;
        END IF;
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER task_exclusion_upgrade BEFORE INSERT OR UPDATE OF state ON kingres_cp.task
    FOR EACH ROW EXECUTE FUNCTION kingres_cp.task_exclusion_upgrade();
