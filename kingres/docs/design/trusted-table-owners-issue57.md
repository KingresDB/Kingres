<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Trusted table owners: a cluster setting that lists the roles whose tables the analytics operations may touch (issue 57)

Status: built on the branch `040-i57-trusted-owners` (2026-12-06; contract 0.45.0 is a placeholder, no migration, no extension change); written 2026-12-06 after the owner's decision of the same day (a cluster setting that lists the trusted table owners, empty by default, every change audited, in release 0.4.0). It is one of four designs that come from GitHub issues (57, 58, 59, 61) and are collected in [ADR 0068](../adr/0068-a-cluster-setting-lists-the-table-owners-that-the-analytics-operations-trust.md) to [ADR 0071](../adr/0071-kingresd-serves-the-openapi-document-of-its-own-version.md). The contract revision and the alert kind are placeholders that are taken at the merge from the allocation table of [releases-0.3-0.4-integration.md](releases-0.3-0.4-integration.md) (sections 2.3 and 6.3). What is marked **[Needs verification]** was not settled by reading the tree and names the test that settles it.

Release 0.3.1 documents the limitation ([guide/limitations.md](../guide/limitations.md) and the operator guide, section 11, as changed on the branch `031-i57-62-docs`); this design is what 0.4.0 does about it.

## 1. What the issue asks, and what the owner decided

The report (issue 57, version 0.2.3): `PUT .../tables/audit_events/storage?dryRun=true` with `{"accessMethod":"columnar"}` answers the blocker `owner_not_trusted`, because the table is owned by `wallet_migrator`, which is not a superuser. No role of KingresDB that people sign in with is a superuser, so the blocker applies to every user table, and the only way past it is to turn on the cluster-wide setting `analytics.allowNonSuperuserOwners`. The request: a per-role allow-list instead of one global switch.

The owner decided on 2026-12-06: **a cluster setting lists the trusted table owners; it is empty by default; every change is audited; it ships in 0.4.0.** The decision leaves open how it relates to the global switch, what exactly "trusted" allows, and the console, REST, CLI and audit forms; this design settles them, and asks the owner one question (section 11, question Q57-1).

## 2. Facts of the tree (checked 2026-12-06 on the tree of `kingres-18` at `97ae5d9407`)

