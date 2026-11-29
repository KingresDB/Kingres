<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# kingres-upgrade-helper

The root-owned helper of the upgrade of a KingresDB cluster from the console (phase 19). **Status: code and unit tests, not released, not in any package.** The design is [../../../docs/design/cluster-upgrade-phase19.md](../../../docs/design/cluster-upgrade-phase19.md); the decisions are [ADR 0036](../../../docs/adr/0036-a-root-owned-helper-installs-only-packages-signed-by-a-trusted-release-key.md), [0037](../../../docs/adr/0037-the-cluster-trusts-a-set-of-release-keys-rotated-in-the-standard-way-and-added-by-an-administrator.md), [0038](../../../docs/adr/0038-the-upgrade-helper-takes-the-package-as-a-file-descriptor-on-a-unix-socket-and-installs-its-own-copy.md) and [0039](../../../docs/adr/0039-the-key-set-is-files-owned-by-root-and-a-key-is-endorsed-by-a-signed-statement.md).

## What it does, in one paragraph

`kingresd` runs as the user `kingres` and cannot install a package. This program, started as root by a systemd socket unit, installs **one package file** when, and only when, the SHA-256 of that file is in a sums file whose signed note verifies with a release key that this server trusts, and the package is a newer one of the same PostgreSQL major and the same platform as the installed one. It runs two commands of the system package manager with fixed arguments and nothing else. It takes no path, no program name and no package manager argument from a request.

## Where it lives and why

In the module of the verifier (`kingres/verifier`): the command is `cmd/kingres-upgrade-helper` and the code is `internal/upgrade`. Reasons: the helper has to check a release with the same code that signs it (`internal/release`, `internal/signednote`, `internal/edkey`, `internal/safefile`), and `internal` packages cannot be imported from another module, so a separate module would have to copy about 900 lines of verification code (`signednote`, `release`, `edkey`), which then drift from the signer. The verifier module is standard library only, and so is this program. The helper links the packages above and nothing else of the verifier (no `internal/cli`, no ledger code): `go list -deps ./cmd/kingres-upgrade-helper` shows the list: four packages of the verifier (`release`, `signednote`, `edkey`, `safefile`) and the standard library (`net`, `os/exec`, `os/user`, `encoding/json`, `regexp` among them). The production code is 2,050 lines with comments (about 1,700 without comments and blank lines): 1,810 in `internal/upgrade` and 234 in `main.go`; the checks that matter are in `helper.go` (`pkg`, `install`) and `keys.go`.

## The interface

One connection to the Unix socket `/run/kingres-upgrade/helper.sock` is one request and one answer. A frame is a 4 byte big-endian length (at most 256 KiB) and that many bytes of JSON; unknown fields are refused. The package file is **not a path**: it is one open file descriptor sent with the first bytes of the request (SCM_RIGHTS). The helper reads the credentials of the peer from the kernel (SO_PEERCRED) and accepts the uid of the user `kingres` only; the socket is also `root:kingres 0660`.

| Operation | Takes | Does |
|---|---|---|
| `status` | optionally a request key | Reads the installed package, the key set and the state of a request. Changes nothing. |
| `verify` | file descriptor, `file_name`, `sums`, `note` | All the checks of an install, then the SHA-256 of the file; installs nothing. |
| `install` | the same and a `request_key` | The checks, a private copy of the file, the checks of the copy, one install command, a check of the result. |
| `key-add` | `key`, `endorsement` | Adds a key that a trusted key that is not retired has endorsed. |
| `key-retire` | `fingerprint` | Retires a key; refuses to retire the last trusted one. |

Anything else is refused with `E_REQUEST`. A request key makes `install` repeatable: the service may be restarted by the very package it installs, so after the restart it asks again with the same key (or with `status`), and a request that is done is answered from its record and installs nothing again.

### What `install` checks, in this order

