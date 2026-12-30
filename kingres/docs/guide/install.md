<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Installing KingresDB

KingresDB is released for two PostgreSQL majors at the same time. Choose one; a cluster runs one major, and the package manager refuses to mix them.

| | PostgreSQL 18 | PostgreSQL 19 |
|---|---|---|
| Product branch | `kingres-18` | `kingres-19` |
| Git tag of a release | `kingres-<version>-pg18` | `kingres-<version>-pg19` |
| Debian package (Ubuntu 24.04) | `kingres_<version>+pg18-<revision>_amd64.deb` | `kingres_<version>+pg19-<revision>_amd64.deb` |
| Debian package for Debian 12 and Debian 13, since 0.4.0 | `kingres_<version>+pg18-<revision>+deb12_amd64.deb` and `...+deb13_amd64.deb` | `kingres_<version>+pg19-<revision>+deb12_amd64.deb` and `...+deb13_amd64.deb` |
| RPM (RHEL 9 and 10 families, Fedora 44 and 45; one file per system), since 0.2.0 | `kingres-pg18-<version>-<revision><dist>.x86_64.rpm`, `<dist>` = `.el9`, `.el10`, `.fc44` or `.fc45` | `kingres-pg19-<version>-<revision><dist>.x86_64.rpm` |
| Container image | `kingres:<version>-pg18` | `kingres:<version>-pg19` |
| What the server reports | `18.x (KingresDB <version>)` | `19.x (KingresDB <version>)` |

The bases are PostgreSQL 18.7 (`kingres-18`, upstream tag `REL_18_7`) and PostgreSQL 19.0 (`kingres-19`, upstream tag `REL_19_0`, the branch moved from `REL_19_RC2` on 2026-11-22; [../dev/releases.md](../dev/releases.md)).

## Download a release

The current release is KingresDB 0.6.1 (2026-12-31). Install 0.6.1, not 0.1.0, 0.1.1, 0.2.0, 0.2.1, 0.2.2, 0.2.3, 0.3.0, 0.3.1, 0.4.0, 0.4.1, 0.5.0, 0.5.1, 0.5.2, 0.5.3, 0.5.4, 0.5.5, 0.5.6 or 0.6.0: 0.1.0 has a wrong answer of the pushdown of some outer joins (fixed in 0.1.1 and, with a more general rule, in 0.2.0), and 0.2.0 has the faults that the `[0.2.1]` section of [../../CHANGELOG.md](../../CHANGELOG.md) lists as fixed (the preload list of a standby that is copied, the administration grant of a role, pg_cron missing), and 0.2.1 those that the `[0.2.2]` section lists (a change to the settings of a server lost when two writers change them at once, the failed build of the image on a clean cache), and 0.2.2 the one that the `[0.2.3]` section lists (adding a server after a failover failed with `KS001`), and 0.2.3 those that the `[0.3.0]` section lists (a new standby that stayed in the state `creating` after a cut-off copy, and a failover that paused for a connection and waited for an operator), and 0.3.0 those that the `[0.3.1]` section lists (the stored LDAP bind password, the alerts of a server whose home instance is a standby, the lease watchdog after a restart, the stale lock file after a hard stop, a partitioning policy that left a hole, the missing `en_US.UTF-8` locale of the image, and the network access rules of a new cluster on Kubernetes), and 0.3.1 those that the `[0.4.0]` section lists (among them the open alert counts that were always 0, issue 66), and 0.4.0 those that the `[0.4.1]` section lists (among them a single server that could not reach its own node, issue 68, and servers added at the same time that did not trust each other), and 0.4.1 those that the `[0.5.0]` section lists (among them a primary whose postmaster was killed and stayed down, the issues 73 to 82), and 0.5.0 those that the `[0.5.1]` section lists (among them the paused failover of the map group that could not be answered while the leader was gone, issue 83, the catalogs of sharded databases, issue 84, and the database create that waited for ever for a server that holds only standbys), and 0.5.1 those that the `[0.5.2]` section lists (among them the stricter REST server and command line of pull request 93 with its Breaking list, the MCP server and the administration commands of pull request 94, a planned switchover without the long pause, and the log of a new node), and 0.5.2 those that the `[0.5.3]` section lists (among them the package `kingres-cdc` that was never seen, so no Debezium mirror started, and `add_node` that no longer confirmed the prepared transaction of a new node that had `kingres_shard`), and 0.5.3 those that the `[0.5.4]` section lists (among them four findings of the Go standard library fixed by Go 1.27.5, the third review of the whole system, and a stored backup settings document that could not be repaired), and 0.5.4 those that the `[0.5.5]` section lists (among them the console and control-plane fixes found with the screenshots taken on 0.5.4, and the SSL "unexpected eof" lines that `kingres_shard` sessions caused in the logs of the other servers), and 0.5.5 those that the `[0.5.6]` section lists (among them the rebalance that left the buckets of a database on one server, issue 110, a bucket move that failed on PostgreSQL 18, issue 103, a statement that waited about 60 seconds for a server that could not be reached, issue 102, and a change data capture mirror from PostgreSQL 15 or 16, issue 112), and 0.5.6 those that the `[0.6.0]` section lists (among them a returning server that could start its old primary writable, issue 120, a `NULL` of a change data capture source that arrived as the column default, a failover of the map group after which the new primary had no synchronous standby, issue 122, and a failover of a vanished server that started about a minute late), and 0.6.0 those that the `[0.6.1]` section lists (among them a change data capture mirror from PostgreSQL that lost the values of generated columns without a word, every configuration change ending failed after a switchover or a failover while a value was set for a database, and a healthy cluster shown as degraded by every server but the manager leader); they are superseded. Each major has its own release page on GitHub:

| | Release page | Tag |
|---|---|---|
| PostgreSQL 18 | [kingres-0.6.1-pg18](https://github.com/KingresDB/Kingres/releases/tag/kingres-0.6.1-pg18) | `kingres-0.6.1-pg18` |
| PostgreSQL 19 | [kingres-0.6.1-pg19](https://github.com/KingresDB/Kingres/releases/tag/kingres-0.6.1-pg19) | `kingres-0.6.1-pg19` |

Each page carries the Debian package (`kingres_0.6.1+pg<N>-1_amd64.deb` for Ubuntu 24.04, and `kingres_0.6.1+pg<N>-1+deb12_amd64.deb` and `kingres_0.6.1+pg<N>-1+deb13_amd64.deb` for Debian 12 and 13), the RPM package of each target (`kingres-pg<N>-0.6.1-1.el9.x86_64.rpm`, `.el10`, `.fc44` and `.fc45`), the image archive (`kingres-0.6.1-pg<N>-image.tar.gz`, for `docker load`), the manifest `kingres-upgrade-0.6.1.json` that the upgrade from the console reads, and `kingres-SHA256SUMS` with its signed note `kingres-SHA256SUMS.note`. The sums name the files of both majors by their plain names, without a folder. The release pages of 0.1.1 ([kingres-0.1.1-pg18](https://github.com/KingresDB/Kingres/releases/tag/kingres-0.1.1-pg18), [kingres-0.1.1-pg19](https://github.com/KingresDB/Kingres/releases/tag/kingres-0.1.1-pg19)) and of 0.1.0 ([kingres-0.1.0-pg18](https://github.com/KingresDB/Kingres/releases/tag/kingres-0.1.0-pg18), [kingres-0.1.0-pg19](https://github.com/KingresDB/Kingres/releases/tag/kingres-0.1.0-pg19)) are marked as superseded; 0.1.0 and 0.1.1 have no RPM. The files of the standalone verifier were not published again: they stay on the page of `kingres-0.1.0-pg18` (the binaries for linux-amd64, linux-arm64, darwin-arm64 and windows-amd64, `RELEASE`, and the signed sums of the verifier named `kingres-verify-SHA256SUMS` and `kingres-verify-SHA256SUMS.note`).

Check the files before you install anything. Put the downloaded files into one folder, and let `sha256sum` skip the files of the other major:

```
mkdir kingres-0.6.1 && cd kingres-0.6.1
# download kingres-SHA256SUMS and kingres-SHA256SUMS.note here, and the .deb, the RPM or the image archive of your major
sha256sum -c --ignore-missing kingres-SHA256SUMS      # every line that is checked must read OK
sudo apt install ./kingres_0.6.1+pg18-1_amd64.deb
# or: gunzip -c kingres-0.6.1-pg18-image.tar.gz | docker load
```

`kingres-SHA256SUMS` protects against a damaged download. Its note is signed with the release key, which protects against a release page that someone else controls, if you check the note with a verifier you trust and the key from the documentation:

```
kingres-verify release verify --sums kingres-SHA256SUMS --note kingres-SHA256SUMS.note \
    --key <release key> --binary kingres_0.6.1+pg18-1_amd64.deb
```

**From 0.5.0 the checksums are in several signed parts.** A signed note holds at most 32 lines and a release has more files than that, so there is no single `kingres-SHA256SUMS`: each of `kingres-SHA256SUMS-pg18-deb`, `-pg18-rpm`, `-pg18-image`, the same three for `pg19`, and `-manifest` is a sums file with its own signed note (`<part>.note`) and lists the files of one major and one kind. Check a part the same way (`sha256sum -c --ignore-missing kingres-SHA256SUMS-pg18-deb`, then the command above with that part and its note: `--sums kingres-SHA256SUMS-pg18-deb --note kingres-SHA256SUMS-pg18-deb.note`); the loop that checks every part is in [../../verifier/README.md](../../verifier/README.md). The verifiers already published accept these parts unchanged.

Use a `kingres-verify` built from the source of `kingres-18` at or after 2026-11-28 ([../../verifier/README.md](../../verifier/README.md)). The verifier of 0.1.0 refuses file names with a `+` and files over 256 MiB, so it cannot check the packages and images of 0.1.1, 0.2.0, 0.2.1, 0.2.2, 0.2.3, 0.3.0, 0.3.1, 0.4.0 or 0.4.1. The packages and images themselves are not signed, and there is no apt or dnf repository ([../../packaging/README.md](../../packaging/README.md#checking-the-files-of-a-release)). History: the checksums of 0.1.0 (`SHA256SUMS`, with folders) are not signed; those of 0.1.1, 0.2.0, 0.2.1, 0.2.2, 0.2.3, 0.3.0, 0.3.1, 0.4.0 and 0.4.1 are.

The verifier files are signed. Check them with a verifier you already trust (a build of your own, or one from an earlier release) and with the release key printed in [../../verifier/README.md](../../verifier/README.md) and on the wiki page of the verifier, not with a key from the place you downloaded the files:

```
kingres-verify release verify --sums kingres-verify-SHA256SUMS --note kingres-verify-SHA256SUMS.note \
    --key <release key> --binary kingres-verify-linux-amd64
```

The line you want is `VERIFIED`. The `kingres-verify` that the package installs is the same program; the verifier README describes the command and its exit statuses.

## From the Debian package

Supported, on amd64:

| System | File | Since |
|---|---|---|
| Ubuntu 24.04 | `kingres_<version>+pg<N>-<revision>_amd64.deb` | 0.1.0 |
| Debian 12 (bookworm) | `kingres_<version>+pg<N>-<revision>+deb12_amd64.deb` | 0.4.0 |
| Debian 13 (trixie) | `kingres_<version>+pg<N>-<revision>+deb13_amd64.deb` | 0.4.0 |

Take the file of your system: each package is built on its own release and depends on the libraries of that release, so the Ubuntu file does not install on Debian. Other distributions are not tested. Install it with apt so that the run-time libraries come along:

```
sudo apt install ./kingres_<version>+pg18-<revision>_amd64.deb            # Ubuntu 24.04
sudo apt install ./kingres_<version>+pg18-<revision>+deb12_amd64.deb      # Debian 12
sudo apt install ./kingres_<version>+pg18-<revision>+deb13_amd64.deb      # Debian 13
```

**Debian and 0.3.x or earlier.** The `.deb` files of 0.3.1 and earlier were built on Ubuntu 24.04 only and do not install on Debian (`Depends: libicu74 ... but it is not installable`; Debian 12 has `libicu72`, Debian 13 `libicu76`). On Debian use 0.4.0 or later, or the container image, which carries its own libraries and runs on any Docker host.

The Debian packages carry the same layout, service and scripts as the Ubuntu one, and the bundled pgvector, pg_cron and pgaudit (built on that release; a target whose digests are not pinned yet ships without them, and the release notes say so). PostGIS is a separate package, as before. The console upgrade works for a Debian node from 0.4.0 to later releases: the node knows its platform (`deb12-amd64` or `deb13-amd64`) from 0.4.0 on, and the release after 0.4.0 lists the Debian files. The manifest of 0.4.0 itself does not list them (no earlier Debian release exists to upgrade from), so until the next release upgrade with `sudo apt install ./<new file>`.

Install the file that matches the system: the plain name on Ubuntu 24.04, `+deb12` on Debian 12, `+deb13` on Debian 13. The package scripts do not stop you from putting one over another (the maintainer script is told the version that is installed, not the version that arrives, so it cannot tell the targets apart), and `dpkg -i` does not refuse an Ubuntu file over a `+deb12` one of the same revision; the dependencies fail on the wrong system, and the console upgrade refuses a package of another target. A node that was forced onto Debian with the Ubuntu 24.04 package under 0.3.x (it does not install without overriding its dependencies) is detected as `deb-amd64` by 0.3.x and as `deb12-amd64` or `deb13-amd64` from 0.4.0, so after 0.4.0 reinstall it with the package of its own Debian release (`sudo apt install ./<the +deb12 or +deb13 file>`); the data is kept.

What it does:

- Puts the product under `/opt/kingres` and links the commands into `/usr/bin`: `kingresd`, `kingres-verify` and the clients with a `kingres-` prefix (`kingres-psql`, `kingres-pg_dump`, `kingres-pg_dumpall`, `kingres-pg_restore`, `kingres-pg_basebackup`, `kingres-pg_isready`, `kingres-pg_config`). The prefix keeps them apart from the `psql` of the distribution. The server programs (`postgres`, `initdb`, `pg_ctl`) are not on the `PATH`; `kingresd` runs them from `/opt/kingres/bin`. It also installs the root-owned upgrade helper `/opt/kingres/bin/kingres-upgrade-helper` (not on the `PATH`) with the systemd units `kingres-upgrade.socket` and `kingres-upgrade@.service`, and enables the socket: the console upgrade (phase 19) installs packages through it, and only the `kingres` user can connect (`/run/kingres-upgrade/helper.sock`, `root:kingres` 0660). The image has no helper.
- Installs the service `kingres.service` (runs as the user `kingres`, never root) and starts it. The node is then uninitialized and its console listens on `127.0.0.1:8091` only.
- Keeps settings in `/etc/kingres/kingresd.json` and secrets in `/etc/kingres/kingresd.env` (mode 0600). Both are conffiles: your changes survive an upgrade, and a file you delete stays deleted (the package does not make `kingresd.env` again; the service runs without it).
- Keeps all state in `/var/lib/kingres` (the database in `instances/1/pgdata`, the certificates in `pki/`, the audit log). The server log is in `instances/1/pgdata/log/`, and the log of `kingresd` is in the journal (`journalctl -u kingres`).

Then create or join a cluster: [quickstart.md](quickstart.md).

**Only one major per machine.** The package `kingres` has the same name for both majors, and `+pg19` sorts after `+pg18`, so apt would offer one as an upgrade of the other. The package's `preinst` script refuses it before anything is unpacked, when a package or a data directory of the other major is on the machine. There is no procedure yet to move a cluster between majors ([upgrade.md](upgrade.md)).

**Settings you may need to change before the first run:**

| Need | Setting |
|---|---|
| The console reachable from other machines | `KINGRES_LISTEN=0.0.0.0:8091` in `kingresd.env`, and TLS with `KINGRES_TLS_CERT_FILE` and `KINGRES_TLS_KEY_FILE` (readable by the `kingres` user) |
| Setup from another machine while the node is uninitialized | `KINGRES_ALLOW_REMOTE_SETUP=true` (the setup token is still required) |
| Another database port (the distribution's PostgreSQL uses 5432) | `pg-port` in `kingresd.json` |
| Another port for the instance, the standby instances (`standby-port-base`, `standby-port-end`), the console or the internal API | Keep every such port outside the range of source ports of the kernel (`cat /proc/sys/net/ipv4/ip_local_port_range`, usually 32768-60999), or add it to `net.ipv4.ip_local_reserved_ports`: an outgoing connection can hold a port of that range when the instance binds it, and the instance then starts without that address. The defaults (5432, 6432-6930, 8091, 8092) are outside the range, and `kingresd` logs a warning at start for a port that is inside it |
| Several servers | `server-host`, `internal-listen` (the console port plus one; **required on every server, the first one too**, and not set by the container image: without it nothing can be joined, see the troubleshooting entry in [quickstart.md](quickstart.md)), `pg-listen`: see [quickstart.md](quickstart.md) |
| Prometheus scraping | `KINGRES_METRICS_TOKEN` in `kingresd.env`; metrics are at `/metrics` |

All settings of `kingresd`, with their defaults, are listed in [settings.md](settings.md) (`kingresd -h` prints the same list); [../../control-plane/README.md](../../control-plane/README.md), "Configuration", describes how they are read.

**Service control.**

| What | Command |
|---|---|
| Restart everything, database included | `sudo systemctl restart kingres` |
| Restart only the manager; the database keeps running and connections stay open | `sudo systemctl kill --kill-whom=main --signal=SIGTERM kingres` |
| Stop everything | `sudo systemctl stop kingres` |

**Removing.** `apt remove kingres` stops the node and removes the programs; data, settings and the user stay, and installing again brings the same cluster back. `apt purge kingres` also deletes `/var/lib/kingres` (every database of the node, the certificates, the audit log). Take a backup first.

## From the RPM package (RHEL 9 and 10 families, Fedora)

Since 0.2.0 (0.1.0 and 0.1.1 have no RPM). There is one file per system, because each is built in a container of that system and links against its libraries; take the file whose dist tag is yours (`cat /etc/os-release`):

| Your system | File to take (PostgreSQL 18; `kingres-pg19-...` for 19) |
|---|---|
| RHEL 9, AlmaLinux 9, Rocky Linux 9 | `kingres-pg18-<version>-<revision>.el9.x86_64.rpm` |
| RHEL 10, AlmaLinux 10, Rocky Linux 10 | `kingres-pg18-<version>-<revision>.el10.x86_64.rpm` |
| Fedora 44 | `kingres-pg18-<version>-<revision>.fc44.x86_64.rpm` |
| Fedora 45 | `kingres-pg18-<version>-<revision>.fc45.x86_64.rpm` |

amd64 only. Do not take the file of another system: it is neither built nor tested for yours (the programs link against the glibc and the libraries of the system they were built in, and `dnf` checks the library names in the dependencies, not whether another release's build will run). The packages are built and tested on AlmaLinux 9, AlmaLinux 10 and Fedora 44 and 45; Rocky Linux and RHEL are binary compatible with AlmaLinux of the same major, but were not run. Fedora 43 and earlier are not built (a Fedora release is supported for about 13 months). Install it with dnf so that the run-time libraries of the distribution come along; the installation itself needs no network once they are there:

```
sudo dnf install ./kingres-pg18-<version>-<revision>.el9.x86_64.rpm      # or .el10, .fc44, .fc45
```

It does what the Debian package does (same layout under `/opt/kingres`, same commands in `/usr/bin`, the service `kingres.service` enabled and started, the node uninitialized with its console on `127.0.0.1:8091`, settings in `/etc/kingres/` that an upgrade does not overwrite, state in `/var/lib/kingres`), with these differences:

- **The major is in the name**: `kingres-pg18` and `kingres-pg19`. The two conflict, so `dnf` refuses one over the other before it changes anything, and the package also refuses a data directory of the other major that stays after a removal. There is no procedure yet to move a cluster between majors ([upgrade.md](upgrade.md)).
- **Upgrade** is `sudo dnf install ./kingres-pg18-<new>.rpm`; the service restarts, the data is not touched. A settings file you changed is kept; a changed default is written next to it as `*.rpmnew`. After an upgrade of the operating system to the next release (for example Fedora 44 to 45, or AlmaLinux 9 to 10), install the file of the new system: the one you have was built for the old one.
- **Remove**: `sudo dnf remove kingres-pg18` stops the node and removes the programs; data, user and group stay (a settings file you changed stays as `*.rpmsave`, one you did not change is removed with the package). **RPM has no purge**: to delete everything, after the removal, `sudo rm -rf /var/lib/kingres /etc/kingres && sudo userdel kingres` (every database of the node, the certificates and the audit log go; take a backup first).
- **Firewall and SELinux**: the package opens no port; open 8091 (console), 8092 (server-to-server API) and 5432 (database) with `firewall-cmd` where other machines must reach them. The service runs under SELinux in enforcing mode without a policy module of its own (this was derived from the policy of each system, which was read with `sesearch` on all four, and not run with enforcing SELinux). The details are in [../../packaging/rpm/README.md](../../packaging/rpm/README.md).
The RPM carries **pgvector**, **pg_cron** and **pgaudit** like the Debian package and the image (files in `/opt/kingres/extensions/`, notices and SBOMs in `/usr/share/doc/kingres/extensions/`); a release for a system whose digests are not in the registry would ship without them and is refused by the release script unless that is meant. Switching them on is the same as on the other packages: they need their library in the preload list, their settings (pg_cron: three, set on the Configuration page after the first restart) and a database that has sharding on; the order, with the calls, is in chapter 15 of the [operator guide](operator-guide.md) ("Switching on pgaudit and pg_cron").


Check the package with `kingres-verify release verify` and the release key before you install it ([above](#download-a-release)): `--binary kingres-pg18-<version>-<revision>.el9.x86_64.rpm` (the file you took).

## From a container image

The image is `kingres/kingres:<version>-pg18` or `kingres/kingres:<version>-pg19` on [Docker Hub](https://hub.docker.com/r/kingres/kingres) (public) and, from 0.3.1, also on GitHub Packages as `ghcr.io/kingresdb/kingres:<version>-pg18` or `-pg19` (the same image, the same digest; use it where Docker Hub is limited or blocked), and `kingres:<version>-pg18` or `-pg19` when you load the archive of a release or build it yourself. There is no tag without the major. The tags `latest-pg18` and `latest-pg19` follow the newest release (0.5.0 now); a cluster should name the version. **Use 0.5.0:** the older releases have faults that the CHANGELOG lists as fixed in the later ones ([../../CHANGELOG.md](../../CHANGELOG.md)).

**Pull it** (the first way):

```
docker pull kingres/kingres:0.6.1-pg18
docker run -d --name kingres --stop-timeout 120 \
  -p 127.0.0.1:8091:8091 -p 127.0.0.1:5432:5432 \
  -v kingres-data:/var/lib/kingres kingres/kingres:0.6.1-pg18
docker exec kingres cat /var/lib/kingres/setup-token
```

**Check what you pulled.** Each image on Docker Hub is the image of the release archive, and its label `org.opencontainers.image.revision` is the commit of the tag of the release. Compare it with the tag on the release page:

```
docker inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' kingres/kingres:0.6.1-pg18
# the commit of the tag kingres-0.6.1-pg18 for 0.6.1-pg18 and of kingres-0.6.1-pg19 for 0.6.1-pg19
# (for the history: 0.1.1-pg18 gives b70e7d0c90ac8bb31585ac248a848b55a93ae4f2 and 0.1.1-pg19 gives c796d5f43f1b6151e97fbcd4223fda8e7ef96b4f)
```

The label shows which source the image was built from; it is not a signature (the images are not signed, and a registry tag can be moved). To check the bytes, use the archive of the release page and the signed `kingres-SHA256SUMS` (from 0.5.0 its part `kingres-SHA256SUMS-pgNN-image`) ([above](#download-a-release)).

**Offline, or to check the archive first.** Load the image archive of a release ([above](#download-a-release)); the image is then `kingres:0.6.1-pg18`:

```
gunzip -c kingres-0.6.1-pg18-image.tar.gz | docker load
docker run -d --name kingres --stop-timeout 120 \
  -p 127.0.0.1:8091:8091 -p 127.0.0.1:5432:5432 \
  -v kingres-data:/var/lib/kingres kingres:0.6.1-pg18
docker exec kingres cat /var/lib/kingres/setup-token
```

You can also build it from a product branch (`kingres/packaging/docker/build-image.sh --rev kingres-18`; needs Docker).

**Publish the console port and the database port on 127.0.0.1 only, as above.** The image listens on `0.0.0.0:8091` over plain HTTP and accepts setup from other machines (`KINGRES_LISTEN`, `KINGRES_ALLOW_REMOTE_SETUP=true`, `KINGRES_PG_LISTEN=0.0.0.0`); only the setup token guards it. `docker run -p 8091:8091` on a network that is not trusted sends the setup token and the first administrator password in clear text. Bind to `127.0.0.1` as the compose file does, or put TLS in front (`KINGRES_TLS_CERT_FILE`, `KINGRES_TLS_KEY_FILE`). The PostgreSQL port 5432 also listens on `0.0.0.0` inside the container (`KINGRES_PG_LISTEN`): publish it on `127.0.0.1` or on a private network only, and add rules on the network access page before other machines connect.

Open `http://127.0.0.1:8091/`, enter the token and create the cluster. Give `docker stop` time to shut the database down (`--stop-timeout 120`); use a volume with one major only. The image runs as the non-root user `kingres` (uid and gid 10001). A plain `docker run` does not make the root file system read-only or drop capabilities; the compose file does (`read_only: true`, a tmpfs on `/tmp`, `cap_drop: ALL`, `no-new-privileges`), and the compose tests run the image that way. To run it so with `docker run`, add `--read-only --tmpfs /tmp --cap-drop ALL --security-opt no-new-privileges:true`. By default the database accepts no network login: add rules on the console's network access page before other containers connect. The full list of settings, the volume layout and the three-node compose cluster are in [../../packaging/README.md](../../packaging/README.md).


### On Windows

The commands above are for a Linux shell. On Windows (Docker Desktop) three things differ:

- **Git Bash.** Git Bash rewrites an argument that looks like a Unix path into a Windows path, so `docker exec kingres cat /var/lib/kingres/setup-token` fails with `cat: 'C:/Users/.../Git/var/lib/kingres/setup-token': No such file or directory`. Switch the rewriting off for the command, or double the first slash:

  ```
  MSYS_NO_PATHCONV=1 docker exec kingres cat /var/lib/kingres/setup-token
  docker exec kingres cat //var/lib/kingres/setup-token
  ```

  PowerShell and CMD do not rewrite arguments and need no change.
- **Loading the image.** In PowerShell or CMD, `docker load` reads the compressed archive itself; there is no `gunzip`: `docker load -i kingres-0.6.1-pg18-image.tar.gz`.
- **Line continuation.** The backslash at the end of a line is bash only. In PowerShell put the command on one line, or end each line with a backtick. The ports stay bound to `127.0.0.1`:

  ```
  docker run -d --name kingres --stop-timeout 120 -p 127.0.0.1:8091:8091 -p 127.0.0.1:5432:5432 -v kingres-data:/var/lib/kingres kingres/kingres:0.6.1-pg18

  docker run -d --name kingres --stop-timeout 120 `
    -p 127.0.0.1:8091:8091 -p 127.0.0.1:5432:5432 `
    -v kingres-data:/var/lib/kingres kingres/kingres:0.6.1-pg18

  docker exec kingres cat /var/lib/kingres/setup-token
  ```

  (The first form and the second are the same command.) In CMD the continuation character is `^`.

## From source

Two ways: build exactly what a release contains, or build a development tree.

### The release build

On Ubuntu 24.04, as an unprivileged user, with the build packages of `kingres/dev/setup-ubuntu.sh` plus `libsystemd-dev libxml2-dev liburing-dev libnuma-dev uuid-dev dpkg-dev file`, and the pinned Go and Node.js (`kingres/packaging/build/toolchain.sh` installs them and checks their checksums):

```
git clone <repository> && cd <repository>
kingres/packaging/build/toolchain.sh ~/toolchain
export PATH=~/toolchain/go/bin:~/toolchain/node/bin:$PATH

# PostgreSQL 18 (use --rev kingres-19 for PostgreSQL 19; the recipe is the same)
kingres/packaging/build/build.sh --rev kingres-18 --work ~/kingres-build18
kingres/packaging/deb/build-deb.sh --work ~/kingres-build18       # the .deb is in ~/kingres-build18/deb
sudo apt install ~/kingres-build18/deb/kingres_*+pg18-1_amd64.deb
```

`build.sh` exports a clean snapshot of the revision (uncommitted work is never built), builds the server, the clients and every `contrib/kingres_*` extension with meson (optimized, assertions off), builds the console and `kingresd` with the console embedded, builds `kingres-verify`, and stages the tree under `/opt/kingres`. The tree it was given decides the major. Always build from a branch or a commit.

To stay at the staged tree without a package, copy `<work>/stage/opt/kingres` to `/opt/kingres` on a machine that has the run-time libraries and run `kingresd` yourself (`kingresd -data-dir /var/lib/kingres -pg-bin-dir /opt/kingres/bin`). The package does more for you (user, unit, directories), so prefer it.

### A development tree

For hacking on KingresDB, not for running a cluster: [../dev/getting-started.md](../dev/getting-started.md). It builds with assertions, installs into a private prefix and runs the test suites. The extensions need `shared_preload_libraries = 'kingres_shard'` and `max_prepared_transactions` above zero on every node when you run them by hand; `kingresd` sets both on the instances it manages.

## After installing

- Check the version: `kingresd -version`, and `SELECT version();` in `kingres-psql` (the answer ends with `(KingresDB <version>)`).
- The extensions of a database: `\dx` in `kingres-psql`. The five extensions are `kingres_shard`, `kingres_ledger`, `kingres_columnar`, `kingres_sketch` and `kingres_timepart`. When a database is created, `kingresd` creates `kingres_shard` or `kingres_ledger` in it when sharding or the ledger is on, and also `kingres_columnar` and `kingres_timepart` (and the same on a server that is added later). `kingres_sketch` is installed by the task `database.approximateAggregates` ([operator-guide.md](operator-guide.md), section 11) or with `CREATE EXTENSION`. A database made by an earlier version gets `kingres_columnar` and `kingres_timepart` at the first storage or policy operation.
- `kingresd` writes `shared_preload_libraries = 'kingres_shard,kingres_ledger,kingres_columnar,pg_stat_statements'`; a library that the installation has no file for is left out (`kingres_columnar` and `pg_stat_statements` are the optional ones; an instance that has had `kingres_columnar` in its list keeps it, and does not start until the package that has the file is installed). The list takes effect at a restart of the instance; the console's restart of pending instances orders standbys before primaries ([../../packaging/README.md](../../packaging/README.md), "The preload of `kingres_columnar`"). A conversion to columnar storage is refused until every instance of every server has loaded the library.

## If an instance does not start after a restart: "lock file already exists"

**What you see.** After a container was killed or the host restarted (a power cut, `docker kill`, the out-of-memory killer), the container stays unhealthy, the readiness endpoint does not answer, the group shows as degraded and the Query API answers 503. The log of the instance says one of

```
FATAL: lock file "/var/lib/kingres/run/1/.s.PGSQL.5432.lock" already exists
HINT:  Is another postmaster (PID 48) using socket file "/var/lib/kingres/run/1/.s.PGSQL.5432"?
FATAL: lock file "postmaster.pid" already exists
```

**Cause.** PostgreSQL keeps a lock file for its data directory (`postmaster.pid`) and one for its Unix socket (`.s.PGSQL.<port>.lock`). Each holds the process id of the postmaster, and PostgreSQL refuses to start when that id belongs to a process that is alive. After a hard stop the files stay, and where process ids start again from 1 (a container, a rebooted host) the old id can belong to any new process, often one of PostgreSQL's own helpers or of `kingresd`, so the instance never starts although nothing else runs. No data or WAL is damaged.

**What 0.3.1 does.** Before it starts an instance, and before it believes that one is running, `kingresd` reads both lock files and looks at the process they name. It removes a lock only when two things hold. First, no postmaster of the data directory can still be running: the shared memory segment that `postmaster.pid` names (its seventh line) has no process attached; if there is one, or the segment cannot be looked up, nothing is removed. Nothing is removed either if a postmaster accepts a connection on the socket that the lock names (it may run in another namespace), or if the lock names a data directory that cannot be seen from here. Second, the process is proved not to be that postmaster: it is a zombie, or it runs a program that is not PostgreSQL, or its working directory is not the data directory that the lock names (compared by directory identity, not by name). The case of the report is the last one: the id belonged to a helper process of another instance. A process that merely started later than the lock is not taken as proof, because the clock can step. A lock of a live postmaster is never touched, and a file that is not a complete lock is left alone; each removal, and each removal that was held back, is logged as a warning. The image removes the sockets and their locks when the container starts (an instance whose `postmaster.pid` shows a running postmaster is skipped). The Debian and RPM packages keep the sockets in `/run/kingres`, which the system empties at a reboot.

**One data volume, one container.** A data volume (or data directory) must never be shared by two containers or hosts that run PostgreSQL: a process id written in another process id namespace names an unrelated process here, and the shared memory of the other container cannot be seen. PostgreSQL does not protect that case either. Run one instance per volume.

**Recovery on 0.3.0 and earlier (0.3.1 does it for you).** Make sure that no process of the instance runs, move the stale files away (do not delete them until the instance is up), and start again:

- **Image.** Stop the container (`docker stop <container>`; a stopped container runs nothing). Move the files with a throwaway container on the same volume, the same image and the service user:

  ```
  docker run --rm --user 10001:10001 --entrypoint sh --volume <volume>:/var/lib/kingres <image> -c \
    'mkdir -p /var/lib/kingres/stale-locks && mv /var/lib/kingres/run/1/.s.PGSQL.* /var/lib/kingres/stale-locks/'
  ```

  Then `docker start <container>`. If the log names `postmaster.pid` instead, move that file from `/var/lib/kingres/instances/1/pgdata/` the same way. Never move either file while a process of the instance is running.
- **Debian package and RPM.** `systemctl stop kingres`, check with `ps -u kingres -o pid,args` that no `postgres` process is left, move `/run/kingres/1/.s.PGSQL.*` (and, if named in the log, `postmaster.pid` of the data directory) to another directory, then `systemctl start kingres`.

**The status of the cluster.** Until 0.3.1 the overall health looked only at the catalog: a primary that the catalog calls active counted as available even when its instance did not accept connections, so a group could be down while the cluster said `healthy`. From 0.3.1 `getCluster` tries the active primary of every group (a connection, at most every few seconds); a primary that does not answer twice in a row makes the cluster `degraded`, and `critical` when the group holds buckets (they are unavailable). Only a failure of the connection counts (refused, timeout, closed); a refused login, a missing certificate or "too many clients" show that the instance answers.