| # | Fact | Source |
|---|---|---|
| F1 | The rule lives in one file. `settingNonSuperuserOwners = "analytics.allowNonSuperuserOwners"` is the key of `kingres_cp.cluster_setting`; `nonSuperuserOwnersAllowed` reads it (no table or no key means off); `untrustedOwner(allowed, owners...)` returns the first owner that is not a superuser unless the switch is on; `ownerNotTrustedText` is the one sentence of the refusal | `control-plane/internal/ops/owners.go:26`, `:45-67`, `:69-80`, `:82-86` |
| F2 | The rule is consulted at four places and no other: the preview and the task of a conversion (`setTableStorage`, both the table and, for a partition, its parent: `owner_not_trusted` as a blocker), the `PUT` of a partition policy (refused with `partition_policy_conflict` when the policy is enabled), the start of a run of a policy (`partition.maintain`, by hand or by the scheduler: the scheduler gets `partsched.BlockedError`, which raises one alert, a person gets `partition_policy_conflict`), and the read of a policy (`ownerTrusted`, `tableOwner`) | `ops/storage_task.go:393-411`; `ops/partition_policy.go:345-358` and `:240`; `ops/maintain.go:105-135`; `ops/owners.go:89-101` |
| F3 | The reason of the rule: the DDL of `kingres_timepart` runs in a session of the service role (a superuser) with the session setting `kingres_timepart.trust_table_owners` on. The code of the owner of a table (an index expression, a check, a default, a trigger on a partition) then runs as the owner **inside that session**, and what it leaves behind (a `SET`, a prepared statement, a `LISTEN`, a session-level advisory lock, a changed role) can act with the rights of the service role. The extension says it cannot clean the session completely, so it refuses an owner that is not a superuser unless the driver says it trusts the owners. The control plane says so by opening the connection with the setting on, **after** its own check | `ops/maintain.go:248-271` (the `set_config` at `:267`); `contrib/kingres_timepart/kingres_timepart--0.4.sql:2165-2213` (the comment and `owner_code_not_trusted` in `timepart__exec_as`), `:641-651` (`timepart__trust_owners`) |
| F4 | The extension does not change: its refusal is by the superuser flag and by the session setting, not by a list. The control plane is the only place that knows the cluster's rule | same |
| F5 | The setting is stored as a `jsonb` value under a text key in `kingres_cp.cluster_setting` (`key`, `value`, `updated_at`); an update writes the keys of the request in one transaction with `INSERT ... ON CONFLICT DO UPDATE`; the request type has `analytics.allowNonSuperuserOwners` as a pointer to a bool and the validation says "required" when the object is present without it | `ops/settings.go:126-131` and `:164`; `api/requests.go:203-205`; `sysdb/migrations/0001_init.sql:39-43` |
| F6 | The read of the settings maps the key to `AnalyticsSettings{AllowNonSuperuserOwners}`; the contract says `analytics` is optional and requires that property | `store/pgstore/databases.go:343-345`; `api/misc.go:317-320`; `api/openapi.yaml:16202-16210` (response) and `:16508-16514` (request) |
| F7 | The audit of `updateClusterSettings` is written for every call (the operation is mutating, role `kingres_admin`), and the handler adds details only for the data transfer settings (old and new values); **a change of `analytics.allowNonSuperuserOwners` is audited without the old and the new value** | `api/openapi.yaml:4880-4898`; `httpapi/handlers_ops.go:689-715` |
| F8 | Roles are replicated by name to every server (`replicateRoles`, `replicateRoleDrop`); the OID of a role differs between instances, so a stored OID would be meaningless on another server | `ops/fanout.go:383-390` |
| F9 | A partition may have another owner than its parent. The conversion preview checks both (`owners[0]` is the partition's, then the table's); the start of a run checks **only the parent's owner** (`owner` is read with `tableOwnerOf(schema, table)`) | `ops/storage_task.go:392-408`; `ops/maintain.go:125-131` |
| F10 | The console confirms the switch in a dialog before it is turned on, and `OwnerNotice` explains `owner_not_trusted` | `web/src/pages/SettingsPage.vue:67`, `:158-159`, `:211-214`; `web/src/components/tables/OwnerNotice.vue:5` |
| F11 | `kingres-cli` can read the settings (`cluster settings`, operation `getClusterSettings`) and has **no** command that changes them: `updateClusterSettings` is listed as "rare, structured" and is reached with `api call` | `internal/cli/commands.go:46`; `internal/cli/coverage.go:58` |

F9 is a gap in the present rule that the list makes more visible: a run converts and retires existing partitions, whose owners can differ from the parent's. Section 6 closes it.

## 3. What "trusted" means

A table owner is **trusted** when one of three things holds, tested in this order and reported by name:

1. the owner is a superuser (`superuser`): as today;
2. the owner's role name is in the list `analytics.trustedOwners` (`listed`);
3. the global switch `analytics.allowNonSuperuserOwners` is on (`switch`): as today, and it makes the list irrelevant (section 5).

**What trust allows** is exactly what the switch allows today, no more: the four places of F2. A trusted owner's table may be converted between heap and columnar (a table or a partition), may have a partition policy that is enabled, and its policy may run (by hand and by the scheduler) with the session of the service role open to the owner's code for the time of the call. **Nothing else consults the setting**, and this design adds no other use: not a role privilege, not a permission to sign in or to see other tables, not a right in any other operation, not the install of an extension, not a ledger operation. A reviewer's check is a search for the two names `untrustedOwner` and `ownerTrusted` in the code: the four places are the only users, and a test of the contract (section 12) lists them.

**What trust is, said plainly.** Trusting an owner is, for its tables, as good as giving that role the rights of the service role, which is a superuser. The code of the owner runs inside the service role's session, and F3 says that what it leaves behind (a deferred trigger, a cursor `WITH HOLD`, a prepared statement, a changed setting, a `LISTEN`, an advisory lock) cannot be cleaned up from SQL and runs later or changes what the service role's next statements mean. So the owner can, through objects of its own on its tables, run statements with superuser rights (read files, run programs, change roles). **List only a role that you would give superuser access to.** The list does not create the privilege (the switch gave it to every role, and a superuser owner has it already); it makes it a decision about named roles. The console, the guide and the dialog say this in these words.

**Trusting a role trusts everyone who can become it.** A table that a role owns can be made by any member of the role that has the `SET` option (`ALTER TABLE ... OWNER TO` needs it), and a member can write the code that runs. So an entry names a role that is held by one person or one service (a login role such as `wallet_migrator`), and the setting refuses the roles that are groups by purpose (section 4). The console shows the members of every listed role, so the administrator sees whom the trust reaches.

