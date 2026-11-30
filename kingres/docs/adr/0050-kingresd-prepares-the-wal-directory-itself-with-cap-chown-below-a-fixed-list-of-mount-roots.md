<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0050: kingresd prepares the WAL directory itself, with CAP_CHOWN, below a fixed list of mount roots

- Status: Superseded by [ADR 0051](0051-the-wal-of-a-server-lives-below-one-fixed-root-and-the-service-gets-no-new-access.md)
- Date: 2026-11-29
- Source in architecture.md: "Phase 20: memory warm-up of tables from the console", decision M14 (task 20); decided by the project owner on 2026-11-29

## Context

Phase 20 puts the WAL of an instance on a separate device, at the setup and by moving it (M4, M8). The packaged unit runs `kingresd` as the user
`kingres` with `ProtectSystem=strict`, `ReadWritePaths=/var/lib/kingres` ("the only other place the service may write"), `NoNewPrivileges=yes` and empty
capability sets; everything it starts sees every other path read-only. A freshly made file system has a root directory owned by root, so a device
mounted for the WAL is not writable by `kingres`, even below `/var/lib/kingres`, until something with privilege changes its owner.

The first revision of the design left that step to root: a subcommand of a root script that wrote a drop-in of the unit for an operator-named path, after
which the operator restarted the manager.

## Decision

The owner decided in three steps on 2026-11-29:

1. Told that a WAL path outside the service's writable paths needs a step run as root, the owner answered: give `kingresd` the access, so that it does
   this automatically.
2. Offered a single fixed WAL root without any new privilege, and told that an arbitrary path needs capabilities close to root, the owner chose the
   capabilities (the change of ownership; bypassing file permissions was named too).
3. Told that a capability does not lift the read-only mounts of the unit, so the writable paths must be widened too, and asked how far, the owner chose:
   **the WAL path is allowed below a few named mount roots; the unit stays `ProtectSystem=strict`.**

What it means:

- **The roots.** `ReadWritePaths` of the packaged unit gains a fixed list of conventional mount roots, each optional so that a missing one is ignored:
  `/mnt`, `/srv` and `/data`, besides `/var/lib/kingres` (the design gives the reason for each and leaves out `/media`). The list is part of the package
  and is not settable from the console, by REST or by any file `kingresd` can write; an operator who wants another root adds it as root in a drop-in.
- **The capability.** `CAP_CHOWN`, and only it, in the unit's bounding and ambient sets. `CAP_DAC_OVERRIDE`, also named by the owner, is left out: it
  would let the process read every file of the server and is not needed when the named directory exists and can be listed. If a packaging test shows that
  `CAP_CHOWN` alone is not enough, the question goes back to the owner; nothing is added silently.
- **What `kingresd` does with it.** The administrator names an existing directory below one of the roots. `kingresd` opens it once without following
  links and, through that handle only, checks that it is below an allowed root, on another device than the data, on an accepted file system, large
  enough, and that it holds nothing but `lost+found` or is already a WAL root of this server; then it takes ownership of that one directory. A directory
  that already belongs to `kingres` needs no capability.
- **Containment, as requirements with tests.** No child holds the capability: `kingresd` clears its ambient and inheritable sets, and its effective set,
  at its start, before it starts anything, so PostgreSQL, `initdb`, `pg_basebackup` and every script run without it. The effective set is raised only
  inside the one function that takes ownership, on its own thread, and dropped at once; a static test fails when any other code raises it. The function
  is reachable only through the internal call that prepares a WAL directory, sent by the manager leader inside an operation an administrator started,
  for a path that passed the checks in the same call; every use is audited with the path, the device and the previous owner.

## Consequences

- **The residual risk.** A bug elsewhere in `kingresd` runs without the capability in effect. But someone who controls the `kingresd` process can raise
  it again and take ownership of any file below the allowed roots and below `/var/lib/kingres`, including the data of other applications that live below
  those roots on the same server. It cannot touch `/etc`, `/usr` or the rest of `/var`, which are read-only in its mount namespace, so this is not
  equivalent to root. A stolen administrator session can make `kingresd` take ownership of an empty directory below those roots and nothing else. The
  guide recommends not keeping other data below the allowed roots on a KingresDB server.
- The root step and the restart of the manager of the first revision are gone; what stays a root step is an optional extra root, and, on an
  SELinux-enforcing host, the labelling of the directory (a relabel needs the policy's permission, not a capability).
- After a reboot the unit does not wait for the mount of a WAL device (the path is not known to it): an instance whose WAL directory is not recognised by
  its marker is not started, is retried, and an alert is raised until the device is there.
- Documents change when this is built: the comments of the units, the packaging README, the phase 19 section of architecture.md where it says that
  `kingresd` holds no privilege, and the context of ADR 0036.
- **Relation to ADR 0036.** The upgrade helper of phase 19 stays what it is: a small root-owned program that installs only signed packages and nothing
  else, so that a stolen administrator session does not become root. This decision does not widen it. It gives `kingresd` itself a bounded privilege,
  which ADR 0036 had avoided; the bound is the capability, the roots, the read-only rest of the system, and the containment above.

## Alternatives considered

- **Any path on the server** (`ProtectSystem=full` and the capability): equivalent to root for someone who controls `kingresd`. Offered, not chosen.
- **Only one fixed directory, no capability**: the device is mounted at `/var/lib/kingres/wal` and a constant step of the package, run by systemd with
  privilege, gives it to `kingres`; `kingresd` gets nothing. Offered, not chosen: the owner wanted the path free within named roots.
- **A root step for each path** (the first revision: a root script writes a drop-in and the operator restarts the manager): no privilege for
  `kingresd`, a manual step on every server, and a restart of the manager. Not chosen.
- **A root-owned helper that takes a path from `kingresd`**: makes a stolen administrator session equivalent to root on every server, which the owner
  refused for phase 19 (ADR 0036). Not chosen.
