<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Upgrade of a cluster from the console: design of phase 19

Status: **proposed**, 2026-11-29. Written after the owner's decisions U1 to U8 ([architecture.md](../architecture.md), "Phase 19: upgrade of a cluster from the console"; [ADR 0035](../adr/0035-a-cluster-upgrade-takes-its-package-from-github-releases-or-an-upload-and-starts-only-at-an-administrators-request.md), [0036](../adr/0036-a-root-owned-helper-installs-only-packages-signed-by-a-trusted-release-key.md), [0037](../adr/0037-the-cluster-trusts-a-set-of-release-keys-rotated-in-the-standard-way-and-added-by-an-administrator.md)). It does not re-decide them. It makes tasks 1 to 14 of the roadmap section concrete, proposes two ADRs for what those three ADRs leave open ([0038](../adr/0038-the-upgrade-helper-takes-the-package-as-a-file-descriptor-on-a-unix-socket-and-installs-its-own-copy.md), [0039](../adr/0039-the-key-set-is-files-owned-by-root-and-a-key-is-endorsed-by-a-signed-statement.md)), and says what exists. Ships with release 0.3.0.

**What exists today (2026-11-29):** this document, the two ADRs, and the helper: code, unit tests and drafts of its two systemd units in [`kingres/verifier/cmd/kingres-upgrade-helper`](../../verifier/cmd/kingres-upgrade-helper/README.md) and [`kingres/verifier/internal/upgrade`](../../verifier/internal/upgrade). Nothing of the control plane, the contract, the console, `kingres-cli` or the packaging is built or edited; those increments wait until the three merges of 0.2.0 have landed (section 15). The helper has never run as root, never run a real `dpkg` or `rpm`, and has had no independent review.

Statements are marked as in the architecture document: sourced facts carry a file name; **[Recommendation]** is a proposal; **[Needs verification]** is a claim not checked yet; **[Owner]** is a question that only the project owner can decide, with the recommended default (collected in section 16).

## 1. The design in ten lines

1. The manager leader fetches the release once (GitHub, or an upload), keeps it in a store of its own, and sends it to every server over the internal mutual-TLS API. **Every server verifies independently**, through its own helper, before anything is installed anywhere.
2. The trust root is a **set of release keys on each server, in files that only root can write**. The key never comes from the place the package came from.
3. **The helper** is a root program started per request by a systemd socket unit. It takes a file descriptor, not a path; makes its own copy; hashes the copy against the signed sums; installs the copy with `dpkg --install` or `rpm --upgrade` with fixed arguments; and refuses everything else.
4. One durable task, `cluster.upgrade`, runs the upgrade: preflight, distribute and verify on every server, a restore point, the routing settings off, then **a step per server** (install, come back), the extensions, the ledger, the settings back, a final check. It can be paused and resumed and survives a change of the manager leader.
5. The leader's server goes **last**. The new version's code runs the end of the task, so **the list of steps is a frozen contract** between versions.
6. Nothing is promised that has not been measured: the **pause of writes** per group is measured first (section 10), a **planned switchover** between two versions is used only if a cluster test shows it safe (section 11).
7. There is **no rollback** in 0.3.0. The **stop state** (section 12) is defined, tested with a fault at every step, and documented; the one point of no return is the first `ALTER EXTENSION ... UPDATE`.
8. A key that is not endorsed by a trusted key needs a **local root step** on each server (U8). An endorsed key is added from the console.
9. The first release with the helper (0.3.0) cannot itself be installed through the helper. **[Owner]** Q1.
10. The tests use a fake release server and run the whole task with a fault at every step under a write load; one recorded run against a real GitHub release is the last gate.

## 2. Sources read

| Source | What it settled |
|---|---|
| [architecture.md](../architecture.md) "Phase 19", [ADR 0035](../adr/0035-a-cluster-upgrade-takes-its-package-from-github-releases-or-an-upload-and-starts-only-at-an-administrators-request.md) to [0037](../adr/0037-the-cluster-trusts-a-set-of-release-keys-rotated-in-the-standard-way-and-added-by-an-administrator.md) | The decisions U1 to U8, the 15 tasks |
| [guide/upgrade.md](../guide/upgrade.md) | What is painful and what works today: no rollback, the extensions updated by hand in every database on every server, the mixed-version window (distributed scans and fan-out writes fail; `enable_pushdown`, `enable_bulk_routing`, `enable_copy_routing` off), no switchover while versions are mixed, `versionMismatch`, the order "a recommendation and not a tested procedure" |
| `verifier/internal/release/release.go`, `info.go`, [verifier/README.md](../../verifier/README.md) "The release key" and "The files of the product" | The sums format (`<64 hex>  <plain name>`, names of letters, digits, `.`, `-`, `_`, `+`, no path), `MaxFile` 1 GiB, `MaxSums` 64 KiB, the signed note over the sums, key name `kingres-verify-release`, the fingerprint is the SHA-256 of the public key, `kingres-verify release verify`; the verifier is standard library only |
| `verifier/internal/signednote`, `edkey`, `safefile` | `signednote.Verify` ignores signatures of unknown keys and refuses a note when a signature of a trusted key does not verify; `edkey.Check` refuses a key of small order; `safefile` opens files without blocking |
| `packaging/release/release.sh`, [dev/releases.md](../dev/releases.md) "The release script" | A release publishes, per major, the Debian package, an RPM per target (`el9`, `el10`, `fc44`, `fc45`), the image archive, and **one** `kingres-SHA256SUMS` + `.note` that lists the files of **both** majors by plain name; signed with one key (`--key-file`); the packages themselves are not signed |
| `packaging/deb/kingres.service`, `preinst`, `postinst`; `packaging/rpm/kingres.spec` (`%pre`, `%post`) | `kingresd` runs as `kingres` with `NoNewPrivileges=yes`, `CapabilityBoundingSet=` empty, `ProtectSystem=strict`, `ReadWritePaths=/var/lib/kingres`; `ExecStop` stops the instances with a fast shutdown while the lease is still renewed; the package refuses the other PostgreSQL major in `preinst` / `%pre`; an upgrade restarts a running service (`deb-systemd-invoke restart` / `systemctl try-restart`) and leaves a stopped one stopped; the RPM copies the Debian unit |
| `packaging/rpm/README.md` "SELinux" | `kingresd` runs as `unconfined_service_t` because its `bin_t` file is executed by `init_t`; `/opt/(.*/)?bin(/.*)?` is `bin_t`; not verified by running (WSL2 has no SELinux) |
| `control-plane/internal/task/task.go` | The task engine: `Definition.Dynamic` (a step list built from the input), `Step.Run`, `Pause`/`Skip`, `Env.SetMark`/`ReadMark`, `Definition.Committed` (a task past its point of no return is paused, never failed or cancelled), `NonIdempotent` + `Recover`, a lease with a fencing epoch that another leader takes over, one active task per subject |
| `control-plane/internal/sysdb/migrations/0016*.sql`, `0046*.sql` | The exclusions between tasks are triggers in the system database under one advisory lock (`KX001` to `KX009`); a failover is never refused for another task, because it keeps the cluster available |
| `control-plane/internal/internalapi/internalapi.go` | The server-to-server API: client certificate only, a fixed table of calls with a policy (`LeaderOnly`, `AnyPeer`, `ToLeader`), "never executes a path or program name from a request", internal version `1` bumped only for an incompatible change |
| `control-plane/internal/relay/relay.go`, `internal/staging`, [ADR 0027](../adr/0027-transfers-are-staged-encrypted-files-run-as-the-requesting-role.md) | The streaming relay (a frame, then raw bytes, 64 KiB segments, an idle timeout, no size limit on the body) used by the data uploads and downloads; the staging store (encrypted at rest, quota and free-space reserve, a janitor that deletes only what has no row) |
| `control-plane/internal/monitor/versions.go`, `kinds.go` | `versionMismatch`: the manager leader compares KingresDB, PostgreSQL and extension versions of the servers that answer |
| `control-plane/internal/ops/ext_tasks.go`, `extupdate.go`, `ledger_client.go`; `api/openapi.yaml` (`installDatabaseExtension`, the text of `extension.update`) | The task `extension.update` has a step "Take a restore point" (a coordinated restore point of every group); `ALTER EXTENSION ... UPDATE` runs on every server; `ledger.upgrade` is a task of every server; `KindLedgerUpgrade` |
| `control-plane/internal/extregistry/preload.go` `RestartOrder`; [design/config-phase13.md](config-phase13.md) | The restart order of the preload list: standbys before primaries when a library is added, the map group last |
| [architecture.md](../architecture.md) "Part 1: every server hosts a primary (chained placement)", [ADR 0011](../adr/0011-replica-count-per-cluster.md) | Server *i* is the primary of group *i* and a standby of its neighbour; replica count per cluster, durability per database |
| `contrib/kingres_shard/kingres_shard--0.10.sql` `kingres.check_cluster()`; `contrib/kingres_shard/src/kingres_shard.c` | `check_cluster` exists (a table function of findings); `kingres_shard.enable_pushdown`, `enable_bulk_routing`, `enable_copy_routing` are `PGC_USERSET` settings |
| `control-plane/internal/pgconfig/policy.go` | The three routing settings are not in the refusal tables of the configuration push (they are not refused by name) |
| `control-plane/cmd/kingres-cli/README.md`; `api/openapi.yaml` (`createDataUpload`, `uploadDataChunk`, `listTasks`, `getTask`, `cancelTask`) | The CLI covers every operation of the contract (a test checks it); the shape of a chunked upload; there is no REST pause or resume of a task today |

