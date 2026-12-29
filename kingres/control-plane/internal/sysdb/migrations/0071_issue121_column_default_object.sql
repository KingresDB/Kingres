-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp 0071: the cutover of a mirror records each column default that it sets on the target (issue 121), so that a cancel drops only its own and a repeat of the step
-- knows its own work. The name of such an object is the JSON array [schema, table, column, expression].
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.

ALTER TABLE kingres_cp.cdc_mirror_object
    DROP CONSTRAINT cdc_mirror_object_kind_check,
    ADD CONSTRAINT cdc_mirror_object_kind_check CHECK (kind IN ('publication', 'slot', 'role', 'schema', 'table', 'trigger', 'function', 'grant', 'progress_row', 'comment', 'identity', 'foreign_key', 'column_default'));
