<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Moving a PostgreSQL database to KingresDB

This page is for a team that has a running PostgreSQL database (a `pg_dump -Fc` file, or a server to dump from) and wants it in a KingresDB cluster. It was written after a report (issue 60) from a team that moved a PostgreSQL 16 database with 171 migrations, immutability triggers and roles. It says what differs, in which order to work, and which statements do not work and why.

**What the project has tested and what it has not.** The control-plane operations named here (create a database with a locale and an owner, the extension API, the policies) are covered by the tests of the control plane. The order of the `pg_dump` and `pg_restore` steps follows the documented behaviour of PostgreSQL; the project has not run a migration of a large database end to end, so test the whole procedure on a copy first and compare the results (the last section).

## What is different in KingresDB

- **No role is a superuser.** The only superuser is the service role of `kingresd`, which people do not sign in with. Everything that needs a superuser in a PostgreSQL migration needs another way: `pg_restore --disable-triggers`, `CREATE EXTENSION` of an extension that is not trusted, `ALTER ... OWNER` to a role you cannot `SET ROLE` to, and the `SUPERUSER`, `BYPASSRLS` and `REPLICATION` attributes in a dump of roles. A `kingres_admin` makes roles in the console or with `CREATE ROLE`.
- **The settings of a database that the control plane keeps are made when the database is made.** The ledger mode, sharding and the bucket count are chosen in `POST /api/v1/databases`. A database that was made with SQL `CREATE DATABASE` (as `pg_restore --create` does) is not known to the control plane: its approximate-aggregates and ledger settings cannot be changed afterwards (409 "This database was not created by the control plane" and "The ledger is not enabled on this database"). Adopting an existing database into the control plane is not available in 0.3.x. From release 0.4.0 the operation `adoptDatabase` (`kingres-cli database adopt`; the read-only preflight is `getDatabaseAdoption`, and `listUnmanagedDatabases` lists the candidates) registers a database that SQL made, so you can also restore with `pg_restore --create` and adopt the result (operator guide, "Adopting a database that SQL made"). In 0.3.x make the database through the control plane first, and restore into it.
- **The extensions of KingresDB are installed by the operation that needs them**, not by `CREATE EXTENSION`: `kingres_ledger` by `ledger.mode` of the database, `kingres_sketch` by the approximate-aggregates operation, `kingres_columnar` by the storage operations, and `kingres_timepart` by the first `PUT .../partition-policy`. Because of this `POST /databases/{db}/extensions` answers `extension_not_listed` for `kingres_timepart`: it is not an entry of the extension list, it is not missing. Third-party extensions (pgvector, pgaudit) are installed through that API ([operator-guide.md](operator-guide.md), section 15), not by `CREATE EXTENSION`.
- **The text sort order depends on the locale.** A libc collation sorts as the glibc of the host does. Choose the same locale as the source database (below), or the order of `ORDER BY` and the text indexes change.
- **A table with a default partition cannot have a time-partitioning policy in 0.3.x** (release 0.4.0 accepts it with `kingres_timepart` 0.5; the way from a default to a policy is in [limitations.md](limitations.md)), and the owner of a table must be trusted for conversions and policies (below).

## The order of work

1. **Read the source.** Note the encoding, `lc_collate` and `lc_ctype` (`SELECT datname, pg_encoding_to_char(encoding), datcollate, datctype FROM pg_database`), the roles that own objects, the extensions (`\dx`), the default partitions, and the triggers that must not fire while data is loaded.
2. **Make the roles.** Make every role that owns an object or is granted a privilege, before the restore: in the console (Roles) or with `CREATE ROLE` as a `kingres_admin`. Do not replay a `pg_dumpall --roles-only` file as it is: the attributes `SUPERUSER`, `BYPASSRLS` and `REPLICATION` are not available to a console role,; a password hash is better set again, unless you want the people to keep their passwords: then send the SCRAM-SHA-256 verifier of the source role (`SELECT rolpassword FROM pg_authid WHERE rolname = 'x'` as a superuser of the source; a value that starts with `md5` is not accepted and the password has to be set again) as `passwordVerifier` in `POST /api/v1/roles` or `kingres-cli role create x --password-verifier-file FILE` (since 0.5.0), and the role signs in with its old password on every server. Do not make roles with `CREATE ROLE` in SQL on one server: such a role is not copied to the other servers, and `POST /api/v1/databases` with it as the owner is refused (422) until you copy it with `PATCH /api/v1/roles/x` (`kingres-cli role update x`). Give the role that restores the right to `SET ROLE` to the owners you need (`GRANT owner_role TO restoring_role WITH SET TRUE`): `CREATE DATABASE ... OWNER x` and `pg_restore --role=x` both need it.
3. **Make the database with the control plane**, with the locale, the owner, the ledger mode and sharding you want:

   ```
   POST /api/v1/databases
   {"name":"shop","general":{"owner":"shop_owner","lcCollate":"en_US.UTF-8","lcCtype":"en_US.UTF-8"},
    "ledger":{"mode":"optIn"}}
   ```

   The locale must exist on the servers. The container image has `en_US.UTF-8` from 0.3.1 (and `C`, `C.utf8`, `POSIX`); on a Debian or Ubuntu host run `locale-gen en_US.UTF-8` (the Debian package only recommends `locales`, which does not generate the locale by itself), and on an RPM host install `glibc-langpack-en`. Since 0.3.1 an unknown locale is refused when you ask, with a validation error on `/general/lcCollate` or `/general/lcCtype`; the list the server knows is `GET /api/v1/database-create-options`. The ICU collations are not the same as glibc's: they order punctuation and spaces differently (a measured example in [limitations.md](limitations.md)), so use the glibc locale of the source when the order must stay identical.
