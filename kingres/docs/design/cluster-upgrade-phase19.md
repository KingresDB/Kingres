<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Upgrade of a cluster from the console: design of phase 19

Status: **proposed**, 2026-11-29, revised the same day after two independent reviews (of the helper and of this design) and for the package set of phase 16. Written after the owner's decisions U1 to U8 ([architecture.md](../architecture.md), "Phase 19: upgrade of a cluster from the console"; [ADR 0035](../adr/0035-a-cluster-upgrade-takes-its-package-from-github-releases-or-an-upload-and-starts-only-at-an-administrators-request.md), [0036](../adr/0036-a-root-owned-helper-installs-only-packages-signed-by-a-trusted-release-key.md), [0037](../adr/0037-the-cluster-trusts-a-set-of-release-keys-rotated-in-the-standard-way-and-added-by-an-administrator.md)); it does not re-decide them. It makes tasks 1 to 14 of the roadmap section concrete, proposes two ADRs for what those three leave open ([0038](../adr/0038-the-upgrade-helper-takes-the-package-as-a-file-descriptor-on-a-unix-socket-and-installs-its-own-copy.md), [0039](../adr/0039-the-key-set-is-files-owned-by-root-and-a-key-is-endorsed-by-a-signed-statement.md)), and says what exists. Ships with release 0.3.0.

**What exists today (2026-11-29):** this document, the two ADRs, and the helper: code, unit tests and drafts of its two systemd units in [`kingres/verifier/cmd/kingres-upgrade-helper`](../../verifier/cmd/kingres-upgrade-helper/README.md) and [`kingres/verifier/internal/upgrade`](../../verifier/internal/upgrade). Nothing of the control plane, the contract, the console, `kingres-cli` or the packaging is built or edited; those increments wait until the three merges of 0.2.0 have landed (section 15). The helper has never run as root, never run a real `dpkg` or `rpm`; its first version had an independent security review (no critical or high finding, six medium and eleven low, all closed or answered in the second version), the second version has had none.

Statements are marked as in the architecture document: sourced facts carry a file name; **[Recommendation]** is a proposal; **[Needs verification]** is a claim not checked yet; **[Owner]** is a question that only the project owner can decide, with the recommended default (collected in section 16).

## 1. The design in twelve lines

1. The manager leader fetches the release once (GitHub, or an upload), keeps it in a store of its own, and sends each server **the files that server needs** over the internal API. **Every server verifies independently**, through its own helper, before anything is installed anywhere.
2. The trust root is a **set of release keys on each server, in files that only root can write**. The key never comes from the place the package came from.
3. **The unit of an installation is a set** of packages: the main package and the optional packages installed with it (phase 16, ADR 0046). **The helper** is a root program started per request by a systemd socket unit. It takes one file descriptor for each file of the set; copies them; hashes the copies against the signed sums; runs a dry run and then one `dpkg --install` or `rpm --upgrade` for the whole set with fixed arguments; checks that what is installed is exactly the set; and refuses everything else.
4. One durable task, `cluster.upgrade`, runs the upgrade: preflight, distribute and verify on every server, a restore point, the routing settings off, then **a step per server** (install, come back and be in sync), then the migration of the system database, the extensions, the ledger, the settings back, a final check. It can be paused and resumed and survives a change of the manager leader.
5. **A durable cluster state "upgrade in progress / mixed versions"**, not the state of the task, guards the cluster from the first install until the versions agree again, and the cancel of a started upgrade is a restricted operation of its own.
6. The leader's server goes **last**. The new version's code runs the end of the task, so **the list of steps is a frozen contract**, checked by the engine on every resume.
7. **The system database is migrated by an explicit, idempotent step** of the task, because a change of the group 0 primary during the run would otherwise leave the new code on the old schema.
8. The internal API of two neighbouring releases must be compatible; a release that bumps its version is **not** upgraded rolling, and the preflight says so.
9. Nothing is promised that has not been measured: the **pause of writes** per group and the **stall of the standby's group** are measured first (sections 10, 11); a **planned switchover** between two versions is used only if a cluster test shows it safe.
10. There is **no rollback** in 0.3.0. The **stop state** (section 12) is defined, tested with a fault at every step, and documented; the one point of no return is the first `ALTER EXTENSION ... UPDATE`.
11. A key that is not endorsed by a trusted key needs a **local root step** on each server (U8). An endorsed key is added from the console. A key is retired from the console only with the project's retirement statement.
12. The first release with the helper (0.3.0) cannot itself be installed through the helper (Q1); the tests use a synthetic next release that changes everything a release can change (section 14).

## 2. Sources read

| Source | What it settled |
|---|---|
| [architecture.md](../architecture.md) "Phase 19", [ADR 0035](../adr/0035-a-cluster-upgrade-takes-its-package-from-github-releases-or-an-upload-and-starts-only-at-an-administrators-request.md) to [0037](../adr/0037-the-cluster-trusts-a-set-of-release-keys-rotated-in-the-standard-way-and-added-by-an-administrator.md) | The decisions U1 to U8, the 15 tasks |
| [ADR 0046](../adr/0046-the-unit-of-a-package-installation-is-a-set-and-phase-19s-helper-must-take-one.md) (phase 16, proposed: "the unit of a package installation is a set, and phase 19's helper must take one") and its design [build-options-phase16.md](build-options-phase16.md) section 3.3 | The main package plus the optional packages `plpython`, `plperl`, `jit` and `dev` (`devel` on RPM) at the exact version; `apt install main.deb` alone proposes to remove the optional packages; the set goes in one transaction with no removal; the helper reads the installed `kingres*` packages and refuses a set that leaves one behind |
| [guide/upgrade.md](../guide/upgrade.md) | What is painful and what works today: no rollback, the extensions updated by hand in every database on every server, the mixed-version window, no switchover while versions are mixed, `versionMismatch`, "a recommendation and not a tested procedure" |
| `verifier/internal/release/release.go`, `info.go`, [verifier/README.md](../../verifier/README.md) "The release key" and "The files of the product" | The sums format (`<64 hex>  <plain name>`, names of letters, digits, `.`, `-`, `_`, `+`), `MaxFile` 1 GiB, `MaxSums` 64 KiB, the signed note over the sums, key name `kingres-verify-release`, the fingerprint is the SHA-256 of the public key; the verifier is standard library only |
| `verifier/internal/signednote`, `edkey`, `safefile` | `signednote.Verify` ignores signatures of unknown keys and refuses a note when a signature of a trusted key does not verify; `edkey.Check` refuses a key of small order |
| `packaging/release/release.sh`, [dev/releases.md](../dev/releases.md) "The release script" | A release publishes, per major, the Debian package, an RPM per target, the image archive, and **one** `kingres-SHA256SUMS` + `.note` that lists the files of **both** majors; signed with one key; the packages themselves are not signed |
| `packaging/deb/kingres.service`, `preinst`, `postinst`; `packaging/rpm/kingres.spec` (`%pre`, `%post`) | `kingresd` runs as `kingres` with `NoNewPrivileges=yes`, an empty capability set, `ProtectSystem=strict`, `ReadWritePaths=/var/lib/kingres`; `ExecStop` fast-stops all instances while the lease is still renewed; `TimeoutStopSec=120s`; an upgrade restarts a running service and leaves a stopped one stopped; the postinst restart is what a conffile kept by `--force-confold` can break |
| `packaging/rpm/README.md` "SELinux" | `kingresd` runs as `unconfined_service_t` because its `bin_t` file is executed by `init_t`; not verified by running |
| `control-plane/internal/task/task.go` | `Definition.Dynamic`; `Step.Run`; `Pause`/`Skip`; `Env.SetMark` (one mark string per task, refused after a cancel) and `Definition.Committed`; a lease with a fencing epoch; one active task per subject; **steps are rebuilt from the code on every run and resumed by index only: stored step names are never compared with the code's** |
| `control-plane/internal/sysdb/migrations/0016*.sql`, `0046*.sql` | Exclusions are triggers under one advisory lock (`KX001` to `KX009`) on tasks that are `pending`, `running` or `paused`; a failover is never refused for another task |
| `control-plane/internal/internalapi/internalapi.go` | A fixed table of calls with a policy; "never executes a path or program name from a request"; **every call is refused with 409 `version_mismatch` unless the caller's internal version equals this server's** (the header check); the body limits of the calls other than `/forward-stream` |
| `control-plane/internal/cluster/cluster.go`, `member.go`, `pkirenew.go` | **`MigrateSystem` runs only when `kingresd` starts and after a join, and does nothing on an instance in recovery**; no hook runs it on a promotion |
| `control-plane/internal/leader/leader.go` | The manager leader is the primary of group 0, so the system database and the task store live there |
| `control-plane/internal/config/ha.go` | `StandbySyncGrace` (30 seconds by default): the last standby of a group leaves `synchronous_standby_names` after that time |
| `control-plane/internal/relay`, `internal/staging`, [ADR 0027](../adr/0027-transfers-are-staged-encrypted-files-run-as-the-requesting-role.md) | The streaming relay (64 KiB segments, an idle timeout); the staging store |
| `control-plane/internal/monitor/versions.go` | `versionMismatch` compares the servers that answer; with fewer than two answers it is neither raised nor cleared |
| `control-plane/internal/ops/ext_tasks.go`, `extupdate.go`, `ledger_client.go`; `api/openapi.yaml` | `extension.update` has "Take a restore point"; `ledger.upgrade` is `ALTER EXTENSION kingres_ledger UPDATE` in every group; `extension.package-check` gives `KE003` for a digest that differs and `KE004` for a missing file |
| `control-plane/internal/extregistry/preload.go`, `internal/instance/configfile.go`; [design/config-phase13.md](config-phase13.md) | The restart order of a preload change; **the preload list is rewritten when the new `kingresd` starts**, so a package changes it by itself |
| [architecture.md](../architecture.md) "Chained placement", [ADR 0011](../adr/0011-replica-count-per-cluster.md) | Server *i* is the primary of group *i* and a standby of its neighbour |
| `contrib/kingres_shard/kingres_shard--0.10.sql`, `src/kingres_shard.c` | `kingres.check_cluster()`; the three routing settings are `PGC_USERSET`; **with them off the extension refuses multi-row `INSERT`, `INSERT ... SELECT`, a row whose key is not a constant, and `COPY ... FROM` into distributed tables**; further `enable_pushdown_*` settings exist |
| `control-plane/internal/pgconfig/policy.go` | The routing settings are not in the refusal tables of the configuration push |
| [design/phase8-atomic-visibility.md](phase8-atomic-visibility.md), [phase8-multinode-ledger.md](phase8-multinode-ledger.md) | A restart or an extension update is a recording gap; a covered statement fails `evidence_missing` unless the cluster is ready with equal settings; the mode cannot leave `off` on a mixed cluster |
| `api/openapi.yaml`, `control-plane/cmd/kingres-cli/README.md` | `cancelTask` needs `kingres_ops`; typed-name confirmations exist for other destructive operations; the CLI covers every operation (a test checks it) |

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
        internal API, mTLS  |  (the files that each server needs)
                            v
 +-----------------------------------------------------------+
 | every server: kingresd (user kingres)                      |
 |   store, then a request to the local helper                |
 +--------------------------+--------------------------------+
     Unix socket root:kingres 0660, peer uid, file descriptors
                            v
 +-----------------------------------------------------------+
 | kingres-upgrade-helper (root, one process per request)     |
 |   key set (root-owned files), sums + signed note,          |
 |   copy + hash, dry run, dpkg / rpm for the set, audit      |
 +-----------------------------------------------------------+