## 3. Parts and trust boundaries

```
 GitHub (not trusted)          administrator (console, REST, kingres-cli)
      |  https                          |  https, kingres_admin
      v                                 v
 +-----------------------------------------------------------+
 | manager leader: kingresd (user kingres, no privileges)     |
 |   fetch / upload -> store /var/lib/kingres/upgrade        |
 |   task cluster.upgrade                                     |
 +--------------------------+--------------------------------+
        internal API, mTLS  |  (a stream of the file, then calls)
                            v
 +-----------------------------------------------------------+
 | every server: kingresd (user kingres)                      |
 |   store, then a request to the local helper                |
 +--------------------------+--------------------------------+
     Unix socket root:kingres 0660, peer uid, a file descriptor
                            v
 +-----------------------------------------------------------+
 | kingres-upgrade-helper (root, one process per request)     |
 |   key set (root-owned files), sums + signed note,          |
 |   copy + hash, dpkg / rpm with fixed arguments, audit      |
 +-----------------------------------------------------------+
```

What each party is trusted with:

| Party | Trusted to | Not trusted to |
|---|---|---|
| GitHub and the network | carry bytes | say what a file is; supply a key |
| the manager leader's `kingresd` | decide when an upgrade runs, move bytes, show what the helpers say | make a server trust a key without an endorsement; install anything that a trusted key did not sign |
| a server's `kingresd` | pass a file to the helper | the same |
| the helper | the decision to install | anything outside its list of operations |
| the administrator (`kingres_admin`) | start, pause, cancel; add an **endorsed** key; retire a key | become root on a server (U8) |
| root on a server | add a key that is not endorsed, by the local step | |

A compromised `kingresd` or a stolen administrator session can start an upgrade to a **newer package that a trusted key signed**, which is what the administrator can do already, and can retire keys, which can stop an upgrade and not start one. It cannot make a server install anything else.

## 4. Task 1: the source

**Who fetches and how the package reaches every server.** The manager leader fetches once (a [Recommendation] of the roadmap that this design confirms: every server fetching needs outbound access on every server, asks GitHub many times, and can end with different files). It keeps the files in an **upgrade store** and sends them to every server (section 6); every server verifies on its own (section 5).

**What is fetched.** For a cluster of PostgreSQL major *M* and version *V*: the release `kingres-V-pgM` (the tags are listed in [dev/releases.md](../dev/releases.md)); `kingres-SHA256SUMS` and `kingres-SHA256SUMS.note`; and for each platform in the cluster the package of that platform: `kingres_V+pgM-R_amd64.deb`, or `kingres-pgM-V-R.<target>.x86_64.rpm` for `el9`, `el10`, `fc44`, `fc45`. A platform is known from the helper's `status` of each server (the installed package name and release). A server that runs from the container image has no helper; the console reports its version and says the image has to be replaced; a cluster with such a server is not upgraded from the console (**[Recommendation]**, [Owner] Q5).

**The GitHub client** (in the control plane, standard library):

- `GET https://api.github.com/repos/KingresDB/Kingres/releases` with an `If-None-Match` ETag, so that an unchanged answer is a `304`. A release is **offered** only when it is not a draft and not a pre-release, its tag matches `^kingres-([0-9]+\.[0-9]+\.[0-9]+)-pg(18|19)$` with the cluster's major, and its version is newer than the oldest server's. The repository is a constant, not a setting. **[Needs verification]** against GitHub's documentation in the increment C1: the rate limit of unauthenticated requests and whether a `304` counts against it; the shape of an asset's download address.
- Downloads go to the asset address of the release (the same repository). HTTPS only; at most 5 redirects; **the connection is refused when the address resolved is loopback, private, link-local or unique-local**, so that a redirect cannot make the leader call the inside of the network (when a proxy is configured, the proxy makes the connection and this rule is not applied; the proxy is set in `kingresd.env`, which only root writes, not in a cluster setting). Sizes: a package at most 1 GiB (`release.MaxFile`), the sums and the note at most 64 KiB; a release at most 4 GiB in the store. A timeout of the whole download and an idle timeout. What GitHub says is not believed: the name must be a name of section 5, and the hash is checked against the signed sums after the download.
- **The check.** A scheduled job of the leader asks for the releases at the interval of the setting (default **[Owner]** Q2: off until an administrator switches it on; "check now" always works; minimum one hour). A newer release raises the alert `upgradeAvailable` (information) and is shown on the Upgrade page. A request shows the address of the cluster to GitHub; both that and the rate limit are said in the guide.
- **The fetch** is a short task `upgrade.fetch` (a step per file), started by an administrator. Nothing is fetched by itself unless the setting `fetchEnabled` is on (then only after a check found a release), and nothing is ever installed by itself (U5).

**The upload (U6)** is the same store filled by hand: one upload per file (the sums, the note, one package per platform in the cluster), the chunked shape of `createDataUpload` / `uploadDataChunk` over the streaming relay (a server that is not the leader forwards the stream to the leader). The sums and the note come first and are verified (section 5); a package whose name the sums do not list is refused at the upload. A run uses one source; mixing fetched and uploaded files of one release is refused.

