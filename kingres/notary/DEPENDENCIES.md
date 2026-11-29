<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Dependencies of kingres-notary

`kingres-notary` is the only program of KingresDB that links a third-party consensus library. The dependency policy of the project is the standard library first; this is the exception of [ADR 0033](../docs/adr/0033-multi-node-ledger-witnesses-then-a-bft-notary-of-checkpoints.md) and [ADR 0034](../docs/adr/0034-phase-8-is-off-by-default-staged-and-has-a-kill-switch.md) (a pinned CometBFT, limited to this module). **Nothing here is imported by `kingresd`, `kingres-verify` or `kingres-witness`**: the verifier module has no dependency at all and reads notary proofs with the standard library (`kingres/verifier/notaryproof`); a test keeps it so, and a differential test in this module (`difftest`) ties its encodings to CometBFT's.

## The pinned version: CometBFT v0.38.26

`github.com/cometbft/cometbft v0.38.26`, released 2026-08-13, Apache-2.0, `go.sum`:

```
github.com/cometbft/cometbft v0.38.26 h1:MIPYgOSvyyiN1jo3SZljKy4ZXqs896aQnj3pQFfUmaE=
github.com/cometbft/cometbft v0.38.26/go.mod h1:mDrAs+NMp7gc2ExoTE2/S6lDMespxaEc2Nd2BvDbbmM=
```

Why this version (checked on 2026-11-28 against the module proxy and the project's GitHub pages):

- It is the **newest patch of the 0.38 line, which is still maintained**: 0.38.26 came out on 2026-08-13, after 0.40.0 (2026-07-27) and 0.39.4 (2026-07-28). The 1.x line is not a choice: its last release, 1.0.1, is from February 2025, and its releases are not on the project's releases page any more; 2.0.0 exists only as alpha and rc versions.
- It has the ABCI 2.0 interface (`PrepareProposal`, `ProcessProposal`, `FinalizeBlock`) that the application needs, and the light-client verification and state-sync snapshots that the notary uses. 0.39 and 0.40 are newer and add things the notary does not need (libp2p transport, a new validator key type); they are younger releases of a line with fewer patch releases behind them. A later move to 0.40 or a successor is a coordinated upgrade of every validator (a new rule set, see the README, "Upgrades") and is an ADR of its own; `difftest` fails first if an encoding changes.
- **Licence:** Apache-2.0 (the `LICENSE` file of the module). The licence of every module that links into the binary is listed below, and the texts are in [licenses/](licenses/).

## Security advisories

**CometBFT's own** (the project's list, read 2026-11-28; fixed versions as the project states them):

| Advisory | What | Fixed in the 0.38 line | Status at v0.38.26 |
|---|---|---|---|
| CSA-2026-001 "Tachyon" (critical) | the BFT time of a block can be pushed forward by a faulty validator; commit signature verification and the derivation of the block time disagree; no workaround | 0.38.21 | fixed |
| ASA-2025-003 (high) | invalid BitArray handling can halt the network | 0.38.19 | fixed |
| ASA-2025-002 (high), ASA-2025-001 (low) | block parts and block sync, February 2025 | fixed in 0.38.x before 0.38.26 | fixed |
| ASA-2024-011, -009, -008, -004, -001, ASA-2023-002 | older (vote extensions, state sync from a malicious node, block sync, evidence window, vote extension height, `MaxBytes`) | fixed long before | fixed |

**BFT time and this program.** The notary's state machine reads no time. But the **verifier's freshness rule rests entirely on the block time**: `max_notary_age` compares the time in the signed header (the BFT time) with the time of the check, and `kingres-verify` also refuses a block time or a pin time later than the check by more than 10 minutes. A validator that can push the BFT time forward (the Tachyon class) could therefore make an old proof look fresh, or a fresh one stale. 0.38.26 is above the fix level, and the proof format carries the signed header, so a verifier can judge the time itself; but anyone who raises the pin to another CometBFT line must check that line's advisory status for this class first.

**Go modules and the standard library** (`govulncheck ./cmd/kingres-notary`, 2026-11-29, Go 1.27.3). Before the update below it reported 11 findings. Fixed by moving the modules (CometBFT 0.38.26 does not forbid newer versions of them; the network tests and the unit tests were run again):

