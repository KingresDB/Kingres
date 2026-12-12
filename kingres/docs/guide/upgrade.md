<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Upgrading

Three things change when you upgrade: the package (the programs, including `kingresd` and the console), the extensions in each database (SQL objects), and the cluster's own state in the system database. The package does the first and the third by itself. The second you do by hand.

Before you begin: back up ([operator-guide.md](operator-guide.md), section 7), and read the release notes and the [CHANGELOG](../../CHANGELOG.md) for the version. The first release was 0.1.0, and 0.1.1, 0.2.0, 0.2.1, 0.2.2 and 0.2.3 followed, then 0.3.0, 0.3.1 and 0.4.0: the paths below are the ones the code and the tests support for the steps between versions, including 0.1.x to 0.2.0 (see the `[0.2.0]` section "Upgrade" of the CHANGELOG) and [0.2.0 to 0.2.1](#from-020-to-021), [0.2.1 to 0.2.2](#from-021-to-022), [0.2.2 to 0.2.3](#from-022-to-023) [0.2.x to 0.3.0](#from-02x-to-030), [0.3.0 to 0.3.1](#from-030-to-031) and [0.3.1 to 0.4.0](#from-031-to-040).

## From 0.3.1 to 0.4.0

0.4.0 is a large release: the shared credential store, backup and restore, clone and snapshot, live transfer of a database, atomic visibility and the multi-node ledger, the upgrade of a Kubernetes cluster by the operator, adoption of an existing database, and Debian 12 and 13 packages. What it changes is in the `[0.4.0]` section of the [CHANGELOG](../../CHANGELOG.md). This section is for a cluster that runs 0.3.1. It is written from the code and the ADRs of the 0.4.0 line; it was also run on the release candidate of 0.4.0: a Debian-family package, an RPM and an image each upgraded from a 0.3.1 server that held data (all ten migrations, 0050 to 0059, applied; `kingres_shard` 0.10 to 0.12 by one `ALTER EXTENSION ... UPDATE`; `kingres_timepart` 0.5 by the `extension.update` job of `kingresd`; the data was intact), and a three-server cluster on Kubernetes (kind) went from 0.3.1 to 0.4.0 by the manual procedure of the Kubernetes guide. The operator's upgrade of a Kubernetes cluster by an image run (test-operator-upgrade.sh, with a test 0.4.1 image built from the 0.4.0 release candidate as the target, the operator pod killed after every pod replacement) and the manual step from 0.3.1 were run on kind (kind v0.33.0, Kubernetes v1.37.0) on PostgreSQL 18 and 19 on 2026-12-10 and passed. The signed rolling upgrade of package servers from the console was not run end to end, because that needs a second signed release as its target.

### What you do, in order

1. **Back up first, and test that the backup restores** ([operator-guide.md](operator-guide.md), section 7). There is no rollback of a package, of a system database migration or of an `ALTER EXTENSION ... UPDATE`. The managed backup of 0.4.0 (phase 22) is off until an administrator switches it on, so the first backup of the upgrade is one you make by other means.
2. **Read [limitations.md](limitations.md) and the CHANGELOG section of 0.4.0.**
3. **Upgrade the package or the image, one server at a time, the manager leader last**, as in "The package" and "An order for a whole cluster" below. The package upgrade restarts the service and with it the instances of the server; a group without a synchronous standby is unavailable while its server restarts. Servers of 0.3.1 and of 0.4.0 work together while it lasts and the alert `versionMismatch` shows the progress; finish without delay. The rolling upgrade from the console is possible from 0.3.0 on, and the preflight of the run decides whether it accepts the release. In the source the preload list of the instances and the version of the internal API (`1`) are the same as in 0.3.1, so neither of the checks that refuse a release for those reasons has cause to; this was not run against a signed 0.4.0 release. **Debian 12 and 13:** the signed manifest of 0.4.0 does not list the Debian files, because a node of 0.3.x refuses a manifest with a platform key it does not know ([ADR 0076](../adr/0076-the-debian-package-is-also-built-for-debian-12-and-13-each-in-a-container-of-its-release.md)). The `.deb` files of 0.3.1 and earlier were built for Ubuntu 24.04 and do not install on Debian at all, so there is no Debian upgrade into 0.4.0: a Debian host installs 0.4.0 as a new package ([install.md](install.md)), and the console upgrade of a Debian node is supported from 0.4.0 to later releases.
4. **The system database is migrated by `kingresd` itself**, by ten new migrations, **0050** to **0059** (0.3.1 ends at 0049): 0050 the credential store, 0051 adoption of an existing database, 0052 the image run of the upgrade (it replaces the functions of migrations 0048 and 0049 so that the new task kind takes part in the exclusion rules `KX011` and `KX012`), 0053 and 0054 backup and restore, 0055 clone and snapshot, **0056** the witnesses and **0057** the notary of the ledger, **0058** atomic visibility, **0059** live transfer. Every server migrates its own system database at its own start, unless that database is a standby (it gets the migrations by replication); you do nothing. They are not reversible. A test migrates a system database up to 0049 (the schema of 0.3.1) and up to 0055 and checks that the result has exactly the schema of a fresh one.
5. **Update the extensions** in every database that uses them, on every server, after every server runs the new package ([the section below](#the-extensions-alter-extension--update)). Two have a new version: **`kingres_shard` 0.10 to 0.12** (one `ALTER EXTENSION kingres_shard UPDATE` takes 0.10 through 0.11 to 0.12: 0.11 adds `kingres.lock_table_everywhere` for clone and snapshot, 0.12 the objects of atomic visibility) and **`kingres_timepart` 0.4 to 0.5** (a table with a DEFAULT partition can have a policy; until the update the behaviour is that of 0.4 and the console says "not read"). `kingres_ledger` stays 0.3, `kingres_columnar` 0.2 and `kingres_sketch` 1.0. The order rule of `kingres_shard` holds: update every node soon after the last restart, and start no bucket move before. The console does the update for you in the rolling upgrade, and by hand it is the operation `extension.update` (the console and REST), which takes a restore point first. The atomic visibility of a database cannot be switched on before every primary of its groups has the 0.12 objects: the page says what a node lacks.
6. **Check at the end:** the alert list has no `versionMismatch`; `SELECT * FROM kingres.check_cluster()` on the map group primary is clean; the Servers page shows every server at 0.4.0.

### Restart every instance before `secret rekey` or `secrets-key-file`

See the section "From 0.3.x to 0.4.0: restart every instance before `secret rekey` or `secrets-key-file`" below. The credential store itself needs nothing from you: the default key file is `/var/lib/kingres/secrets/store.key`, and what it does and does not protect is said first in [credential-store.md](credential-store.md).

### Contract and clients

The REST contract goes from 0.42.0 (0.3.1) to **0.53.0**, additive in each revision (0.43.0 to 0.53.0; see [../../api/README.md](../../api/README.md)); a client written for 0.42.0 keeps working. `GET /api/v1/openapi.yaml` of a server returns the document of its own version ([ADR 0071](../adr/0071-kingresd-serves-the-openapi-document-of-its-own-version.md)). The console, `kingresd` and `kingres-cli` of one package belong together. Two answers are more correct than before, which a script may notice: `GET /api/v1/cluster` and `GET /api/v1/cluster/summary` now count the open alerts of all servers (they answered 0 in every release until 0.3.1), and say when the count may be incomplete (`openAlerts.partial`, `missingServers`) (issue 66).

### Settings and features that are off by default

Nothing below does anything until an administrator switches it on; the upgrade changes no behaviour of a running cluster by itself.

- **Backup and restore** (phase 22): off until switched on; no schedule of restore points of its own.
- **Clone and snapshot of a database and a table** (phase 23): the three parts are off (`getCloneSnapshotSettings`).
- **Live transfer of a database** (phase 24): `liveTransfer.enabled` is false; switching it off is refused while a transfer is active.
- **Atomic visibility** (phase 8): the mode of every database is `off`; it is set per database, one stage at a time, and has a cluster-wide kill switch.
- **The ledger witnesses and the notary**: no witness is listed and the notary submitter is off.
- **`analytics.trustedOwners`** is empty, so the analytics operations behave as in 0.3.x; the global setting `analytics.allowNonSuperuserOwners` stays, deprecated.
- **`kingres_timepart.default_scan_max_mb`** is 0 (only an empty DEFAULT partition is accepted).
- **The check for a new release and the fetch of one** stay as you left them (`checkEnabled`, `fetchEnabled`).
- **The optional key `build_commit` of the signed upgrade manifest** is read and ignored by 0.4.0; nothing reads it yet.

### Kubernetes

**The step from 0.3.x into 0.4.0 is the manual procedure** of the [Kubernetes guide](kubernetes.md) ("What the chart alone does not do", the item "Upgrade"): the image run is a task of the running `kingresd`, and a cluster that runs 0.3.x has none ([ADR 0075](../adr/0075-the-operator-upgrades-a-kubernetes-cluster-by-replacing-pods-in-the-order-of-an-image-run-of-kingresd.md)). Upgrade the operator chart first: the Role gains `delete` on `pods`, and the CRD (a chart template guarded by `crds.install`, so `helm upgrade` carries it) gains `status.update.runId`, `releasedRevision` and `imageDigest`. Then change the image of the StatefulSet, delete the pods one at a time with the manager leader's server last, and update the extensions. **From 0.4.0 to the release after it** the operator does the upgrade: change `spec.version` and `spec.image.digest`, approve the staged revision (`spec.update.approve`), and the operator starts the image run and deletes the pod that the run awaits; see "Upgrade by the operator" in the Kubernetes guide. The check of the image on the nodes (`spec.update.imageCheck`) is `Manual` by default; `Pod` is available. The PostgreSQL server certificate on port 5432 now also names the client Service (`<name>-client` and its namespace forms), so `sslmode=verify-full` works through the Service. Checked on kind with the release candidate (three servers): the operator chart upgraded in place (new CRD fields, `delete` on pods); a 0.3.1 cluster with a staged 0.4.0 answers `UpgradeUnsupported` / `NoImageRun`, as written above; the manual procedure took the cluster to 0.4.0 pod by pod, the manager leader last; after `renewServerCertificates` the certificate of each server named the client Service and a client of another namespace verified it with `sslmode=verify-full` (the connection then stopped at the access rules, which is the next gate and not the certificate). The approval refusals (another revision, no backup confirmation, a typed version that differs, a digest that differs) and a release missing from the store (`ReleaseNotInStore`) were checked too. The operator upgrade by an image run was run on kind on PostgreSQL 18 and 19 on 2026-12-10 and passed, and the check of the image by Pod and its reasons were run on kind on PostgreSQL 18.

### What cannot be undone or needs care

- **There is no rollback** of the package, of the migrations 0050 to 0059 or of the extension updates. Restore from the backup. A failed image upgrade on Kubernetes is rolled forward, not back.
- **A snapshot of a database is a copy on the same servers and not a backup.**
- **Atomic visibility is not a global snapshot**; write skew across groups remains ([limitations.md](limitations.md)).

## From 0.3.x to 0.4.0: restart every instance before `secret rekey` or `secrets-key-file`

The library `kingres_ldap_password` is loaded once, when an instance starts. After the package is replaced, an instance that has not been restarted still runs the library of the release before, which reads only the raw `store.key` and the files of 0.3.x. Step by step:

1. Upgrade the package on the server (the rolling upgrade or the manual procedure of this page).
2. **Restart every instance of the server** (standbys first, then primaries), whether or not a stored LDAP bind password is in use.
3. Only then run `kingres-cli secret rekey <server>` or set `secrets-key-file` in the config file.

`kingresd` checks this itself: for each running instance that has `kingres_ldap_password` in its preload list it compares the start of the postmaster with the library file (and with the mapping in `/proc/<pid>/maps`). A rekey is refused, before any file is touched, with "instance N still runs an older kingres_ldap_password library: restart the instance first". With a `secrets-key-file`, in the same case only the stored LDAP bind password is held on that server (the alert `secretSurroundingsUnsafe` with the finding `ldapLibraryStale`, a log line that names the instance, and the LDAP secret operations refuse with the reason); every other kind of secret works with your key. The check repeats every minute. `kingresd` writes `secrets-key-file` into the instance files at its start (also for a running instance, which then shows the setting as pending a restart), whatever the state of the instances. To set or change `secrets-key-file`: edit the config file, restart `kingresd`, then restart every instance once (standbys first); that one restart gives an instance the current library and the key file together. The stored LDAP bind password opens again by itself when every running instance runs with the setting. An instance that is not running is not checked.

## From 0.3.0 to 0.3.1

0.3.1 makes the stored LDAP bind password of search and bind available (it was held out of 0.3.0; [ADR 0062](../adr/0062-the-stored-ldap-bind-password-is-held-out-of-0-3-0.md), [operator-guide.md](operator-guide.md), section 16.1a). What it changes is in the `[0.3.1]` section of the [CHANGELOG](../../CHANGELOG.md).

**This is the manual procedure, not the rolling upgrade of the console**, because the release adds a library to the fixed preload list of every instance (`kingres_ldap_password`), and the preflight of the upgrade helper refuses a release that changes the preload list. Do it as the sections "The package" and "An order for a whole cluster" below say, one server at a time, the manager leader last: install the package (or the image) of the same major on the server, wait until `kingresd` is back, and **restart the instances of the server, standbys of a group before its primary** (the restart of an instance on the Servers page of the console; sending the extra preload list again with the restart switched on, as in "From 0.2.0 to 0.2.1", item 4, restarts them in the safe order). `kingresd` of 0.3.1 renders the new preload list and the new setting `kingres_ldap_password.store_dir` into the managed file of each instance when it starts; an instance takes them up at its restart (the Preload page and `GET /api/v1/cluster/preload` show an instance that still runs the old list as `differs`).

- **Until every instance is restarted** the library is not loaded there. Nothing uses it before you store a password: the operations answered 422 in 0.3.0, so no rule can name a reference. After you store one, a rule that names it works on an instance only after that instance has restarted with the new list; on one that has not, the login fails (the directory is sent the reference as the password and refuses it). Restart first, then store the password and write the rule.
- **Storing a password needs every server on 0.3.1** (the stage reaches every server and names one that cannot be reached or does not answer).
- **No data change for this.** The store of 0.3.0 was never written, its file format is unchanged, the system database has no new migration, and no extension version changes. (The REST contract goes from 0.41.0 to 0.42.0, additively: an optional field of the setup request and corrected texts; a client built for 0.41.0 keeps working.) A server whose installation lacks the library (a package that was not upgraded) writes a rule that names a stored password as `reject`.
- **If a clear `ldapbindpasswd` is in a `pg_hba.conf`** (written by hand), the start of the instance turns that line into a `reject` line, as in 0.3.0.

## From 0.2.x to 0.3.0

0.3.0 is a large release: the upgrade of a cluster from the console, Warm-up and the WAL on its own device, Kubernetes, and the authentication methods GSSAPI, LDAP and PAM. What it changes is in the `[0.3.0]` section of the [CHANGELOG](../../CHANGELOG.md). This section is for a cluster that runs 0.2.0, 0.2.1, 0.2.2 or 0.2.3 on the same PostgreSQL major. There is no path from 0.1.x that skips 0.2 (the `[0.2.0]` section "Upgrade" of the CHANGELOG), and none between PostgreSQL majors ("What cannot be done" below).

**The step to 0.3.0 is the manual procedure.** No 0.2.x package carries the upgrade helper (`kingres-upgrade-helper`) of phase 19: the Debian package and the RPMs of 0.2.x do not ship it, `kingresd` of 0.2.x has no Upgrade page or `kingres-cli upgrade`, and the release keys of the helper arrive with the 0.3.0 packages. So a cluster of 0.2.x cannot be upgraded from the console to 0.3.0. You do what the sections "The package", "An order for a whole cluster" and "`kingresd` and the cluster state" below say, one server at a time. From 0.3.0 on, a later release can be installed from the console ([the rolling upgrade from the console](#the-rolling-upgrade-from-the-console-and-kingres-cli)).

### What you do, in order

1. **Back up first, and test that the backup restores** ([operator-guide.md](operator-guide.md), section 7). There is no rollback of a package, of a migration or of an `ALTER EXTENSION ... UPDATE`. 0.3.0 has no managed backup (phase 22 is later).
2. **Read [limitations.md](limitations.md) and the Known issues of the `[0.3.0]` section of the CHANGELOG.**
3. **Upgrade the package or the image, one server at a time, the manager leader last.** Replace the package (or the image) of the same major, wait for the server to come back (Servers page: instances running, standbys in sync) before the next. Servers of 0.2.x and of 0.3.0 work together while it lasts, and the alert `versionMismatch` shows the progress. Finish without delay, and while the versions are mixed do not rebalance, drill a failover, change tables, add or remove servers, or send a change of the preload list or of a configuration that needs a restart (the rule of "From 0.2.0 to 0.2.1", item 2, still holds: a preload change is refused while a server runs an older version). A server of 0.2.x does not know the new internal calls of 0.3.0, so the new pages and `kingres-cli` commands show nothing for it, and the alert `serverFactsUnreadable` can come for it if it stays on 0.2.x for more than ten minutes (from the code; not observed).
4. **A group without a synchronous standby is unavailable while its server restarts.** Plan the window for it. The package upgrade restarts the service and with it the instances of the server.
5. **The system database is migrated by `kingresd` itself**, by the two new migrations, **0048** (the state of the upgrade: settings, releases, keys, the exclusion codes `KX010` and `KX011`) and **0049** (Warm-up and the WAL move: its tables, and the exclusion rules `KX012` and a changed `KX005`). Every server migrates its own system database at its own start, unless that database is a standby (a standby gets the migrations by replication); the copy on the map-group primary is migrated when the leader restarts. You do nothing. They only add tables and one trigger on the task table each; no existing table or column is changed. They are not reversible. With the followers first and the leader last the schema versions went 47/47/47, then 47/49/47, 47/49/49 and 49/49/49 in the gate test, followers on 0.3.0 ran fine against a map primary still at 47, the cluster stayed healthy with its data intact on both majors, and no alerts appeared. A `kingresd` of 0.2.x does not refuse to start on a database that has been migrated: it logs "upgrading the system database at start" at error level (the schema is newer than that binary) and keeps running on a schema it does not know, which is unsupported. So do not restart a 0.2.x server after its database has migrated, and upgrade one server after the other without a pause, with the leader last.
6. **The extensions need no update.** No SQL install or update script of any extension changed since 0.2.3 (`git diff kingres-0.2.3-pg18 kingres-0.3.0-pg18 -- contrib/` shows only `contrib/kingres_shard/src/ext_registry.h`, the compiled-in registry), so `kingres_shard` stays 0.10, `kingres_ledger` 0.3, `kingres_columnar` 0.2, `kingres_timepart` 0.4 and `kingres_sketch` 1.0, and no `ALTER EXTENSION ... UPDATE` is needed. The shared library of `kingres_shard` is replaced with the package, and a running server loads the new one at its restart, which the package upgrade does. The table of update paths below does not change.
7. **Check at the end:** the alert list (the Alerts page or `GET /api/v1/alerts`) has no `versionMismatch`; `SELECT * FROM kingres.check_cluster()` on the map group primary is clean; the Servers page shows every server at 0.3.0 and the package table of every server without a difference.

### The package: new libraries and files

- **Build options and libraries.** The package, the RPMs and the image are built with GSSAPI, LDAP and PAM (`-Dgssapi=enabled -Dldap=enabled -Dpam=enabled`; `share/BUILD-OPTIONS` of the installation says so). Their run-time dependencies are new: the Debian package depends on `libldap2`, `libgssapi-krb5-2` and `libpam0g`, and the RPMs on `libldap`, `libgssapi_krb5` and `libpam` (found by `dpkg-shlibdeps` and by `rpm`; `apt` and `dnf` install them from the system repositories). With the Docker image they are in the image. To build from source, the libraries to build against are `libldap-dev`, `libkrb5-dev` and `libpam0g-dev` (`openldap-devel`, `krb5-devel` and `pam-devel` on the RPM targets); a build that lacks one of the three options writes a rule of that method as `reject`.
- **Files that are new:** `/etc/pam.d/kingres` (a configuration file that denies everything until you replace it; it is kept on upgrade if you changed it), `/usr/lib/tmpfiles.d/kingres-wal.conf` (the owner and mode of the WAL root), `/var/lib/kingres/secrets` (made empty with mode 0700 by the Debian `postinst`; reserved for the stored LDAP bind password of a later release), the upgrade helper `/opt/kingres/bin/kingres-upgrade-helper` (root 0755, not on the `PATH`), its units `/usr/lib/systemd/system/kingres-upgrade.socket` and `kingres-upgrade@.service` (root 0644; the socket `/run/kingres-upgrade/helper.sock` is `root:kingres` 0660 and is enabled and started by the package) and its state directory `/var/lib/kingres-upgrade` (root; made by the unit; `apt purge` removes it, an RPM erase keeps it) and new lines in the service unit (`RequiresMountsFor=` and `ExecStartPre=+` for the WAL root; with no device configured they change nothing). Your changes to `/etc/kingres/kingresd.json` and `kingresd.env` are kept.
- **Nothing is turned on by the upgrade:** no rule uses `gss`, `ldap` or `pam` until you write one, and the stored LDAP bind password is held out of 0.3.0 (available from 0.3.1: [From 0.3.0 to 0.3.1](#from-030-to-031)), so in 0.3.0 an `ldap` rule uses simple bind or search and bind with an anonymous search.

### Contract and clients

The REST contract goes from 0.37.0 (0.2.1 to 0.2.3) to **0.41.0**, **additively only**: the contract changelog ([../../api/README.md](../../api/README.md), revisions 0.38.0 to 0.41.0) says "no change that is not additive" and "Breaking: None" for each of the four, and the operations go from 199 to 257 (205 paths). New: the tag `Upgrade` (20 operations), the tag `Warm-up` (30 operations) and `checkSetupMemory`, seven operations of phase 16 (`getServerPackages` and six for the stored LDAP password, of which the four that change something answer 422 `unsupported_operation` in 0.3.0 because the feature is held out), new task kinds, alert kinds, problem codes and audit actions, additive fields (the descriptions and conflicts of extensions, the rule methods and options, `Role.externalAuth`), and `resumeTask` for a paused `wal.move`. A client written for 0.37.0 keeps working. Use the console and `kingres-cli` of the same package as `kingresd`; during the rolling upgrade a new page or command answers 404 or 422 on a server that still runs 0.2.x. The internal API version stays 1.

### Settings that are off by default

- **Warm-up is off in a new cluster and in a cluster upgraded from 0.2.x.** While it is off KingresDB does nothing for it (no job, task, session or setting change). An administrator switches on the master switch and then each of six parts separately (manual warm-up, automatic prewarm, warm tables, memory advice, memory profiles, moving the WAL). Switching it on for a database installs `pg_prewarm` and `pg_buffercache` there; switching off removes nothing.
- **The memory of an instance is not changed by the upgrade.** The profile `balanced` is the memory formula of 0.2.0 byte for byte; advice and profiles only stage values that a restart you start takes up.
- **The WAL on a device of its own** needs the mount at `/var/lib/kingres/wal` and the part "moving the WAL" switched on; instances made by 0.2.x keep their WAL in the data directory until you move them (one instance at a time; read chapter 17 of the operator guide first, the move has no way back).
- **The check for a new release and the fetch of one** (the settings of the upgrade from the console) are off: `checkEnabled` and `fetchEnabled` are false until an administrator switches them on. Only then does `kingresd` contact GitHub, and the check shows the address of the cluster to GitHub.
- **Console sign-in checks the SCRAM verifier of the role** (a fix of the security review, see the CHANGELOG). The check also accepts an MD5 hash and warns once per such role, but **an MD5 role has never been able to sign in** (the rules `kingresd` writes use `scram-sha-256` only). Before relying on an administrator that was imported, restored from a dump or made before `password_encryption` was `scram-sha-256`, set its password again; list such roles with `SELECT rolname FROM pg_authid WHERE rolpassword LIKE 'md5%'` as a superuser. A role with no password (an `externalAuth` role) cannot sign in to the console.
- **Ports:** a port of an instance, of the standby instances, of the console or of the internal API that lies in the kernel's range of source ports (`/proc/sys/net/ipv4/ip_local_port_range`) and is not reserved can be taken by an outgoing connection when the instance binds it. 0.3.0 stops and starts such an instance again and warns at the start; the shipped defaults are outside the range. See [limitations.md](limitations.md) and [install.md](install.md).
- **Authentication:** automatic failover is as it was; Kerberos, LDAP and PAM rules are used only when you create them. A rule whose method the build lacks is written as `reject`; check the package table on the Servers page before you add such a rule. A Kerberos rule needs the keytab `/etc/kingres/krb5.keytab` (readable by the service user), an LDAP rule `ldaps` or `startTls` and a client library that verifies the certificate of the directory, and a PAM rule a service file `/etc/pam.d/kingres` that allows what you want (chapter 16 of the operator guide).
- The new optional keys of `kingresd.json` (`orchestrator`, `peer-address-refresh`, `trusted-proxies`) matter only on Kubernetes. An unknown key stops the server at its start, so do not copy a 0.3.0 file to a server that still runs 0.2.x.

### Kubernetes

The Helm chart and the operator are new, and **upgrades on Kubernetes are manual in 0.3.0:** the operator reports `UpgradeUnsupported`, and the procedure is the one of the [Kubernetes guide](kubernetes.md) ("What the chart alone does not do", the item "Upgrade": change the image, delete the pods one at a time with the manager leader's last, then update the extensions, which 0.3.0 does not need). A 0.2.x cluster that was made by hand is not taken over by the operator unless you follow the adoption steps of that guide.

From 0.4.0 (the image run of the upgrade, released in 0.4.0; not in 0.3.x), a cluster of the operator is upgraded by changing `spec.version` and `spec.image.digest` and approving the staged revision: see "Upgrade by the operator" in the [Kubernetes guide](kubernetes.md). The step into 0.4.0 is still the manual procedure.

**A failed image upgrade is rolled forward.** There is no cluster restore and no operator rollback as its exit: fix the image or the cause and run the image upgrade again for the same target (a restore of a cluster is not available in a container, and a restore is refused beside an unfinished image run). A failed upgrade by package still has the restore of the cluster from a backup taken before it as its exit.

### What cannot be undone or needs care

- **There is no rollback** of the package, of the system database migrations or of an extension update. Restore from the backup.
- **The WAL move has no way back** into the data directory, and none between two places below the root; replacing the device is a copy of the root with the service stopped. Resuming a move paused with a warning removes the old WAL directory.
- **Dropping the warm-up extensions is manual** (`DROP EXTENSION pg_prewarm;` and the like, in each database).
- **A release key, once trusted, is changed only by an endorsed statement or by root on every server;** a key is not retired while a run goes on.

### After 0.3.0

From 0.3.0 on (the packages carry the helper), `kingres-cli upgrade check`, `release fetch VERSION` (or `upload add`), `preflight VERSION` and `start VERSION --confirm VERSION --confirm-backup [--accept-outage GROUPS]` do the rolling upgrade; read the section "The rolling upgrade from the console and `kingres-cli`" below. It does not replace a backup, and it refuses a release that changes the internal API, the preload list or a key of `kingresd.json` that a server has: the procedure above is then the way.

## From 0.2.2 to 0.2.3

0.2.3 is a patch release: no extension has a new version (`kingres_shard` stays at 0.10; the fix is in its C library only), the REST contract is the same as in 0.2.2 (0.37.0), there is no new migration, and nothing has to be done by hand in a database. What the release changes is in the `[0.2.3]` section of the [CHANGELOG](../../CHANGELOG.md).

1. **Upgrade by package or by image, one server at a time.** Replace the package (or the image) of the same major on each server and wait for it to come back (Servers page) before the next one, as in "The package" below. A rolling upgrade is allowed: servers of 0.2.2 and of 0.2.3 work together while it lasts, and the alert `versionMismatch` shows the progress.
2. **Add a server, and rely on the failover fix, only after the leader runs 0.2.3.** The fix of the failure of adding a server after a failover (`KS001`) is in the session that the leader opens to the new server, so it takes effect when the leader runs 0.2.3. The separate polling loop for failover tasks (an orphaned failover no longer waits behind a long task) also runs on the leader of the manager, so it too takes effect when the leader runs 0.2.3.
3. **There is no rollback.** Back up first ([operator-guide.md](operator-guide.md), section 7).

When the last server runs 0.2.3, check the alert list (the Alerts page or `GET /api/v1/alerts`) and see that `versionMismatch` is gone.

## From 0.2.1 to 0.2.2

0.2.2 is a patch release: no extension has a new version, the REST contract is the same as in 0.2.1 (0.37.0), there is no new migration, and nothing has to be done by hand in a database. What the release changes is in the `[0.2.2]` section of the [CHANGELOG](../../CHANGELOG.md).

1. **Upgrade by package or by image, one server at a time.** Replace the package (or the image) of the same major on each server and wait for it to come back (Servers page) before the next one, as in "The package" below. A rolling upgrade is allowed: servers of 0.2.1 and of 0.2.2 work together while it lasts, and the alert `versionMismatch` shows the progress.
2. **The failover of a vanished server is fixed on the leader.** The automatic failover of a server whose host drops every packet now starts on time and does not wait for an operator (see the CHANGELOG). The tasks of a failover run on the leader of the cluster, so the fix is in force when the leader runs 0.2.2; during the rolling upgrade a server that is still on 0.2.1 gives up a connection that is not made only after the connect timeout of the system, so upgrade the servers one at a time without delay. Nothing is to be configured. In a cluster of two servers a vanished server still pauses the failover for an operator.
3. **There is no rollback.** Back up first ([operator-guide.md](operator-guide.md), section 7).

When the last server runs 0.2.2, check the alert list (the Alerts page or `GET /api/v1/alerts`) and see that `versionMismatch` is gone.

## From 0.2.0 to 0.2.1

0.2.1 is a patch release: no extension has a new version, the REST contract is additive, and nothing has to be done by hand in a database. What the release changes is in the `[0.2.1]` section of the [CHANGELOG](../../CHANGELOG.md).

1. **Upgrade by package or by image, one server at a time.** Replace the package (or the image) of the same major on each server and wait for it to come back (Servers page) before the next one, as in "The package" below. A rolling upgrade is allowed: servers of 0.2.0 and of 0.2.1 work together while it lasts, and the alert `versionMismatch` shows the progress. The system database migration 0047 (the checks of a ledger verification and the audit of the publication) is applied by the control plane.
2. **Send no change of the preload list until every server runs 0.2.1.** A change of the list (`PUT /api/v1/cluster/preload`, the Preload page, the switch-on of pgaudit or pg_cron) is decided by the leader of the cluster; a request sent to another server is forwarded to it. While the leader runs 0.2.1 and another server still runs 0.2.0, the change is refused with 409 `server_requirement_missing` ("finish the upgrade of every server first"), and a task that was already started fails at its first step with that code, before anything is written or restarted. While the leader itself still runs 0.2.0 there is no such check: the change is accepted and runs as in 0.2.0, with its known issue (a standby copied meanwhile can keep the old list). So send the change only after every server is upgraded.
3. **pg_cron is bundled again, and it is off.** 0.2.0 shipped without it. The package and the image of 0.2.1 carry it (with pgvector and pgaudit), and it does nothing until you switch it on with the steps of the operator guide, chapter 15: its library goes into the preload list with a restart, its three cluster-level settings (`cron.use_background_workers`, `cron.max_running_jobs`, `cron.database_name`) are set with a second restart, and it is then switched on in the one user database that `cron.database_name` names (sharding on, not `postgres` or a system database, no drop task; every other database is refused). The upgrade changes no setting, starts no job and adds nothing to the preload list.
4. **The contract is additive, 0.35.0 to 0.37.0.** New: the checks of a ledger verification (`anchors`) and the audit of the publication (0.36.0), `resumeTask` for a paused preload task and the `instances` of a server in the preload list (0.37.0). A client or a script written for 0.35.0 keeps working; use the console and `kingres-cli` of the same package as `kingresd`.
5. **Roles that 0.2.0 broke are not healed automatically.** A role that was made an administrator under 0.2.0 and later lost `kingres_admin` has no administration grant, and 0.2.1 does not change it: `kingresd` gives the grant back only for a role it took it from itself. For such a role a superuser runs the SQL of the operator guide, chapter 1 ("Giving the administration grant back to a role"), after the check that the guide shows.
6. **There is no rollback.** Back up first ([operator-guide.md](operator-guide.md), section 7).

When the last server runs 0.2.1, check the alert list (the Alerts page or `GET /api/v1/alerts`) and see that `versionMismatch` is gone, and run `SELECT * FROM kingres.check_cluster()` on the map group primary. If the preload list was changed under 0.2.0 while a standby was being copied, the standby can still have the old list: `GET /api/v1/cluster/preload` shows it (`differs`), and sending the list again with `restart` true repairs it.

## What cannot be done

- **Between PostgreSQL majors.** There is no procedure to move a cluster from 18 to 19 or back. The package refuses it: its `preinst` script stops before anything is unpacked when the other major is installed (or removed without purge), or when a data directory of the other major exists. The sharding extension refuses a node of another major. To go from 18 to 19, build a new cluster of 19 servers and move the data (the extension README, "Requirements and installation"). Do not leave nodes of two majors running side by side except for the short time of an upgrade of the whole cluster that has stopped the traffic. A rolling in-place upgrade and a standby of another major (impossible with physical replication) are not supported.
- **Downgrade and rollback.** There is no rollback of a package upgrade or of an `ALTER EXTENSION ... UPDATE`. Restore from a backup.

## The package

```
sudo apt install ./kingres_<new version>+pg<same major>-<revision>_amd64.deb
```

- Your changes to `/etc/kingres/kingresd.json` and `kingresd.env` are kept (conffiles). Data in `/var/lib/kingres` is untouched.
- The upgrade restarts the service, and with it the database: new server programs must not run under old processes. Upgrade one server at a time, and wait for it to come back (Servers page) before the next. A server of the new version next to servers of the old one raises the alert `versionMismatch` until the last one is upgraded; treat that as the progress of an upgrade, and finish it before you do anything else (no rebalance, no failover drill, no change of tables). In particular make no planned switchover and no restore of preferred primaries while the versions are mixed: a server of the older version does not honour the request to read the proof of a stop alone, and a repeated read can then release a lease that the switchover just took; the leader logs the warning "failover: the server of the old primary did not honour the request for the proof alone" when it happens; search the log for it.
- A package upgrade was tested for a revision bump of the same version (`+pg18-1` to `+pg18-2`). Upgrades between different KingresDB versions are exercised by the extension tests and the cluster tests, not by the package tests.
- Nothing in the package updates the extensions of your databases. Do that next. From 0.3.0 on, the upgrade of the whole cluster can be done from the console ([the section below](#the-rolling-upgrade-from-the-console-and-kingres-cli)); the step from 0.2.x to 0.3.0, and every step on Kubernetes in 0.3.0, uses the procedure here.

## The extensions: `ALTER EXTENSION ... UPDATE`

A database keeps the SQL objects of the version it was created with. After the new library is loaded, update each database that uses the extension, on **every server**, with a superuser. The paths that exist:

| Extension | Default version of this release | Update paths | Notes |
|---|---|---|---|
| `kingres_shard` | 0.12 | 0.1 to 0.2 to ... to 0.9 to 0.10 to 0.11 to 0.12, one `ALTER EXTENSION kingres_shard UPDATE` takes any of them to 0.12 | See the order below |
| `kingres_ledger` | 0.3 | 0.1 to 0.2, 0.2 to 0.3, and 0.1 to 0.3 in one step | See the note below |
| `kingres_columnar` | 0.2 | 0.1 to 0.2 | Update it before `kingres_timepart` converts an indexed partition |
| `kingres_timepart` | 0.5 | 0.1 to 0.2, 0.2 to 0.3, 0.3 to 0.4, 0.4 to 0.5; one `ALTER EXTENSION kingres_timepart UPDATE` takes any of them to 0.5 | 0.5 accepts a table with a DEFAULT partition (issue 58); 0.4 honours the feature locks of extension management (`KE007`); 0.2 adds the conversion of old partitions to columnar storage; 0.3 adds policies on user-partitioned distributed tables, which need `kingres_shard` 0.9 |
| `kingres_sketch` | 1.0 | none (one version) | |

`kingres_shard` 0.11 adds `kingres.lock_table_everywhere` (clone and snapshot, phase 23) and 0.12 the objects of atomic visibility (phase 8). `kingres_shard` 0.8 is phases 10 and 11 (splitting a bucket, weights, plans by disk size, distributed schemas); 0.9 adds columnar tables, the refusal of ledger tables by `create_distributed_table`, approximate `count(DISTINCT)`, and schemas in the rebalance plan and in `check_cluster`. Repartitioned joins and `MERGE` on distributed tables add no SQL object. The version check of a bucket move asks for 0.9 on every active primary.

```
ALTER EXTENSION kingres_shard UPDATE;      -- in each database, on each server
```

**`kingres_shard`: the order matters.** A node whose library is new and whose SQL objects are not yet updated cannot answer the helper functions that the other nodes call; the library says so ("runs an older version of the kingres_shard SQL objects"). Distributed scans and fan-out writes of the whole cluster fail from the moment a node restarts with the new library until every node has run `ALTER EXTENSION kingres_shard UPDATE`; single-key reads and writes keep working. So:

1. Install the new package on every server, one after the other (each restarts).
2. Run `ALTER EXTENSION kingres_shard UPDATE` on every node, at once and soon after.
3. Do not start a bucket move before that is done: a move refuses unless every active primary reports the current extension version, and names the node that does not.

Until a node has been updated, `create_distributed_table` and `create_reference_table` refuse with "the kingres_shard objects of this database are older than the library". A statement that was pushed down can fail with `KS001` while versions differ; the client repeats it after the upgrade has reached every node. Nodes of the previous protocol and of the new one do not cooperate on the fragments that phase 2b sends: while the cluster is mixed, set `kingres_shard.enable_pushdown`, `enable_bulk_routing` and `enable_copy_routing` to `off`, and set them back to `on` when the last node is upgraded. The extension README ("Requirements and installation") has the full text.

**`kingres_ledger`.** After the library is new and before `ALTER EXTENSION kingres_ledger UPDATE` has run, the capture trigger keeps working and your applications keep working, but the block builder does not, and the ledger is not written until the update has run. Update soon. The console can do it for you: the Ledger page, or `POST /api/v1/databases/{db}/ledger/upgrade` (task `ledger.upgrade`, every server). Client keys and signature policies need 0.3 in every group.

**`kingres_columnar` and `kingres_timepart`.** Install the new library, then `ALTER EXTENSION kingres_columnar UPDATE`. `kingresd` preloads `kingres_columnar` (an instance made by an earlier package gets the new list when `kingresd` starts), but the list takes effect only at a restart of each instance, standbys of a group before its primary; a conversion to columnar storage is refused until every instance has loaded the library ([limitations.md](limitations.md)).

## `kingresd` and the cluster state

- The system database `kingres_system` is migrated by `kingresd` itself: its migrations run at every start and after a join, and a migration that was skipped is applied late. You do nothing.
- The contract (REST API) is additive between revisions. A client written for an older revision keeps working; the console and `kingresd` of one package belong together.
- Settings: a new version may add settings; unknown keys in `kingresd.json` stop the server at start, so remove a key that a newer or older version does not know.
- The failover journal and the tasks survive the restart of an upgrade; a task that was running is resumed by the leader after it restarts.

## An order for a whole cluster

1. Back up.
2. Upgrade one server at a time and wait for each to be healthy. A suggested order, which is a recommendation and not a tested procedure: servers that hold only standbys first, the manager leader last.
3. When every server runs the new package, update the extensions in every database on every server (the order above), and check the alert list: `versionMismatch` must be gone.
4. Run `SELECT * FROM kingres.check_cluster()` on the map group primary and look at the Dashboard.
5. Only then resume rebalance and table changes.

## The rolling upgrade from the console and `kingres-cli`

Phase 19, in release 0.3.0 and later; it does not take a cluster of 0.2.x to 0.3.0 (no 0.2.x package has the helper), and on Kubernetes it is not available in 0.3.x (from 0.4.0 the operator runs it for a cluster of images: see "Upgrade by the operator" in [kubernetes.md](kubernetes.md)). The steps above are what the console does for you, one server at a time, with the checks that the list asks you to remember. It needs a helper on every server (`kingres-upgrade-helper`, a root service that the package installs) and a release that the cluster trusts. It does **not** replace a backup: the run asks you to confirm that one exists and can be restored, and does not check it. A release that changes the internal API, the preload list or a key of `kingresd.json` that a server has is refused by the preflight; use the manual procedure for it.

**A change of the helper socket.** When a package changes the unit of the helper socket, the package restarts the socket only when no helper instance is running. When the console upgrade itself installs that package, the helper is running, so the socket keeps its old settings until it is next started or the server reboots (the package leaves the file `/run/kingres-upgrade-socket-restart-pending` and prints a note). Restart `kingres-upgrade.socket` after the run, or reboot, to apply it.

**Known issue (SELinux enforcing, RPM targets).** The helper and its units were tested on AlmaLinux 9 with SELinux off (the test kernel has none) and on Ubuntu; under an enforcing policy they are untested, and `NoNewPrivileges` may block a transition of the SELinux domain. On such a server use the manual upgrade procedure above. Debian 12 and 13, AlmaLinux 10, Fedora 44 and 45 and PostgreSQL 19 were not tested by the package tests of this branch; the release run builds them.

**The commands** (every one is also a REST operation under `/api/v1/upgrade`, and the Upgrade page of the console):

| Step | Command |
|---|---|
| See the state, the version of every server and the newest release | `kingres-cli upgrade status` |
| Ask GitHub for a newer release now (shows the address of the cluster to GitHub) | `kingres-cli upgrade check` |
| Settings of the check (all three are given) | `kingres-cli upgrade settings show`, `upgrade settings set --check-enabled --check-interval 24h --fetch-enabled=false` |
| Fetch a release and have every server verify its files (installs nothing) | `kingres-cli upgrade release fetch VERSION`; `upgrade release list` |
| Or upload the files (a cluster with no way to GitHub) | `kingres-cli upgrade upload add FILE...` (also `upgrade upload show`, `upgrade upload delete`) |
| The checks, P1 to P14, with the expected pause of every group | `kingres-cli upgrade preflight VERSION` |
| Start | `kingres-cli upgrade start VERSION --confirm VERSION --confirm-backup [--accept-outage GROUPS]` |
| Follow, pause, resume, cancel | `upgrade show TASK`, `upgrade pause TASK`, `upgrade resume TASK`, `upgrade cancel TASK --confirm VERSION` |
| Keys | `upgrade key list`, `upgrade key add --key-string KEY [--endorsement-file FILE]`, `upgrade key retire FINGERPRINT --statement-file FILE` |
| After a stop | `upgrade state clear [--force ...]`, `upgrade state restore-primaries` |

**What the run does, in order.** The preflight again; every server receives and verifies its files; a restore point (a WAL marker, not a backup); the routing settings that refuse bulk writes are switched off; then, one server at a time with the manager leader last, the install and a wait until the server is back (instances running, standbys in sync, leases held, its kingresd at the new version); the migration of the system database; the extensions in every database; the routing settings back; the preferred primaries; the final check; the clean-up. The state of the cluster is `mixed` from the first install until the final check clears it. While it is `mixed`, rebalance, table operations, export and import, adding or removing servers, preload and extension changes and a configuration change that needs a restart are refused with `cluster_upgrade_in_progress`; an automatic or manual failover is not.

**The groups that restart.** A group with no synchronous standby is unavailable while its server restarts. The preflight lists them; `--accept-outage` names the groups whose outage you accept. Bulk `INSERT ... SELECT`, `COPY` and rows whose key is not a constant into distributed tables are refused for the length of the run.

**Pauses and what to do.** A run never goes on silently. It pauses, with the reason in the task's detail (`upgrade show TASK`), when:

| The reason says | What to do |
|---|---|
| a server is stopped on purpose, or does not answer, before its install | start it or fix it, then `upgrade resume` |
| a helper is busy, refuses the files (`E_HASH`, `E_DEPENDENCIES`, `E_SPACE`, `E_NOT_NEWER`) or the install was interrupted | read the code in the detail; for an interrupted install run `kingres-upgrade-helper recover` as root on that server, then resume |
| a server did not come back within the wait timeout | look at it (the instance, its standbys, its leases); the next server is not touched; resume |
| the leader's own server is next while another server leads | the leader is upgraded last; resume, or move the leadership first |
| **the final check found only standbys that the leader is still rebuilding** | nothing for minutes: a server that was failed over during the run comes back as a standby by itself. The run waits and the detail says "waiting for the standbys of S to be rebuilt by the leader". After the wait timeout it pauses: wait until `GET /replication/topology` (or the Dashboard) shows them as streaming, or start the rebuild with `POST /standby/rebuild` on that server, then `upgrade resume` |
| any other finding of the final check (a version below the target, an instance that does not run, a `check_cluster()` line, an extension at the wrong version) | fix what the detail lists, then resume; it is not waited for |
| an extension update fails in a database | the detail names the extension and the database; fix the cause, resume |

After the migration the run is past the point of no return: a failure there pauses the task, it does not end or undo it, and a cancel only records a note. Before the first install a cancel ends the run and puts the routing settings back. A run that stopped with some servers installed is finished by starting a new run to the same target: the servers that already run it are left out.

**A server that never returns.** Remove it with `server remove` (allowed while the state is `mixed`), then the final check or `upgrade state clear --force --confirm VERSION --server HOST` clears the state; the forced form requires every other server to be at the target.

**Keys.** The run installs only files whose signed sums a trusted key signed. The project key is shipped in the package. On a cluster that runs from the image there is no helper: the image ships the same key files in `/opt/kingres/share/release-keys` and `kingresd` reads them itself, so the project key is trusted once you add its published key string (`upgrade key add --key-string`, no endorsement) and every server lists it ([ADR 0080](../adr/0080-a-server-that-runs-from-an-image-reads-the-release-keys-of-its-image-for-the-key-state-of-the-cluster.md)). A key that is only in the database, or whose file is malformed or writable by others, is not trusted. Retiring a key by statement needs helpers, so on an image cluster a retirement arrives with the next image. A new key is added with an endorsement signed by a trusted key (`kingres-release-tool endorse`), or without one, and then it stays pending until root adds it on each server. A key is not retired while a run goes on.

**The manual run against GitHub (test 23 of the cluster test list, the owner's).** On a cluster of two or more servers, on the old release, with a backup that was restored once: `upgrade check` shows the new release with `source: github`; `upgrade release fetch N+1` ends `done` and `upgrade release list` shows it `stored` and `verified`, signed by the project key; `upgrade preflight N+1` shows P1 to P14 with warnings only (P9, P11); `upgrade start` and `upgrade show` follow the steps above; each server restarts as it is installed; at the end every server reports N+1, the state is `none`, `check_cluster()` is clean and the routing settings are as they were. Record the date, the two versions, the duration of the steps and every warning or pause, with the task id and the log of the leader for anything that differs.