**The match is by exact name.** No pattern, no group expansion (a role whose member owns the table is not trusted for that reason), no `PUBLIC`. Role names are replicated by name (F8), so the list is a list of names, kept the same on every server because it is stored in the system database.

## 4. The setting

Key `analytics.trustedOwners` in `kingres_cp.cluster_setting`, a JSON array of role names, sorted, without duplicates. Absent or `[]` means nobody: **the default is empty and an empty list means nothing** (the owner's standing rule "off means nothing"): with no entry and the switch off, behaviour is exactly that of 0.3.x.

**Validation at the change** (all errors are `validation_failed` with the field `/analytics/trustedOwners/add/N`):

| Rule | Why |
|---|---|
| the name is a valid role identifier (`sqlx.NewIdent`) and the role exists now | a typo trusts nothing, and the administrator is told at once (`not_found`) |
| the role is not a superuser (`already_trusted`) | a superuser is trusted already; an entry would suggest a decision that was not taken and would survive the loss of the attribute |
| the role is not one of the four cluster roles `kingres_readonly`, `kingres_stats`, `kingres_ops`, `kingres_admin` (`group_role`) | those are groups of people; trusting one trusts every member of it |
| at most 64 entries (`too_many`) | a list that long is a decision to use the switch or to rethink the roles |
| the role may log in, or the request says `allowGroupRole: true` (`group_role`) | a role without `LOGIN` is a group by definition in PostgreSQL's own terms; the administrator confirms that it is meant |

**Identity, not only a name.** A name alone would trust again a role that was dropped and made again under the same name by anyone who holds `CREATEROLE`, with no decision of an administrator about that role. So an entry is bound to the role itself. Role OIDs differ between groups (F8) but are the same on the instances of one group (physical replication), so the stored value of the key is a list of entries `{name, oids: {<groupId>: oid}}`. The control plane fills the OIDs **at the add**, by asking the primary of every group (the fan-out that replicates roles by name already reaches them), and the leader fills the OID of a group that is added later at the next run of the settings job; **a group without a recorded OID trusts nothing until it is filled** (fail safe). At every use (section 6) the owner's OID on the instance that runs the action must equal the recorded OID of that instance's group. A role that was dropped and made again has another OID: the table is refused with the reason `trusted_owner_changed` and the alert `trustedOwnerMissing` is raised as **critical**. A role that was renamed keeps its OID and stays trusted; the console shows the entry as "renamed". The API shows names; `trustedOwnersInfo[].identity` is `ok`, `renamed`, `missing`, `changed` or `pending`. The contract needs no OID.

**Order when a role is dropped through the control plane.** The two things cannot be one transaction (the list is in the system database, the role is dropped on every instance by `replicateRoleDrop`), so `deleteRole` removes the entry **first**, as its own audited step, and then drops the role; a failure of the drop leaves a role that is no longer trusted, never a trusted name without a role. A test crashes between the two (T57-2).

**The alert.** `trustedOwnerMissing`: an entry whose identity is `missing` or `changed` on some group, raised by the same watcher that raises the other settings alerts, **critical** (a changed identity is what an attacker would make), cleared when the entry is removed or the identity is `ok` again. The entry trusts nothing while the identity is not `ok`.

## 5. The global switch: kept, deprecated, never replaced silently

The switch `analytics.allowNonSuperuserOwners` **stays and keeps its meaning**: on means every owner is trusted. It is **deprecated**: the contract description, the console and the guide say that it trusts every role, that the list is the narrower way, and that the switch is meant for the cluster that had it on before 0.4.0. Reasons for keeping instead of replacing it:

- a cluster that turned it on in 0.2 or 0.3 would otherwise lose the conversions and the scheduled runs at the upgrade, which is a behaviour change a patch of the security model should not make silently (the standing rule that nothing fails by itself);
- the owner decided on 2026-12-06 (Q57-1) to keep it, deprecated; its removal is a later decision.

**The two together:** the effective rule is "superuser or listed or switch". With the switch on, the list does not narrow anything; the console says so on the card of the list ("the global switch is on: every owner is trusted, the list has no effect") and the alert `trustedOwnersIgnored` is **not** added (no new alert for a state the administrator chose and sees on the page). The audit of a change of the list while the switch is on says `switchOn: true` in its details.

**The upgrade.** The migration is empty: no setting is written, the list does not exist until it is first changed, and a cluster with the switch on stays as it was. The preview of a conversion and the read of a policy say who trusts the owner (`ownerTrustedBy`: `superuser`, `listed`, `switch`, or `null` for not trusted), so an administrator can find the tables whose trust rests on the switch only (the console filter "trusted only by the switch") and list their owners before turning it off.

## 6. The check, written once

`nonSuperuserOwnersAllowed` and `untrustedOwner` are replaced by one function that returns the **trust rule of the moment** and one that applies it:

```
type ownerTrust struct { All bool; Listed map[string]uint32 }       // name -> recorded OID of this instance's group; read once per call
func (o *Ops) ownerTrust(ctx) (ownerTrust, error)                      // one read of both keys, one statement
func (t ownerTrust) by(w ownerInfo) string                             // "superuser" | "listed" (name and OID match) | "switch" | ""; ownerInfo gets the OID
func untrustedOwner(t ownerTrust, owners ...ownerInfo) string          // first owner with by() == ""
```

The four places of F2 call `ownerTrust` where they call `nonSuperuserOwnersAllowed` today, and keep their structure; `fillOwner` also fills `ownerTrustedBy`. The text of the refusal says what to do in the same sentence: "the table is owned by role "x", which is not a superuser and is not on the list of trusted owners (cluster setting analytics.trustedOwners); the code of its owner would run in the session of the service role while the table is converted or maintained". The old sentence is not kept for the new rule; a test pins the new text.

**Every owner the action touches (F9).** A run converts and retires partitions, and a conversion of a partition has a parent. So the owners that the check reads are: the parent's, and **the owner of every partition that the plan of the run will convert or retire** (read in the same transaction as the plan, so they are the owners of the moment). A run is refused at its start, before it creates anything, if any of them is not trusted, and the message names the first one and the partition. The extension runs the statements of an action as the owner of the **parent** (`o_owner_oid := v_info.r_owner_oid` of the parent, `kingres_timepart--0.4.sql:2341`, used by `timepart__exec_as`), so the code that the statements make run is, on the evidence of the script, the parent owner's; a partition of another owner is touched by that role's privileges, and the DDL of a partition whose owner is not the parent's owner or a member of it fails on privilege. **[Needs verification, test T57-1]:** that no code of a partition owner (a trigger function it owns, an index expression on the partition) runs during a conversion or a retirement made as the parent's owner. If it does not, the extra read below is a cheap guard that costs one query; if it does, the extra read is required, and the test shows a partition of an untrusted owner under a parent of a trusted one is refused. Either way the read is kept, because a code path that changes later would otherwise open the gap silently. The scheduler's blocked alert (F2) gets the partition owner in its text.

**When the list is read, and what a removal does.** The rule is read once at the start of each call that opens the maintenance connection (a preview, a task step, a run's phase), in the same step as the owner of the table (today the setting is read before the transaction that reads the owner, `maintain.go:105-125`; the change moves the read into that transaction so that the two are one picture). A change of the list takes effect at the **next** such call: an action that is running is not interrupted (the DDL of one partition is one transaction and a cancel in its middle is not the administrator's wish), the next phase and the next scheduled run are refused. The guide says so; a test (T57-3) removes an owner between two phases of a run and shows the second phase refused and the run `partial`, no silent skip.

**A TOCTOU.** The owner of a table can change between the check of the control plane and the action. For a **policy run** the extension already closes it: `timepart__begin_run` and `timepart__step_begin` compare the owner of the table, by OID, with the owner the policy was set for and fail the run with `owner_changed` (`contrib/kingres_timepart/kingres_timepart--0.4.sql:2060-2073` and `:2329-2334`), so a table handed to another role after the policy was set does not run that role's code. What remains is the **list**, not the owner: a role removed from the list between the check and the action (covered above) and a **conversion task**, whose preview and whose step are separate calls. The step of a conversion repeats the check of the owners it reads (it reads the table's owner in the same transaction as the conversion statements) and ends with `owner_not_trusted` when the rule no longer holds. **[Needs verification, test T57-4]:** that the conversion step reads the owner and the rule again, and does not rely on the preview.

