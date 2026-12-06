<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0068: A cluster setting lists the table owners that the analytics operations trust

- Status: Accepted (owner decision of 2026-12-06 on the list, its default and its audit; the fate of the switch was decided on 2026-12-06, see the note at the end)
- Date: 2026-12-06
- Source: [../design/trusted-table-owners-issue57.md](../design/trusted-table-owners-issue57.md); GitHub issue 57; `control-plane/internal/ops/owners.go`; no section of architecture.md (the analytics operations are phase 12, [ADR 0044](0044-untrusted-languages-are-registry-entries-that-need-their-package-and-are-audited.md) is the nearest decision on running other people's code as the service role)

## Context

The conversion of a table to columnar storage and the runs of a time-partitioning policy drive the DDL of `kingres_timepart` in the session of the service role, a superuser, with the code of the table's owner (index expressions, defaults, triggers) running inside that session. Since the second review of phase 12 these operations are open only for tables of superusers, unless the cluster setting `analytics.allowNonSuperuserOwners` is on. No role that people sign in with is a superuser, so in practice the global switch is the only way (issue 57). The switch trusts every role at once.

## Decision

1. KingresDB has a cluster setting, `analytics.trustedOwners`, a list of role names. It is **empty by default**, an empty list means nobody is trusted, and **every change is audited** with the old and the new list. It ships in release 0.4.0 (owner decision).
2. An owner is trusted when it is a superuser, or is on the list **with the identity it had when it was listed** (an entry is bound to the role's OID on each group, so a role that is dropped and made again under the same name is not trusted), or the global switch is on. Trusting an owner is, for its tables, as good as giving it the rights of the service role, and the console and the guide say so. What trust allows is exactly what the switch allows today (the conversion of a table and of a partition, the policy that is enabled, its runs by hand and by the scheduler) and nothing else.
3. The list is changed by `add` and `remove` members in `PATCH /settings/cluster`, by `kingres_admin` (the role that already decides the switch). Superusers, the four cluster roles and roles that cannot log in (unless confirmed) are refused as entries. The match is by exact name, never by group or pattern.
4. The global switch **stays and is deprecated** (decided 2026-12-06, Q57-1): it keeps its meaning, so no cluster loses a conversion or a scheduled run at the upgrade, and its removal is a later decision.
5. The audit of a change of the switch also gets its old and new value (a gap today). A role dropped through the control plane leaves the list first, as its own audited step; an entry whose identity is missing or changed trusts nothing and raises the critical alert `trustedOwnerMissing`.
6. The check covers every owner that an action touches (the parent and the partitions), and is read at the start of each call, so a removal takes effect at the next action.
7. The extension `kingres_timepart` does not change; the control plane remains the one place that decides.

## Consequences

- An administrator can allow the conversions of one migration role without allowing every role. The exposure of a listed role is real (its code runs in the service session) and the console, the guide and the audit say so; a listed role is trusted together with everyone who can become it.
- A new alert kind, one contract revision (additive), a new `kingres-cli` command group (`settings trusted-owners`), and a new console card.
- Binding to the OID needs the control plane to record it per group and to fill a group that joins later (a group without a recorded OID trusts nothing until it is filled).
- **[Needs verification]** items, each with a test in the design (T57-1 to T57-5): which owner's code runs during a conversion or a retirement of a partition; the removal of a role between two phases of a run; the old leader in a rolling upgrade.

## Alternatives considered

- **Keep only the global switch and document it** (the 0.3.1 answer): does not give the reporter what the issue asks and keeps the one wide setting as the only way.
- **Treat members of `kingres_admin` as trusted**: widens privilege silently (the handoff of the 0.3.1 work rejected it); a role's trust must be a decision about that role.
- **A per-database list**: narrower, but the owner decided one cluster setting; it can come later.
- **Replace the switch at once**: changes a running cluster's behaviour at the upgrade; left to a later decision.
- **A list of bare names**: a role dropped by SQL and made again by anyone with CREATEROLE would be trusted at once; the list therefore also records the OID of each group.

Note, 2026-12-06: the owner answered Q57-1: the global switch is kept, deprecated. Nothing in this ADR is open any more except the [Needs verification] tests.
