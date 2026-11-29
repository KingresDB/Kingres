<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0038: The upgrade helper is reached over a Unix socket, takes the package as a file descriptor, and installs a copy that it made and hashed itself

- Status: Proposed
- Date: 2026-11-29
- Source in architecture.md: "Phase 19: upgrade of a cluster from the console", task 5; detail of [ADR 0036](0036-a-root-owned-helper-installs-only-packages-signed-by-a-trusted-release-key.md), which fixed the direction and left the design to a document and a review; design in [../design/cluster-upgrade-phase19.md](../design/cluster-upgrade-phase19.md), code in [../../verifier/cmd/kingres-upgrade-helper](../../verifier/cmd/kingres-upgrade-helper/README.md)

## Context

ADR 0036 decided that a small root-owned helper installs a package only when its checksum is in a sums file signed by a trusted release key, and that `kingresd` (user `kingres`, `NoNewPrivileges=yes`, empty capability set, `ProtectSystem=strict`) keeps its hardening. It did not say how `kingresd` asks the helper, what the request may contain, or how the helper avoids installing something other than what it verified. Those choices decide whether the helper is a narrow door or a wide one:

- A request that carries a **path** lets the caller point the helper at any file, and a path that is checked and then used can be swapped between the check and the use (a file in a directory the caller can write; a symbolic link).
- A request that carries **arguments for the package manager** is a shell for root.
- A **request directory** that the helper polls needs a protocol for ownership, races and cleanup, and gives no identity of the caller.
- The installation restarts `kingres.service`, the caller, in the middle of the request: the answer has to survive that.

## Decision

1. **A systemd socket unit, one process per connection.** `kingres-upgrade.socket` (`Accept=yes`, a Unix stream socket, `root:kingres`, mode 0660) starts `kingres-upgrade@.service` for each connection. No root process waits between upgrades. The helper reads the credentials of the peer from the kernel (`SO_PEERCRED`) and accepts the uid of the user `kingres` and no other; the mode of the socket is the second layer. The unit is a unit of its own, not part of `kingres.service`, so that the restart of the service by the installed package does not stop the helper.
2. **A request is one JSON frame of at most 256 KiB, strictly decoded (unknown fields refused), and one file descriptor.** The operations are `status`, `verify`, `install`, `key-add` and `key-retire`; anything else is refused. The fields are the plain file name, the sums file, its signed note, a request key, and for the keys a key string, an endorsement and a fingerprint. **No field is a path, a program name or an argument of a package manager.**
3. **The package file is a file descriptor** that comes with the request (`SCM_RIGHTS`). The helper requires a regular file of at most 1 GiB, copies it into a directory of root (`0700`, one directory per run, the plain file name inside) while it computes the SHA-256 of what it copied, compares that hash with the line of the signed sums, and installs **that copy**. What was verified is what is installed, whatever the caller does with its file afterwards.
4. **The system package manager is run with fixed arguments and nothing else:** `dpkg --install --force-confdef --force-confold --refuse-downgrade <copy>` on Debian, `rpm --upgrade <copy>` on the RPM targets, and the read-only queries that the checks need. Absolute program paths, no shell, an empty standard input, a fixed environment. The package manager is chosen when the helper is built (one build per package kind), not by the request. `dpkg` and `rpm` fetch nothing, so the helper needs no network. The helper never kills a package manager that has started.
5. **The answer survives the restart of the caller.** `install` carries a **request key** (for example the task and the server). The helper writes a record of the request (`running`, then `done` or `failed`) in a directory of root. If the connection is lost because the service was restarted by the package, the helper finishes anyway; the restarted service asks again with the same key, or asks `status`, and a request that is done is answered from the record without installing again. A record that is still `running` when the helper runs again is an earlier run that died: it is reported as `interrupted` and nothing is repeated on top of it.
6. **Refusals before the copy change nothing.** The checks are, in order: the caller; the shape of the request; the file name is a package name of this system; the signed note verifies with a trusted key that is not retired and signs exactly the sums; the file is listed; a package is installed and the candidate is of the same PostgreSQL major, the same platform and **strictly newer**; the descriptor is a regular file of a lawful size; the lock; room on the disk; the hash of the copy; the metadata of the package says what its name says; and, after the install, the installed package is the candidate. The codes are in the README of the helper.
7. **One audit line per request** in an append-only file of root and in the journal, and a `started` line before the package manager runs. A line holds no key and no package content.
8. **The helper lives in the module of the verifier** (`kingres/verifier/cmd/kingres-upgrade-helper`, `internal/upgrade`) and links `internal/release`, `internal/signednote`, `internal/edkey` and `internal/safefile`, so that it checks a release with the code that the release is signed with and does not copy it. It is standard library only.

## Consequences

- The helper has no operation that could install anything but a newer, signed package of the installed major and platform, and no field through which a caller could name another file.
- A compromised `kingresd` can ask for an installation of any package that a trusted key signed and that is newer: that is the whole power it gets, and it is what the key set protects (ADR 0037, 0039). It can also send a file that is not the listed one, and is refused.
- The copy costs the size of the package in free disk space and a second read of up to 1 GiB; both are accepted for the guarantee. The preflight of the upgrade checks the space.
- `kingresd` needs a small client of this protocol (a Unix socket, a frame, a descriptor). It is in the control plane and shares golden request files with the helper's tests.
- The first release that carries the helper cannot be installed through it: a cluster reaches the first version with the helper by the manual procedure of [../guide/upgrade.md](../guide/upgrade.md).
- Not yet shown by running: the real `dpkg` and `rpm`, the units, their hardening, and the upgrade of the helper by itself. The design lists the container tests.

## Alternatives considered

- **A request directory that the helper reads** (the caller drops a file and a request, the helper polls or is triggered by a path unit): the caller must write into a place that root reads, which needs ownership and race rules; there is no identity of the caller; the file can change after the check.
- **A path in the request, checked by the helper:** the check and the use are two steps on a file the caller can write; rejected for the descriptor and the private copy.
- **A long-running root daemon:** a root process that waits for months for a request; the socket unit has no process between upgrades.
- **`apt-get install` or `dnf install` of the file:** they resolve dependencies from the configured repositories and use the network, so the arguments and the effects depend on the system's configuration; `dpkg` and `rpm` are narrower. The package tests use `apt-get` and `dnf` today; the design lists the one test that installs through the helper's own commands.
- **A setuid program or a sudo rule:** rejected in ADR 0036.
