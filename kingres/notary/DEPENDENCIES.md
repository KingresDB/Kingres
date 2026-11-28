<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Dependencies of kingres-notary

`kingres-notary` is the only program of KingresDB that links a third-party consensus library. The dependency policy of the project is the standard library first; this is the exception of [ADR 0033](../docs/adr/0033-multi-node-ledger-witnesses-then-a-bft-notary-of-checkpoints.md) and [ADR 0034](../docs/adr/0034-phase-8-is-off-by-default-staged-and-has-a-kill-switch.md) (a pinned CometBFT, limited to this module). **Nothing here is imported by `kingresd`, `kingres-verify` or `kingres-witness`**: the verifier module has no dependency at all and reads notary proofs with the standard library (`kingres/verifier/notaryproof`); a test (`go list -deps` of the verifier) keeps it so.

## The pinned version: CometBFT v0.38.26

`github.com/cometbft/cometbft v0.38.26`, released 2026-08-13, Apache-2.0, `go.sum`:

```
github.com/cometbft/cometbft v0.38.26 h1:MIPYgOSvyyiN1jo3SZljKy4ZXqs896aQnj3pQFfUmaE=
github.com/cometbft/cometbft v0.38.26/go.mod h1:mDrAs+NMp7gc2ExoTE2/S6lDMespxaEc2Nd2BvDbbmM=
```

Why this version (checked on 2026-11-28 against the module proxy and the project's GitHub pages):

- It is the **newest patch of the 0.38 line, which is still maintained**: 0.38.26 came out on 2026-08-13, after 0.40.0 (2026-07-27) and 0.39.4 (2026-07-28). The 1.x line is not a choice: its last release, 1.0.1, is from February 2025, and its releases are not on the project's releases page any more; 2.0.0 exists only as alpha and rc versions.
- It has the ABCI 2.0 interface (`PrepareProposal`, `ProcessProposal`, `FinalizeBlock`) that the application needs, and the light-client verification and state-sync snapshots that the notary uses. 0.39 and 0.40 are newer and add things the notary does not need (libp2p transport, a new validator key type); they are younger releases of a line with fewer patch releases behind them. A later move to 0.40 or a successor is a coordinated upgrade of every validator and of the verifier's encodings, and is an ADR of its own.
- **Security advisories** (the project's list, read 2026-11-28): CSA-2026-001 "Tachyon" (critical, BFT time; patched in 0.38.21, "all versions" affected before; no workaround); ASA-2025-003 (invalid BitArray handling can halt the network, high; fixed in 0.38.19, published 2025-10-14); ASA-2025-002 and ASA-2025-001 (February 2025, block parts and block sync; fixed in 0.38.x); ASA-2024-011, -009, -008, -004, -001 and ASA-2023-002 (older, fixed long before). 0.38.26 is above every fix version listed. The notary does not use BFT time for anything (the block time is shown, and freshness is judged on it only by an auditor who accepts that a validator set of the pinned strength produced it), so the Tachyon class matters for it less than for a chain that reads time in its state machine; it is pinned above the fix anyway. A new advisory is a reason to move the pin; `go list -m -u` and the advisory page are looked at at every release of the project.
- **Licence:** Apache-2.0 (the `LICENSE` file of the module). The licence of every module that links into the binary is listed below.

## How the build is pinned

- `go.mod` and `go.sum` pin every module by version and by hash. The build uses `-mod=readonly` (the Go default) and the module proxy with its checksum database, so a changed module fails the build; there is no fetch at build time beyond the proxy. A vendored copy was not made (about 60 modules, tens of megabytes); a release build may add `go mod vendor` in its own working directory.
- The SBOM entry of the release lists the modules of the table below with their versions and the `go.sum` hashes.

## Modules that link into `kingres-notary`

From `go list -deps ./cmd/kingres-notary` (the test-only modules are not in it). The licence column is the licence text found in the module, classified by its heading.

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
| github.com/google/go-cmp | v0.6.0 | BSD |
| github.com/google/orderedcode | v0.0.1 | Apache-2.0 |
| github.com/gorilla/websocket | v1.5.3 | BSD |
| github.com/hashicorp/golang-lru/v2 | v2.0.7 | **MPL-2.0** |
| github.com/hashicorp/hcl | v1.0.0 | **MPL-2.0** |
| github.com/klauspost/compress | v1.17.11 | Apache-2.0 |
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
| golang.org/x/crypto | v0.33.0 | BSD |
| golang.org/x/net | v0.35.0 | BSD |
| golang.org/x/sync | v0.11.0 | BSD |
| golang.org/x/sys | v0.30.0 | BSD |
| golang.org/x/text | v0.22.0 | BSD |
| google.golang.org/genproto/googleapis/rpc | v0.0.0-20241202173237-19429a94021a | Apache-2.0 |
| google.golang.org/grpc | v1.70.0 | Apache-2.0 |
| google.golang.org/protobuf | v1.36.5 | BSD |
| gopkg.in/ini.v1 | v1.67.0 | Apache-2.0 |
| gopkg.in/yaml.v3 | v3.0.1 | Apache-2.0 |

**Open decision for the owner: MPL-2.0.** Two modules, `hashicorp/hcl` and `hashicorp/golang-lru/v2`, are under the Mozilla Public License 2.0, which the rule "Apache-2.0 and MIT accepted" (design 10, point 6) does not name; BSD and ISC are permissive and read like MIT. MPL-2.0 is a file-level copyleft: unmodified, linked into a program under another licence, it only requires that the source of those files stays available and that the licence text is shipped. MPL-2.0 section 3.3 allows a combined work under the GNU licences (the project's own code is AGPL-3.0-only). The modules are used unmodified, are fetched from the proxy by hash, and their source is therefore available at the pinned versions. Both enter only through CometBFT (the configuration reader and an LRU cache); no project code imports them. Until the owner decides, the package of `kingres-notary` must carry their licence texts. If the owner does not accept them, the choice is a CometBFT version that does not need them (none of the lines checked drops them) or a patched fork, which this project does not take.

Everything the module imports of the project itself is the verifier module's public package `witness` (the rules for checkpoints and epochs, shared with the witness so that they cannot differ) through a `replace` to `../verifier`.
