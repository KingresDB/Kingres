-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp 0063: the names a mirror takes at its source are unique to the cluster (ADR 0086, decision 8; design cdc-kubernetes.md, F15 and section 13).
-- Until 0.5.x the PostgreSQL slot and publication of a mirror were kingres_cdc_<mirrorId> and the replica id of a MySQL or MariaDB mirror was 4000000000 + mirrorId, numbers of one
-- cluster only, so two clusters that mirror one source could choose the same name or id. From this release a mirror made after this migration is named with the cluster id as well
-- (slot kingres_cdc_<8 hex of the cluster id>_<mirrorId>; a derived replica id). A mirror that exists now keeps its names (its slot and replica id exist at its source): the
-- boundary below is the first mirror id that takes the new names. A cluster that is new has the boundary 1.
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.

CREATE TABLE kingres_cp.cdc_naming (
    only_row               boolean PRIMARY KEY DEFAULT true CHECK (only_row),
    first_unique_mirror_id bigint  NOT NULL CHECK (first_unique_mirror_id >= 1)
);
INSERT INTO kingres_cp.cdc_naming (only_row, first_unique_mirror_id)
SELECT true, COALESCE(max(mirror_id), 0) + 1 FROM kingres_cp.cdc_mirror;