## 7. Audit

The owner's rule is "every change audited". The audit of `updateClusterSettings` exists (F7) but says nothing about the analytics values. This design adds, for every change of an analytics setting, the details (the handler pattern of the data transfer settings, `handlers_ops.go:698-715`):

```
details: { "analytics": {
  "trustedOwners": { "added": ["a"], "removed": ["b"], "before": ["b","c"], "after": ["a","c"], "switchOn": false },
  "allowNonSuperuserOwners": { "before": false, "after": true } } }
```

- A call that changes nothing (adding a name that is there) is still audited, with empty `added` and `removed`, so an attempt is not invisible.
- A refused call is audited by the existing mechanism with `outcome: failure` or `denied`, and its details carry the names that were asked for.
- `deleteRole` of a listed name removes it first, as its own step, and adds `trustedOwnerRemoved: "name"` to its details (section 4: the two cannot be one transaction).
- The audit of the switch gets its old and new value in the same change (a gap that exists today, F7), so that the two ways of trusting are equally visible.
- The details never contain anything but role names and booleans.

The change is made in one transaction that first takes `pg_advisory_xact_lock` on a fixed key of the settings (a `SELECT ... FOR UPDATE` locks nothing when the key does not exist yet, which is the default), reads the list, applies `add` and `remove`, writes it, and **returns the list before and after to the handler**, which puts them in the audit details (the handler of the data transfer reads old and new values outside the transaction, `handlers_ops.go:699-713`, which would show a racing change a list that it did not replace; this design does not copy that). So two administrators who add different names both succeed and each audit shows exactly what that change replaced. A test (T57-2b) runs two concurrent adds on a cluster where the key does not exist.

