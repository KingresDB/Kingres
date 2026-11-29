<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0036: A small root-owned helper installs packages, and only packages whose checksum is in a sums file signed by a trusted release key

- Status: Accepted
- Date: 2026-11-29
- Source in architecture.md: "Phase 19: upgrade of a cluster from the console", task 5, decision U2; decided by the project owner on 2026-11-29

## Context

Installing a package needs root. `kingresd` does not run as root: the unit [../../packaging/deb/kingres.service](../../packaging/deb/kingres.service) runs it as the user `kingres` with `NoNewPrivileges=yes`, an empty `CapabilityBoundingSet` and `AmbientCapabilities`, and `ProtectSystem=strict`. The RPM carries the same unit (`kingres/packaging/rpm/make-rpm.sh` copies it from the Debian packaging), so the same helper has to exist on both kinds of package. Whatever lets the console cause an installation is the place where a mistake gives root to whoever controls the API.

## Decision

1. A small helper, owned by root and started by its own systemd unit, installs a package file. It installs only a file whose checksum is in a sums file whose signed note verifies with a trusted release key (ADR 0037), and it accepts no other request.
2. `kingresd` keeps running as the unprivileged user `kingres` and keeps the hardening of its unit. It stages the file and asks the helper; the helper verifies again by itself and does not rely on what `kingresd` says.
3. The detailed design of the helper, and an independent review of it by somebody who did not write it, come before code and before release. This ADR fixes the direction, not the design.

## Consequences

- The helper is the security-critical part of the phase: it must be small enough to review in one sitting, have its own audit record, and exist on the Debian and the RPM targets.
- Its trust input (the key set) must live in a place that `kingresd` cannot write (ADR 0037); otherwise a compromised `kingresd` becomes root on every server.
- A new unit and a new program enter the package, with tests: a file that fails verification, a replayed older package, a file that changed after verification, and a request from a user other than `kingres`.

## Alternatives considered

- **`kingresd` runs as root:** undoes the hardening of the unit and makes every flaw of the API a flaw of root.
- **A setuid program:** a program that any local user can start with root rights, with a large attack surface for a small job.
- **sudo rules for the user `kingres`:** the rule would name a command that installs packages, and it would be as wide as the command; a rule cannot say "only a signed file".
- **polkit:** an authorization layer for desktop-style actions; it asks who may do something, and it does not verify the file that is installed.
- **An operator runs one command on every server:** safe, and it is the manual procedure that exists today; it is not what the owner asked for.

See also [ADR 0046](0046-the-unit-of-a-package-installation-is-a-set-and-phase-19s-helper-must-take-one.md): with optional packages "a package" means a set of files.
