<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# kingres-upgrade-helper

The root-owned helper of the upgrade of a KingresDB cluster from the console (phase 19). **Status: code and unit tests, not released, not in any package.** The design is [../../../docs/design/cluster-upgrade-phase19.md](../../../docs/design/cluster-upgrade-phase19.md); the decisions are [ADR 0036](../../../docs/adr/0036-a-root-owned-helper-installs-only-packages-signed-by-a-trusted-release-key.md), [0037](../../../docs/adr/0037-the-cluster-trusts-a-set-of-release-keys-rotated-in-the-standard-way-and-added-by-an-administrator.md), [0038](../../../docs/adr/0038-the-upgrade-helper-takes-the-package-as-a-file-descriptor-on-a-unix-socket-and-installs-its-own-copy.md) and [0039](../../../docs/adr/0039-the-key-set-is-files-owned-by-root-and-a-key-is-endorsed-by-a-signed-statement.md); the unit of an installation is a set of packages ([ADR 0046](../../../docs/adr/0046-the-unit-of-a-package-installation-is-a-set-and-phase-19s-helper-must-take-one.md), proposed; point 4 of ADR 0038 takes it over).

## What it does, in one paragraph

`kingresd` runs as the user `kingres` and cannot install a package. This program, started as root by a systemd socket unit, installs **a set of package files** (the main package, and the optional packages that are installed with it) when, and only when, the SHA-256 of every file is in a sums file whose signed note verifies with a release key that this server trusts, the files agree in version, revision, PostgreSQL major and platform, and the set is newer than, and exactly replaces, what is installed. It runs a dry run and one install command of the system package manager with fixed arguments and nothing else. It takes no path, no program name and no package manager argument from a request. A set of one file (the main package) is the ordinary case.

## Where it lives and why

In the module of the verifier (`kingres/verifier`): the command is `cmd/kingres-upgrade-helper` and the code is `internal/upgrade`. Reasons: the helper has to check a release with the same code that signs it (`internal/release`, `internal/signednote`, `internal/edkey`, `internal/safefile`), and `internal` packages cannot be imported from another module, so a separate module would have to copy about 900 lines of verification code (`signednote`, `release`, `edkey`), which then drift from the signer. The verifier module is standard library only, and so is this program. The helper links the packages above and nothing else of the verifier: `go list -deps ./cmd/kingres-upgrade-helper` shows the list (four packages of the verifier and the standard library, `net`, `os/exec`, `os/user`, `encoding/json` and `regexp` among them). The production code is about 2,900 lines with comments (about 2,400 without comments and blank lines; it grew by a third with the set, the statements and the state checks, and is no longer a quick read: the parts that decide are `prepare`, `install` and the key checks); the checks that matter are in `helper.go` (`prepare`, `pkg`, `install`), `keys.go` and `statements.go`.

## The interface

One connection to the Unix socket `/run/kingres-upgrade/helper.sock` is one request and one answer. A frame is a 4 byte big-endian length (at most 256 KiB) and that many bytes of JSON. The request is read strictly: one object, field names that match byte for byte, no name twice, no unknown name, nothing after the closing brace. The package files are **not paths**: they are open file descriptors sent with the first bytes of the request (SCM_RIGHTS), one for each name of `files`, in the same order, at most eight. The helper reads the credentials of the peer from the kernel (SO_PEERCRED) and accepts the uid of the user `kingres` only; the socket is also `root:kingres 0660`. A connection that sends no byte in 3 seconds is dropped; the whole request must arrive in 30 seconds.

| Operation | Takes | Does |
|---|---|---|
| `status` | optionally a request key | Reads the installed packages, the key set, the state of a request and of an interrupted install. Changes nothing. |
| `verify` | descriptors, `files`, `sums`, `note` | All the checks of an install, then the SHA-256 of each file; installs nothing. |
| `install` | the same and a `request_key` | The checks, a private copy of the files, the checks of the copy, a dry run, one install command for the set, a check of the result. |
| `key-add` | `key`, `endorsement` | Adds a key that a trusted key that is not retired has endorsed (a signed statement, valid today). |
| `key-retire` | `fingerprint`, `statement` | Retires a key on the strength of a retirement statement of the project, signed by **another** trusted key. Without a statement a key is retired locally, by root. |

