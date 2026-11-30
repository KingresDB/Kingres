<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0051: The WAL of a server lives below one fixed root, and the service gets no new access

- Status: Accepted
- Date: 2026-11-29
- Source in architecture.md: "Phase 20: memory warm-up of tables from the console", decision M14 (as now decided; task 20); decided by the project owner on 2026-11-29
- Supersedes: [ADR 0050](0050-kingresd-prepares-the-wal-directory-itself-with-cap-chown-below-a-fixed-list-of-mount-roots.md)

## Context

Phase 20 puts the WAL of an instance on a separate device, at the setup and the join and by moving it (M4, M8). The packaged unit runs `kingresd` as
the user `kingres` with `ProtectSystem=strict`, `ReadWritePaths=/var/lib/kingres` ("the only other place the service may write"),
`NoNewPrivileges=yes` and empty capability sets; everything it starts sees every other path read-only. The root directory of a newly made file system
belongs to root, so a device mounted for the WAL is not writable by `kingres` until something with privilege changes its owner.

**The history.** On 2026-11-29 the owner first chose that `kingresd` prepares the WAL directory itself, with the capability `CAP_CHOWN`, below a
fixed list of mount roots ([ADR 0050](0050-kingresd-prepares-the-wal-directory-itself-with-cap-chown-below-a-fixed-list-of-mount-roots.md), the first
form of M14). A check of the design the same day showed that the capability reaches further than the owner had been told and than ADR 0050 states as
its residual risk: someone who controls `kingresd` could also take ownership of file systems mounted below the roots after the service started, and,
through `/proc` of a process of the user `kingres` that runs outside the service (where the service's read-only mounts do not apply), of files
anywhere on the host, which can lead to root. The owner was told this the same day and was offered three ways:

1. a small root-owned helper that does one thing, hand over an empty mount point below the roots to `kingres`;
2. the capability, with more hardening around it;
3. one fixed directory, `/var/lib/kingres/wal`, with no new access of any kind.

The owner chose the third.

## Decision

**The WAL of the instances of a server lives only below `/var/lib/kingres/wal`, and the service gets no new access.**

- **The unit is not widened.** It keeps `ProtectSystem=strict`; its `ReadWritePaths` stay `/var/lib/kingres`, which already contains the WAL root;
  its capability sets stay empty; no helper is added. `kingresd` gets nothing new.
- **What an operator does:** only mount the device at `/var/lib/kingres/wal` (for example in `/etc/fstab`). Attaching and mounting a disk is a job of
  the operating system.
- **What the package does:** it creates `/var/lib/kingres/wal` and puts its owner right, also after a file system was mounted there, by one fixed
  `tmpfiles.d` rule (`d /var/lib/kingres/wal 0700 kingres kingres -`). systemd applies the rule at boot, after the local file systems are mounted, and
  the unit applies it again at every start of the service by an `ExecStartPre=+` line that runs `systemd-tmpfiles --create` on that one file. The
  boot run covers a device mounted from `/etc/fstab`; the start run covers a device mounted after the boot. The command and the path are constants:
  they take no input from `kingresd`, from the console or from any file `kingresd` can write, so they give `kingresd` nothing.
- **The unit names the root in `RequiresMountsFor=/var/lib/kingres/wal`**, next to the data path, so that after a reboot the service starts only when a
  configured device is mounted. With no device configured the directive adds nothing beyond what the data path already has.
- **What `kingresd` does:** everything else. It offers the WAL root in the console and at the setup and the join; it checks, through one handle on the
  directory, that a file system is really mounted there, that it is another device than the data, its type and its size; it creates
  `<root>/<instance>/pg_wal` with its markers beside it; it runs `initdb --waldir`, `pg_basebackup --waldir` and the move. The confirmation shows the
  mount source and the mount point. A WAL directory anywhere else is refused with its own reason, and the text names the WAL root and says to mount
  the device there.

## Consequences

- **Every instance of a server shares the one WAL device**; a server cannot give its instances different WAL devices.
- **A configured WAL device that fails to mount keeps the service of that server from starting**, and with it every instance of that server; the
  other servers report the server as down. The operator recovers by fixing the mount, or by taking its line out of `/etc/fstab`, reloading systemd
  and starting the service; the instances whose WAL is on the missing device then stay down, with an alert, until it is back.
- A device mounted while the service runs gets its owner at the next start of the service. Nothing restarts by itself; a restart of the manager
  alone keeps the instances running, while `systemctl restart` restarts the instances of that server.
- On the RPM targets the package ships no SELinux policy module or file context; the service and PostgreSQL run in the unconfined domain
  `unconfined_service_t`, so no label is required for the mounted file system; `kingresd` probes that it can write there and reports a denial.
- **Needs verification by a packaging test under the real unit, on the Debian and the RPM targets:** that a file system mounted at the root is
  writable inside the service's mount namespace, when it is mounted before the service starts and while it runs; that the ownership rule works at boot
  and at a service start; what an operator must do after mounting a device while the service runs; and, by the rules of the RPM targets' policy, that
  the unconfined domain may write the mounted file system.
- The list of mount roots of ADR 0050 is gone, and with it the open question of which roots to allow. ADR 0036 and the sandbox of the unit are not
  changed.

## Alternatives considered

- **The capability `CAP_CHOWN` below a list of mount roots** (ADR 0050). It removed the root step, but the check showed that it reaches file systems
  mounted later below the roots and, through `/proc` of a process of `kingres` outside the service, files anywhere on the host, which can lead to root.
  Offered again with more hardening around it; not chosen.
- **A small root-owned helper that hands over an empty mount point below the roots.** No capability for `kingresd`, a free choice of the path within
  the roots; but a second program with root besides the upgrade helper of phase 19 ([ADR 0036](0036-a-root-owned-helper-installs-only-packages-signed-by-a-trusted-release-key.md)),
  whose input comes from `kingresd`. Not chosen.
- **An arbitrary path on the server.** It needs a wider unit and privilege close to root for someone who controls `kingresd`. Not chosen.

## Note of 2026-11-30: later users of the WAL device, and containers

The WAL device is shared by every instance of a server, so WAL that later features keep on it counts against the same device: the archive backlog of
the managed backup (phase 22) and the slots of live transfers (phase 24), both in release 0.4.0. The size check of the design takes a WAL allowance that
those phases fill and bound, and they refuse to switch on where it does not fit the device. In a container (phase 21) this release offers no WAL root:
a pod has one volume at `/var/lib/kingres`, and the console says that the WAL root is not available there. The design
([design/memory-warmup-phase20.md](../design/memory-warmup-phase20.md), section 17) has the details.