```

| Party | Trusted to | Not trusted to |
|---|---|---|
| GitHub and the network | carry bytes | say what a file is; supply a key |
| the manager leader's `kingresd` | decide when an upgrade runs, move bytes, show what the helpers say | make a server trust a key without an endorsement; install anything that a trusted key did not sign |
| a server's `kingresd` | pass files to the helper | the same |
| the helper | the decision to install | anything outside its list of operations |
| the administrator (`kingres_admin`) | start, pause, cancel; add an **endorsed** key | become root on a server (U8); retire a key without the project's statement |
| root on a server | add a key that is not endorsed, retire and unretire keys, clear an interrupted install | |

A compromised `kingresd` or a stolen administrator session can start an upgrade to a **newer set that a trusted key signed**, which is what the administrator can do already. It cannot make a server install anything else, add a key without an endorsement valid today, or retire a key.

## 4. Task 1: the source

**Who fetches and how the packages reach every server.** The manager leader fetches once (the roadmap's [Recommendation], confirmed: every server fetching needs outbound access everywhere, asks GitHub many times, and can end with different files). It keeps the files in an **upgrade store** and sends **each server only the files that server needs** (its platform's set, section 6); every server verifies on its own (section 5).

**What is fetched.** For a cluster of PostgreSQL major *M* and version *V*: the release `kingres-V-pgM`; `kingres-SHA256SUMS` and `.note`; and for each platform in the cluster the **set** that the servers of that platform have installed (the main package, and the optional packages that any server of the platform has installed: `kingres[-<part>]_V+pgM-R_amd64.deb`, `kingres-pgM[-<part>]-V-R.<target>.x86_64.rpm` for `el9`, `el10`, `fc44`, `fc45`). A platform and the installed set are known from each helper's `status`. A server that runs from the container image has no helper; the console says the image has to be replaced; a cluster with such a server is not upgraded from the console (**[Recommendation]**, [Owner] Q5). **[Recommendation]** `GET /state` reports an explicit "packaging" field (`image`, `deb`, `rpm`), so that the refusal says "image" and not "helper missing".

**The GitHub client** (in the control plane, standard library):

- `GET https://api.github.com/repos/KingresDB/Kingres/releases` with an `If-None-Match` ETag. A release is **offered** only when it is not a draft and not a pre-release, its tag matches `^kingres-([0-9]+\.[0-9]+\.[0-9]+)-pg(18|19)$` with the cluster's major, and its version is newer than the oldest server's. The repository is a constant. **[Needs verification]** in C1: the rate limit of unauthenticated requests and whether a `304` counts against it; the shape of an asset's download address. **What the version is:** the version shown to the administrator is derived from the verified file names and the signed manifest and must equal the tag; GitHub's text is not believed. The signed sums bind no version, so GitHub can **withhold** a newer release or offer an older one that is still newer than the installed one; only the helper's "strictly newer" rule and the manifest's `min_from` limit that. This is stated in the guide and accepted (a signed "latest" statement with a sequence number is a possible later hardening).
- Downloads go to the asset address of the release. HTTPS only; at most 5 redirects; a **host allowlist as defence in depth** (`api.github.com`, `github.com` and the asset hosts of GitHub; **[Needs verification]** the list) and **the check of the address in the dialer at connect time** (a check after name resolution can be raced by DNS rebinding): loopback, private, link-local and unique-local addresses are refused. When a proxy is configured the proxy connects and the address rule is not applied; the proxy is set in `kingresd.env`, which only root writes. Sizes: a package at most 1 GiB, the sums and the note at most 64 KiB; a release at most 4 GiB in the store per platform. An asset name that appears twice in a release is refused. A timeout of the download and an idle timeout. The hash is checked against the signed sums after the download.
- **The check.** A scheduled job of the leader asks at the interval of the setting (default **[Owner]** Q2: off; "check now" always works; minimum one hour). A newer release raises the alert `upgradeAvailable`. A request shows the address of the cluster to GitHub; both that and the rate limit are said in the guide.
- **The fetch** is a short task `upgrade.fetch`. Nothing is fetched by itself unless `fetchEnabled` is on, and nothing is ever installed by itself (U5).