**The store.** `/var/lib/kingres/upgrade/<version>-pg<M>/<plain name>` on every server (the directory `kingres` already owns and may write: `ReadWritePaths=/var/lib/kingres`), mode 0700, a quota and a free-space reserve in the manner of the transfer staging (`internal/staging`), and a janitor that deletes only files of a release that no unfinished task uses and that are older than the retention (**[Owner]** Q12: removed when the run ends, and after 7 days otherwise). The metadata is a table of the system database (release, source, time, the hash of the sums, who fetched or uploaded). The files are public software and are not encrypted at rest (unlike the transfer staging, whose files are user data).

## 5. Task 2: verification before anything is installed

**Layers, and who does each.**

| # | Check | By | Authority? |
|---|---|---|---|
| 1 | The name of every file is a plain name of a package of this platform (letters, digits, `.`, `-`, `_`, `+`; the fixed pattern of section 8) | the control plane at fetch and upload; the helper again | the helper |
| 2 | The signed note of `kingres-SHA256SUMS` verifies with **a trusted key that is not retired**, its text is exactly the sums, the sums are well formed | the helper (`verify`, `install`) on every server, and the leader's own helper before it distributes | the helper |
| 3 | The SHA-256 of the file is the one on its line of the sums | the receiving `kingresd` as an early check; the helper on **its own copy** | the helper |
| 4 | The package's own metadata (`dpkg-deb --show`, `rpm --query --package`) says the name, version, revision, release and architecture of its file name | the helper | the helper |
| 5 | The same PostgreSQL major as installed, the same platform, **strictly newer** | the preflight (early, readable reasons); the helper | the helper |

The key set is read by the helper from root-owned files (section 7); **the key never comes from GitHub or from the files of the release.** A release whose note verifies with no trusted key is refused with the code `E_NOTE_SIGNATURE`, and the console says which servers refused it and why (a server that does not trust the key that signed it, in the middle of a rotation, is the case of section 7). The helper's `verify` is the "verified on this server" that the console shows, with the fingerprints of the keys that signed (`signed_by`); it installs nothing.

**What the release signs.** The release signs the sums file, not each package ([dev/releases.md](../dev/releases.md)); the sums file lists the files of both majors and every RPM target, so a package is found by its plain name. A sums file of 0.1.0 is unsigned and has paths; the console does not offer a release older than 0.1.1, and an upgrade from the console starts at 0.3.0 (the first with the helper).

