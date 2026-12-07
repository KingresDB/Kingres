<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# kingres-notary

`kingres-notary` is a validator of the **checkpoint notary** of the KingresDB multi-node ledger (phase 8, layer 2; [design](../docs/design/phase8-multinode-ledger.md) sections 5.2, 15 and 18, [ADR 0033](../docs/adr/0033-multi-node-ledger-witnesses-then-a-bft-notary-of-checkpoints.md)). A network of validators runs [CometBFT](https://github.com/cometbft/cometbft) and agrees on one ordered record of the signed checkpoints of ledger logs. The application is a deterministic registry: it verifies a signed checkpoint and a consistency proof, remembers the latest checkpoint of every log, refuses a rollback or a fork, and records equivocation as evidence. It **executes no SQL** and holds no data of any member: only origins, public keys, sizes, roots and the signed notes.

It is a separate module and binary so that the consensus library and its dependency tree stay out of `kingresd` (see [DEPENDENCIES.md](DEPENDENCIES.md)). It is **not packaged yet**; the section "Packaging" says what a package needs.

## What it proves, and what it does not

Read this before relying on it.

**What a notary proof shows.** In the state of the notary after block *H-1*, the log with this origin was registered at this size and root; validators holding more than two thirds of the voting power of the validator set that **you pinned** signed block *H*; the registry entry leads to the application hash in that block's header. A registered log cannot go back (a smaller size is refused), cannot fork (a checkpoint that is not a consistent extension is refused), and a log whose key signed two checkpoints of one size with different roots is frozen with both signed notes kept. The order of registrations is the block order.

**What it does not show.**

- **Independence.** In this release every validator is run by the project, or by the cluster's own operator. That is **one trust domain**. A four-validator BFT network under one administrator tolerates crashes and bugs of up to a third of its voting power; it does not tolerate that administrator. It does **not** protect against the operator of a cluster when that operator also runs the validators. What it does prove is that the mechanism works (the formats, the quorum and freshness rules, the epoch rules, the failure handling) under crashed, faulty and conflicting participants: it is a **test deployment** of the mechanism. "Agreement among organisations on each other's checkpoints" is a claim only for a deployment with real, independent members, and a trust file says whether the auditor considers the validators independent (`independent_of_log_operator`); the verifier prints "no independent validator" otherwise.
- **That it is the latest registration.** A proof shows the state at one block; its freshness is the age of that block (`max_notary_age` in the trust file).
- **That the data is right**, that writes were authorised, or that anything was prevented. The notary records checkpoints. An epoch change after a restore is visible and countable, not prevented.
- **Fault tolerance with fewer than four validators.** With one to three validators a single fault stops or breaks it.
- **A weak-subjectivity root by itself.** Validator sets change over time; old keys that are no longer validators could sign a rewritten history later. A verifier trusts only the set pinned in its trust file for a limited `trust_period`, and refuses a proof of any other set (it tells you to refresh the pin from a channel you trust, never from the proof itself).

## Run four validators on one machine

```
kingres-notary testnet -out ./net -validators 4 -chain-id kingres-notary-test -registry registry-genesis.json -base-port 26656
for i in 0 1 2 3; do kingres-notary start -home ./net/node$i -api 127.0.0.1:2668$i & done
```

`testnet` writes the home directories (`config/` with `config.toml`, `genesis.json`, `node_key.json`, `priv_validator_key.json`; `data/`), one shared genesis, and the persistent peers of every node (a closed network: peer exchange is off). Node *i* uses the ports `base+3i` (p2p), `base+3i+1` (RPC, loopback) and `base+3i+2` (the API address you give to `start`).

`registry-genesis.json` holds the members (who may vote on new logs) and the logs:

```
{
  "members": [ {"id": "org-a", "key": "<base64 Ed25519 public key>"}, ... ],
  "logs":    [ {"origin": "<aggregate log origin>", "keys": ["<base64 Ed25519 key of the log>"],
                "epochs": true, "successors": ["<origin of the next epoch>"]} ]
}
```

For validators on separate machines: run `kingres-notary init -home DIR` on each, collect the `show-validator` outputs and the node ids, write one genesis (`config/genesis.json`, the validators and the registry genesis as `app_state`), set `p2p.persistent_peers` in each `config.toml`, open the p2p port between the validators only, and start them.

## Commands

| Command | What it does |
|---|---|
| `init -home DIR [-chain-id ID] [-registry FILE] [-trust-height H -trust-hash HEX] [-state-sync-rpc A,B] [-p2p-listen ADDR]` | creates the keys and the signing state (files of mode 0600), the configuration (with the trust point and state-sync servers of a joining node) and, when there is none, a one-validator genesis |
| `testnet -out DIR -validators N ...` | generates N homes on one machine for trying it out |
| `start -home DIR [-api ADDR] [-snapshot-interval N]` | runs the node |
| `show-node-id`, `show-validator -home DIR` | print public data only |
| `status`, `logs -api URL` | node status; the registered logs |
| `proof -api URL -origin O [-min-size N] [-wait D] [-o FILE]` | a registration proof of a log (waits until at least `min-size` is registered) |
| `submit -api URL -tx FILE\|-` | submits a transaction and returns when it is in a block |
| `backup -home DIR -out DIR`, `restore -from DIR -home DIR -last-height H -peer-rpc URL[,URL]` (the restore asks the running validators for their latest height and refuses an H that is not above it; `-no-peer-check` says that none is running) | keys and configuration only; **never the validator state file**; a backup goes into a new directory; `restore` needs `-last-height` (see below) |
| `version` | the version, the CometBFT version and the registry version |

The API (`/v1/status`, `/v1/logs`, `/v1/state?height=`, `/v1/proof`, `/v1/tx`) has **no authentication** and listens on the loopback interface by default; keep it there. A transaction is verified by the registry (a note signed by the log's key, a consistency proof), so a stranger who reaches it can only submit what the log's key signed. The CometBFT RPC listens on the loopback interface too, with the unsafe methods off.

## Transactions

All transactions are JSON (`{"v":1,"kind":...}`, unknown fields refused, at most 160 KiB):

- `submit` with `old` (the size the notary holds), `proof` (the RFC 9162 consistency proof from the registered head, base64 hashes) and `note` (the signed checkpoint, base64). Accepted only if the note is signed by a key of the log, `old` is the registered size, and the proof leads from the registered root to the new one. Repeating the registered head is an idempotent success.
- `close`: the signed closing statement of an epoch change, the same object a witness records (`kingres-epoch-closed/v1`); it must name exactly the registered head; the successor must be declared for the log; one successor per closed log.
- `report` with `{"type":"equivocation","notes":[...]}` (two signed checkpoints of one size with different roots, or one that conflicts with the registered head) records the equivocation and freezes the log. **Evidence is a successful, recorded transaction**; a refused submission leaves no record by itself, so any participant sends the report. `{"type":"refusal",...}` records a submission refused as an inconsistent extension, bounded and marked as unproven (a failed proof can come from a careless submitter), without freezing the log.
- `register_log` adds a log if more than two thirds of the members signed its configuration.

The rules for extensions, forks and epochs are those of the witness (`kingres/verifier/witness`), applied by the same code, so the notary and a witness cannot disagree. A frozen aggregate log at the publisher (design 5.1, third review) submits nothing; the closing statement it signs is the one to submit with `close`.

Not built: removing or rotating a member, changing the validator set by a transaction (the validator set is fixed by the genesis; changing it is a coordinated restart, and verifiers then refuse proofs until they refresh their pin), and a rate limit by owner of a log (the registry has no owner of a log; the votes of a member are limited, see Hardening).

## Proofs, and how a verifier uses them

`kingres-notary proof` returns JSON of the format `kingres-notary-proof/v1`: the registry entry with its audit path, the header of block *H* (it carries the application hash of the state after block *H-1*), its commit (the precommit signatures) and the validator set. `kingres-verify notary check PROOF --trust FILE` verifies it with the standard library only (no CometBFT code): see the [verifier README](../verifier/README.md). The trust file has a `notary_policy` with the pinned set, `pinned_at`, `trust_period` and `max_notary_age`. The proof is for the state after block *H-1*, so it exists one block after a registration; the notary creates empty blocks, so that is a second or so.

## Keys, state and backups

- `priv_validator_key.json` and `node_key.json` are files of mode 0600; `start` refuses a key file that other users can read (not checked on Windows). Keys are never written to the log or printed by any command.
- **Supervised by `kingresd` is one trust domain with `kingresd`.** When `kingresd` runs `kingres-notary` (the `ledger-notary-*` options), the process, its keys and its API are on the host of the manager leader and in the same trust domain as the operator of that cluster: such a node shows that the mechanism works, and gives an auditor no protection from that operator. Protection comes only from validators of other organisations (see the section on what project-run validators prove).
- `data/priv_validator_state.json` holds the last height, round and step the validator signed. **Never restore it from a backup, and never replace a missing one by an empty one**: a validator with no record of what it signed can sign again at a height it already signed, which is double signing (the network records it as evidence against the validator, and with another fault two blocks could be committed). `start` therefore **refuses a key without its state file** (`init` creates both together; `show-validator` and `show-node-id` only read). `backup` leaves the state file out and `restore` refuses a non-empty home directory, then **writes a signing state itself at the height you give with `-last-height`**, which is required and never zero: it must be above anything the validator could have signed (the latest height of the chain at the time of the restore plus a margin of several blocks), and the validator signs nothing at or below it, so after the restore it waits, syncing, until the chain is past that height.
- The application state is `data/app/app-state.json` (written to a temporary file, synced and renamed whenever the registry changes, and every 32 blocks otherwise); a file that does not match its application hash is refused at start. State-sync snapshots are kept under `data/app/snapshots` (`-snapshot-interval`, the last three).
- **Weak subjectivity.** `start` refuses to run without a trust point (`statesync.trust_height` and `trust_hash`, a block of the network from a channel you trust: `init -trust-height H -trust-hash HEX`) unless you give `-no-trust-point`, which says that the genesis document is your only anchor (a validator that starts from the genesis has it); state sync cannot be turned on without one. The block store is compared with it at start and **again while the node runs, as soon as the store reaches the trusted height**: on a mismatch the node stops itself and says why. A node that syncs from snapshots needs the CometBFT state-sync settings (`statesync.enable`, `rpc_servers`, `trust_period`) with the same root; the application checks the restored state against the application hash that CometBFT's light client trusted.

## Tests

`go test ./...` in this directory: the registry (unit, a model with random interleavings of honest and malicious submissions, replay determinism, fuzzing), the application (restart, tampered state file, snapshots), the node (keys, trust check, configuration) and `nettest`, which starts **four validators as separate processes** and kills them: one crashed and returned, one that computes a wrong application hash (the others go on; with a second fault the network halts and commits nothing wrong), one member that sends conflicting registrations. No cluster test framework is used; the test builds `internal/testnode` (or takes it from `KINGRES_NOTARY_TESTNODE`, for a prebuilt binary). `KINGRES_NOTARY_FIXTURE_DIR` makes the network tests write the real proofs that the verifier tests use (`verifier/testdata/notary`).

## Packaging

A validator is a package of its own, not part of the `kingres` package or the image (design section 26, choices I-2 and I-6).

- **Binary.** `scripts/build-one.sh GOOS GOARCH VERSION OUTPUT` builds it with the flags of `kingres-verify` (CGO off, `-trimpath`, `-buildvcs=false`, `-buildid=`, `GOFLAGS=-mod=readonly`, `GOWORK=off`, `GOENV=off`); the dependencies are the `go.sum`-pinned ones of [DEPENDENCIES.md](DEPENDENCIES.md). The module needs `../verifier` (a `replace`), so the build runs in the tree.
- **Debian and Ubuntu.** `packaging/deb/build-deb.sh --binary FILE --version V --epoch SECONDS` makes `kingres-notary_<V>-<revision>_amd64.deb`: `/usr/bin/kingres-notary`, the unit, the documents, a manual page, `DEPENDENCIES.md` and the licence texts of every linked module (`licenses/`, MPL-2.0 included). The postinst makes the user `kingres-notary` and `/var/lib/kingres-notary` (0700) and does not enable or start anything. **No key is shipped or made by the package**: the operator runs `kingres-notary init` as the service user. Not even purge removes the home directory (the validator key and its signing state) or the user. The unit has `LimitCORE=0` and the hardening, and `build-deb.sh` refuses a unit that lost them.
- **RHEL family and Fedora.** `packaging/rpm/kingres-notary.spec` and `build-rpm.sh`, for `rpmbuild` in a builder of `kingres/packaging/rpm`.
- **Tests.** `kingres/packaging/test/test-notary-package.sh --binary FILE` (no Docker): the file list including every licence file, modes, the unit, reproducible bytes, `init` in the installed program (key files 0600, a second `init` never replaces the key, `start` refuses a key without its signing state), the maintainer scripts with stand-ins for the system tools, the static checks of the spec, lintian.
- **Owed.** Building the RPM in a builder, installing the package on a real systemd and starting a validator from it.

## Hardening and the rule set

- **Spam control.** The votes of one member in `register_log` transactions are limited too (a burst of 6, then one every ten seconds, charged to every voting member or to none; a refused registration and a recheck cost nothing). A transaction has one accepted spelling (the canonical JSON of the tool; other whitespace, field order or escapes are refused), so one valid note cannot be replayed under other bytes. `CheckTx` refuses an idempotent repeat of the registered head (the API still answers it as a success, without a block) and bounds the transactions the mempool takes for one log (a burst of 40, then 5 a second). The p2p listen address defaults to the loopback interface, peer exchange is off, and a generated network sets the peers to the validators (`unconditional_peer_ids`) and the peer limits to their number; the p2p port must still be closed to all but the validators by the firewall, as a second layer.
- **Local interfaces.** `start` refuses a non-loopback `rpc.laddr`, `rpc.grpc_laddr`, `rpc.pprof_laddr` or `-api` address unless `-allow-remote-api` is given (behind your own access control: they have no authentication), refuses `rpc.unsafe = true` always, and refuses `p2p.pex = true` unless `-allow-open-p2p` is given. `POST /v1/tx` and waiting proofs serve at most 16 requests at once each.
- **A panic does not halt the network.** A panic inside the decision of a transaction becomes a fixed refusal (the same on every validator, no change of state).
- **Limits.** A note in a transaction is at most 16 KiB, a note kept as a refusal claim 8 KiB, a transaction 64 KiB; the largest entry the registry can hold is below the leaf limit of the verifier (a test computes it), so a proof of a log with recorded equivocation never fails for size. A snapshot offered to a syncing node has at most 64 chunks.
- **Keys.** A log key, a member key or a validator key that is not the canonical encoding of a point of the curve, or of small order, is refused; two members cannot share a key; the votes of members for a new log carry the chain id.
- **The rule set.** The decisions of the registry are those of `kingres/verifier/witness`, which is changed for other reasons than the notary, so the consensus rules are named: `registry.RulesVersion`. It is in the genesis (a binary of another rule set refuses it), in the parameters leaf of the state (so the application hash of block 1 already differs between binaries of different rules), in every state file and snapshot, and in the application version `Info` reports. **Golden vectors** (`registry/testdata/golden.json`) apply one fixed sequence of transactions and fail when a change of the witness library or of the registry alters any decision or the state hash. Such a change is a new rule set.
- **Upgrades.** A change of the rules (the golden test fails) means: change `RulesVersion`, regenerate the golden file **and extend it with a step for every new or changed rule** (a vector that shows the new behaviour with its transaction, result code and state hash, beside the old steps that must still give the same hashes unless the change is meant to alter them; an upgrade that only regenerates the file proves nothing), and upgrade **every validator together** (stop all, install the new binary, start all; the state files and snapshots of the old rule set are refused by the new binary, so a chain continues only through a new genesis or a migration that is written for that change). A change that does not alter a decision (a log line, an API field) needs no new rule set and validators may differ in it. A move to another CometBFT version is also an upgrade of every validator, and `difftest` and the network tests are run first.
