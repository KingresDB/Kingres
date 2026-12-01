<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0043: The authentication libraries become hard dependencies of the main package, after their size and dependency lists are measured; an unusual figure goes back to the owner

- Status: Accepted
- Date: 2026-11-29
- Source in architecture.md: "Phase 16: build options of the released packages and extension packages", decision D3; decided by the project owner on 2026-11-29

## Context

With GSSAPI, LDAP and PAM on, `postgres` and `libpq` link `libgssapi_krb5`, `libldap` and `libpam`, so the main package needs the system libraries that
provide them. The Debian dependency list comes from `dpkg-shlibdeps` ([../../packaging/build/build.sh](../../packaging/build/build.sh)) and the RPM
list from `rpm` itself ([../../packaging/rpm/kingres.spec](../../packaging/rpm/kingres.spec)); the container image installs the same list. No
figure for size or dependencies exists in the repository.

## Decision

1. The three libraries become hard dependencies of the main package on the Debian package and on every RPM target (`el9`, `el10`, `fc44`, `fc45`).
2. This happens **after** the installed size, the dependency lists, the closure on a clean base image and the image size are measured for the Debian package
   and the four RPM targets, with and without each option (the plan: [../design/build-options-phase16.md](../design/build-options-phase16.md), section 6).
3. If a figure is **unusual**, the project owner is asked again before the dependency is made hard. The conditions that count as unusual are proposed
   in the design (section 6.2: a package from outside the target's default repositories, a closure of more than 20 packages or 50 MB, a growth of the
   main package by more than 10 %, one target more than twice the median, a dependency that a supported server image does not already meet, a licence
   problem). The numbers are **Proposed** and are open question Q1 of the design; the owner may change them with the figures in front of them.

## Consequences

- The first increment of the phase is the measurement, and it blocks the packaging increments but not the control-plane work.
- The measurement needs Docker builds on five containers and both majors, and so waits until the 0.2.0 release gate is over.
- An upgrade of the main package from a release without these libraries needs them to be installable: `apt install ./x.deb` and `dnf install ./x.rpm`
  resolve them from the system's repositories, `dpkg -i` and `rpm -U` of the single file do not. Phase 19's helper must account for that (the design,
  section 7.2). Whether a minimal server image already has them is measured (M3).
- If the measurement finds an unusual figure, the work stops at that point and the owner decides; this ADR is not rewritten, a new ADR records the
  outcome.

## Alternatives considered

- **Soft dependencies (Recommends) or a separate authentication package:** the methods would work on some servers and not on others, and a `pg_hba.conf`
  line for a method the server lacks stops it from starting (`hba.c`); the owner chose a hard dependency.
- **Decide the dependency now without measuring:** declined by the owner; figures first.

## Notes

- 2026-11-30: the numbers of the rule for an unusual figure, which the Decision calls Proposed and open question Q1 of the design, were accepted by the project owner as proposed (20 packages, 50 MB installed, 10 MB download, 10 percent growth of the main package, twice the median closure, no repository outside the distribution's own, a compatible licence). A server that lacks the three libraries cannot take the main package by an upgrade that refuses unmet dependencies; the guide and the release notes give a step to do first, and the preflight of phase 19 reports it ([../design/build-options-phase16.md](../design/build-options-phase16.md), 3.3).
