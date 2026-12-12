-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp 0060: the reject rule of an incoming live transfer (phase 24). Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.
--
-- (The number is provisional: it is taken at the merge.) The table of the transfer role's rules (live_transfer_access of 0059) names kingres_xfer_<id> by a check
-- and belongs to the outgoing direction; an incoming transfer needs the opposite rule, for the role of the person who asked for it: that role is refused every login
-- to the private database of the transfer, so only the router's node sessions write into it. One row per incoming transfer; the revision counter is the same one
-- (live_transfer_access_revision). No secret is in the row.
CREATE TABLE kingres_cp.live_transfer_reject (
    transfer_id   bigint PRIMARY KEY REFERENCES kingres_cp.live_transfer ON DELETE CASCADE,
    role_name     text   NOT NULL CHECK (role_name <> '' AND length(role_name) <= 63),
    database_name text   NOT NULL CHECK (database_name <> '' AND length(database_name) <= 63),
    revision      bigint NOT NULL CHECK (revision >= 0)
);
