<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0046: The unit of a package installation is a set, and the upgrade helper of phase 19 must take one

- Status: Accepted
- Date: 2026-11-30
- Source in architecture.md: "Phase 16: build options of the released packages and extension packages" (decision D2) and "Phase 19: upgrade of a cluster from the console" (decisions U2 and U1); accepted as proposed by the project owner on 2026-11-30

## Context

ADR 0035 and ADR 0036 (Accepted) describe a helper that installs **a package file** whose checksum is in the signed sums. ADR 0042 (Accepted) splits the
product into a main package and optional packages that depend on the main package at the exact version. With an optional package installed, a single main
file cannot be installed: on Debian `apt install ./main.deb` proposes to remove the optional package (and does so with `-y`), on RPM the transaction
fails ([../design/build-options-phase16.md](../design/build-options-phase16.md), section 3.3). Phase 19 is built in parallel with phase 16 and may
ship first.

## Decision

1. The unit of installation, by hand and by the helper, is the **set** of the main package and every optional package installed on that server, all at
   the new version, installed in one transaction (`apt-get install --no-remove` of the files, `dnf upgrade` of the files). The helper never installs one
   file of a set alone and never removes an optional package as a side effect.
2. **What the helper must do for a set** (the contract phase 19's design takes over):
   1. The request **carries a list of files**, not one.
   2. The helper **copies all of them into its own root-owned directory first**, and only then verifies them against the signed sums (no file is
      verified in a place that another user can still change), and installs from that directory.
   3. **Every file must be in the signed sums**, and the files of the set must **agree** in version, PostgreSQL major, revision and platform.
   4. **No installed optional package may be missing from the set**, `kingres-dev` included: the helper reads the installed `kingres*` packages and
      refuses a set that would leave one behind. It also refuses a set that adds or removes an optional package that the administrator did not ask for.
   5. **The helper itself passes the no-removal option** to the package manager (`apt-get install --no-remove`; for RPM a `dnf upgrade` without
      `--allowerasing`); the caller cannot turn it off.
3. **Ordering:** whichever of phase 16's packages and phase 19's helper ships second must already work with the set. No release carries an optional
   package before the helper takes a set, and phase 16 increment 3 does not start until the helper on the phase 19 branch takes a set; a helper that ships first is designed for the set from the start.
4. ADRs 0035 to 0037 are not rewritten. This ADR states what a "package file" in them means once there are optional packages; phase 19's design cites it.

## Consequences

- Phase 19's preflight resolves the dependencies of the whole set (`apt-get install -s`, `dnf install --assumeno`), its fetch chooses assets by platform
  and by the installed set, and its run has one step per server for the set.
- Phase 16's increment 3 (packages) is released only after that.
- The manual upgrade in `guide/upgrade.md` is the same command for an operator without the console.

## Alternatives considered

- **One file at a time, in dependency order:** impossible, since the old optional packages require the old main version exactly and the intermediate state
  is not installable.
- **Optional packages that depend on a version range:** the modules are PostgreSQL contrib code and are ABI-compatible within a major, but the owner
  decided "the same version" (D2) so that the module and the server are one build.

## Notes

- 2026-11-30: accepted by the project owner as proposed, with the ordering rule. The owner decided the same day (D6) that phase 16 ships in release 0.3.0 together with phase 19, so the ordering rule now binds inside one release: increment 3 of phase 16 (the packages) does not start until the helper on the phase 19 branch takes a set, and release 0.3.0 is not made unless the helper of phase 19 installs a set ([ADR 0057](0057-the-release-plan-after-0-2-0.md)). Phase 19 is built by another team; this ADR is the contract it takes over.
- 2026-11-30 (after a review): the commands named in the Decision (`apt-get install --no-remove`, `dnf upgrade`) are the ones assumed when it was written. The helper of phase 19, as designed on its own branch, installs with `dpkg` and `rpm`, and its question about that is still open; phase 19 is not changed by this ADR. The rule of the set stands with either command line (all files of the set, one version, no optional package missing from the set, none removed as a side effect, the result checked after the install). The install commands follow whatever phase 19 decides, and section 3.3 of the design of phase 16 and its tests depend on them and are written again to match.
