<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# kingres-witness

A witness of the multi-node ledger (design `docs/design/phase8-multinode-ledger.md`, ADR 0033). It is a small standalone program that
follows the checkpoints of one or more KingresDB ledger logs, cosigns a new checkpoint only when it is an extension of the last one it
cosigned, and refuses a rollback or a fork. It implements C2SP `tlog-witness` (`add-checkpoint`, and the monitoring call) and signs with
the Ed25519 checkpoint cosignature of C2SP `tlog-cosignature` (signed-note type 0x04). All decisions are made by the library
`kingres/verifier/witness`, which the verifier and `kingresd` use too. Standard library only.

## Commands

    kingres-witness keygen -name <witness name> -out <key file>   # makes the key (mode 0600, never overwritten); prints the public vkey
    kingres-witness run -config <file>
    kingres-witness version

The vkey that `keygen` prints (`<name>+<key id>+<base64>`) is what an auditor puts in a trust file. The key file holds the base64 of the
32 byte seed; the program refuses to start when group or others can access it (on systems that have modes), when it is a link, or when it
is not a seed. The seed is never logged or printed.

## Configuration

See `packaging/witness.example.json`. The file is read strictly (unknown member, duplicate origin, a log key that is not a valid
Ed25519 point, trailing data: an error). Each log lists the origin and the public keys that sign its checkpoints under the name of the
origin. `epochs: true` lets the witness accept a closing statement (an epoch change) for the log, and only to a successor origin listed in `successors` (at most 8; never a log of the same file, so one log's statement cannot decide another log's first checkpoint). `trusted_proxies` (IP or CIDR) names reverse proxies whose `X-Forwarded-For` is read for the source address of the limits; without it the connection address is the source. A log that is not listed answers 404.

| Call | Meaning |
|---|---|
| `POST /add-checkpoint` | tlog-witness: old size, proof, checkpoint; 200 cosignature line, 400, 403, 404, 409 (`text/x.tlog.size`), 422 |
| `POST /kingres-close-log` | the project's call: a closing statement of an epoch (library `epoch.go`); the old log is closed, one successor only |
| `POST /kingres-close-log-check` | the dry run of the call above: the same decision, nothing recorded, no limit spent; 200 `would-record` or `already-recorded`, or the refusal the real call would give |
| `GET /<sha256 of origin>/checkpoint` | tlog-witness monitoring: the latest cosigned checkpoint with the lines of the log and of this witness |
| `GET /healthz` | `ok` |

Limits: the body of `add-checkpoint` is at most `MaxRequestSize` of the library, a closing statement 64 KiB; a token bucket per
source address (`per_ip_per_minute`, from the connection, never from a header) and per log (`per_origin_per_minute`); epoch changes have
their own limits per address and hour and per log and day (`close_log_per_hour`, `close_log_per_day`; the day counter is kept in memory
and starts again at a restart; the repeat of an accepted statement is free). Timeouts of the HTTP server are set. TLS is optional
(`tls_cert`, `tls_key`); without it put the witness behind a TLS terminator.

## State and durability

One file for each log in `state_dir` (`<sha256 of origin>.json`): the size and root of the latest checkpoint it cosigned, the time, the
note it serves, the epoch records. A state is written to a temporary file, synced, renamed over the old one and the directory is synced
**before** the answer is sent, under a lock for the log, so two requests for one log never race and a cosignature is never given for a
position a restart could forget. A state file that does not parse, or does not fit its name, stops the start with a message: the witness
`evidence-fork.log` holds, as JSON lines, every request that was refused although the log's signature on it was valid and that needs the holder of the log key to have signed two histories (a fork, a closing statement that names another head, a second successor), with the note as sent: it can prove that the log misbehaved. It is never rotated away (it grows until an operator moves it; at 256 MiB new records are not written and an error is logged). `evidence.log` (rotated at `evidence_max_bytes`, one older file kept) holds the lesser kind (growth of a closed log). A replay of an old public checkpoint is refused and kept nowhere: it proves nothing about the log. A request whose signature does not verify is not kept.

## Successors: following the new epoch of a log

After the operator of a cluster accepted a restore of its system database, the cluster starts a new epoch of its aggregate log under a new origin. The witness follows it only if you declared that origin:

