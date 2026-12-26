-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp 0066: external observations of a recovery drill (issue 118, ADR 0089). What only a client can know (first read, first write, last confirmed
-- transaction, data and application checks) is written here by an operator; rows are only added, never changed.
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.

CREATE TABLE kingres_cp.recovery_observation (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    subject_type text        NOT NULL CHECK (subject_type IN ('failoverReport', 'restore')),
    subject_id   text        NOT NULL CHECK (subject_id ~ '^[1-9][0-9]{0,17}$'),
    group_id     integer,
    kind         text        NOT NULL CHECK (kind IN ('clientRead', 'clientWrite', 'dataCheck', 'applicationCheck', 'lastConfirmedTransaction')),
    name         text        NOT NULL DEFAULT '' CHECK (length(name) <= 100),
    result       text        CHECK (result IN ('pass', 'fail')),
    observed_at  timestamptz NOT NULL,
    detail       text        NOT NULL DEFAULT '' CHECK (length(detail) <= 500),
    recorded_by  text        NOT NULL DEFAULT '',
    recorded_at  timestamptz NOT NULL DEFAULT now(),
    CHECK ((kind = 'lastConfirmedTransaction') = (result IS NULL)),
    -- a read or write of a failover is tied to a group (an observation never counts for groups it did not name)
    CHECK (kind NOT IN ('clientRead', 'clientWrite') OR subject_type = 'restore' OR group_id IS NOT NULL)
);

CREATE INDEX recovery_observation_subject ON kingres_cp.recovery_observation (subject_type, subject_id, observed_at);

CREATE FUNCTION kingres_cp.recovery_observation_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'recovery observations are only added, never changed or removed';
END
$$;
CREATE TRIGGER recovery_observation_immutable BEFORE UPDATE OR DELETE ON kingres_cp.recovery_observation
    FOR EACH ROW EXECUTE FUNCTION kingres_cp.recovery_observation_append_only();
CREATE TRIGGER recovery_observation_no_truncate BEFORE TRUNCATE ON kingres_cp.recovery_observation
    FOR EACH STATEMENT EXECUTE FUNCTION kingres_cp.recovery_observation_append_only();