Anything else is refused with `E_REQUEST`. A request key makes `install` repeatable: the service may be restarted by the very package it installs, so after the restart it asks `status` with the same key. **Ask `status` first, and ask `install` again only when `status` says the request is unknown or failed**: a request that is done is answered from its record, but only after the signed note verifies again with the keys that are trusted now, so a key retired in the meantime refuses the replay. `E_BUSY` for a request that is running means: wait.

### What `install` checks, in this order

1. the caller is the service user (`E_PEER`);
2. the request is well formed (`E_REQUEST`): one to eight names, one descriptor for each, the sums, the note, a request key of 8 to 96 characters, nothing else;
3. every file name is exactly the name of a KingresDB package of this system (`E_NAME`): `kingres[-<part>]_<X.Y.Z>+pg<NN>-<revision>_amd64.deb` for the Debian build, `kingres-pg<NN>[-<part>]-<X.Y.Z>-<revision>.<el|fc><N>.x86_64.rpm` for the RPM build, with the parts `plpython`, `plperl`, `jit` and `dev` (the RPM names the last one `devel`); no pre-release, no leading zeros, no path;
4. the files are one set (`E_SET`): exactly one main package, no name and no part twice, and the same version, revision, PostgreSQL major and platform;
5. the key set can be read and is not empty (`E_KEYS`);
6. the note is a signed note (`E_NOTE_MALFORMED`), signed by a trusted key that is not retired (`E_NOTE_SIGNATURE`; a signature of a trusted key that does not verify refuses the whole note), and its text is exactly the sums (`E_NOTE_TEXT`); the sums are well formed (`E_SUMS`); every file is listed (`E_NOT_LISTED`);
7. a request key that is done is answered from its record, for the same files only (`E_REQUEST_KEY` for another set); a request that is running is `E_BUSY`;
8. the installed packages are read. No main package installed (`E_NOT_INSTALLED`: a first installation is not this program's job); a package that is unpacked, half configured, held or installed twice (`E_HALF_INSTALLED`; `status` reports it too); an installed package of the family that this program does not know, such as an extension RPM (`E_UNKNOWN_INSTALLED`). The set is of the same PostgreSQL major (`E_MAJOR`) and the same distribution release (`E_PLATFORM`, RPM) and **strictly newer** (`E_NOT_NEWER`: older, the same and a lower revision are refused; a build with a `~` suffix gives way to the release of the same number). **The optional packages of the set are exactly the installed ones**: an installed optional package that is not in the set is `E_SET_MISSING`, a package that is not installed is `E_SET_EXTRA` (an optional package is installed by the administrator, never by an upgrade);
9. every descriptor is a regular file that is not empty (`E_FILE`), not larger than 1 GiB (`E_TOO_LARGE`), and the set is not larger than 4 GiB;
10. **one request copies at a time**: the helper takes the lock of the copy phase (`copy.lock`, polled for two minutes, then `E_BUSY`), and inside it checks that the disk has room and that the copies of other requests together are within the limit (`E_SPACE`), and again before each file, so that eight connections cannot each pass the check and then each write gigabytes; leftovers of runs that died are removed (a run that is alive holds a lock on its own directory, whatever its age);
11. **before the lock is taken**, the helper copies each descriptor into a directory of root (`/var/lib/kingres-upgrade/incoming/r-*/<plain name>`, mode 0700/0600) while it hashes what it copied; the SHA-256 of **the copy** is the one in the sums (`E_HASH`). The copy has a deadline of a minute plus a second for every 2 MiB (`E_TIMEOUT`): a source that stalls does not hold the lock. What is installed is the copy, so a caller that changes its file after the checks changes nothing;
12. each package's own metadata (`dpkg-deb --show`, `rpm --query --package`) says the same name, version, revision, release and architecture as its file name (`E_METADATA`);
13. the lock (`E_BUSY`), and **everything from steps 6 and 8 is done again under it** (the keys and the installed packages may have changed while the files were copied); an earlier install that did not finish leaves a marker that no request key clears (`E_INTERRUPTED`);
14. the **dependency check** (`E_DEPENDENCIES`), which changes nothing: `dpkg` unpacks before it checks `Depends`, so an unmet dependency must be found before the install or it leaves the package unpacked and not configured. On Debian the helper **reads `Depends` and `Pre-Depends` of every package of the set itself** (`dpkg-deb --field`, after the hashes were checked), asks `dpkg-query` for each alternative, compares versions with `dpkg --compare-versions`, treats a package of the set as satisfying a dependency on its own name, and refuses a dependency that is not installed by name (a virtual package included); then the **dry run** of the package manager on the set is the second line (`dpkg` does not unpack in it; whether it reports a missing `Depends` is not shown, which is why the first check is the helper's own);
15. it writes the record `running` and the marker, runs the one install command, removes the marker, reads the installed packages again and requires them to be **exactly** the set, nothing missing and nothing more (`E_INSTALL`, `E_POSTCHECK`), writes the record `done`, removes the copies.

A refusal before step 15 changes nothing on the system. **If the install itself fails** the package manager may have unpacked the new files: the answer is `E_INSTALL` with the last 2 KiB of its output, and `status` then reports `E_HALF_INSTALLED` until the operator has finished or undone the install with the system's own tools: on Debian `dpkg --configure -a` (install the missing dependency first), then `dpkg --audit` must say nothing; on the RPM targets complete or undo the transaction (`dnf history`, or remove the older of two entries of one package) so that `rpm -q kingres*` shows one version of each package. No request installs until that is done. An install that **died** (the machine stopped, the process was killed) leaves `install.marker`: after looking at the package manager, root runs `kingres-upgrade-helper recover`.

### The commands it runs

Only these, with absolute program paths, no shell, an empty standard input, the fixed environment `PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C DEBIAN_FRONTEND=noninteractive`, and an output buffer of 64 KiB:

```
Debian    /usr/bin/dpkg-query --show --showformat=${Package}\t${Status}\t${Version}\n kingres*
          /usr/bin/dpkg-deb --show --showformat=${Package} ${Version} ${Architecture}\n <copy>
          /usr/bin/dpkg-deb --field <copy> Depends Pre-Depends
          /usr/bin/dpkg-query --show --showformat=${Status} ${Version}\n <a package named in a dependency>
          /usr/bin/dpkg --compare-versions <installed> <lt|le|eq|ge|gt> <wanted>
          /usr/bin/dpkg --install --dry-run --force-confdef --force-confold --refuse-downgrade <copy>...
          /usr/bin/dpkg --install --force-confdef --force-confold --refuse-downgrade <copy>...
RPM       /usr/bin/rpm --query --all --queryformat "%{NAME} %{VERSION} %{RELEASE}\n" kingres*
          /usr/bin/rpm --query --package --queryformat "%{NAME} %{VERSION} %{RELEASE} %{ARCH}\n" <copy>
          /usr/bin/rpm --upgrade --test <copy>...
          /usr/bin/rpm --upgrade <copy>...
```

The files of a set go in **one** command, one transaction, in the order of the request. `dpkg` and `rpm` have no network, so a dependency that is not installed fails; the dry run is what finds it before anything changes (**[Needs verification]** in the container test: that the dry run of `dpkg` reports an unmet `Depends` of a set as a failure; if it does not, the check has to read `Depends` itself). Nothing is removed: `dpkg --install` of files removes a package only for a `Conflicts` that it is not allowed to resolve, and `rpm --upgrade` erases only the old version of each package it upgrades; the check of the result catches the rest. The helper never kills the package manager once it started (a stopped `dpkg` leaves the system worse than a slow one). The Debian and the RPM builds differ by one linker flag, `-X main.packageManager=dpkg|rpm`; a request cannot choose. Pre-release builds of the Debian package (a `-rc1` suffix, which `dpkg` orders after the release) are refused as installed versions; the RPM `~rc1` form is understood.

### The key set

`/opt/kingres/share/release-keys/<fingerprint>.key` (shipped by the package: one key string and a newline, and `<fingerprint>.retired` when a package retires a key), `/var/lib/kingres-upgrade/keys/<fingerprint>.key` (added: `key:`, `added:`, `how: endorsed|local`, `endorsed-by:` lines) and `<fingerprint>.retired` (a marker), and `/var/lib/kingres-upgrade/seen/<fingerprint>` (a record that a package shipped the key once). The trusted keys are shipped plus added minus retired. Every file and directory, **and every parent directory up to `/`**, must be owned by root and not writable by group or others; a missing shipped directory is an error; a name that looks like a key file and is not the SHA-256 of the key in it is refused; any other name is ignored and listed in `status` as a stray; a key must be Ed25519, canonical and not of small order (`internal/edkey`); two keys with one key id are refused. `kingresd` cannot write any of this.

A **statement** is a signed note whose text is a header line naming its purpose, what it is about, `created: YYYY-MM-DD` and `not-after: YYYY-MM-DD`, signed by a trusted key that is not retired: `kingres-release-key-endorsement/1` (`key:`, `fingerprint:`) to add a key, `kingres-release-key-retirement/1` (`fingerprint:`) to retire one. It is valid from a day before its creation until two days after its last day, and at most 400 days long, so an old statement cannot be replayed for ever. The signer of a retirement must be another key than the one that is retired. A key that was retired, or that a package shipped once, is **not added again over the socket**, whatever endorsement is shown (`E_KEY_WITHDRAWN`); root adds it on the server if that is meant.

### The local commands (run by root on one server)

```
kingres-upgrade-helper keys list
kingres-upgrade-helper keys add-local (--key-string K | --key-file F) [--fingerprint HEX]
kingres-upgrade-helper keys retire FINGERPRINT
kingres-upgrade-helper keys unretire FINGERPRINT
kingres-upgrade-helper recover
```

They take the same lock as the socket, so a retirement from the socket and one from the command cannot both pass the rule that the last trusted key stays. `add-local` is the step of decision U8 for a release key that no trusted key endorsed: it prints the key and its fingerprint, says that the fingerprint is then the only check, and adds the key only when the operator types the fingerprint back (from the project's publication) or gives it with `--fingerprint`. `unretire` removes a marker that root or the socket wrote (not one that a package ships). `recover` removes the marker of an install that died (it takes the lock). If a package ships the retirement of the last trusted key, no release verifies: root adds a key with `keys add-local`, which needs no trusted key, or removes the retirement file under `/opt/kingres/share/release-keys`. Every local command writes a line to the audit log, and refuses to run unless the user is root.

### Audit

One JSON line per request in `/var/lib/kingres-upgrade/audit.log` (append only, 0644, root; rotated at 1 MiB, four old files kept, one process rotating at a time) and in the journal; **the lines of installs and key changes also go to `install.log`** (eight files of 4 MiB), which only they write to, so no refusal can rotate them away (it is opened again by its name for every line; **the answer to a request that is done is not written there**, only to `audit.log`, limited per request key): time, operation, request key, peer uid and pid, the file names of the set, the SHA-256 of each, the keys that signed, installed and candidate packages, code, a fixed message, duration; an install writes a `started` line before the package manager runs and an end line after, and **these are never dropped**. **Every refusal is written at most once in 10 seconds for each code** (and each foreign uid), and unreadable frames likewise; the lines that were left out are counted in the field `suppressed` of the next line of that kind; so a peer that connects in a loop can neither fill the disk nor push the lines of an install out of the log; the failure of an install that began is never limited. Text of a request is reduced to printable ASCII and 64 characters before it is logged. The line holds no key, no package content and no output of the package manager (that goes to the record of the request and, cut to 2 KiB, to the answer of a failed install).

### State on disk (`/var/lib/kingres-upgrade`, root, 0755)

`keys/`, `seen/`, `requests/<request key>.json` (0600; the newest 64 are kept), `incoming/` (0700; a directory per run, removed at the end), `audit.log`, `install.log`, `install.marker` (the request key, the process id and its start time, only while an install runs or after one died), `copy.budget`, `lock`, `copy.lock`, `.rate-*`.

### The budget of the copy phase

A copy that ends in a refusal is written down in `copy.budget` (a full disk is not: it is not the peer's doing); after three in a row the helper refuses to copy for a pause (10 seconds, doubling, at most 10 minutes), and it refuses when the failed copies of the last hour wrote more than 16 GiB (`E_BUSY`). The deadline of a copy is 30 seconds and a second for every 8 MiB (about nine minutes for 4 GiB). **What the caller does with `E_BUSY` and `E_TIMEOUT`** is in the design (section 9): it waits with a growing delay and does not loop; the legitimate failures of a download also count, and three in a row put the caller under the pause. A copy that succeeds clears the count. Each file is copied up to the size that its descriptor showed; a file that grows is cut and refused.$1 (not done: `kingres/packaging` is not edited by this part)

| File | Mode | Debian | RPM |
|---|---|---|---|
| `/opt/kingres/bin/kingres-upgrade-helper` (in `bin`, not `libexec`, because the policy of the RPM targets labels `/opt/(.*/)?bin(/.*)?` as `bin_t`, which is what gives the service domain a transition; no link in `/usr/bin`) | root 0755 | `dpkg` build | `rpm` build |
| `/usr/lib/systemd/system/kingres-upgrade.socket` and `kingres-upgrade@.service` | root 0644 | `packaging-draft/` of this directory | the same |
| `/opt/kingres/share/release-keys/<fingerprint>.key` (and `.retired` for a key the project retires) | root 0644, the directory 0755 | the project's release key, and the next one when a rotation is on | the same |
| `/var/lib/kingres-upgrade/` | root 0755 | made by the unit (`StateDirectory=`) or `install -d` in `postinst` | `%dir` |
| enable the socket | | `deb-systemd-helper enable` and start in `postinst` | `systemctl enable --now` in `%post` |

Rules for the scripts: **the `postinst` and the `%post` call `kingres-upgrade-helper keys record-shipped`** (the keys that the package they belong to ships are written down; the command takes no lock, because the helper holds its lock while the script of the package it installs runs, and it only creates files that do not exist, so it is safe at any time; the script ignores its exit status, `|| true`, because a failure of it must not fail the install and the helper records the keys itself at its next request); `daemon-reload` otherwise only; never stop or restart the socket or an instance (the helper may be the process that is running the script). The package must not own `/var/lib/kingres-upgrade/keys` or `seen`. Removing the package removes the helper, the units and the shipped keys; `purge` also removes `/var/lib/kingres-upgrade`. **Optional packages:** a package that needs the main package at the exact version (`Depends: kingres (= ...)`, `Breaks` in the main package) is why a set is installed in one transaction; RPM extension packages (`kingres-pg<major>-<extension>`) are not understood yet and make the upgrade refuse with `E_UNKNOWN_INSTALLED`.

## Tests

`go test ./internal/upgrade ./cmd/kingres-upgrade-helper` in `kingres/verifier`: unit tests with a fake package manager behind the `Runner` interface (they check the exact command lines, including a set of three files in one command), for the accepted path, for each refusal above, for the replay of a request, for a file that changes after the checks, for a stalled copy, for the keys read again under the lock, for the set rules (a mixed set, an installed optional package missing, an extra package, a package removed or added by the package manager), for the key set and the statements (expired, in the future, too long, for another key or purpose, by an unknown or retired signer, by the key itself, a key shipped once, a retirement shipped by a package, a stray file, a parent that others can write), for strict decoding, for the audit rotation and the rate limit, and for the local commands (the lock, `unretire`); on Linux also the socket (descriptor passing, a set of two, the peer's credentials, bad frames, more descriptors than a set can have, the first-byte timeout, a pipe, the lock). `kingres/docs/design/cluster-upgrade-phase19.md` section "Tests" lists what is still to be tested in containers: the real `dpkg` and `rpm`, the units and their hardening, the upgrade of the helper by itself.

## Not done here (and a reviewer should look at)

- **The container test with a missing dependency is a gate of increment H1**: a package whose `Depends` names a package that is not installed must be refused and change nothing, on a real Debian, for a set of one and for a set of three; the helper's own check is not shown against the real `dpkg-deb` and `dpkg-query` output until then.
- A holder of one trusted key can fill the 64 places for retirements of keys that the server does not know; the project's later retirements of such keys are then refused (`E_KEY_UNKNOWN`) until root removes markers (`keys unretire FINGERPRINT` removes one marker, whatever the fingerprint).
- The clock: a statement is valid by the system clock, so a clock moved back makes an expired statement valid again (up to 400 days plus the move); the preflight of the control plane compares each server's clock with the leader's.
- Nothing was run with a real package manager, as root, or under the unit; the capability list and the sandbox of the service unit are drafts, and the notes in the unit file say which options need the container tests.
- The deb file name carries no distribution release (the platform check is empty for Debian): a package built for a newer release than the server is stopped by the dry run, not by a name. Binding the platform to the signed sums or the manifest is a release-side decision (design, increment R1).
- Freshness: a signed release carries no sequence number, so an older release that is still newer than the installed one is accepted (a withheld update cannot be told from a missing one). The design says so.
- The peer's uid is checked, not its pid or its executable; the second layer is the mode of the socket.
- Two independent reviews of the first version and one re-review of the second were made; the third version (this one) has had none.