4. **Prepare the dump without what a role cannot run.** `pg_restore -l shop.dump > shop.list`, delete from the list the lines of `EXTENSION` entries (and their `COMMENT`) that are not trusted extensions, and the lines of objects KingresDB does not carry, then `pg_restore -L shop.list`. Install the extensions the database needs through the extension API first (step 5). Restore with `--no-owner --role=shop_owner` (or `--no-owner` as the owner itself), and `--no-acl` if the grants name roles you have not made.
5. **Install the extensions** the source used, through the extension API ([operator-guide.md](operator-guide.md), section 15), before the restore. Do this before the restore, not after: an extension that `pg_restore` makes with `CREATE EXTENSION` exists on one server only (the statement runs on the server you restore to) and is shown as `partial` with an open alert `extensionDiffers`. From 0.5.0 the same install, run afterwards, completes it on the other servers and keeps the one that exists (operator guide, section 15); in 0.4.1 and before the install is refused as already installed and the only way out is to remove the extension, which drops the objects that depend on it. Keep the `EXTENSION` lines out of the restore list as step 4 says.
6. **Restore the whole archive, not only the data.** `kingres-pg_restore -h <server> -U shop_owner -d shop --no-owner -L shop.list shop.dump`. In a complete restore `pg_restore` loads the rows first and creates triggers, foreign keys and indexes after them, so `--disable-triggers` is not needed: no trigger exists yet while the rows are loaded. It matters only for a `--data-only` restore into tables that already have triggers; then, as the owner of each table, use `ALTER TABLE t DISABLE TRIGGER USER` before and `ENABLE TRIGGER USER` after (the owner may do this; it needs no superuser). An append-only trigger of your own that rejects `UPDATE` or `DELETE` does not stop a load that only inserts.
7. **Restart the work that depends on the host.** `REINDEX` the text indexes if the locale is not the same as the source's; `ANALYZE`; reset sequences (`setval`) if you restored data only.
8. **Apply the KingresDB features, table by table.** Distribute tables ([operator-guide.md](operator-guide.md), section 5), turn on the ledger for the tables that need it (`PUT .../tables/{t}/ledger`, see the ledger section of [operator-guide.md](operator-guide.md)), convert old partitions to columnar storage and set time-partitioning policies. For a policy:
   - in 0.3.x the table must have no default partition: follow the sequence in [limitations.md](limitations.md) (create the partitions ahead, check that the default is empty, detach it, then set the policy). From 0.4.0 a default is accepted once the extension is updated;
   - the `timezone` of the policy must match the bounds of the partitions that already exist. Partitions made with UTC month bounds fit `UTC` and not `Asia/Tehran`; since 0.3.1 a policy that would leave a month uncovered is refused;
   - the owner of the table must be trusted. A table made by a console role is owned by a role that is not a superuser, and conversions and policies are refused for it unless the cluster setting `analytics.allowNonSuperuserOwners` is on. Turn it on only if you trust the owners of those tables as you trust the administrator ([operator-guide.md](operator-guide.md), section 11). From 0.4.0 the cluster setting `analytics.trustedOwners` lists the roles to trust instead.

## Assess the migration before the first table moves

Before step 8, ask the control plane for one report on the whole migration. It reads only: no table is distributed and no statement is run. You propose a distribution for each table, and you can add the statements that the application will run later (the migrations that follow):

```
kingres-cli distribution assess shop --tables @keys.json --statements @later.json
```

`keys.json` is `[{"schema":"public","table":"payments","distributionColumn":"customer_id"},{"schema":"public","table":"regions","method":"reference"}]`; `later.json` is `[{"id":"m1","sql":"CREATE INDEX CONCURRENTLY wbal ON wallets(balance)"}]`. The same call is `POST /api/v1/databases/{db}/distribution/assessment` (operation `assessDistribution`), and the console has **Assess a migration** on the page of a database.

The report tells you, per table and per object (an index, a key, a trigger, the table):