**An upgrade manifest.** The preflight has to know things about the *new* release that the *old* code cannot read from a package: the lowest version it may be upgraded from, the default version of every extension and the first version it can update from, whether the preload list changes (section 9), the lowest helper version it needs, and a link to the notes. **[Recommendation]** (it is not in the three ADRs and needs the owner's agreement, Q4): the release publishes a small file `kingres-upgrade-<version>.json` (strict, versioned format) **listed in the signed sums like any other file**, so the signature covers it; the helper's `verify` accepts that one more name (a small change, increment H2), and `kingresd` reads it after the helper verified it. The old code refuses a manifest whose format version it does not know and says that the release needs the manual procedure. Without the manifest the preflight can check only what the installed version knows.

## 6. Task 3: distribution to every server

New calls of the internal API (additive; the internal version stays `1`, as `/forward-stream` was added), each in the table `Calls` with a policy and none taking a path or a program name:

| Call | Policy | Does |
|---|---|---|
| `POST /upgrade/receive` | `LeaderOnly` | A frame (release, plain file name, size, SHA-256 from the sums), then the raw bytes, through the relay's copy loop. The server writes `<name>.part`, checks the size and the hash, renames. Nothing is buffered beyond a segment; an idle timeout. |
| `POST /upgrade/verify` | `LeaderOnly` | Opens the stored file and asks the local helper for `verify`. Returns the helper's answer (code, `signed_by`). |
| `GET /upgrade/status` | `LeaderOnly` | The helper's `status` (installed package, key set), the files in the store, free space, and, for a request key, the state of that request. |
| `POST /upgrade/install` | `LeaderOnly` | Opens the stored file and asks the local helper for `install` with a request key. **It returns when the helper answers, and the caller does not depend on that**: the service restarts inside the install, so the leader asks `status` with the same request key until the server is back. |
| `POST /upgrade/keys` | `LeaderOnly` | `key-add` and `key-retire` to the local helper. |

The leader sends the files **to every server before any install** (a step per server), so that a server that cannot receive or that refuses the file stops the run when nothing has changed. Each file is read from the store and streamed once per server; a restart of the leader resumes at the first server that has not got the file (the receiver's `.part` is discarded, the file is sent again; a package is at most 1 GiB, the transfer is bounded by the idle timeout). Disk: the preflight checks, on every server, free space of at least the size of the files plus the helper's copy plus a reserve in the store, in `/var/lib/kingres-upgrade` and in `/opt`.

**Calls are frozen once released.** During the run the leader is old and the servers it has upgraded are new: a new `kingresd` must keep serving the calls of this table as they are, and the leader of 0.3.0 can drive servers of the next version. A change that breaks them needs a new internal version and a note in the manifest.

## 7. Task 4: the trusted key set

Stored and checked as in [ADR 0039](../adr/0039-the-key-set-is-files-owned-by-root-and-a-key-is-endorsed-by-a-signed-statement.md): shipped files `/opt/kingres/share/release-keys/<fingerprint>.key` (the package), added `/var/lib/kingres-upgrade/keys/<fingerprint>.key` and `.retired` markers (the helper), trusted = shipped + added - retired. The first key is the project's release key published in [verifier/README.md](../../verifier/README.md) and the wiki page "The Verifier" (fingerprint `81ac03cf...`).

| Case | What happens |
|---|---|
| **Ordinary rotation** | Release N is signed with the current key and ships the next key in its key directory. After N is installed a server trusts both. Release N+1 is signed with both keys for an overlap (**[Owner]** Q7: at least two releases; the release process, not the console, decides), then with the new one only. A server that skips releases can fail to verify one that is signed only by a key it has not seen: it then needs the intermediate release, or the local step. No action by an administrator. |
| **Adding an endorsed key** | The project publishes, with the new key, `kingres-release-key-endorsement` signed by a key servers already trust. The administrator pastes or uploads the key and the endorsement in the console, REST or `kingres-cli`; the console shows the **fingerprint** and the administrator confirms it against the project's publication; each server's helper adds it through `key-add` (it verifies the endorsement itself). Shown as *endorsed*, with who signed. Audit event. |
| **A key that is not endorsed (U8)** | Recorded by the control plane as **pending**; trusted by no server. The console says that root must run, on each server, `kingres-upgrade-helper keys add-local --key-string K` and shows the command, the fingerprint and the warning that the fingerprint is then the only check. The per-server state (pending, trusted) comes from each helper's `status`. A release that only the pending key signed is **not offered** on the Upgrade page, and a server that has not accepted the key refuses it with `E_NOTE_SIGNATURE`. |
| **Retirement** | An administrator retires a key (console, REST, CLI) or root does it locally. A retired key verifies nothing and endorses nothing; the last trusted key cannot be retired. A release signed only by it is refused. |
| **Compromise** | The project announces it in the verifier README and the wiki, with the new key and its fingerprint. The new key is **not endorsed** (the old key is not to be believed), so each server needs the local step; then the operator retires the compromised key everywhere. A release signed with the compromised key before the retirement is accepted by a server that still trusts it: this is the exposure, and why the announcement says to retire first. |
| **Loss of the key** | The same as compromise without the urgency. |

The release side (increment R1): the release tool signs the sums with more than one key (`kingres-release-tool sign` with two key files writes two signature lines, as `TestTwoSignaturesOverlap` of the helper shows the note format allows), `kingres-release-tool endorse` makes the endorsement (`upgrade.SignEndorsement` is the function), `release.sh` takes several `--key-file`, ships the key directory into both packages, and verifies the result with the helper's own `verify` in a test.

## 8. Task 5: the helper

The helper is built, reviewed in this part and documented in its [README](../../verifier/cmd/kingres-upgrade-helper/README.md); [ADR 0038](../adr/0038-the-upgrade-helper-takes-the-package-as-a-file-descriptor-on-a-unix-socket-and-installs-its-own-copy.md) records the decision. In short:

- **Where.** `kingres/verifier/cmd/kingres-upgrade-helper` and `kingres/verifier/internal/upgrade`: the helper must verify with the code that signs (`internal/release`, `signednote`, `edkey`, `safefile`), and Go does not let another module import `internal` packages, so a separate module would copy about 900 lines (`signednote`, `release`, `edkey`). Standard library only; about 1,700 lines without comments and blank lines, the part to read being `helper.go` (`pkg`, `install`) and `keys.go`.
- **How `kingresd` asks.** A Unix socket `/run/kingres-upgrade/helper.sock`, `root:kingres`, mode 0660, started by `kingres-upgrade.socket` (`Accept=yes`): one helper process per connection, none between upgrades. The helper reads `SO_PEERCRED` and accepts only the uid of the user `kingres`. A request is a length-prefixed JSON frame (at most 256 KiB, unknown fields refused) and **one file descriptor** (`SCM_RIGHTS`). The operations are `status`, `verify`, `install`, `key-add`, `key-retire`; nothing else exists. **No field is a path, a program name or an argument.**
- **The only actions.** On Debian: `dpkg --install --force-confdef --force-confold --refuse-downgrade <copy>`; on the RPM targets: `rpm --upgrade <copy>`; and read-only queries (`dpkg-query`, `dpkg-deb --show`, `rpm --query`). Absolute paths, no shell, empty standard input, a fixed environment. The kind is chosen when the helper is built (`-X main.packageManager`), not by a request. `dpkg` and `rpm` have no network. **[Owner]** Q3: `dpkg`/`rpm` and not `apt-get`/`dnf` (the package tests use `apt-get` and `dnf` today, so one test of increment T2 installs with the helper's own commands).
- **What it refuses**, in order, with a code each: the caller (`E_PEER`); a request that is not well formed (`E_REQUEST`); a file name that is not a package name of this system (`E_NAME`); an unreadable or empty key set (`E_KEYS`); a note that is malformed, signed by no trusted key, or signing other text (`E_NOTE_MALFORMED`, `E_NOTE_SIGNATURE`, `E_NOTE_TEXT`); sums that are not well formed (`E_SUMS`); a name that is not listed (`E_NOT_LISTED`); no installed package (`E_NOT_INSTALLED`); another PostgreSQL major, another distribution release, a package that is not strictly newer (`E_MAJOR`, `E_PLATFORM`, `E_NOT_NEWER`: a downgrade, a replayed older package, a reinstall); a descriptor that is not a regular, non-empty file of at most 1 GiB (`E_FILE`, `E_TOO_LARGE`); another request running (`E_BUSY`), an earlier run that died (`E_INTERRUPTED`), no space (`E_SPACE`); a copy whose hash is not the listed one (`E_HASH`); a package whose metadata disagrees with its name (`E_METADATA`); a request key reused for another file (`E_REQUEST_KEY`); a failed install or one whose result is not the candidate (`E_INSTALL`, `E_POSTCHECK`); and for keys `E_KEY_INVALID`, `E_KEY_NOT_ENDORSED`, `E_KEY_EXISTS`, `E_KEY_UNKNOWN`, `E_LAST_KEY`. A refusal before the copy changes nothing.
- **Privilege handling.** The helper starts as root from its unit and does not drop privileges (the package manager needs them). It reads from a descriptor it was given; it writes only under `/var/lib/kingres-upgrade` (root, 0755; `incoming/` 0700; the records 0600), the audit log and what the package manager writes. It never kills a package manager that has started. It runs the maintainer scripts only through `dpkg` or `rpm`.
- **What it logs.** One JSON line per request in `/var/lib/kingres-upgrade/audit.log` (append only, 0644) and in the journal: time, operation, request key, peer uid and pid, the plain file name, the SHA-256 from the sums, the keys that signed, installed and candidate package, the code, a fixed message, the duration; an install writes a `started` line first. Text of a request is reduced to printable ASCII and 64 characters. It holds no key and no package content. `kingresd` copies the answer into the audit log of the cluster (section 13).
- **Units.** Drafts in `packaging-draft/` of the helper's directory: `kingres-upgrade.socket` and `kingres-upgrade@.service` (`PrivateNetwork`, `PrivateTmp`, `ProtectHome`, a capability bounding set that `dpkg` and `rpm` need, and no `ProtectSystem` because the package manager writes to `/usr`, `/opt`, `/etc` and `/var`). The unit is not part of `kingres.service`, and the maintainer scripts only `daemon-reload` it: the package restarts `kingres.service` in the middle of the install the helper is running.
- **What the packages must install** (increment P1; not done, `kingres/packaging` is not edited): the helper in `/opt/kingres/bin` (not `libexec`: the RPM policy labels `bin` directories `bin_t`, which is what gives the service the same domain transition as `kingresd`); the two units; the key directory with the keys; `/var/lib/kingres-upgrade` (`%dir` in the RPM, `install -d` in the `postinst`); the socket enabled and started in `postinst` and `%post`. The package must not own `/var/lib/kingres-upgrade/keys`.
- **SELinux** (RPM): `kingresd` is `unconfined_service_t`, so it may connect to the socket; the helper, executed from a `bin_t` file by `init_t`, takes the same domain. Not verified by running (the build machine has no SELinux); the increment H1 adds the check to the analysis script.

**Review points** for the independent reviewer (ADR 0036 requires one before release): the order of the checks in `pkg` and `install`; that nothing a request says reaches a path or an argument (`req.FileName` is used for a path inside a fresh root directory only after it matched a pattern with no separator); the copy-then-hash-then-install sequence and that `Describe` and `Install` receive the copy; the private directory and its removal on every exit; `ReadRequest` (one message, descriptors closed, a length bound); the idempotence (a record `done` answers a replay, `running` is never repeated); `OwnerRootOnly` and the key file checks (names, links, `.tmp-` leftovers); `edkey` use; the `Newer` rule and the two installed-version parsers; that `ExecRunner` runs only the argument lists of `Dpkg` and `RPM`; the units' capability list and that `kingres-upgrade@.service` survives the restart of `kingres.service`; the first-install story (the helper is not there yet).

## 9. Tasks 6 and 7: preflight and the run

**The task.** Kind `cluster.upgrade`, subject `cluster/upgrade` (one unfinished upgrade at a time through `task_one_active_per_subject`), input: the target version, the source (fetch or upload), the list of servers **in the order decided at the start**, the platform of each, the request keys, and what the administrator confirmed (the backup, the groups whose outage is accepted). Registered with `Definition.Dynamic` (a step per server), `Committed` (section 12), and an `OnFail` that touches nothing.

**Exclusion.** A new migration (placeholder number; the next free after 0046 at the time of the merge) adds a trigger in the manner of `0016` and `0046`: while a `cluster.upgrade` is pending, running or paused, no other task starts except the tasks that cannot change placement or availability (the read-only ledger verification and digest tasks, and **the automatic failover and the restore of preferred primaries**, which keep the cluster available and are never refused, as `0046` says); and `cluster.upgrade` does not start while another task of the refused kinds is unfinished (two new exclusion codes, the next free `KX010` and `KX011`, which `task.IsExclusionCode` has to learn). The steps that change settings or update extensions call the same code the tasks call, **inside this task** (the way the extension step of the phase 15 tasks does), and do not submit tasks of their own.

**The preflight** is a dry run: `POST` with the target returns a list of checks, each `ok`, `warning` or `blocked` with a reason, and the same list is run again as the first step of the task. A `blocked` check refuses the start.

| # | Check | Source |
|---|---|---|
| P1 | Every server answers and is healthy; no server is in a failover or has a lost lease | the servers' status, the leader's view |
| P2 | Every server has a helper of at least the version the release needs, and `status` shows a trusted key that signed the sums | `GET /upgrade/status`, `verify` |
| P3 | Every platform in the cluster has its package in the store, verified; no server runs from the container image | the store, the helpers |
| P4 | The target is newer than every server; a server already at the target is skipped (a run is **idempotent by target version**); no server is newer than the target; the lowest version is at least the manifest's `min_from` | versions, the manifest |
| P5 | No unfinished task that the exclusion refuses (listed by kind); no rebalance, table operation, export, import, failover or switchover | the task table |
| P6 | `kingres.check_cluster()` is clean in every distributed database (run on the map group primary of each); no critical alert; every group that commits synchronously has its standby in sync | `check_cluster` ([kingres_shard--0.10.sql](../../../contrib/kingres_shard/kingres_shard--0.10.sql)), the replication state |
| P7 | An update path exists for each installed extension version in each database to the version the release ships | the manifest against the databases (the registry's check in `extension.update` is the model) |
| P8 | Disk space on every server (section 6) | `GET /upgrade/status` |
| P9 | **Outage:** for every group, whether a restart of its primary server is an outage (no standby, or the standby is not in sync), with the pause measured in section 10 shown as the expectation. A group whose outage the administrator did not accept is `blocked` (**[Owner]** Q16) | topology, durability |
| P10 | The release does not change the preload list in a way that needs an ordered restart (the manifest says so); if it does, the console says to use the preload task and the manual procedure | the manifest |
| P11 | The administrator confirmed that a backup exists and is restorable (the task does not check) | the request |
| P12 | Nothing else changes the helpers: no key operation is running | the lock |

**The steps** (frozen names, parameterised by server id; section 12 explains why):

1. `Preflight` (again, now authoritative).
2. `Receive and verify on <server>` for every server: stream the files, then the helper's `verify`. Any refusal stops the run **before anything is installed**.
3. `Take a restore point` (the step of `extension.update`: a coordinated restore point of every group; its name is the detail).
4. `Switch the routing settings off` (`kingres_shard.enable_pushdown`, `enable_bulk_routing`, `enable_copy_routing` on every server, reload; the previous values go into the task's mark). **[Needs verification]** that the push of the configuration of phase 13 accepts these three settings (they are user settings of the extension and not in `policy.go`'s refusals) and reverts to the previous values; if it does not, the step needs a small operation of its own, which C2 decides.
5. For each server, in order: `Install on <server>` (the helper's `install` with the request key `upgrade-<task id>-<server>`; at-least-once, safe because a request key that is done is answered without installing again), then `Wait for <server>` (the instance is ready, its standbys stream, `kingresd` reports the target version, the alert of a lost lease is gone).
6. `Mark: packages done` (`Env.SetMark`; after this nothing is cancelled, section 12).
7. `Update the extensions`: in every database on every server, in the order of [guide/upgrade.md](../guide/upgrade.md), `ALTER EXTENSION ... UPDATE` through `ApplyExtensionInstall` (the paths that exist today: `kingres_shard` any earlier version to the current, `kingres_ledger`, `kingres_columnar` before `kingres_timepart`, `kingres_sketch`); idempotent per database and server; progress is the task's detail.
8. `Upgrade the ledger` where a ledger exists (the code of `ledger.upgrade`, `KindLedgerUpgrade`).
9. `Switch the routing settings back` to the recorded values.
10. `Final check`: wait for `versionMismatch` to clear (the leader's check), `check_cluster()` clean in every database; then the run is `done`.
11. `Clean the store`.

**The order of the servers.** [guide/upgrade.md](../guide/upgrade.md) says "servers that hold only standbys first, the manager leader last", and the roadmap makes it a tested procedure. In the chained placement every server is the primary of its own group (architecture.md line "Chained"), so **no server holds only standbys** unless the cluster has servers beyond the groups; the rule then selects nothing. This design orders: the manager leader's server last; before it the servers by ascending number of primaries they hold, then by id. Every restart of a server pauses its own groups' writes and those of the groups it is the synchronous standby of (section 10). **The order of the preload restart cannot be copied:** `extregistry.RestartOrder` puts the standbys of a group before its primary when a library is added, and a restart of a whole server restarts all of its instances, so the constraints "the server that holds the standby of group *g* before the server that holds its primary" form a cycle in the chained placement (server 2 before 1, 3 before 2, ..., 1 before *N*). A release that adds a library to the preload list must say so in its manifest (P10) and is not upgraded from the console in 0.3.0; for the usual release, the primary and the standby of a group run different package versions for a while, which PostgreSQL's physical replication allows for the minor versions the package carries **[Needs verification]** for each PostgreSQL minor (the cluster tests of T1 run a pair of servers across the minor in the package).

**Pause and resume.** A step returns `task.Pause(reason)` when a server does not come back within the timeout (**[Recommendation]** 15 minutes, tuned by the measurement), when the helper refuses with a code that an operator can fix (for example `E_SPACE`), or when an extension update fails on a node; the administrator can also pause between steps. A paused task keeps its steps, releases its lease and is resumed by the leader from the step that paused (the step is idempotent). New REST operations `pauseUpgrade` and `resumeUpgrade` (there are none for tasks today); cancel is `cancelTask` as for other tasks (section 12 for what it leaves).

**A change of the manager leader.** The task is a row; its lease is taken over by the new leader, which resumes at the first step not done (`internal/task`). The leader's own server is upgraded last, so the leader's `kingresd` restarts inside the step `Install on <leader server>`: the lease expires, another server leads (or the same one, after its restart), and the step is run again: the helper answers from the record of the request key (`done`) and the step goes on to `Wait`. **The new leader runs the rest of the task with the new code.** The steps after the leader's restart (extensions, ledger, settings, final check) are therefore the **new version's** code, which is what is wanted (it knows the new extensions); and the recorded step list must match the new code's list: see section 12, "the frozen list".

## 10. Task 8: the pause of writes (U3): what to measure first

**What a restart is.** A package upgrade restarts `kingres.service`, and with it the database of the server: `ExecStop` stops the instances with a fast shutdown while the lease is still renewed (so the watchdog stands down: [packaging/deb/kingres.service](../../packaging/deb/kingres.service)), the unit starts again, `kingresd` starts the instances, the standbys reconnect. For a server in the chained placement that is a restart of the primary of its own group and of the standby of its neighbour's. Writes to the group are paused for the length of the shutdown, the start and the time until the lease is held again. For a group that commits synchronously, a restart of its standby's server stalls its commits as well until the standby streams again (**[Needs verification]**: the behaviour for each durability setting of ADR 0011; and whether a restart triggers an automatic failover when it takes longer than the lease).

**The measurement (increment M0, before the console promises anything).** A write load in the cluster rig (one writer per group, each inserting a row with a unique id and recording the acknowledged ids and the time of each acknowledgement and of each error, and a probe every 10 ms), the package upgrade of one server from the previous release to the next, and for each group:

- the **pause**: the longest gap between two acknowledged writes, and the number of errors the clients saw (the router's retries included);
- its parts: the shutdown (the checkpoint at the fast shutdown, which grows with the dirty buffers), the unpack, the start, recovery (none after a fast shutdown, but measured), the time until the lease is held, the time until the standbys stream;
- for a synchronous group, the stall while its standby's server restarts;
- **no acknowledged write is lost** (every acknowledged id is there afterwards), on both majors, on the Debian package and on one RPM target, with a small and a large dataset, with one and with two standbys, and with a package that changes the PostgreSQL minor.

The numbers go into [guide/upgrade.md](../guide/upgrade.md) as a table and into the preflight's P9 as the expected pause. **[Owner]** Q8: whether a bound is set (for example "refuse when the expected pause is above a limit the administrator sets"); the recommendation is no fixed bound, only the numbers and the explicit acceptance of the outage of a group that has no synchronous standby.

## 11. Task 9: a planned switchover between two versions (U3): what must be measured

The idea: move the primary of the group of server *S* to its standby before *S* restarts, so that the pause of that group is the switchover and not the restart. The guide forbids it while versions are mixed, for a defect of the **older** version: a server of the older version does not honour the request to read the proof of a stop alone, and a repeated read can release a lease that the switchover just took; the leader logs "failover: the server of the old primary did not honour the request for the proof alone" ([guide/upgrade.md](../guide/upgrade.md)). So whether it is safe is a property of the pair *(from version, to version)* of the two servers involved, and it is decided by tests, not by this document:

1. Which released versions honour the request (read the failover code of each; the answer is a table, **[Needs verification]**).
2. For each pair of the matrix (old primary with new standby, new primary with old standby, both orders) a cluster test of a planned switchover under the write load of section 10, with a fault at each step of the switchover (the test of `restorePreferredPrimaries` is the model): no acknowledged write is lost, no group has two primaries, the lease is never released by the repeated read.
3. Whether the switchover shortens the measured pause enough to be worth the added complexity (a switchover is a task of its own and is excluded from the upgrade by `0016` today).

Until a pair is shown safe the run does **not** use a switchover, and the preflight does not offer it. The decision is recorded in the work log with the matrix; if it is positive, a later version adds a step `Switch over <group>` before the install of its primary's server and the manifest lists the from-versions for which it is allowed.

## 12. Tasks 11, 12: failure, the stop state, the frozen step list

**Failure.** What the task does:

| Event | What the task does | State left |
|---|---|---|
| A server cannot receive or verify the files (step 2) | stops, **nothing was installed** | unchanged |
| The helper refuses an install on a server before the copy (`E_*` that is a refusal) | pauses with the code and the text; the administrator fixes it and resumes, or cancels | servers before it are new, the rest old |
| `dpkg` or `rpm` fails (`E_INSTALL`) | pauses with the excerpt of the output (2 KiB); the package manager's own state is what it left (dpkg may leave the package half-configured: the operator runs `dpkg --configure -a`, as the guide will say) | mixed |
| A server does not come back in the timeout | pauses; the groups it holds are handled by the failover as designed (the standby is promoted when the lease runs out); the returned server is rebuilt as a standby by the rules of the failover | mixed |
| An extension update fails on a node | pauses with the database and the node; the routing settings stay off | mixed packages are all new; some extensions updated |
| The manager leader changes | the new leader resumes (section 9) | as above |
| A failover happens during the run | the run re-reads the topology before each server and does not restart an instance whose role changed in a way the order assumed (as the preload task does, `ops.checkInstanceRole`); the failover is never refused | as above |
| The helper died in the middle of an install | the record is `running`; a new request with the same key gets `E_INTERRUPTED` and the task pauses: the package manager must be looked at by the operator | mixed, possibly one server half-installed |

**The stop state.** There is no downgrade (the guide) and no rollback in 0.3.0 (U4). *Stop* means the task is paused, failed or cancelled **before the mark `packages done` is reached** or **after** it:

| Where | The cluster | What works | What does not | Exits |
|---|---|---|---|---|
| after step 2 or 3 | unchanged | everything | | cancel; or start again |
| inside step 5 (some servers new, some old) | **mixed packages**, routing settings **off**, `versionMismatch` raised, extensions at their old versions | single-key reads and writes (routed); the reads and writes on every group | distributed scans and fan-out writes (the guide), a bucket move, `create_distributed_table`; no rebalance, no failover drill, no table change, no planned switchover (the exclusion enforces it) | **resume** (the forward exit); **cancel** leaves the mixed state and the settings off, and a **new run of the same release** finishes it (idempotent by target version: servers already at the target are skipped); going back is a manual package downgrade on the upgraded servers (**not promised**) or the restore point |
| after the mark, in step 7 or 8 (some extensions updated) | all servers new; **some databases updated** | as above | as above for the databases not updated | only **resume**; `ALTER EXTENSION ... UPDATE` has no downgrade, so a package downgrade is no longer possible; the engine's `Committed` guard pauses the task instead of failing or cancelling it, and cancel ends it as failed with a note and undoes nothing (`CanceledNote`) |
| after step 9 | done but the final check not yet | everything | | resume |

The console says in words which of these the cluster is in, what does not work, and what the operator does. **The stop state is tested with a fault at every step** (section 14, T1); the table above is the specification of what the test asserts. [guide/upgrade.md](../guide/upgrade.md) says that no rollback is promised in 0.3.0 and that going back is a restore from the backup or the restore point; whether a package downgrade is built is not decided (and cannot be offered after the first `ALTER EXTENSION`).

**The frozen list of steps.** The task engine records `Steps` for a task when it is made and resumes by position; the leader that runs the end of the task is **a different version** from the one that made it. Therefore the names and the order of the steps of `cluster.upgrade` are a compatibility contract for all versions that support the console upgrade: a golden list is checked in a test, and a change needs a new kind (`cluster.upgrade.v2`) that a version offers only when every server can run it. The *behaviour* of the later steps may change from version to version (that is the point). A step list with a server per step is stable because the servers are in the input.

**Downgrade refusal** is in four places: the console does not offer an older release; the preflight blocks a target that is not newer than every server (P4); the helper refuses a package that is not strictly newer (`E_NOT_NEWER`); `dpkg` is given `--refuse-downgrade` and `rpm --upgrade` refuses an older package itself. The replay of an older, validly signed package is the attack the check stops.

**Mixed-version rules** while the run is on or stopped: no switchover and no restore of preferred primaries (section 11); no bucket move; no rebalance, no table change, export or import; `create_distributed_table` refuses (the library message); the three routing settings are off; the alert `versionMismatch` stays until the last server and the last extension update; the console shows a banner. The rules are the guide's, now enforced by the exclusion instead of by the reader.

## 13. Task 13: the interfaces

**REST** (all additive; one contract revision, **placeholder 0.38.0**, renumbered when merged; operations are `x-required-role`):

| Operation | Method and path | Role | Does |
|---|---|---|---|
| `getUpgradeStatus` | `GET /api/v1/upgrade` | `kingres_readonly` | the version, platform and helper of every server; the newer release; the files in the store and their verification per server; the key set per server; the current run |
| `getUpgradeSettings`, `updateUpgradeSettings` | `GET`, `PUT /api/v1/upgrade/settings` | read: `kingres_readonly`; write: `kingres_admin` | `checkEnabled`, `checkInterval`, `fetchEnabled` |
| `checkUpgrade` | `POST /api/v1/upgrade/check` | `kingres_admin` | ask GitHub now |
| `listUpgradeReleases` | `GET /api/v1/upgrade/releases` | `kingres_readonly` | the releases offered |
| `fetchUpgradeRelease` | `POST /api/v1/upgrade/releases/{version}/fetch` | `kingres_admin` | starts the task `upgrade.fetch` |
| `createUpgradeUpload`, `getUpgradeUpload`, `uploadUpgradeChunk`, `deleteUpgradeUpload` | under `/api/v1/upgrade/uploads` | `kingres_admin` | the chunked upload (the shape of `createDataUpload`) |
| `getUpgradePreflight` | `POST /api/v1/upgrade/preflight` | `kingres_admin` | the dry run |
| `startUpgrade` | `POST /api/v1/upgrade/runs` | `kingres_admin` | starts `cluster.upgrade`; the body carries the version and the confirmations |
| `pauseUpgrade`, `resumeUpgrade` | `POST /api/v1/upgrade/runs/{id}/pause`, `/resume` | `kingres_admin` | |
| (existing) `getTask`, `listTasks`, `cancelTask` | | | the progress per server is the task's steps |
| `listUpgradeKeys` | `GET /api/v1/upgrade/keys` | `kingres_readonly` | per key: fingerprint, endorsed or not, state per server |
| `addUpgradeKey` | `POST /api/v1/upgrade/keys` | `kingres_admin` | a key and, optionally, its endorsement (without one the key is recorded as pending) |
| `retireUpgradeKey` | `POST /api/v1/upgrade/keys/{fingerprint}/retire` | `kingres_admin` | |

**[Recommendation]** `kingres_admin` may check, fetch, upload, start, pause, resume, cancel and manage keys; `kingres_readonly` may read the status (the page is useful to every operator) (**[Owner]** Q6). Every action is an audit event (`upgrade.check`, `upgrade.fetch`, `upgrade.upload`, `upgrade.start`, `upgrade.pause`, `upgrade.resume`, `upgrade.cancel`, `upgrade.key.add`, `upgrade.key.retire`, `upgrade.settings`) that carries the target version, the fingerprints and, for an install, the helper's request key and answer code. Alerts: `upgradeAvailable` (information), `upgradeStopped` (warning while the task is paused or failed), `releaseKeyPending` (information while a key is pending somewhere), `upgradeHelperMissing` (warning: a server whose helper does not answer), and the existing `versionMismatch`.

**Console.** One page, **Upgrade**: the installed version of every server (and its platform and helper), the newer release and its verification per server, the files, the key set (state per server, the fingerprint, the local command for a pending key), the preflight with its reasons and the expected pause per group, the confirmations (backup, accepted outages), the progress per server with pause and resume, and a banner on every page while the cluster is mixed. The text of a release's notes comes from GitHub and is **shown as plain text, escaped and truncated**, never as markup; a link to the release page is shown.

**`kingres-cli`** (the CLI is kept current with every REST change; the coverage test fails without these):

```
kingres-cli upgrade status
kingres-cli upgrade check [--wait]
kingres-cli upgrade settings show
kingres-cli upgrade settings set [--check-enabled BOOL] [--check-interval DURATION] [--fetch-enabled BOOL]
kingres-cli upgrade release list
kingres-cli upgrade release fetch VERSION [--wait]
kingres-cli upgrade upload add FILE...            (the sums, the note, the packages)
kingres-cli upgrade upload list | delete ID
kingres-cli upgrade preflight VERSION [--json]
kingres-cli upgrade start VERSION --confirm-backup [--accept-outage GROUP...] [--wait]
kingres-cli upgrade show [TASK]                    (the progress per server)
kingres-cli upgrade pause TASK | resume TASK | cancel TASK
kingres-cli upgrade key list
kingres-cli upgrade key add --key-string K [--endorsement-file F]
kingres-cli upgrade key retire FINGERPRINT
```

The local command is not part of the CLI: it is `kingres-upgrade-helper keys add-local`, run by root on the server.

## 14. Task 14: the tests

**Done now (the helper, with a fake package manager behind the `Runner` interface):** the accepted path with the exact command lines; every refusal listed in section 8 with an assertion that nothing was installed, no record was written, no private copy was left, and one audit line was written; a request key that is done answers without installing again, an interrupted one is never repeated, a failed one may be retried; a file that is replaced after the checks is not installed (the copy is); two signatures on a note; a retired key; the key set (a key file that is not owned by root, a wrong name, a key of small order, an endorsement by an unknown, a retired or the new key itself, an endorsement for another key, a changed text, a duplicate, the last key, a leftover temporary file); the local commands (a wrong fingerprint adds nothing); on Linux the socket (descriptor passing, the peer's credentials, a frame that is too long, empty, not JSON, with two values or with an unknown field, two descriptors, a descriptor on a request that takes none, a pipe, the lock). **Counts are in the work log.** Mutant checks: 19 checks broken one at a time (the peer, the hash, the major, the platform, the downgrade, the metadata, the replay, the interrupted run, the post-install check, the free space, the note text, retired keys, the endorsement binding, the last key, the key file name, the version grammar, a dpkg argument, and two more): 17 killed outright; 2 are equivalent by design, because a second check gives the same answer (the size pre-check and the regular-file check; the regular-file check is killed on Linux together with the empty-file check, by the test of a pipe).

**Still to do, by increment:**

| Test | What it needs | Increment |
|---|---|---|
| **A fake release server** (an HTTPS server in the test, with a release API, assets, ETags, redirects, an address in a refused range, a body that is too large, a slow body, a note signed by a test key) for the fetch, the check and the upload, with no network | C1 | C1 |
| **The helper under its units in containers**: the real `dpkg` on Debian 12 and 13 (or the project's base image) and the real `rpm` on `el9`, `el10`, `fc44`, `fc45`, both majors: an upgrade from the previous test package to the next through the socket, as the user `kingres`; the same as another user (refused); a request while another runs; a package that fails verification; a replayed older package; a file that changed after verification; a request after the service restarted; **the upgrade of the helper by itself** (the package that replaces the helper, the units and the key directory while the helper is the running process); that `kingres.service` restarting during an install does not stop the helper; the hardening of the unit does not break a maintainer script (the capability list); that `kingresd`'s sandbox (`ProtectSystem=strict`) can connect to the socket; the SELinux analysis extended to the helper | H1 (in a directory of its own under the helper's, no edit of `packaging/test` until P1) |
| **Package tests** of a version-to-version upgrade on the Debian and the four RPM targets and both majors, installing through the helper's own commands | P1, T2 | T2 |
| **The pause of writes** (section 10) | M0 | M0 |
| **Cluster tests of the whole run with a fault at every step**, with a write load running and a check that nothing acknowledged is lost: a server dies during its own install; the manager leader changes at each step (including inside the leader's own install); a package fails verification on one server (nothing is installed); the helper refuses on one server; an extension update fails on one node; a failover during the run; a server that does not return; the stop state of section 12 asserted at every step; the run again by a new task after a cancel; the golden list of steps | C2, T1 | T1 |
| **The key set through the console path**: a rotation through a transition release (a package that ships the next key); an added and endorsed key; an added key without endorsement that stays pending and is trusted by no server until the local step ran there, and a release signed by it refused by a server that has not run the step; a retired key; a release signed by an unknown key; a forged endorsement | C1, H1 | T1 |
| **Contract tests**: the operations, the roles, the audit events, the CLI coverage, golden requests shared by the helper and its client in `kingresd` (one set of files that both sides decode) | C3, L1 | C3 |
| **One recorded manual run against a real GitHub release** before the phase is called done | V1 | V1 |

Machine rules: the cluster tests need the lanes and the WSL area; container tests need Docker and disk (check the free space of the drive first and stop under 30 GB); neither runs while the 0.2.0 release gate runs.

## 15. Increments, relative sizes and order

Sizes are relative (S about a day, M a few days, L about a week or more). "Waits" means the increment touches `kingres/control-plane`, the contract, the console or the packaging, which the three merges of 0.2.0 (the phase 15 rest, the extension packaging with the RPM extension step, and the repartitioned joins) change; they wait until those have landed.

| # | Increment | Touches | Size | Waits for the 0.2.0 merges? | After |
|---|---|---|---|---|---|
| **H0** | **The helper: code, unit tests, drafts, README, this design, ADR 0038 and 0039** | `kingres/verifier`, docs | M | no (done) | |
| H1 | Container tests of the helper on real `dpkg` and `rpm` (section 14), the capability list and the sandbox fixed by them, the SELinux check | a new directory under the helper's | L | no (needs Docker and disk) | H0 |
| H2 | Independent review of the helper and its fixes; the helper's `verify` accepts the manifest's name | `kingres/verifier` | M | no | H1 |
| R1 | Release side: the key directory in both packages, `kingres-release-tool` signs with several keys and makes endorsements, the upgrade manifest, `release.sh` and `dev/releases.md` | `packaging/release`, `kingres/verifier/cmd/kingres-release-tool`, docs | M | **yes** (`release.sh`) | H0, Q4, Q7 |
| M0 | The measurement of the pause of writes and the version matrix of the switchover (sections 10, 11) | new tests in `clustertest` and the guide | M | **yes** (`clustertest`) | a free rig |
| P1 | Packaging: the helper, the units, the key and state directories, the scripts' rules, SELinux, in the Debian package and every RPM | `packaging/deb`, `packaging/rpm`, `packaging/test` | M | **yes** | H1, R1 |
| C1 | Control plane: the store, the GitHub client with its fake server, the upload, the internal calls, the helper client, the key records (a migration), the settings | `control-plane`, the system database | L | **yes** | H2 |
| C2 | The task `cluster.upgrade`: preflight, the steps, pause and resume, the exclusion migration, the extension, ledger and settings steps, the frozen list | `control-plane` | L | **yes** | C1, M0 |
| C3 | The REST contract (placeholder 0.38.0), generated types, roles, audit events, alerts | `api`, `control-plane` | M | **yes** | with C1 and C2 |
| W1 | The console page Upgrade and the banner | `web` | M | **yes** | C3 |
| L1 | The `kingres-cli upgrade` commands, tests, README | `control-plane/cmd/kingres-cli` | S | **yes** | C3 |
| T1 | Cluster tests of the whole run with a fault at every step and the key set tests (section 14) | `clustertest` | L | **yes** | C2, P1 |
| T2 | Package tests of version-to-version upgrades on every target through the helper's commands | `packaging/test` | L | **yes** | P1 |
| D1 | `guide/upgrade.md` rewritten around the console with the manual procedure kept; release notes; the wiki; the operator guide | docs | S | no (docs) but waits for the numbers | M0, T1 |
| V1 | One recorded manual run against a real GitHub release | | S | | all |

Order: H1 then H2 (the review gates everything that installs); R1 and M0 in parallel with C1; P1 after H1 and R1; C2 after C1 and M0 (the preflight needs the numbers and the manifest format); C3, W1, L1 with them; T1 and T2 last; D1 and V1 close the phase. The phase needs nothing from phases 16 or 17. It adds one system-database migration for the keys, the releases and the exclusion, and **no SQL object of the extensions** (the steps call existing `ALTER EXTENSION` and `check_cluster()`); if C2 finds it needs one, the rule of one line of work at a time on `contrib/kingres_shard` applies.

## 16. Questions for the project owner

Each has a recommended default; the work goes on with the default unless the owner says otherwise.

| # | Question | Recommended default |
|---|---|---|
| Q1 | The first release with the helper (0.3.0) cannot be installed through it: a cluster at 0.2.0 reaches it by the manual procedure. Is that acceptable, or must 0.2.x ship a minimal helper (which would reopen 0.2.0)? | Accept; say it in the 0.3.0 release notes and the guide |
| Q2 | Is the check for a newer release on or off by default? (A request shows the cluster's address to GitHub; ADR 0035 allows both.) | **Off** until an administrator switches it on; "check now" always available |
| Q3 | The helper installs with `dpkg --install` and `rpm --upgrade` (no network, no repository, fixed arguments), not with `apt-get` and `dnf` (which the package tests use today). | `dpkg` and `rpm`; one package test installs with the same commands |
| Q4 | Each release publishes a signed upgrade manifest (`kingres-upgrade-<version>.json`, listed in the signed sums): the lowest from-version, extension versions and paths, whether the preload list changes, the lowest helper version. Without it the preflight cannot see the new release. | Yes |
| Q5 | A cluster with a server that runs from the container image is not upgraded from the console, and the run is refused as a whole. | Refuse the whole run and say which server |
| Q6 | Roles: `kingres_admin` for every action that changes anything; `kingres_readonly` reads the Upgrade page. | As stated |
| Q7 | How long the two release keys overlap in a rotation (releases signed with both). | At least two releases and not less than six months |
| Q8 | Is there a fixed bound on the pause of writes (the console refuses above it), or only the measured numbers and an explicit acceptance of the outage of a group with no synchronous standby? | No fixed bound; numbers and acceptance |
| Q9 | An endorsement signed by the new key as well (proof of possession), a second signature on the same statement. | No; the endorsing key vouches |
| Q10 | A scheduled start of an upgrade (a maintenance window). U5 says an upgrade starts when an administrator starts it. | Not in 0.3.0; start now only |
| Q11 | Who may start: one `kingres_admin`, or two (one starts, another confirms). | One, with the audit event |
| Q12 | How long the fetched or uploaded files stay in the stores after a run. | Removed when the run ends; 7 days if it never ran |
| Q13 | The RPM extension packages (`rpm-ext` branch: `kingres-pg<major>-<extension>`) would need several files in one install. | One main package per request now; revisit when `rpm-ext` has merged |
| Q14 | A cluster that has groups without a standby: the upgrade is an outage of those groups. | Refuse unless the administrator names the groups whose outage is accepted (P9) |
| Q15 | The notes of a release (the body of the GitHub release) are shown. | As escaped plain text, truncated, with a link |
| Q16 | A release that changes the preload list (a library added or removed) cannot be upgraded in the chained placement by a whole-server restart (section 9). | Not upgradeable from the console in 0.3.0; the manifest says so and the guide points to the preload task |

## 17. What this design leaves open that nobody can decide yet

- The measured pause and the switchover matrix (sections 10, 11): numbers, not opinions.
- The real behaviour of `dpkg` and `rpm` under the unit's hardening, the capability list, the upgrade of the helper by itself, and SELinux enforcing on the RPM targets (the build machine has none).
- GitHub's rate-limit and conditional-request behaviour for the unauthenticated API; the exact shape of the asset download addresses.
- Whether the configuration push of phase 13 carries the three routing settings and reverts them (step 4 of the run).
- The independent review of the helper.