**The upload (U6)** is the same store filled by hand: one upload per file (the sums, the note, the files of each platform's set), the chunked shape of `createDataUpload` / `uploadDataChunk` over the streaming relay, with a quota for one upload and for all, and a janitor for half finished uploads (as the data uploads have). The sums and the note come first and are verified; a file the sums do not list is refused at the upload. A run uses one source.

**The store.** `/var/lib/kingres/upgrade/<version>-pg<M>/<plain name>` on every server, mode 0700, a quota and a free-space reserve **against the volume that holds the data of the instances** (the store is under the directory of the instances: a package of 1 GiB and the helper's copy must not fill the volume that PostgreSQL needs; the preflight checks the volume), and a janitor that runs **before the preflight**. It deletes only files of a release that no unfinished task uses; **the files are kept while the cluster is mixed** (a cancel followed by a new run, and an air-gapped cluster, need them; Q12). The metadata is a table of the system database. The files are public software and are not encrypted at rest.

## 5. Task 2: verification before anything is installed

| # | Check | By | Authority? |
|---|---|---|---|
| 1 | The name of every file is a plain name of a package of this platform | the control plane at fetch and upload; the helper again | the helper |
| 2 | The signed note of `kingres-SHA256SUMS` verifies with **a trusted key that is not retired**, its text is exactly the sums | the helper (`verify`, `install`) on every server, and the leader's own helper before it distributes | the helper |
| 3 | The SHA-256 of each file is the one on its line of the sums | the receiving `kingresd` early; the helper on **its own copy** | the helper |
| 4 | Each package's metadata says the name, version, revision, release and architecture of its file name | the helper | the helper |
| 5 | The files are one set (same version, revision, major, platform), the same major as installed, the same platform, **strictly newer**, and the optional packages are exactly the installed ones | the preflight (readable reasons); the helper | the helper |
| 6 | The package manager's **dry run** of the set finds no unmet dependency and no conflict | the helper (before the install); the preflight asks the same through `verify` | the helper |

The key set is read by the helper from root-owned files (section 7); **the key never comes from GitHub or from the files of the release.** The helper's `verify` is the "verified on this server" that the console shows, with the fingerprints of the keys that signed (`signed_by`); it installs nothing. The release signs the sums file, not each package; the sums list the files of both majors and every RPM target. A sums file of 0.1.0 is unsigned; an upgrade from the console starts at 0.3.0.

**An upgrade manifest.** The preflight has to know things about the *new* release that the *old* code cannot read from a package. **[Recommendation]** (needs the owner's agreement, Q4): the release publishes `kingres-upgrade-<version>.json` (strict, versioned format), **listed in the signed sums**, so the signature covers it; the helper's `verify` accepts that one more name (increment H2) and `kingresd` reads it after the helper verified it. The old code refuses a manifest whose format version it does not know and says the release needs the manual procedure. Its fields:

| Field | Used for |
|---|---|
| `min_from` | the lowest version that may be upgraded from (P4) |
| `packages` | the main package and the optional packages of the release by platform, and the **system packages** the release needs |
| `sysdb_version` | the version of the schema of the system database the release migrates to (section 9, step 8) and whether the old code can read it |
| `internal_version` | the version of the internal API (section 6, "Compatibility"); a release that changes it is **not** upgraded rolling (P4) |
| `extensions` | the default version of each extension and the first version it updates from; the extension packages of phase 15 that must be upgraded with it, with their digests per platform |
| `routing_settings` | the settings that step 4 switches off (the list is the release's, not a constant of the task) |
| `preload_changes` | whether the preload list changes (P10). **It is not believed on the author's word:** `release.sh` runs a test that compares the effective preload list of the previous release with this one by `extregistry.PreloadDirection` and fails the release when the manifest disagrees (increment R1) |
| `conffile_changes` | keys of `kingresd.json` that are removed, renamed or new and mandatory: the package keeps the administrator's file (`--force-confold`), and a new `kingresd` stops at start on a key it does not know ([guide/upgrade.md](../guide/upgrade.md)); the preflight compares them with each server's file and blocks the run when a key would stop the new `kingresd` |
| `notes_url` | a link to the notes |

## 6. Task 3: distribution to every server

New calls of the internal API (additive; the internal version stays `1` as `/forward-stream` was added), each in the table `Calls` with a policy; none takes a path or a program name:

| Call | Policy | Does |
|---|---|---|
| `POST /upgrade/receive` | `LeaderOnly` | A frame (release, plain file name, size, SHA-256 from the sums), then the raw bytes, through the relay's copy loop; the receiver enforces the size (at most 1 GiB) because the server's body limit does not, and the key of the call needs the **size exemption that `/forward-stream` has by name** and the idle-deadline body of the relay (the server's 30 s read timeout would end the transfer). It writes `<name>.part`, checks size and hash, renames. |
| `POST /upgrade/verify` | `LeaderOnly` | Opens the stored files and asks the local helper for `verify` of the set. |
| `GET /upgrade/status` | `LeaderOnly` | The helper's `status` (the installed packages, the key set and its strays, an interrupted install), the files in the store, free space, and the state of a request key. |
| `POST /upgrade/install` | `LeaderOnly` | Opens the stored files and asks the local helper for `install` of the set with a request key. The service restarts inside the install, so the caller asks `status` with the same request key until the server is back (section 9). |
| `POST /upgrade/keys` | `LeaderOnly` | `key-add` and `key-retire` to the local helper. |

The leader sends each server **only the files of its own set** before any install (a step per server), so that a server that cannot receive or that refuses the files stops the run when nothing has changed. A restart of the leader resumes at the first server that has not got the files. Disk: the preflight checks, on every server, free space for the set plus the helper's copy plus a reserve in the store, in `/var/lib/kingres-upgrade` and in `/opt`.

**Compatibility of the internal API across one upgrade step (finding H4).** The code refuses every internal call, lease grants, heartbeats and failover calls included, with `409 version_mismatch` unless the caller's internal version equals the server's (`internalapi.go`). Therefore:

1. **A release that changes `internalapi.Version` cannot be upgraded rolling**: from the first restart the mixed cluster would lose its lease and failover traffic. Its manifest says `internal_version`; **P4 blocks** a run across a change, and the guide documents an offline procedure for that release (stop the cluster, upgrade every server, start it). The release process refuses to bump the version without a note in the manifest.
2. **For every release that does not bump it, N and N+1 must differ only by ignorable changes** in all calls (a JSON field that an old server ignores, such as `ProofOnly`; no new required field; no changed meaning). The same release must serve the calls of the table above as released (the upgrade calls are frozen: the leader of version N drives servers of N+1).
3. **A compatibility test** (increment T1): the binary of the previous release against the new one over every entry of `Calls`, with golden request and answer files shared by both sides, run in the release gate.
4. **0.3.0 as the first release:** there is no earlier release with these calls, so the first run is from 0.3.0 to 0.4.0, and 0.4.0 is the first release that can be tested against a real from-version. Until then the tests use a synthetic next release (section 14).

## 7. Task 4: the trusted key set

Stored and checked as in [ADR 0039](../adr/0039-the-key-set-is-files-owned-by-root-and-a-key-is-endorsed-by-a-signed-statement.md): shipped files `/opt/kingres/share/release-keys/<fingerprint>.key` (and `.retired` for a key a package retires), added keys and retirement markers in `/var/lib/kingres-upgrade/keys/`, a record of the keys a package once shipped; trusted = shipped + added - retired; every file and every parent directory owned by root and not writable by others. The first key is the project's release key published in [verifier/README.md](../../verifier/README.md) and the wiki (fingerprint `81ac03cf...`).

| Case | What happens |
|---|---|
| **Ordinary rotation** | Release N is signed with the current key and ships the next key. After N is installed a server trusts both. Release N+1 is signed with both keys for an overlap (**[Owner]** Q7: at least two releases and six months), then with the new one only; a later release ships the retirement of the old one. No action by an administrator. |
| **Adding an endorsed key** | The project publishes, with the new key, an endorsement (a statement signed by a trusted key, valid for at most 400 days). The administrator pastes or uploads both in the console, REST or `kingres-cli`; the console shows the **fingerprint** and the administrator confirms it against the project's publication; each helper adds it through `key-add`. A key that was retired or once shipped is refused over the socket. |
| **A key that is not endorsed (U8)** | Recorded by the control plane as **pending**; trusted by no server. The console says root must run `kingres-upgrade-helper keys add-local --key-string K` on each server and shows the command and the warning that the fingerprint is then the only check. A release that only the pending key signed is **not offered**, and a server that has not accepted the key refuses it. |
| **Retirement** | The project ships it in a package (a retirement file next to the keys), or publishes a retirement statement that an administrator submits (`key-retire` accepts it when it is signed by **another** trusted key), or root retires locally. **An administrator's click alone does not retire a key over the socket** ([Owner] Q17: this narrows ADR 0037's "an administrator can retire a key"; the reason is that a retirement the service can make by itself, and that nothing undoes, lets a compromised service roll the set back or stop every upgrade). Root can undo a local retirement with `keys unretire`. The last trusted key is never retired. |
| **Compromise** | The project announces it and ships a release, signed with the new key, that carries the retirement of the old one. The new key is **not endorsed** (the old key is not to be believed), so each server needs the local step first; until then a release signed with the compromised key is accepted by a server that still trusts it: this is the exposure, and why the announcement says to retire first. |
| **A key retired in the middle of a run** | The helper reads the keys again under the lock before every install. A step that was installed before the retirement stays installed; a later server refuses the sums if only the retired key signed them, and the task pauses with `E_NOTE_SIGNATURE`. A replay of an install that is done is answered by `status` of its request key (which does not look at the note); the task asks `status` first (section 9). |

The release side (increment R1): `kingres-release-tool` signs the sums with more than one key and makes endorsements and retirements (`upgrade.SignEndorsement`, `SignRetirement`), `release.sh` takes several `--key-file`, ships the key directory into every package, writes the manifest, runs the preload test of section 5 and verifies the result with the helper's own `verify` in a test.

## 8. Task 5: the helper

The helper is built and documented in its [README](../../verifier/cmd/kingres-upgrade-helper/README.md); [ADR 0038](../adr/0038-the-upgrade-helper-takes-the-package-as-a-file-descriptor-on-a-unix-socket-and-installs-its-own-copy.md) records the decision and [ADR 0039](../adr/0039-the-key-set-is-files-owned-by-root-and-a-key-is-endorsed-by-a-signed-statement.md) the key set. In short:

- **Where.** `kingres/verifier/cmd/kingres-upgrade-helper` and `internal/upgrade`: it must verify with the code that signs (`internal/release`, `signednote`, `edkey`, `safefile`), and Go does not let another module import `internal` packages, so a separate module would copy about 900 lines. Standard library only. About 2,900 lines with comments, 2,400 without; it grew by a third with the set, the statements and the state checks.
- **How `kingresd` asks.** A Unix socket `/run/kingres-upgrade/helper.sock`, `root:kingres 0660`, one helper process per connection started by `kingres-upgrade.socket`. `SO_PEERCRED` uid check. A request is a strictly read JSON frame (at most 256 KiB) and **one file descriptor for each file of the set, at most eight**. The operations are `status`, `verify`, `install`, `key-add`, `key-retire`. **No field is a path, a program name or an argument.** A silent connection is dropped in 3 seconds.
- **The set.** One main package and the optional packages that are installed, **exactly** (an installed optional package that is not in the set, or a package in the set that is not installed, is refused: Q13 is answered, and an optional package is installed by the administrator, never by an upgrade). One transaction for the set. **A set of one file is today's case and works.**
- **The only actions.** A dry run and `dpkg --install --force-confdef --force-confold --refuse-downgrade <copy>...` on Debian; `rpm --upgrade --test <copy>...` and `rpm --upgrade <copy>...` on the RPM targets; read-only queries. The dry run exists because **`dpkg` unpacks before it checks `Depends`**: an unmet dependency would leave the package unpacked and not configured and the helper unable to repair it (finding M1 of the helper review, and M5 of the design review). **[Needs verification]** in H1 that the dry run of `dpkg` reports an unmet `Depends` of a set as a failure; if it does not, the helper reads `Depends` itself. **[Owner]** Q3: `dpkg`/`rpm` and not `apt-get`/`dnf`. ADR 0046 names `apt-get install --no-remove` and `dnf upgrade` for the manual procedure; the helper passes no option that removes and checks that the result is exactly the set, which is the same rule by other means; ADR 0046 should say so when it is accepted.
- **What a failure leaves.** If `dpkg` fails after it unpacked, `status` reports `E_HALF_INSTALLED` and every later request is refused until the operator has finished or undone the install (`dpkg --configure -a` after the missing dependency is installed; for RPM completing the transaction), and the answer to the failed request says so. An install that died leaves a marker that no request key clears; root looks at the package manager and runs `kingres-upgrade-helper recover`. These are the operator instructions of the console and the guide.
- **What it refuses**, with a code each: the peer, the shape, a file name, the set (`E_SET`, `E_SET_MISSING`, `E_SET_EXTRA`), the keys, the note (three codes) and the sums, a file that is not listed, no installed package, **a half installed package, an unknown installed package**, major, platform, not newer, a file that is not regular or empty or too large, a set that is too large, busy, **timeout of the copy**, no space, a hash, metadata, **a dry run that fails (`E_DEPENDENCIES`)**, a request key reused for another set, an interrupted install, an install that fails or whose result is not exactly the set, and for keys `E_KEY_INVALID`, `E_KEY_NOT_ENDORSED`, `E_KEY_WITHDRAWN`, `E_KEY_EXISTS`, `E_KEY_UNKNOWN`, `E_LAST_KEY`, `E_STATEMENT`. A refusal before the install changes nothing.
- **Privilege handling.** The helper starts as root from its unit and does not drop privileges. It copies the descriptors **before it takes the lock**, with a deadline (a minute and a second for every 2 MiB), so a source that stalls cannot hold the lock; it reads the keys and the installed packages **again under the lock**. It checks the owner and mode of its state directory and of every parent of the key directories at every install.
- **What it logs.** One JSON line per request in `/var/lib/kingres-upgrade/audit.log` (rotated at 1 MiB, four kept) and in the journal; an install writes a `started` line that is never dropped; refused-caller and unreadable-frame lines are limited to one in 10 seconds per kind. It holds no key and no package content.
- **Units.** Drafts in `packaging-draft/` with notes on the options that only the container tests can settle (`NoNewPrivileges` and SELinux transitions, `RestrictNamespaces`, `PrivateNetwork`, the capability list, `UMask`). The socket allows 16 connections; a caller whose connection is refused retries with a pause (a refusal at connect is not queued).
- **What the packages must install** (increment P1; not done): the helper in `/opt/kingres/bin`; the two units; the key directory; the state directory (`StateDirectory=` in the unit or `install -d` in the script); the socket enabled. The package does not own `keys` or `seen`.
- **Freshness.** What is and is not guaranteed: a signed release is accepted when it is newer than what is installed; there is no "latest" binding, so an older signed release that is still newer can be offered by whoever controls the path to GitHub or the upload; the helper cannot tell a withheld update from none (section 4).
- **The deb distribution.** The Debian file name carries no distribution release, so the platform check is empty for Debian; a package built for a newer release than the server is stopped by the dry run of the dependencies, not by a name. **[Recommendation]** the release names the platform in the signed manifest (or builds a deb per Debian release) and the helper binds it (increment R1).

**Review points** for the next independent review of the helper (the first version had one): the set rules and their order in `prepare`; that every path and argument comes from the validated names and the fixed lists; the copy-before-lock sequence and the deadline; that the keys and the installed packages are read again under the lock; the dry run and the check that the result is exactly the set; the marker and `recover`; the statements (dates, purpose, signer, the once-shipped record); the owner and parent checks; strict decoding; the audit rate limit; the units' capability list.

## 9. Tasks 6 and 7: preflight and the run

**The task.** Kind `cluster.upgrade`, subject `cluster/upgrade` (one unfinished upgrade at a time through `task_one_active_per_subject`), input: the target version, the source, the list of servers **in the order decided at the start**, the platform and the **set of files of each server**, the request keys, and what the administrator confirmed (the backup, the accepted outages, the typed target version). Registered with `Definition.Dynamic` (a step per server), `Committed` (section 12), and an `OnFail` that touches nothing.

**The state of the cluster, not of the task (H3).** A durable record in the system database, **`cluster_upgrade_state`** (`none` or `mixed`, the target, the servers at the target, the start time), is set by the first install step and cleared only by the final check or by a run that reaches its end. **The exclusion trigger refuses by this state, not by the state of the task**: while it is `mixed` no rebalance, table operation, bucket move, export, import, `server.add`/`remove`/`leave`, planned switchover, restore of preferred primaries (see the exception below), preload or configuration task, `extension.*` task or `ledger.upgrade` outside the run starts, whether the task is running, paused, failed or cancelled. Excepted: the automatic failover (it keeps the cluster available), and the read-only ledger verification and digest tasks. A new `cluster.upgrade` with the same target is allowed (it finishes the run). The routing settings, the banner and the alert are bound to this state too. The migration number and the codes (`KX010`, `KX011`, which `task.IsExclusionCode` has to learn) are placeholders until the merge.

**The preflight** is a dry run: the response lists checks, each `ok`, `warning` or `blocked` with a reason; the same list is run again as the first step. A `blocked` check refuses the start.

| # | Check | Source |
|---|---|---|
| P1 | Every server answers and is healthy; its service and its instances are running (a server stopped on purpose is not started by an upgrade: the package leaves a stopped service stopped, and the run **blocks** on one); no failover under way or lost lease | the servers' status |
| P2 | Every server has a helper of at least the version the release needs, and a trusted key signed the sums | `GET /upgrade/status`, `verify` |
| P3 | Every platform in the cluster has its set in the store, verified (**the optional packages that the servers have installed**; refused if a server has one the release does not build); no server runs from the container image; **the dry run of the package manager passes on every server** (the dependency pre-check; the manifest lists system packages the release needs) | the store, the helpers |
| P4 | The target is newer than every server (a server at the target is skipped: a run is **idempotent by target version**); no server is newer; the lowest version is at least `min_from`; **`internal_version` equals the installed one** (else: not rolling, section 6); **the schema of the system database of the release is readable by the installed code** (`sysdb_version`, section 9 step 8) | versions, manifest |
| P5 | The state is `none`; no unfinished task that the exclusion refuses | the task table, the state |
| P6 | `check_cluster()` is clean in every distributed database; no critical alert; every group that commits synchronously has its standby in sync | `check_cluster`, the replication state |
| P7 | An update path exists for each installed extension version in each database; **the phase 15 extension packages installed on any server are listed by name, the release's registry digests for them per platform are known, and the packages to upgrade first or with the main package are named** (`KE003`/`KE004` otherwise); third-party extensions are covered | the manifest against the databases and the registry |
| P8 | Disk space: the store, the helper's copy and `/opt` on every server, **and the volume of the data** | `GET /upgrade/status` |
| P9 | **Outage and stall:** for every group, the expected pause of its primary's restart; for the neighbour group whose standby restarts, the stall of its synchronous commits up to `StandbySyncGrace`; **for group 0 the stall of the task store**; **bulk `INSERT`, `INSERT ... SELECT`, a row with a non-constant key and `COPY` into distributed tables are refused while the routing settings are off**, for the whole run; **the ledger writes no blocks from the first restart until its update has run**. A group whose outage the administrator did not accept is `blocked` (**[Owner]** Q16) | topology, durability, measured numbers |
| P10 | The manifest says the preload list does not change (checked at release time); if it does, the console says to use the manual procedure | the manifest |
| P11 | The administrator confirmed that a backup exists and is restorable (the task does not check); the console says plainly that the restore point of step 3 is a WAL marker and **not** a backup | the request |
| P12 | No key operation is running; **a key operation is refused while a run is going** (the run holds a flag the key calls check) | the lock |
| P13 | **Atomic visibility (phase 8):** a database in a mode above `off` is listed. **[Recommendation]** the run **refuses** while any database is above `off` (the mode cannot leave `off` on a mixed cluster, and a restart is a recording gap); the administrator sets the mode to `off` first and back afterwards, which the console offers | the phase 8 settings |
| P14 | Each server's `kingresd.json` against `conffile_changes` of the manifest | the manifest, the servers |

**The steps** (frozen names, parameterised by server id; section 12):

1. `Preflight` (again, now authoritative). Writes the audit event of the start.
2. `Receive and verify on <server>` for every server (its own set). Any refusal stops the run **before anything is installed**.
3. `Take a restore point` (the step of `extension.update`).
4. `Switch the routing settings off`. **The pre-upgrade values are recorded once, durably and outside the run**, in a cluster record (first writer wins; each value tagged "set by the upgrade"), **not in the task's mark** (a task has one mark, which is also the committed flag, and a second run after a cancel would read `off` as the previous value and restore `off` for good). The record is cleared only when step 14 succeeds, or by an administrator who restores by hand. The list of settings is the manifest's. **[Needs verification]** that the configuration push of phase 13 carries these settings and reverts them.
5. For each server, in order: `Install on <server>`: the helper's `install` of the server's set with the request key `upgrade-<task id>-<server>`; **a step first asks `status` for the key**: `done` skips the install, `running` or `E_BUSY` means **wait** (the leader's own install restarts the very `kingresd` that asks), `interrupted` pauses with the instruction, unknown or failed runs `install`. Then `Wait for <server>`.
   **`Wait` is not "versionMismatch cleared":** it requires every instance on the server `running`; every standby instance on the server caught up **and back in `synchronous_standby_names` where the durability requires it** (streaming is not sync state; `StandbySyncGrace` lets a group commit without a standby after 30 seconds, so the next server is not restarted until the standby of the group whose primary just returned is in the synchronous set again); the standby of this server's own group, on the next server, streaming and in sync; the server's own `kingresd` reports the target version; and the leases are held. Each of these is read from the server, not inferred from an alert.
6. `Migrate the system database`: **after the last install and before any step that uses the new schema** (finding H1). `MigrateSystem` runs only when `kingresd` starts and after a join, and not on an instance in recovery, so a failover of group 0 during the leader's own install leaves the new `kingresd` of the new group 0 primary on the old schema, and nothing migrates it later. This step runs the migration **on the current group 0 primary, whoever it is**, reads the schema version back and compares it with `sysdb_version` of the manifest; it is idempotent. **A leader-acquisition duty** is added to the control plane as well (the leader that finds an older schema migrates it before it runs a task: increment C2). **Which code reads which schema:** an older `kingresd` that restarts against a migrated schema only logs that it would upgrade (`sysdb.CheckVersion` has no caller in production), so the rule for N and N+1 is: **the schema change is additive and readable by the previous release's code**, or the manifest says `sysdb_version` is not readable by it and the run is not rolling (P4). Test: a failover of group 0 at each point of the leader's own install.
7. `Mark: the point of no return` **in the same step, immediately before the first `ALTER EXTENSION ... UPDATE`** (not earlier: between the last install and the first alter a package downgrade by hand is still possible, so the engine must not yet treat the task as committed).
8. `Update the extensions`: in every database on every server, in the order of the guide, `ALTER EXTENSION ... UPDATE` through `ApplyExtensionInstall`: `kingres_shard`, `kingres_columnar` before `kingres_timepart`, `kingres_sketch`, **and `kingres_ledger` here and nowhere else**: the code of `ledger.upgrade` (`ALTER EXTENSION kingres_ledger UPDATE` in every group) is called by this step for the ledger databases (step 9 of the first draft duplicated it and is gone); **the ledger update is done as early as the shard update allows**, because from the first restart until it has run the ledger writes no blocks. Then **the phase 15 extensions**: the extension packages are upgraded with the main package (they are in the set or in the manifest's list), and the step runs `extension.update` logic for them and **checks `extension.package-check` on every server** (`KE003`/`KE004` while servers hold different files are expected during step 5 and are not errors until here). Idempotent per database and server; progress is the detail.
9. `Switch the routing settings back` to the recorded values, then clear the record.
10. `Atomic visibility` (only if P13 allowed a mode above `off`): restore the modes; the gap is recorded.
11. `Restore the preferred primaries` **when a group failed over during the run**: the exclusion's exception for it is lifted here; the step runs the restore (or, if the load headroom of P6 does not allow, raises the alert and leaves it to the administrator): after the run a group that failed over stays on its neighbour, with two primaries on one server.
12. `Final check`: reads **each server's** version and extension versions directly (the alert `versionMismatch` leaves out servers that do not answer and is not raised or cleared with fewer than two answers), `check_cluster()` clean in every database, `extension.package-check` clean, every instance `running`, every standby streaming. Then clears `cluster_upgrade_state`.
13. `Clean the store` (the files stay while the state is `mixed`).

The steps are renumbered in the code as a list of names; the numbers above are for this document.

**The order of the servers.** [guide/upgrade.md](../guide/upgrade.md) and the roadmap say "servers that hold only standbys first, the manager leader last". In the chained placement every server is the primary of its own group (architecture.md "Chained"), so **no server holds only standbys** and the rule selects nothing; "by the number of primaries" is no better, since every server holds one until a failover. This design orders: the manager leader's server, which is also the group 0 primary's, **last**; the others by id; after a failover during the run the order is recomputed from the topology before each server. A restart pauses the writes of its own group and stalls the groups it is the synchronous standby of (sections 10, 11). **The preload order cannot be copied** (`extregistry.RestartOrder` puts the standbys of a group before its primary when a library is added, and a restart of a whole server restarts all its instances, so the constraints form a cycle in the chained placement); **and the preload list is rewritten when the new `kingresd` starts** (`instance/configfile.go`), so a package that changes it changes it by itself with no order. A release that changes the preload list is therefore not upgradeable from the console in 0.3.0 (P10, Q16). For other releases a group's primary and standby run different package versions for a while, which physical replication allows for the PostgreSQL minors a package carries **[Needs verification]** (the cluster tests run a pair across the minor).

**Pause and resume.** A step returns `task.Pause(reason)` when a server does not come back within the timeout (**[Recommendation]** 15 minutes, tuned by the measurement), when the helper refuses with a code an operator can fix, when an extension update fails on a node, or between steps at the administrator's request. A paused task keeps its steps and is resumed by the leader from the step that paused. New REST operations `pauseUpgrade` and `resumeUpgrade`.

**A change of the manager leader.** The task is a row; the new leader resumes at the first step not done. The leader's own server is upgraded last, so the leader's `kingresd` restarts inside `Install on <leader server>`: the helper continues without it, the new leader's step asks `status` of the request key (`running` means wait, `done` skips), and goes on to `Wait`. **The new leader runs the rest of the task with the new code**, which is wanted, and which is why the list of steps is frozen (section 12) and the system database is migrated by a step (step 6).

## 10. Task 8: the pause of writes (U3) - what to measure first

**What a restart is.** A package upgrade restarts `kingres.service` and with it the database of the server: `ExecStop` fast-stops all instances while the lease is renewed, `TimeoutStopSec=120s`, the unit starts again, `kingresd` starts the instances, the standbys reconnect. For a server in the chained placement that is a restart of the primary of its own group and of the standby of its neighbour's. Writes to the group are paused for the shutdown, the start and the time until the lease is held again. **The group of the neighbour's standby**: its synchronous commits stall until the standby streams again, **and after `StandbySyncGrace` (30 seconds) the group commits without a standby, silently**, which weakens "no acknowledged write is lost" for that window. **Group 0** is the system database: when its standby's server restarts, the task store stalls for up to the grace, and when its primary's server restarts (the leader's, last) the task is resumed by the new leader.

**The measurement (increment M0, before the console promises anything).** A write load in the cluster rig (a writer per group inserting a row with a unique id, recording acknowledged ids and the time of each acknowledgement and error, and a probe every 10 ms), the package upgrade of one server, and for each group: the pause (the longest gap between two acknowledged writes, and the errors the clients saw); its parts (shutdown with its checkpoint, unpack, start, recovery, the lease, the standbys streaming and in the synchronous set again); **the stall of a synchronous group while its standby's server restarts, with and without the grace expiring**; **the stall of the task store when the group 0 standby's server restarts**; **no acknowledged write is lost** (every acknowledged id is there afterwards) under **both durability levels**, on both majors, the Debian package and one RPM target, a small and a large dataset, one and two standbys, and a package that changes the PostgreSQL minor. The numbers go into [guide/upgrade.md](../guide/upgrade.md) and into P9. **[Owner]** Q8: whether a bound is set; the recommendation is none, only the numbers and the explicit acceptance of the outage of a group that has no synchronous standby.

## 11. Task 9: a planned switchover and a hard failover between two versions

**A planned switchover** (move the primary of server *S*'s group to its standby before *S* restarts). The guide forbids it while versions are mixed for a defect of the **older** version: a server of the older version does not honour the request to read the proof of a stop alone (`ProofOnly`, `failover/types.go`, `cmd/kingresd/switchover.go`), and a repeated read can release a lease that the switchover just took. Whether it is safe is a property of the pair *(from version, to version)*; it is decided by tests:

1. Which released versions honour the request (a table from the failover code of each, **[Needs verification]**).
2. For each pair of the matrix, a cluster test of a planned switchover under the write load of section 10, with a fault at each step: no acknowledged write is lost, no group has two primaries, the lease is never released by the repeated read.
3. Whether the switchover shortens the measured pause enough to be worth the complexity.

Until a pair is shown safe the run does **not** use a switchover.

**A hard failover during the run (finding M2).** A restart that takes longer than the failure timeout, a server that does not come back, or a crash triggers an automatic failover with one side of the pair on the older and the other on the newer code. The first draft only said that failover is never refused. What has to be analysed and tested, and is a task of M0/T1 before the run is offered: (a) what the old and the new `kingresd` do on each side of a hard failover (the proof read, the fencing term, the promotion of a standby that is of the other version); (b) whether a standby of the older package can follow a primary of the newer (the replication across the minor); (c) what the task does after it: it re-reads the topology before each server (as the preload task does), does not restart an instance whose role changed in a way the order assumed, and **step 11 restores the preferred primaries at the end**; (d) the load headroom (a server that takes over a neighbour runs two primaries: the preflight P6 warns). A group that failed over to a standby that is not yet upgraded makes the restart of that standby's server the next restart of the same group: the run waits for the group to be in sync in between (the `Wait` of step 5).

## 12. Tasks 11, 12: failure, the stop state, the frozen step list

**Failure.**

| Event | What the task does | State left |
|---|---|---|
| A server cannot receive or verify the files (step 2) | stops, **nothing was installed** | unchanged |
| The helper refuses an install before the copy (`E_*`) | pauses with the code and the text; the administrator fixes and resumes, or cancels | servers before it are new |
| **The dry run fails** (`E_DEPENDENCIES`) | pauses, nothing changed on that server; the administrator installs the dependency and resumes | as above |
| `dpkg` or `rpm` fails after it began (`E_INSTALL`) | pauses with the excerpt; `status` says `E_HALF_INSTALLED` and no request installs until the operator ran `dpkg --configure -a` (or completed the transaction) | mixed, possibly one server half installed |
| The helper died in the middle | the marker stays; the task pauses; root runs `recover` after looking at the package manager | as above |
| A server does not come back in the timeout | pauses; failover handles its groups as designed; the returned server is rebuilt as a standby by the failover rules | mixed |
| **The new `kingresd` does not start** (a conffile key it does not know, a missing library) | the leader cannot read `status`; the task pauses on the timeout; the instruction names `journalctl -u kingres`, `dpkg --configure -a`, and the key of `kingresd.json`; `Wait` is never marked done on `versionMismatch` alone | mixed |
| **Disk full in the middle of an install** | the helper checks space before the copy but cannot know the unpacked size; `dpkg` fails (`E_INSTALL`), possibly half installed, as above; P8 checks `/opt` and the data volume with a margin | mixed |
| An extension update fails on a node | pauses with the database and the node; the routing settings stay off | all packages new; some extensions updated |
| The manager leader changes | the new leader resumes (section 9) | as above |
| A failover during the run | the run re-reads the topology before each server; the failover is never refused; step 11 restores the preferred primaries at the end | as above |
| A key is retired in the middle | the next server refuses the sums if only that key signed them; the task pauses (`E_NOTE_SIGNATURE`) | mixed |
| **The system database migration step fails** | pauses; the new code does not run steps that need the new schema | as above |

**The stop state; cancel (finding H3).** There is no downgrade and no rollback in 0.3.0 (U4). The state **`cluster_upgrade_state = mixed`** (section 9) is what guards the cluster; the task's state is not. What each point leaves:

| Where | The cluster | What works | What does not | Exits |
|---|---|---|---|---|
| after step 2 or 3 | unchanged (state `none`) | everything | | cancel (nothing to undo); or start again |
| inside step 4 | the routing settings partly off | single-key reads and writes | bulk `INSERT`, `INSERT ... SELECT`, `COPY` into distributed tables where off | resume, or restore by hand from the recorded values |
| inside step 5 | **mixed packages**, state `mixed`, settings **off**, extensions at their old versions; the ledger writes no blocks on a server that is new; `versionMismatch` | single-key reads and writes (routed) | distributed scans and fan-out writes, **multi-row `INSERT`, `INSERT ... SELECT` and `COPY` into distributed tables**, bucket moves, `create_distributed_table`, no rebalance, table change, switchover (the exclusion enforces it) | **resume** (forward); **cancel** (an administrator, with the typed target version) ends the task and **leaves the state `mixed` and the guard on**; a new run of the same release finishes it (idempotent by target version) |
| after step 5 before the mark | all packages new, schema migrated or not | as above | as above | resume; cancel as above; a package downgrade by hand is still possible but not promised |
| after the mark (the first `ALTER EXTENSION`) | all packages new, **some databases updated** | as above for the databases not updated; the columnar and time-partition databases in their old or new version as listed by the step's detail | as above | only **resume**: `ALTER EXTENSION ... UPDATE` has no downgrade; the engine's `Committed` guard pauses instead of failing; **cancel of a committed upgrade is not offered** (the confirmation text says why) and an administrator can only end it with an explicit "abandon" that records a note and **leaves the state `mixed`** |
| after step 9 | all new, settings back | everything | | resume |

**Cancel is its own operation, `cancelUpgrade`, `kingres_admin` only, with a typed confirmation of the target version** (the existing `cancelTask` needs only `kingres_ops` and is **refused for `cluster.upgrade`**: a kind-specific guard in `Definition.Cancellable`). What cancel means: **before step 5** it ends the run and the state is `none`; **after the first install** it ends the task, **leaves the state `mixed`** (so the exclusion and the banner stay until a new run reaches the end or an administrator, on the Upgrade page, declares the cluster consistent after checking it), and the stored files stay; **after the mark** it is "abandon", with the same effects and a note. The console says in words which state the cluster is in, what does not work, and what the operator does.

**The stop state is tested with a fault at every step** (section 14); the table is the specification of what the test asserts.

**The frozen list of steps.** The engine resumes by position and rebuilds the steps from the code on every run (`task.go`); stored step names are never compared with the code's. The leader that runs the end of the task is **a different version** from the one that made it. Therefore: the names and the order of the steps of `cluster.upgrade` are a compatibility contract for all versions that support the console upgrade; a **golden list of every released version** is kept in a test (not only the current one); **an engine check compares the stored step names with the code's on resume and pauses with a clear note when they differ** (increment C2: a small change of `internal/task`, with its own test); a change of the list needs a **new kind** (`cluster.upgrade.v2`) that a version offers only when every server can run it. The *behaviour* of the later steps may change from version to version. Section 11's possible "switch over" step is therefore a new kind, not an addition.

**Downgrade refusal** is in four places: the console does not offer an older release; the preflight blocks a target that is not newer than every server (P4); the helper refuses a set that is not strictly newer (`E_NOT_NEWER`); `dpkg --refuse-downgrade` and `rpm --upgrade` refuse an older package themselves. The replay of an older, validly signed package is the attack the check stops.

**Mixed-version rules** while the state is `mixed`: no switchover and no restore of preferred primaries outside step 11; no bucket move; no rebalance, table change, export or import; `create_distributed_table` refuses (the library message); the routing settings are off; `versionMismatch` stays until the last server and the last extension update; the console shows a banner. The rules are the guide's, now enforced by the state instead of by the reader.

## 13. Task 13: the interfaces

**REST** (all additive; one contract revision, **placeholder 0.38.0**, renumbered when merged):

| Operation | Method and path | Role | Does |
|---|---|---|---|
| `getUpgradeStatus` | `GET /api/v1/upgrade` | `kingres_readonly` | the version, platform, installed set and helper of every server; the newer release; the store and its verification per server; the key set per server; **the state `none`/`mixed`**; the current run |
| `getUpgradeSettings`, `updateUpgradeSettings` | `GET`, `PUT /api/v1/upgrade/settings` | read `kingres_readonly`; write `kingres_admin` | `checkEnabled`, `checkInterval`, `fetchEnabled` |
| `checkUpgrade` | `POST /api/v1/upgrade/check` | `kingres_admin` | ask GitHub now |
| `listUpgradeReleases` | `GET /api/v1/upgrade/releases` | `kingres_readonly` | the releases offered |
| `fetchUpgradeRelease` | `POST /api/v1/upgrade/releases/{version}/fetch` | `kingres_admin` | `upgrade.fetch` |
| `createUpgradeUpload`, `getUpgradeUpload`, `uploadUpgradeChunk`, `deleteUpgradeUpload` | `/api/v1/upgrade/uploads` | `kingres_admin` | the chunked upload |
| `getUpgradePreflight` | `POST /api/v1/upgrade/preflight` | `kingres_admin` | the dry run |
| `startUpgrade` | `POST /api/v1/upgrade/runs` | `kingres_admin` | starts `cluster.upgrade`; **the body carries `confirm` equal to the target version** (as other destructive operations ask for the name), the backup confirmation and the accepted outages; the audit event is written **before the first install** |
| `pauseUpgrade`, `resumeUpgrade` | `POST /api/v1/upgrade/runs/{id}/pause`, `/resume` | `kingres_admin` | |
| `cancelUpgrade` | `POST /api/v1/upgrade/runs/{id}/cancel` | `kingres_admin` | typed confirmation; the meaning above; **`cancelTask` refuses this kind** |
| `declareUpgradeConsistent` | `POST /api/v1/upgrade/state/clear` | `kingres_admin` | clears `mixed` after the versions agree and the check is clean (the final check does it by itself) |
| `listUpgradeKeys`, `addUpgradeKey`, `retireUpgradeKey` | `/api/v1/upgrade/keys` | read `kingres_readonly`; others `kingres_admin` | a key with its endorsement (without one: recorded as pending); a retirement **with the project's statement** |
| (existing) `getTask`, `listTasks` | | `kingres_readonly` | readable by every role: the task's input (the server list, the request keys, the platforms) is visible to read-only users; the design accepts that, it holds no secret |

**Roles.** `kingres_admin` does everything that changes anything; `kingres_readonly` reads the Upgrade page; **`kingres_ops` may read and nothing more** ([Owner] Q6): it can already cancel other tasks, and the matrix says so for this one. Every action is an audit event (`upgrade.check`, `fetch`, `upload`, `start`, `pause`, `resume`, `cancel`, `state.clear`, `key.add`, `key.retire`, `settings`) with the target version, the fingerprints, and for an install the request key and the helper's answer code. Alerts: `upgradeAvailable`, `upgradeStopped`, `releaseKeyPending`, `upgradeHelperMissing`, `clusterMixed` (while the state is `mixed`) and the existing `versionMismatch`.

**Console.** One page, **Upgrade**: the installed version, platform, set and helper of every server, the newer release and its verification per server, the files, the key set (state per server, fingerprint, the local command for a pending key), the preflight with its reasons and the expected pause and stall per group, **the plain statement of what is refused while the routing settings are off and that the ledger writes no blocks until its update has run**, the confirmations (backup, accepted outages, the typed version), the progress per server with pause, resume and cancel, and a banner on every page while the state is `mixed`. The release's notes come from GitHub and are shown as **escaped plain text, truncated**, with a link.

**`kingres-cli`** (kept current with every REST change; the coverage test fails without these):

```
kingres-cli upgrade status
kingres-cli upgrade check [--wait]
kingres-cli upgrade settings show
kingres-cli upgrade settings set [--check-enabled BOOL] [--check-interval DURATION] [--fetch-enabled BOOL]
kingres-cli upgrade release list
kingres-cli upgrade release fetch VERSION [--wait]
kingres-cli upgrade upload add FILE...            (the sums, the note, the files of each platform's set)
kingres-cli upgrade upload list | delete ID
kingres-cli upgrade preflight VERSION [--json]
kingres-cli upgrade start VERSION --confirm VERSION --confirm-backup [--accept-outage GROUP...] [--wait]
kingres-cli upgrade show [TASK]
kingres-cli upgrade pause TASK | resume TASK
kingres-cli upgrade cancel TASK --confirm VERSION
kingres-cli upgrade state clear
kingres-cli upgrade key list
kingres-cli upgrade key add --key-string K [--endorsement-file F]
kingres-cli upgrade key retire FINGERPRINT --statement-file F
```

The local commands are not part of the CLI: `kingres-upgrade-helper keys add-local | retire | unretire`, `recover`, run by root on the server.

## 14. Task 14: the tests

**Done now (the helper, with a fake package manager behind the `Runner` interface):** see the README of the helper and the work log: the accepted path with the exact command lines, **a set of three files in one command**, every refusal of section 8 with an assertion that nothing was installed, no record or marker was written, no private copy was left, and one audit line was written; the replay of a request key; a file that is replaced after the checks; a stalled copy that does not take the lock; the keys and the installed packages read again under the lock; the set rules; the result check against a removed and an extra package; the half installed state; the marker; the key set and the statements; strict decoding; the audit rotation and rate limit; the local commands; and on Linux the socket (a set of two, bad frames, more descriptors than a set can have, the first-byte timeout, a pipe, the lock).

**Still to do, by increment:**

| Test | What it needs | Increment |
|---|---|---|
| **A fake release server** (HTTPS, a release API, assets, ETags, redirects, a refused address, a body too large or slow, a duplicate asset, a tag that disagrees with the file names) | C1 | C1 |
| **The helper under its units in containers**: real `dpkg` on Debian 12 and 13 and real `rpm` on `el9`, `el10`, `fc44`, `fc45`, both majors: an upgrade through the socket as the user `kingres`; **a set of main + optional packages in one transaction**; **a package with an unmet dependency refused by the dry run and nothing changed**; **a package that fails after unpacking and the `E_HALF_INSTALLED` status and recovery**; another user; a request while another runs; a replayed older package; a file that changed after verification; a request after the service restarted; **the upgrade of the helper by itself**; that `kingres.service` restarting during an install does not stop the helper; the hardening does not break a maintainer script; `ProtectSystem=strict` can connect to the socket; SELinux analysis; **the stopped-service rule**: a server whose service was stopped on purpose stays stopped through the install | H1 (a directory of its own under the helper's) |
| **A synthetic release N+1 that changes everything a release can change**: an extension version bump, a system database migration, a new internal API field, an `internalapi.Version` bump (expected refusal), a preload list change (expected refusal), a removed `kingresd.json` key (expected refusal in P14), a new library dependency (expected dry run refusal), a new optional package version. Built from the tree for the tests, signed with a test key; without it steps 6 to 12, the migration timing and the frozen list cannot be tested before 0.4.0 | R1, T1 | T1 |
| **The pause and the stall** (section 10), both durability levels, the grace expiring | M0 | M0 |
| **Cluster tests of the whole run with a fault at every step**, under a write load and the check that nothing acknowledged is lost: a server dies during its own install; the leader changes at each step; **a failover of group 0 at each point of the leader's own install, both outcomes** (the migration step); an old `kingresd` restarted on a migrated schema; a package fails verification on one server; the helper refuses on one server; an extension update fails on one node; a failover during the run and the restore at the end; a server that does not return; **disk full in the middle of an install**; **a key retired in the middle**; **`E_BUSY` and `running` on the replay during the leader's own install**; **cancel then a new run (the routing settings are restored to the recorded originals, not to `off`)**; **cancel after the mark**; the stop state of section 12 asserted at every step; **the exclusion while the state is `mixed` after a cancel**; `cancelTask` refused for the kind; the golden lists of steps of every released version and the engine's check on resume; **phase 8 modes above `off` (refused by P13)**; **phase 15 extension packages installed (P7, `KE003`/`KE004`)** | C2, T1 | T1 |
| **The internal API compatibility test** (the previous release's binary against the new one over every call of `Calls`, golden files) | T1 | T1 |
| **The key set through the console path**: a rotation through a transition release; an added and endorsed key; an added key without endorsement that stays pending; a retired key; a release signed by an unknown key; a forged, expired or replayed endorsement; a retirement shipped by a package | C1, H1 | T1 |
| **Package tests** of a version-to-version upgrade on the Debian and the four RPM targets and both majors, installing through the helper's own commands, **from N-1 and N-2 and with a skipped version if more than one from-version is supported** | P1, T2 | T2 |
| **Contract tests**: the operations, roles (`kingres_ops` and `readonly`), audit events, CLI coverage, golden requests shared by the helper and its client | C3, L1 | C3 |
| **One recorded manual run against a real GitHub release** | V1 | V1 |

Machine rules: the cluster tests need the lanes and the WSL area; container tests need Docker and disk (check the free space of the drive first, stop under 30 GB); neither runs while the 0.2.0 release gate runs.

## 15. Increments, relative sizes and order

Sizes are relative (S about a day, M a few days, L about a week or more). "Waits" means the increment touches `kingres/control-plane`, the contract, the console or the packaging, which the three merges of 0.2.0 change; they wait until those have landed.

| # | Increment | Touches | Size | Waits for the 0.2.0 merges? | After |
|---|---|---|---|---|---|
| **H0** | **The helper (set, dry run, statements, state checks): code, unit tests, drafts, README; this design; ADR 0038 and 0039** | `kingres/verifier`, docs | L | no, **done** | |
| H1 | Container tests of the helper (section 14), the capability list and the sandbox fixed by them, the SELinux check | a new directory under the helper's | L | no (needs Docker and disk) | H0 |
| H2 | **Independent review of the second version of the helper (the set, the dry run, the marker, the statements)**, fixes, and the helper's `verify` accepting the manifest's name | `kingres/verifier` | M | no | H1 |
| R1 | Release side: key directory and retirements in the packages, signing with several keys, endorsements and retirements, **the manifest and its preload test**, the platform of the deb, the optional packages, `release.sh`, [dev/releases.md](../dev/releases.md) | `packaging/release`, `kingres-release-tool`, docs | M | **yes** | H0, Q4, Q7 |
| M0 | The measurement of the pause and the stall, the hard failover analysis and the version matrix of the switchover (sections 10, 11) | new tests in `clustertest`, the guide | M | **yes** | a free rig |
| P1 | Packaging: the helper, the units, the key and state directories, the scripts' rules, SELinux, in the Debian package and every RPM, **with the optional packages of phase 16 when they ship** | `packaging/deb`, `packaging/rpm`, `packaging/test` | M | **yes** | H1, R1 |
| C1 | Control plane: the store, the GitHub client with its fake server, the upload, the internal calls (`LeaderOnly`, the size exemption, the idle body), the helper client, the key records and `cluster_upgrade_state` (migrations), the settings | `control-plane`, the system database | L | **yes** | H2 |
| C2 | The task `cluster.upgrade`: preflight (14 checks), the steps, pause and resume, `cancelUpgrade`, the exclusion by state, the system database migration step **and the leader-acquisition duty**, the extension, ledger and settings steps with the durable record, the final check, the engine's check of step names on resume | `control-plane`, `internal/task` | L | **yes** | C1, M0, **R1 (the manifest format)** |
| C3 | The REST contract (placeholder 0.38.0), generated types, roles, audit events, alerts | `api`, `control-plane` | M | **yes** | with C1 and C2 |
| W1 | The console page Upgrade and the banner | `web` | M | **yes** | C3 |
| L1 | The `kingres-cli upgrade` commands, tests, README | `control-plane/cmd/kingres-cli` | S | **yes** | C3 |
| T1 | Cluster tests, the synthetic release, the internal API compatibility test, the key set tests (section 14) | `clustertest` | L | **yes** | C2, P1, R1 |
| T2 | Package tests of version-to-version upgrades on every target through the helper's commands | `packaging/test` | L | **yes** | P1 |
| D1 | `guide/upgrade.md` rewritten around the console with the manual procedure kept; release notes; the wiki; **the corrections of [architecture.md](../architecture.md) task 7 and of the guide's "An order for a whole cluster"** (they say "servers that hold only standbys first" and "the restart order that exists is kept", which sections 9 and 11 show cannot be done; the 0.3.0 limit for preload changes; what is refused while the routing settings are off) | docs | S | no (docs) but waits for the numbers | M0, T1 |
| V1 | One recorded manual run against a real GitHub release | | S | | all |

Order: H1 then H2 (the review gates everything that installs); R1 and M0 in parallel with C1; P1 after H1 and R1; C2 after C1, M0 and the manifest format; C3, W1, L1 with them; T1 and T2 last; D1 and V1 close the phase. **Phase 16 increment 3 (the packages) does not start until the helper takes a set (H0 done) and is released only with P1** (ADR 0046, point 3). The phase needs nothing else from phases 16 or 17. It adds system-database migrations (keys, releases, the state, the exclusion) and **no SQL object of the extensions**; if C2 finds it needs one, the rule of one line of work at a time on `contrib/kingres_shard` applies.

## 16. Questions for the project owner

Each has a recommended default; the work goes on with the default unless the owner says otherwise. Q17 to Q19 are new.

| # | Question | Recommended default |
|---|---|---|
| Q1 | The first release with the helper (0.3.0) cannot be installed through it: a cluster at 0.2.0 reaches it by the manual procedure. | Accept; say it in the 0.3.0 release notes and the guide |
| Q2 | Is the check for a newer release on or off by default? | **Off** until an administrator switches it on |
| Q3 | The helper installs with `dpkg` and `rpm` (no network, fixed arguments, a dry run) and not with `apt-get` and `dnf`. | `dpkg` and `rpm`; one package test installs with the same commands |
| Q4 | Each release publishes a signed upgrade manifest (`kingres-upgrade-<version>.json`, in the signed sums) whose fields are in section 5, and `release.sh` tests the preload field. | Yes |
| Q5 | A cluster with a server that runs from the container image is not upgraded from the console. | Refuse the whole run and say which server |
| Q6 | Roles: `kingres_admin` for every action that changes anything; `kingres_readonly` and `kingres_ops` read. | As stated |
| Q7 | How long the two release keys overlap in a rotation. | At least two releases and not less than six months |
| Q8 | A fixed bound on the pause of writes, or only the measured numbers and an explicit acceptance? | No fixed bound; numbers and acceptance |
| Q9 | An endorsement signed by the new key as well (proof of possession). | No |
| Q10 | A scheduled start (a maintenance window). | Not in 0.3.0 |
| Q11 | Who may start: one `kingres_admin` or two. | One, with the typed version and the audit event written before the first install |
| Q12 | How long the fetched or uploaded files stay. | Removed when the run ends; **kept while the cluster is mixed**; 7 days if never run |
| Q13 | **Answered by the set rule of ADR 0046:** the helper takes a set; the optional packages of the set are exactly the installed ones; an optional package is installed by the administrator, never by an upgrade. Left open: the RPM extension packages of phase 15 (`kingres-pg<major>-<extension>`), which the helper does not understand yet and refuses (`E_UNKNOWN_INSTALLED`). | Refuse for now; add them to the allowed names when the extension packaging has merged and has its per-platform digests |
| Q14 | A cluster that has groups without a standby: the upgrade is an outage of those groups. | Refuse unless the administrator names the groups whose outage is accepted |
| Q15 | The notes of a release are shown. | As escaped plain text, truncated, with a link |
| Q16 | A release that changes the preload list cannot be upgraded in the chained placement by a whole-server restart. | Not upgradeable from the console in 0.3.0 |
| **Q17** | **A key is retired over the socket only with the project's retirement statement (or shipped in a package, or by root locally); an administrator's click alone does not retire a key.** This narrows ADR 0037 ("an administrator can retire a key"), because the first reading lets a compromised service roll the set back or stop upgrades for good, and a retirement could not be undone. | Accept the narrowing; ADR 0037 stays as accepted until the owner says |
| **Q18** | **A release that bumps the internal API version is not upgraded rolling:** the console refuses and the guide has an offline procedure for it. | Accept; the release process refuses a bump without a manifest note |
| **Q19** | **A database in an atomic visibility mode above `off` (phase 8) makes the run refuse**; the administrator sets the mode to `off` first. | Refuse (once phase 8 ships; today the check is a placeholder) |

## 17. What this design leaves open that nobody can decide yet

- The measured pause and stall, the hard-failover analysis and the switchover matrix (sections 10, 11): numbers, not opinions.
- The real behaviour of `dpkg` and `rpm` under the unit's hardening, the dry run of a set that has an unmet dependency, the upgrade of the helper by itself, and SELinux enforcing on the RPM targets.
- GitHub's rate-limit and conditional-request behaviour for the unauthenticated API; the asset hosts and download addresses.
- Whether the configuration push of phase 13 carries the routing settings and reverts them (step 4).
- Physical replication between two package versions of the same PostgreSQL major with different minors.
- The next independent review of the helper (the second version).

## 18. Where this design differs from the findings of the two reviews

The helper review (11 low, 6 medium): all medium findings are closed in code except as noted: M1 (dry run, half-installed status, the README sentence corrected; the dry-run behaviour of `dpkg` on a missing `Depends` is **[Needs verification]** in H1), M2 (retire over the socket only with a statement, `unretire`, the lock in the local commands), M3 (shipped retirements, the once-shipped record, dated statements), M4 (copy before the lock with a deadline, per-connection limits), M5 (rotation and rate limit), M6 (first-byte timeout, 16 connections). Lows: L1 to L3, L6 to L9, L11 closed; L4 (the deb platform) and L5 (freshness) are stated, not closed, because they are decisions of the release process (section 8); L10 is a note in the unit drafts.

The design review (5 high, 10 medium, 9 low): H1 to H5 and M1 to M10 are in sections 4 to 15 above. Disagreements: L9 counts the verification code of `signednote`, `release` and `edkey` with their tests; without them it is about 860 lines, which is the figure the design gives. The reviewer's finding that the stop table lacks a row for step 3 is not taken: step 3 changes nothing. The suggestion in H1 to run `MigrateSystem` "when this server becomes the group 0 primary" is taken as the leader-acquisition duty of C2, and the explicit step is kept as the proof, because a duty that fires on a promotion cannot be shown to have run in the middle of a task.