| Finding | Module | Was | Now |
|---|---|---|---|
| GO-2026-6617, -6612, -6611, -6603 (HTTP/2 server) | golang.org/x/net | v0.35.0 | v0.63.0 (fixed in v0.60.0) |
| GO-2026-6443, -6348, -6061, -4762 (including an authorization bypass by the `:path` header) | google.golang.org/grpc | v1.70.0 | v1.85.0 (fixed up to v1.83.1) |
| GO-2026-6865 (panic) | github.com/klauspost/compress | v1.17.11 | v1.20.5 (fixed in v1.20.2) |
| GO-2026-6278 (weak mask random generator) | github.com/gorilla/websocket | v1.5.3 | v1.5.4-0.20250319132907-e064f32e3674 (see below) |
| GO-2026-6859 (a crash of the HTTP/1 server through `http.MaxBytesReader`, which the local API uses) | Go standard library | go1.27.3 | **open here**: fixed in go1.27.4; build releases with go1.27.4 or later (the toolchain of the whole project is being moved) |

The gRPC server is only started by CometBFT when `rpc.grpc_laddr` is set, and `kingres-notary` refuses a non-loopback address for it. **Why the websocket module is pinned to a commit.** The fix of GO-2026-6278 (the mask key comes from `crypto/rand`) is on the main branch of `gorilla/websocket` since 2024-07-01 and there is no tagged release after v1.5.3, so the module is pinned by commit, the newest of the main branch at the time of the update (2025-03-19, `e064f32e3674`), after the first commit that carries the fix (`d67f41855da4`, 2024-07-01, used in the first round of this update); CometBFT v0.38.26 builds with it, `go mod verify` and the network tests pass. It has no release signature; the hash in `go.sum` is the pin. **Replace it with the first tagged release after v1.5.3** as soon as there is one.

**The standard library finding is closed only by the toolchain.** GO-2026-6859 stays open for every build made with Go 1.27.3: until the toolchain of the project moves to go1.27.4 or later, a build ships the `MaxBytesReader` race in the local API (the API is on the loopback interface, which limits who can reach it, not what the race does). Do not release a build of `kingres-notary` made with go1.27.3.

**A release checklist item:** run `govulncheck` for `./cmd/kingres-notary` and the verifier, build with the newest patched Go, and record the result here.

## How the build is pinned

- `go.mod` and `go.sum` pin every module by version and by hash. The build uses `-mod=readonly` (the Go default) and the module proxy with its checksum database, so a changed module fails the build; there is no fetch at build time beyond the proxy. A vendored copy was not made (about 60 modules, tens of megabytes); a release build may add `go mod vendor` in its own working directory.
- The SBOM entry of the release lists the modules of the table below with their versions and the `go.sum` hashes.

## Licences

All modules that link into the binary are Apache-2.0, MIT, BSD, ISC or MPL-2.0. **The owner accepted MPL-2.0 on 2026-11-28 on condition that the licence texts ship.** Two modules are under it, `github.com/hashicorp/hcl` and `github.com/hashicorp/golang-lru/v2`, both unmodified and linked only through CometBFT; MPL-2.0 is a file-level copyleft that only requires the source of those files to stay available (the pinned versions are fetched by hash) and the text to be shipped; its section 3.3 allows a combined work under the GNU licences, which covers the project's AGPL-3.0-only code.

**The texts are in [licenses/](licenses/)**, one directory per module with its `LICENSE`, `NOTICE` and `PATENTS` files, and `licenses/MODULES.txt` (module, version, licence). `scripts/gen-licenses.sh` writes them from the build of the program; run it after every change of `go.mod`. A test (`licenses/licenses_test.go`) fails when a linked module has no licence file or is missing from the list, and when the MPL-2.0 texts are missing. **The package of `kingres-notary` must install the `licenses/` directory** (for example under `/usr/share/doc/kingres-notary/licenses/`) and its `NOTICE` files; the packaging checklist is in the README.

## Modules that link into `kingres-notary`

From `go list -deps ./cmd/kingres-notary` (the test-only modules are not in it); the same list, with the licence found in each module, is `licenses/MODULES.txt`.