1. Ask the cluster for the origins: `GET /api/v1/databases/<db>/ledger/aggregate-epoch` gives `origin` (the log this witness follows) and `nextOrigin`.
2. Add `nextOrigin` to `successors` of that log in the configuration (the log needs `"epochs": true`; a successor may not be a log of the same file) and restart the witness. Do this before the cluster starts the epoch; the call `POST /kingres-close-log` of the cluster is answered 403 for an origin that is not declared.
3. The cluster sends the closing statement. The witness checks that it names exactly the head it cosigned, records "closed, successor = X", refuses anything else for that log from then on, and cosigns the first checkpoint of the new log only if it carries `epoch N` and `closes <old origin> <size> <root>`, and every later one only with the same `epoch N`.

A witness that holds another head than the one the cluster chooses stays on the old log. The successor inherits the keys of the old log and what is left of its `successors`.

**A declared successor is a standing permission.** The witness accepts a closing statement for any origin listed in `successors` for as long as the line stays in the configuration, whenever the holder of the log key sends one that names the head the witness holds. Declare one epoch at a time and remove the line (and restart) once the epoch has started. The cluster publishes the signed statement as `<old log prefix>/epoch-closing` (and in bundles), so an auditor can compare it with the `closes` line of the new log.

## What it proves, and what it does not

- A cosignature says: at the time in it, this witness had seen this checkpoint and that it extends everything the witness cosigned before
  for the log. A verifier that requires `k` of `n` witnesses (`2k - n > f`) and checks the age of the cosignatures learns that the
  history it is shown is the one `k` witnesses saw.
- It proves nothing about the data, and nothing about independence. **A witness run by the project, or by the operator of the cluster it
  watches, is in the trust domain of that operator**: it shows that the formats, the quorum and freshness rules, the epoch rules and the
  failure handling work, not that the operator cannot show two histories. Only witnesses of other organisations constrain the operator.
  The trust file marks each witness `independent_of_log_operator`; the verifier and the console say how many are.
- The cosignature time is this machine's clock, the only freshness signal. Keep it right (NTP).
- **A witness must never be restored from a backup, and its state must not be copied or rolled back.** An old state makes it forget a
  larger checkpoint it cosigned and lets it cosign a fork. Replace a lost witness by a new one with a new key (and a new entry in the
  trust files). The key file and the state directory are therefore not part of any backup recipe of the package.

## Packaging

The witness is a package of its own, not part of the `kingres` package or the image: it belongs to another organisation than the cluster it watches (design section 26, choice I-2).

- **Binary.** `scripts/build-one.sh GOOS GOARCH VERSION OUTPUT` builds it the way `kingres-verify` is built (CGO off, `-trimpath`, `-buildvcs=false`, `-ldflags "-s -w -buildid= -X main.version=<version>"`, `GOFLAGS=-mod=readonly`, `GOWORK=off`, `GOENV=off`, the micro-architecture level pinned). The module needs `../verifier` (a `replace`), so the build runs in the tree.
- **Debian and Ubuntu.** `packaging/deb/build-deb.sh --binary FILE --version V --epoch SECONDS` makes `kingres-witness_<V>-<revision>_amd64.deb`: `/usr/bin/kingres-witness`, the unit, `/etc/kingres-witness/witness.json` (the only conffile; the example, which does not start until edited), the documents and a manual page. The postinst makes the user and group `kingres-witness` (no login, no home) and the directories (`/etc/kingres-witness` 0750 root:kingres-witness, `/var/lib/kingres-witness` 0700); it does not enable or start the service. **The key file is neither shipped nor made by the package** and not even `purge` removes the key, the state or the user (`README.Debian` has the steps). The unit has `LimitCORE=0` and the hardening; `build-deb.sh` refuses a unit that lost one of those lines.
- **RHEL family and Fedora.** `packaging/rpm/kingres-witness.spec` and `build-rpm.sh` make the same package for `rpmbuild` (run in a builder of `kingres/packaging/rpm`).
- **Tests.** `kingres/packaging/test/test-witness-package.sh --binary FILE` (no Docker): the file list, modes, the conffile, the unit, reproducible bytes, the installed program (`keygen`, the example configuration refuses to start), the maintainer scripts with stand-ins for the system tools, the static checks of the spec, lintian.
- **Owed.** Building the RPM in a builder, installing both packages on a real system with systemd (and checking there that `/etc/kingres-witness` stays `root:kingres-witness` 0750 under `ConfigurationDirectory=`, so that the service user reads its configuration and key and cannot rewrite them; review L6) (the unit starts with a real configuration), and the image of the witness (none is planned: a witness is a plain package or the static binary).
