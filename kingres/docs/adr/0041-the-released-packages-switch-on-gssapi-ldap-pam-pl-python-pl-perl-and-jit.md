<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0041: The released packages switch on GSSAPI, LDAP, PAM, PL/Python, PL/Perl and JIT; PL/Tcl and NLS only on request

- Status: Accepted
- Date: 2026-11-29
- Source in architecture.md: "Phase 16: build options of the released packages and extension packages", decision D1; decided by the project owner on 2026-11-29

## Context

[packaging/build/build.sh](../../packaging/build/build.sh) builds with `-Dllvm=disabled` and with `-Dgssapi`, `-Dldap`, `-Dpam`, `-Dnls`, `-Dplperl`,
`-Dplpython` and `-Dpltcl` disabled, because each adds a run-time dependency and an attack surface "that is not needed yet" (the comments of the script).
An enterprise customer cannot use Kerberos, LDAP or PAM logins, PL/Python, PL/Perl or JIT with the released packages. The option names are the same
on PostgreSQL 18 and 19 (`meson_options.txt` of both trees).

## Decision

1. The released packages are built with GSSAPI, LDAP, PAM, PL/Python, PL/Perl and JIT (LLVM) switched on, on both majors, from one recipe.
2. PL/Tcl and NLS stay off and are built only when the project owner asks for them.
3. SELinux, libcurl and libxslt are not part of this decision (D5 of the phase keeps its recommendation: not scheduled).

## Consequences

- The server and the private `libpq` gain the three authentication methods; the three languages and JIT are separate modules (ADR 0042 puts them in
  optional packages).
- The control plane must learn the new `pg_hba.conf` methods, their secrets and files, the languages as registry entries, and the package state
  ([../design/build-options-phase16.md](../design/build-options-phase16.md), section 4).
- Every release then has a larger set of files to build, test, sign and publish (the design, section 7.1).
- The size and the dependencies that this adds are **[Needs verification]** until the measurement of ADR 0043 has run; the decision of the owner stands
  either way, and ADR 0043 says what happens if a figure is unusual.
- Nothing is built by this decision; the design is "designed, not built".

## Alternatives considered

- **Keep everything off** (the state of the first release): it leaves the objection of the customer unanswered, and the reason for "off" (a dependency
  and an attack surface) is answered per option by the design.
- **Switch on only the authentication options:** the owner chose all six; PL/Tcl and NLS are the options with the smallest demand (architecture.md,
  phase 16 table) and stay off.