| Module | Version | Licence |
|---|---|---|
| github.com/beorn7/perks | v1.0.1 | MIT |
| github.com/cespare/xxhash/v2 | v2.3.0 | MIT |
| github.com/cloudflare/circl | v1.6.3 | BSD |
| github.com/cometbft/cometbft-db | v0.14.1 | Apache-2.0 |
| github.com/cometbft/cometbft | v0.38.26 | Apache-2.0 |
| github.com/cosmos/gogoproto | v1.7.0 | BSD |
| github.com/davecgh/go-spew | v1.1.2-0.20180830191138-d8f796af33cc | ISC |
| github.com/decred/dcrd/dcrec/secp256k1/v4 | v4.4.0 | ISC |
| github.com/fsnotify/fsnotify | v1.7.0 | BSD |
| github.com/go-kit/kit | v0.13.0 | MIT |
| github.com/go-kit/log | v0.2.1 | MIT |
| github.com/go-logfmt/logfmt | v0.6.0 | MIT |
| github.com/golang/protobuf | v1.5.4 | BSD |
| github.com/golang/snappy | v0.0.4 | BSD |
| github.com/google/btree | v1.1.3 | Apache-2.0 |
| github.com/google/go-cmp | v0.7.0 | BSD |
| github.com/google/orderedcode | v0.0.1 | Apache-2.0 |
| github.com/gorilla/websocket | v1.5.4-0.20240701034025-d67f41855da4 | BSD |
| github.com/hashicorp/golang-lru/v2 | v2.0.7 | **MPL-2.0** |
| github.com/hashicorp/hcl | v1.0.0 | **MPL-2.0** |
| github.com/klauspost/compress | v1.20.5 | Apache-2.0 |
| github.com/lib/pq | v1.12.0 | MIT |
| github.com/magiconair/properties | v1.8.7 | BSD |
| github.com/minio/highwayhash | v1.0.4 | Apache-2.0 |
| github.com/mitchellh/mapstructure | v1.5.0 | MIT |
| github.com/munnerz/goautoneg | v0.0.0-20191010083416-a7dc8b61c822 | BSD |
| github.com/oasisprotocol/curve25519-voi | v0.0.0-20220708102147-0a8a51822cae | BSD |
| github.com/pelletier/go-toml/v2 | v2.2.2 | MIT |
| github.com/pkg/errors | v0.9.1 | BSD |
| github.com/pmezard/go-difflib | v1.0.1-0.20181226105442-5d4384ee4fb2 | BSD |
| github.com/prometheus/client_golang | v1.21.0 | Apache-2.0 |
| github.com/prometheus/client_model | v0.6.1 | Apache-2.0 |
| github.com/prometheus/common | v0.62.0 | Apache-2.0 |
| github.com/rcrowley/go-metrics | v0.0.0-20201227073835-cf1acfcdf475 | BSD |
| github.com/rs/cors | v1.11.1 | MIT |
| github.com/sagikazarmark/slog-shim | v0.1.0 | BSD |
| github.com/spf13/afero | v1.11.0 | Apache-2.0 |
| github.com/spf13/cast | v1.6.0 | MIT |
| github.com/spf13/pflag | v1.0.6 | BSD |
| github.com/spf13/viper | v1.19.0 | MIT |
| github.com/stretchr/testify | v1.10.0 | MIT |
| github.com/subosito/gotenv | v1.6.0 | MIT |
| github.com/syndtr/goleveldb | v1.0.1-0.20210819022825-2ae1ddf74ef7 | BSD |
| golang.org/x/crypto | v0.59.0 | BSD |
| golang.org/x/net | v0.63.0 | BSD |
| golang.org/x/sync | v0.25.0 | BSD |
| golang.org/x/sys | v0.50.0 | BSD |
| golang.org/x/text | v0.44.0 | BSD |
| google.golang.org/genproto/googleapis/rpc | v0.0.0-20260817212433-ac3dfec99bb1 | Apache-2.0 |
| google.golang.org/grpc | v1.85.0 | Apache-2.0 |
| google.golang.org/protobuf | v1.36.12 | BSD |
| gopkg.in/ini.v1 | v1.67.0 | Apache-2.0 |
| gopkg.in/yaml.v3 | v3.0.1 | Apache-2.0 |

The module imports of the project itself are the verifier module public packages `witness` (the rules for checkpoints and epochs, shared with the witness so that they cannot differ; see the rule set in the README) and `notaryproof`, through a `replace` to `../verifier`.
