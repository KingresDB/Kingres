<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Third-party dependencies

Policy: `kingres/docs/dev/coding-standards.md`, section 3 (standard library
first; license compatible with the PostgreSQL License: MIT, BSD and Apache-2.0
are accepted, GPL and AGPL are not). Licenses were read from the LICENSE files
of the module versions in the module cache. Everything else (HTTP routing with
Go 1.22 patterns, sessions, CSRF, rate limiting, logging, configuration, JSON,
embedding, TLS) is the standard library.

## Linked into the `kingresd` binary

| Module | Version | License | Why the standard library is not enough |
|---|---|---|---|
| `github.com/jackc/pgx/v5` | v5.13.0 | MIT | PostgreSQL driver: wire protocol, SCRAM-SHA-256, TLS negotiation, pooling (`pgxpool`). `database/sql` has no driver in the standard library. Used for the login connection (the driver performs SCRAM) and for all catalog reads. |
| `github.com/jackc/pgpassfile` | v1.0.0 | MIT | Dependency of pgx (`.pgpass` support). |
| `github.com/jackc/pgservicefile` | v0.0.0-20240606120523-5a60cdf6a761 | MIT | Dependency of pgx (`pg_service.conf` support). |
| `github.com/jackc/puddle/v2` | v2.2.3 | MIT | Dependency of `pgxpool` (generic resource pool). |
| `golang.org/x/sync` | v0.22.0 | BSD-3-Clause | Dependency of puddle (semaphore). |
| `golang.org/x/text` | v0.41.0 | BSD-3-Clause | Dependency of pgx and used directly by `internal/scram` (`precis`, the SASLprep of SCRAM password verifiers). |

## Linked into the `kingres-cli` binary only

`kingres-cli` links the standard library, the operation table of the contract (`internal/contract`), the MCP server (`internal/mcpserver` with its catalog `internal/mcpcatalog`, own code on the standard library; the catalog of the contract is generated at build time and embedded, as the operation table is) and these two modules; it does not link pgx or any other module of the table above.

| Module | Version | License | Why the standard library is not enough |
|---|---|---|---|
| `golang.org/x/term` | v0.38.0 | BSD-3-Clause | Reads the password from the terminal without echo (`term.ReadPassword`) on Linux, macOS and Windows; the standard library has no way to switch the echo off. It is also used to tell a terminal from a pipe, so that a question is asked only where someone can answer. Added 2026-11-28 with `kingres-cli`; the hashes in `go.sum` were taken from the module cache (no network), so run `go mod verify` once with network access. |
| `golang.org/x/sys` | v0.44.0 | BSD-3-Clause | Dependency of `x/term` (the system calls); `kingres-cli` also imports `x/sys/windows` on Windows to write the access list of its config file (a file with only the current user in it) and to check it. |

## Build and test only (not linked into the binary)

| Module | Version | License | Use |
|---|---|---|---|
| `go.yaml.in/yaml/v3` | v3.0.6 | MIT and Apache-2.0 (the maintained continuation of `gopkg.in/yaml.v3`, whose repository is archived) | Parses `openapi.yaml` in the code generator (`internal/contract/gen`) and in the contract tests. The binary imports no YAML parser: the operation table is generated. |
| `github.com/santhosh-tekuri/jsonschema/v6` | v6.0.3 | Apache-2.0 | JSON Schema 2020-12 validator (the dialect of OpenAPI 3.1) used by the contract tests to validate real responses against the schemas of the contract. |


## Modules of this repository

| Module | License | Why |
|---|---|---|
| `github.com/KingresDB/Kingres/kingres/verifier` (the directory `../verifier`, through a `replace`) | AGPL-3.0-only (own code) | Only its public package `witness` is imported (the checkpoint cosignature of C2SP tlog-cosignature, the add-checkpoint call of tlog-witness, the policy rule 2k - n > f). `kingresd`, `kingres-witness` and `kingres-verify` must read the formats of the cosignatures with one piece of code. The module uses the standard library only, so it adds nothing to `go.sum`. A build of `kingresd` needs the whole source tree, which the packaging recipe already has. |

## Tools (not modules of this repository)

- `golangci-lint` v2 for `.golangci.yml`; `oapi-codegen` v2.8.2 was only
  evaluated (it cannot read the contract, see README) and is not a dependency.
- WSL2 and the KingresDB build for the integration tests (`scripts/`).

The versions are the latest published when they were added (resolved with
`go get ...@latest` on 2026-11-14). `go.sum` is committed; `go mod verify` passes.