## 8. REST and the contract

One revision of the contract (placeholder `0.x.0`, taken at merge; it adds fields and no operation).

**`ClusterSettings.analytics`** (response, `GET /settings/cluster`, `getClusterSettings`): the object keeps `allowNonSuperuserOwners` (now described as deprecated) and gets `trustedOwners` (array of strings, always present, `[]` by default) and `trustedOwnersInfo` (array of `{ name, exists, canLogin, identity: ok|renamed|missing|changed|pending, members: string[] }`, each member a role that can become the listed role; at most 50 members, then `membersMore: true`). `required` becomes `[allowNonSuperuserOwners, trustedOwners]`; an older client ignores the new members.

**`ClusterSettingsUpdateRequest.analytics`** (request, `PATCH /settings/cluster`, `updateClusterSettings`, role `kingres_admin`): `allowNonSuperuserOwners` is no longer required to be present (the `required` error of `settings.go:127-128` is removed: the object needs one of its two members), and `trustedOwners` is an object `{ add?: string[], remove?: string[], allowGroupRole?: boolean }` with at least `add` or `remove`. Add and remove, not a replacement list, so that two administrators do not overwrite each other and the audit is exact. An entry in both lists is `validation_failed`. Removing a name that is not there is accepted (idempotent); removing a name of a role that no longer exists is how the administrator cleans the alert.

**`PartitionPolicy` and `TableStoragePreview`**: `ownerTrusted` stays (bool) and gets the sibling `ownerTrustedBy` (`superuser`, `listed`, `switch`, or `null`). The blocker `owner_not_trusted` stays; its `message` is the new text and an extension member `owner` names the role, so the console can offer "add to the list".

**Problem codes:** none new (`partition_policy_conflict`, `conversion_refused`, `validation_failed` carry the cases). **Role of the operation:** unchanged, `kingres_admin`, the role that already decides the switch (no new privilege: the people who may widen trust today are the people who may list owners).

**What an old control plane does with the new data.** A server that is not yet upgraded applies only the switch (it does not read the key, and its request decoder refuses unknown members, `httpapi/respond.go:52`, so a `PATCH` with `trustedOwners` that reaches an old leader is a 400, which is safe); the leader runs the maintenance operations (the scheduler and the tasks), so the rule that matters is the leader's. An old leader refuses a table that a new leader would run; it never runs one that the new one refuses (the list only adds trust). The guide says the list takes effect when the leader is upgraded.

## 9. Console

- **Settings page, a new card "Trusted table owners"** under the analytics settings: the list with, for each name, whether the role exists, whether it can log in, and the people who can become it; an "Add owner" dialog with a role picker (existing roles that are not superusers and not cluster roles); a plain text above the list: "A listed role can, through the objects it owns on its tables, run statements with the rights of the service role, which is a superuser. List only a role that you would give superuser access to. A listed role is trusted together with everyone who can become it." The add dialog needs the **typed confirmation** of the role name (the pattern of the other dangerous changes), so that the dialog is not clicked through. Removing needs a plain confirm.
- The old switch moves under the card, marked "Deprecated: trusts every role", with its existing confirm dialog (`SettingsPage.vue:211`) kept and a sentence added: "Prefer the list."
- **`OwnerNotice`** (the notice on the storage and policy forms) says who trusts the owner or that nobody does, and, for a `kingres_admin`, a button "Trust this owner" that opens the add dialog with the name filled in. It never trusts in one click.
- The alert `trustedOwnerMissing` is shown in the alert list like the others.
- Mock server and its tests follow the contract (`web/src/mocks/analytics.ts:445`, `handlers.ts:3005-3064`).