- the **blockers** the real distribution would meet (the same lines as the preview of one table, `previewTableChange`), each with what to do next. Foreign keys between tables of the same request are judged together: they are fine when they join the distribution columns of both tables (or point at a reference table), and the tables are then distributed in one request with `relatedTables`;
- the **options** for a blocker. The ones that keep every guarantee come first (another distribution column that is part of every unique key, a reference table for a small table, a key that includes the distribution column on both sides). The ones that give something up say what (`uniqueness`, `accessControl`, `referentialIntegrity`) and are marked **needs a manual review**: for example, adding the distribution column to `UNIQUE (ref)` makes it unique per customer only, so two customers can then use the same reference;
- a verdict for each planned **statement**, as the table will be after the migration: `supported`, `local`, `refused` (for example `CREATE INDEX CONCURRENTLY`, `ENABLE ROW LEVEL SECURITY`, `ALTER COLUMN ... TYPE`), `unknown` (the static rules cannot decide: rehearse it on a clone), `notAffected` or `notDdl`.

The exit status is 7 unless the verdict is `ready` (`needsChanges`: something is blocked or refused; `needsReview`: nothing is refused but a statement or a finding could not be decided, so read it and rehearse), so a pipeline can stop on it; `--json` prints the report as the server sends it (`reportVersion` 1, a fixed order, no times), which you can store and compare between runs. What the check cannot do is listed in [limitations.md](limitations.md).

## What to compare before you switch over

- Row counts of every table, and a checksum of a sample of each (`md5(string_agg(t::text, ',' ORDER BY id))` over id ranges).
- The order of a real sample: the same `ORDER BY` on the old and the new database, on your own data (names in your languages, the strings with punctuation and spaces).
- The functions, triggers and policies: an archive of KingresDB itself (`database export`) does not carry them, and a `pg_dump -Fc` restore does; list them on both sides (`\df`, `\dy`, `pg_trigger`).
- The grants (`\dp`) and the owners of the objects.
- Sequences: the next value of each.

## Backups of the new database

What you had on PostgreSQL (`pg_basebackup` with an `archive_command` of your own, or a tool such as pgBackRest or Barman) is **not** a supported way to back up a KingresDB cluster, and the project has not tested restoring such a copy into one: `kingresd` owns the configuration of every instance, the configuration page refuses `archive_command`, `archive_mode` and `restore_command`, and a cluster is more than one instance (the system database of the control plane, the map of buckets, the other shard groups, and files outside the data directory that must be saved by their own copy). The managed backup and point-in-time recovery of 0.4.0 ([operator-guide.md](operator-guide.md), section 7a) is the supported replacement; it is off until an administrator switches it on and ships in 0.4.0.

- **A ledger is not carried by `pg_dump`.** A dump of a database with ledger tables restores their rows, but the restored database has a new, empty ledger and the restored ledger tables refuse inserts until each is repaired (from 0.5.6: `kingres-cli table ledger repair-restored <db>/<schema>.<table> --mode appendOnly|updatable --yes`; the rows start a new chain, see [operator-guide.md](operator-guide.md), "Logical backups"; a superuser of the instance can do the same with SQL, see the ledger README); take a physical backup when the chain must stay intact. Moving a database from PostgreSQL that had no ledger is not affected: you turn the ledger on after the load (step 8).
- **Until the managed backup is in use**, keep a logical dump (`kingres-pg_dump -Fc`) for the rows and the schema, and a physical copy for the ledger and for a whole node; test the restore of each on a copy of the cluster before you rely on it ([operator-guide.md](operator-guide.md), section 7).

## What does not work, and what to do

| You tried | Why it fails | What to do |
|---|---|---|
| `pg_restore --disable-triggers` | needs a superuser | restore the whole archive, or `ALTER TABLE ... DISABLE TRIGGER USER` as the owner |
| `CREATE EXTENSION kingres_timepart` (or any extension that is not trusted) | needs a superuser | use the operation that installs it, or the extension API |
| an extension that `pg_restore` made with SQL is `partial` and the install says `already_exists` (0.4.1 and before) | it exists on one server only | from 0.5.0 install it again: it is completed on the other servers; before, install the extension through the API before the restore |
| `POST /databases/{db}/extensions` for `kingres_timepart` | it is not an entry of the extension list | `PUT .../partition-policy` installs it |
| `CREATE DATABASE ... OWNER x` | the signed-in role cannot `SET ROLE` to `x` | `GRANT x TO <your role> WITH SET TRUE` |
| ledger or approximate aggregates on a database made with SQL | the control plane did not make it | make the database through `POST /databases` and restore into it |
| a policy on a table with a default partition (0.3.x) | the rule of the extension | the sequence in [limitations.md](limitations.md); accepted from 0.4.0 |
| `UNIQUE (ref)` on a table you distribute by another column (`unique_without_distribution_column`) | a unique index belongs to one bucket | keep the value in a small reservation table distributed by it and write both rows in one transaction: [unique-across-groups.md](unique-across-groups.md) |
| columnar storage for a table owned by a console role | `owner_not_trusted` | see the cluster setting above |
