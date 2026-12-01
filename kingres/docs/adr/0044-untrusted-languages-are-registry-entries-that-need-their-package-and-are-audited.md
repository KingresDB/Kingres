<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0044: Untrusted languages are registry entries that need their package and are audited

- Status: Accepted
- Date: 2026-11-30
- Source in architecture.md: "Phase 16: build options of the released packages and extension packages", decision D4; accepted by the project owner on 2026-11-30 (D4 and Q2)

## Context

The first revision of the extension registry refuses `plpython3u`, `plperlu` and `pltclu` ([../design/extension-management-phase15.md](../design/extension-management-phase15.md),
"Refused list"). With PL/Python and PL/Perl built (ADR 0041) and delivered as optional packages (ADR 0042), the refusal must become a rule that
depends on the package. An untrusted language runs code with the operating-system rights of the database user, inside the backend. Creating a function
in it needs a superuser in stock PostgreSQL, which can already run programs with `COPY ... PROGRAM`.

## Decision

1. `plpython3u`, `plperlu` and `plperl` become **contrib-style** registry entries (`contrib: true`, no list of files and no digest, because these modules are compiled per platform by the main build and a digest set would need pinning on five platforms at every release; status supported, placement everywhere, `trustedOk` false, a new informational field `package` naming the
   optional package that carries the files). `pltcl`, `pltclu` and `plsh` stay refused.
2. An entry with a `package` can be switched on only when every server of its placement has the extension available (the package installed) at the same version; the check is the existing
   `extension.package-check` (KE004 for a missing package; there is no KE003 for these entries). The console shows the state "needs package" on a server without it.
3. Only `kingres_admin` may switch on such an entry in the console, after a confirmation that names the risk, with a reason that goes into the audit. For trusted `plperl`, whose language PostgreSQL grants to PUBLIC, the install task revokes USAGE from PUBLIC and the confirmation says so.
4. The audit gets additive actions `language.untrusted.enable`, `language.untrusted.disable` and `package.set.changed`, written in addition to the
   existing `extension.install` and `extension.remove`; the console lists the untrusted languages that are installed per database.

## Consequences

- The registry schema, its generator and the console change by one field and two states; the audit action enum and the REST contract grow additively.
- The security review (the design, section 8) must check that the console cannot create a superuser, because the argument that an untrusted language
  adds no privilege rests on it; if it can, the owner is asked again.
- Phase 15's text that refuses these languages is superseded in that one part when this ADR is accepted.

## Alternatives considered

- **Keep refusing the untrusted languages:** it makes the packages of ADR 0042 useless for PL/Python and PL/Perl.
- **Let a superuser create them in SQL without the registry:** the escape hatch exists for that and never overrides a refusal; the registry route keeps
  the audit and the package check.
- **No separate audit action:** the existing `extension.install` is enough to record it but cannot be filtered on risk.

## Notes

- 2026-11-30: accepted by the project owner as written (decision D4, "allow with package check and audit"). The owner also decided Q2: `kingres_admin` may switch on an untrusted language from the console, after a confirmation text that names the risk and with a reason that goes into the audit; a superuser-only rule was not chosen. The cost the owner accepted: an administrator account becomes more valuable to an attacker. The condition of the Consequences stands: if the security review finds that the console can create a superuser, the owner is asked again. The tests of the design (section 7.3) and the Security view (design, 4.4) carry the decision.
- 2026-11-30 (after a review of the design): the install of an untrusted language runs as the service role, because PostgreSQL needs a superuser for it and no console role is one; that is the step up that Q2 described, stated here as a privilege: a `kingres_admin` can thereby cause code to run as the operating-system user of `kingresd`, which reads the keys and credentials under `/var/lib/kingres`. It is not new in kind (the cluster setting `analytics.allowNonSuperuserOwners` gives the same route). The confirmation and the reason are required fields of the REST request and of `kingres-cli`, not only of the console. The condition to ask the owner again is now that a role other than `kingres_admin` reaches the install path, not whether the console can create a superuser.
- 2026-11-30 (second round, decision R-P16-2): the project owner confirmed, as decided, that `kingres_admin` may switch on an untrusted language, with the power stated plainly. The console, the guide and this ADR say it: a language switched on this way gives the power of the server's service user, which can read the key of the certificate authority, the ledger signing keys and the credential files of the cluster. The switch is audited with its reason, and the confirmation and the reason are required fields of the REST request and of `kingres-cli`.