## 10. kingres-cli

The CLI gets what it lacks: a command for the settings of the cluster that is more than `api call`. The rule of the project (the CLI follows every change of the operator features) asks for it, and F11 shows the gap.

| Command | Operation | Notes |
|---|---|---|
| `kingres-cli settings trusted-owners list` | `getClusterSettings` | the names with `exists`, `canLogin`, `members`; `--json` as every command |
| `kingres-cli settings trusted-owners add ROLE...` | `updateClusterSettings` | `--allow-group-role`; asks the typed confirmation (`--yes` is not accepted: the role name is typed, as for `database drop`) |
| `kingres-cli settings trusted-owners remove ROLE...` | `updateClusterSettings` | a plain confirmation |

`updateClusterSettings` stays in `notCovered` for its other members, with the reason updated, and `TestSpecsMatchTheContract`, `TestBodiesAndQueries` and a golden file cover the new commands. The help of the commands says what trust gives (the text of section 3).

## 11. Owner question

**Q57-1, the fate of the global switch**: keep it, deprecated, in 0.4.0 and decide its removal later (recommended, and the default of this design); or remove it in 0.4.0 with an upgrade step that turns the switch into a list built from the owners of the tables that have a policy or a columnar partition; or keep it and also forbid turning it **on** when the list is non-empty. The conservative default (keep, deprecated) changes no cluster at the upgrade.

## 12. Tests

- Unit (ops): `ownerTrust.by` for superuser, listed, switch, none; a listed name that matches by prefix or case does not match; a role with a trusted member does not match. The four callers through a table of cases. The new refusal text.
- The settings validation: every rule of section 4; add and remove in one request; the same name twice; 65 entries; a missing role; a cluster role; a superuser; a role without login with and without `allowGroupRole`.
- Audit: the details of an add, a remove, a no-op, a refused call, the switch (old and new), `deleteRole` of a listed name (**T57-2**).
- Integration (PostgreSQL 18 and 19, private installs): a table of a listed owner is converted and a policy runs; a table of an unlisted owner is refused at the preview, the put and the run; the removal between two phases (**T57-3**); the partition owner (**T57-1**); the changed owner (**T57-4**); the leader upgrade order (**T57-5**: an old leader and a new settings row).
- Contract: `check-contract.mjs`, the CLI coverage tests, and a test that fails when a fifth caller of `untrustedOwner` appears without being listed (the list of section 3).
- Web: the card, the dialog with the typed confirmation, the notice, the mock.

## 13. What is not done

- No trust by group, pattern or `PUBLIC`.
- No per-table or per-database trust. A per-database list would be narrower, but the owner decided one cluster setting; it is a possible later step.
- No change to the extension: the extension keeps its own refusal, and the control plane remains the one place that decides.
- No isolation of the owner's code from the service session. That would be the real fix (a session that cannot reach the superuser's rights) and is not possible from SQL, as the extension's comment says (F3); the list is the honest alternative.

## 14. Relies on, and affects

| Design | What |
|---|---|
| Phase 22 (backup and restore) and phase 23 (clone) | the cluster setting is a row of `cluster_setting` in the system database; a cluster restore brings the list of the restore point back with it (the list is not re-checked against the roles of the restored cluster; the alert `trustedOwnerMissing` finds a name whose role is gone). A clone of a database does not copy the list (it is cluster-wide) |
| Phase 20 (warm-up) and phase 24 | none |
| The integration plan | an entry in 2.3 (contract revision; alert kind `trustedOwnerMissing`; the setting key), no migration, no exclusion row (the setting changes no task), build order in 6.3 |

## Owner decisions of 2026-12-06 (Q57-1)

The owner answered the questions of this design on 2026-12-06, each as the design recommended. The ids are kept for traceability; where the text above says "default of this design", "proposal" or "question", the answer below is now the decision.

| Id | Decision |
|---|---|
| Q57-1 | **Decided: the global switch `analytics.allowNonSuperuserOwners` is kept, deprecated.** It keeps its meaning (every owner trusted); the contract, the console and the guide mark it deprecated and point to the list; its removal is a later decision. |
