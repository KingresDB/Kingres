-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp 0063: the names a mirror takes at its source are unique to the cluster and are stored with the mirror (ADR 0086, decision 8; design cdc-kubernetes.md, F15 and section 13).
-- Until 0.5.x the PostgreSQL slot and publication of a mirror were kingres_cdc_<mirrorId> and the replica id of a MySQL or MariaDB mirror was 4000000000 + mirrorId, numbers of one
-- cluster only, so two clusters that mirror one source could choose the same name or id. From this release a mirror is given its names when it is created and they are stored in
-- its row: name_tag (the first 8 hex digits of the cluster id; the slot is kingres_cdc_<name_tag>_<mirrorId>) and replica_id (derived from the cluster id and the mirror id).
-- NULL means the old names, which is what every mirror that exists now keeps (its slot and replica id exist at its source). A later change of the cluster id (a restore or a clone)
-- does not change the names of a mirror.
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.

ALTER TABLE kingres_cp.cdc_mirror
    ADD COLUMN name_tag   text   CHECK (name_tag ~ '^[0-9a-f]{8}$'),
    ADD COLUMN replica_id bigint CHECK (replica_id BETWEEN 4000100000 AND 4294967295);