1. the caller is the service user (`E_PEER`);
2. the request is well formed (`E_REQUEST`): a file descriptor, a plain file name of at most 255 characters, the sums, the note, a request key of 8 to 96 characters, nothing else;
3. the file name is exactly the name of a KingresDB package of this system (`E_NAME`): `kingres_<X.Y.Z>+pg<NN>-<revision>_amd64.deb` for the Debian build, `kingres-pg<NN>-<X.Y.Z>-<revision>.<el|fc><N>.x86_64.rpm` for the RPM build; no pre-release, no leading zeros, no path;
4. the key set can be read and is not empty (`E_KEYS`);
5. the note is a signed note (`E_NOTE_MALFORMED`), signed by a trusted key that is not retired (`E_NOTE_SIGNATURE`; a signature of a trusted key that does not verify refuses the whole note), and its text is exactly the sums (`E_NOTE_TEXT`); the sums are well formed (`E_SUMS`);
6. the file name is listed in the sums (`E_NOT_LISTED`);
7. a request key that is done is answered from its record, for the same file only (`E_REQUEST_KEY` for another file);
8. a KingresDB package is installed (`E_NOT_INSTALLED`: a first installation is not this program's job), the package is of the same PostgreSQL major (`E_MAJOR`) and the same distribution release (`E_PLATFORM`, RPM) and **strictly newer** (`E_NOT_NEWER`: older, the same and a lower revision are refused; a build with a suffix such as `-rc1` gives way to the release of the same number);
9. the descriptor is a regular file that is not empty (`E_FILE`) and not larger than 1 GiB (`E_TOO_LARGE`);
10. the lock of the helper is free (`E_BUSY`), the request is not an earlier run that died in the middle (`E_INTERRUPTED`), and the disk has room for a copy (`E_SPACE`);
11. the helper copies at most 1 GiB from the descriptor into a directory of root (`/var/lib/kingres-upgrade/incoming/r-*/<plain name>`, mode 0700/0600) while it hashes what it copied; the SHA-256 of **the copy** is the one in the sums (`E_HASH`). What is installed is that copy, so a caller that changes its file after the checks changes nothing;
12. the package's own metadata (`dpkg-deb --show`, `rpm --query --package`) says the same name, version, revision, release and architecture as its file name (`E_METADATA`);
13. it writes the record `running`, runs the one install command, reads the installed package again and requires it to be the candidate (`E_INSTALL`, `E_POSTCHECK`), writes the record `done`, removes the copy.

A refusal before step 11 changes nothing on the system.

### The commands it runs

Only these, with absolute program paths, no shell, an empty standard input, the fixed environment `PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C DEBIAN_FRONTEND=noninteractive`, and an output buffer of 64 KiB:

```
Debian    /usr/bin/dpkg-query --show --showformat=${Status}\t${Version}\n kingres
          /usr/bin/dpkg-deb --show --showformat=${Package} ${Version} ${Architecture}\n <copy>
          /usr/bin/dpkg --install --force-confdef --force-confold --refuse-downgrade <copy>
RPM       /usr/bin/rpm --query --all --queryformat "%{NAME} %{VERSION} %{RELEASE}\n" kingres-pg18 kingres-pg19
          /usr/bin/rpm --query --package --queryformat "%{NAME} %{VERSION} %{RELEASE} %{ARCH}\n" <copy>
          /usr/bin/rpm --upgrade <copy>
```

`dpkg` and `rpm` have no network, so a new dependency that is not installed makes the install fail cleanly before it changes anything. The helper never kills the package manager once it started (a stopped `dpkg` leaves the system worse than a slow one). The Debian and the RPM builds differ by one linker flag, `-X main.packageManager=dpkg|rpm`; a request cannot choose.

### The key set

`/opt/kingres/share/release-keys/<fingerprint>.key` (shipped by the package: one key string and a newline) and `/var/lib/kingres-upgrade/keys/<fingerprint>.key` (added: `key:`, `added:`, `how: endorsed|local`, `endorsed-by:` lines) and `<fingerprint>.retired` (a marker). The trusted keys are shipped plus added minus retired. Every file and directory must be a regular file or directory owned by root that group and others cannot write; a name that is not the SHA-256 of the key in the file is refused; a key must be Ed25519, canonical and not of small order (`internal/edkey`); two keys with one key id are refused. `kingresd` cannot write any of this. The endorsement of a key is a signed note whose text is `kingres-release-key-endorsement/1`, `key: <key string>`, `fingerprint: <hex>`, signed by a trusted key that is not retired (`SignEndorsement` makes it).

### The local commands (run by root on one server)

```
kingres-upgrade-helper keys list
kingres-upgrade-helper keys add-local (--key-string K | --key-file F) [--fingerprint HEX]
kingres-upgrade-helper keys retire FINGERPRINT
```

`add-local` is the step of decision U8 for a release key that no trusted key endorsed: it prints the key and its fingerprint, says that the fingerprint is then the only check, and adds the key only when the operator types the fingerprint back (from the project's publication) or gives it with `--fingerprint`. Every local command writes a line to the audit log. The commands refuse to run unless the user is root.

### Audit

One JSON line per request in `/var/lib/kingres-upgrade/audit.log` (append only, 0644, root) and in the journal: time, operation, request key, peer uid and pid, file name, SHA-256 from the sums, installed and candidate package, code, a fixed message, duration; an install writes a `started` line before the package manager runs and an end line after. Text of a request is reduced to printable ASCII and 64 characters before it is logged. The line holds no key, no package content and no output of the package manager (that goes to the record of the request and, cut to 2 KiB, to the answer of a failed install).

### State on disk (`/var/lib/kingres-upgrade`, root, 0755)

`keys/`, `requests/<request key>.json` (0600; the newest 64 finished records are kept), `incoming/` (0700; a directory per run, removed at the end), `audit.log`, `lock`.

## What the packages must install (not done: `kingres/packaging` is not edited by this part)

| File | Mode | Debian | RPM |
|---|---|---|---|
| `/opt/kingres/bin/kingres-upgrade-helper` (in `bin`, not `libexec`, because the policy of the RPM targets labels `/opt/(.*/)?bin(/.*)?` as `bin_t`, which is what gives the service domain a transition; no link in `/usr/bin`) | root 0755 | `dpkg` build | `rpm` build |
| `/usr/lib/systemd/system/kingres-upgrade.socket` and `kingres-upgrade@.service` | root 0644 | `packaging-draft/` of this directory | the same |
| `/opt/kingres/share/release-keys/<fingerprint>.key` | root 0644, the directory 0755 | the project's release key, and the next one when a rotation is on | the same |
| `/var/lib/kingres-upgrade/` | root 0755 | `install -d` in `postinst` | `%dir` |
| enable the socket | | `deb-systemd-helper enable` and start in `postinst` | `systemctl enable --now` in `%post` |

Rules for the scripts: `daemon-reload` only; never stop or restart the socket or an instance (the helper may be the process that is running the script). The package must not ship `/var/lib/kingres-upgrade/keys` (the added keys are local state and survive an upgrade). Removing the package removes the helper, the units and the shipped keys; `purge` also removes `/var/lib/kingres-upgrade`.

## Tests

`go test ./internal/upgrade ./cmd/kingres-upgrade-helper` in `kingres/verifier`: unit tests with a fake package manager behind the `Runner` interface (they check the exact command lines), for the accepted path, for each refusal above, for the replay of a request, for a file that changes after the checks, for the key set (an endorsed key, an unknown or forged endorsement, a retired key that may not endorse, the last key, a bad file name, the owner check, a key of small order) and for the local commands; on Linux also the socket (descriptor passing, the peer's credentials, bad frames, two descriptors, a pipe, the lock). `kingres/docs/design/cluster-upgrade-phase19.md` section "Tests" lists what is still to be tested in containers: the real `dpkg` and `rpm`, the units and their hardening, the upgrade of the helper by itself.

## Not done here (and a reviewer should look at)

- Nothing was run with a real package manager, as root, or under the unit; the capability list and the sandbox of the service unit are drafts.
- The peer's uid is checked, not its pid or its executable; the second layer is the mode of the socket.
- No independent review has been made (ADR 0036 requires one before release).
