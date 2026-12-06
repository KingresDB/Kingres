<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Serving the OpenAPI document from kingresd (issue 61)

Status: design, written 2026-12-06 after the owner's decision of the same day (serve the contract from `kingresd`, a new endpoint, in release 0.4.0; from 0.3.1 the file is attached to every release page). Built on branch `040-i61-openapi` (2026-12-06; the contract revision is a placeholder, see the work log). Two differences from the text below: the operations need `kingres_stats`, the lowest role, because `kingres_readonly` would have refused the monitoring role although the owner decided "any role"; and the release script does not yet compare the attached file (a manual step, see [../dev/releases.md](../dev/releases.md)). It is one of four designs that come from GitHub issues ([ADR 0071](../adr/0071-kingresd-serves-the-openapi-document-of-its-own-version.md)). The contract revision is a placeholder taken at the merge from [releases-0.3-0.4-integration.md](releases-0.3-0.4-integration.md) (sections 2.3 and 6.3). What is marked **[Needs verification]** was not settled by reading the tree and names the test that settles it.

## 1. What the issue asks, and what the owner decided

The report (issue 61): the reporter read request shapes from the console bundle and from validation errors (`storage.accessMethod`, the `partition-policy` fields, the values of `ledger.mode`, the cluster settings), and `/openapi.json`, `/api/v1/openapi.json` and `/docs/openapi.json` answer 404. Request: publish the OpenAPI document.

The owner decided on 2026-12-06: **serve it from `kingresd` (a new endpoint) in 0.4.0.** In 0.3.1 the file `kingres/api/openapi.yaml` is attached to every release page and the guide says where to read it at the tag of a release. This design says how the running server serves **the file of its own version**.

## 2. Facts of the tree (checked 2026-12-06 at `97ae5d9407`)

| # | Fact | Source |
|---|---|---|
| F1 | The contract is one file, `kingres/api/openapi.yaml` (OpenAPI 3.1.0, `info.version` 0.41.0, **1,039,239 bytes**). The Go module is `kingres/control-plane`, so the file is outside the module and `//go:embed` cannot name it (an embed pattern cannot contain `..`) | `api/openapi.yaml:1-4`; `control-plane/go.mod:1`; size by `wc -c` |
| F2 | The tree already carries a **generated** file that is checked against the contract: `internal/contract/operations_gen.go`, written by `go generate ./internal/contract` (`go run ./gen -spec ../../../api/openapi.yaml`), with the test `TestGeneratedTableIsCurrent` that fails when it is stale. The rule of the project for the CLI starts with the same command (`cmd/kingres-cli/README.md`, "Keeping the CLI in step") | `internal/contract/contract.go:13`; `internal/contract/contract_test.go:15-37` |
| F3 | `kingresd` embeds the console the other way: `//go:embed all:dist` of `internal/webui`, the web build replaces a placeholder | `internal/webui/webui.go:20-26` |
| F4 | A constant, `ops.ContractRevision = "0.41.0"`, is the revision the server implements; it is printed by `kingresd -version` and written into database archives; a test (`TestContractRevisionIsTheVersionOfTheContract`) fails when it differs from `info.version` of the file | `internal/ops/dbexport_build.go:23`; `cmd/kingresd/main.go:71-100`; `cmd/kingresd/contractrev_test.go:36-52` |
| F5 | The operations of the contract are routed by `operationId` to handlers (`coreHandlers` and the other maps); the guard runs in a fixed order: the node-state gate (an uninitialized server answers 503 for everything but the tags Health and Setup), the cross-site check for mutating requests, the rate limit **for operations without a session** (the probes `getHealth` and `getReadiness` are exempt), then authentication by the security schemes of the operation and the role | `internal/httpapi/handlers_core.go:90-135`; `internal/httpapi/guard.go:118-200` |
| F6 | An operation with `security: []` and `x-required-role: none` is public (`getHealth`, `getReadiness`, the login, the setup state); every other operation lists 401, 403, 422, 503, and the contract's own checker (`api/scripts/check-contract.mjs`) enforces the uniform rules | `api/openapi.yaml:107-153`; `api/README.md` |
| F7 | A response without a `Cache-Control` gets `no-store` from the writer wrapper; `X-Content-Type-Options: nosniff` is set on every response; a handler sets its own `Cache-Control` and `ETag` when it wants (the data transfer download does) | `internal/httpapi/headers.go:30-60`; `handlers_transfer.go:273-275` |
| F8 | A non-mutating request is answered by the server that receives it; only a mutating cluster operation is forwarded to the leader | `api/openapi.yaml:26-27` (the conventions) |
| F9 | `kingres-cli` is generated against the same file: its table of operations is `internal/contract/operations_gen.go`; `api call` reaches any operation, and every operation must have a command or be listed in `notCovered` with a reason | `internal/cli/coverage.go`; `cmd/kingres-cli/README.md:195-215` |
| F10 | The release page of a tag carries `kingres-SHA256SUMS` and its signed note; from 0.3.1 `openapi.yaml` is attached too (a step of the release; the text of `dev/releases.md` for it is on the 0.3.1 branches, not in this tree at the time of writing) | `docs/dev/releases.md:59-65` (the sums); the answer given to issue 61 for 0.3.1 |

## 3. The endpoint

Two read operations, under the base path `/api/v1`, in a new tag `Reference` (not `Health`: the tag decides the node-state gate, F5):

| Operation | Path | Media type |
|---|---|---|
| `getOpenApiYaml` | `GET /api/v1/openapi.yaml` | `application/yaml` (RFC 9512) |
| `getOpenApiJson` | `GET /api/v1/openapi.json` | `application/json` |

The document describes itself: both operations are in it, with the responses that `check-contract.mjs` requires of an authenticated operation (401, 403, 422, 503, 405) and 200 and 304 (for the public option B: 429, 503, 405, 200, 304). `HEAD` is **not** offered: the router answers 405 for every method that the contract does not list for a path (`methodMux`, `httpapi/server.go:269-291`), and a client that wants only the headers sends `GET` with `If-None-Match` and gets 304. The issue asked for `/openapi.json`; the paths `/openapi.json` and `/docs/openapi.json` outside `/api/v1` are **not** served (the API has one base path, and the console owns the other paths).

**What the JSON is.** The same document, converted once from the embedded YAML (the YAML parser of the module, `go.yaml.in/yaml/v3`, `control-plane/go.mod:8`), with the keys in the order of the file. It is a convenience for tools that do not read YAML; the YAML is the document of record and the release page carries it. **[Needs verification, test T61-2]:** that the JSON, parsed, equals the YAML parsed, on the whole file (the YAML has no anchors or tags that JSON cannot carry; the mechanical check is a deep comparison, and `check-contract.mjs` is run against the JSON too).

## 4. Authentication (decided 2026-12-06, Q61-1: signed in, any role)

**Decided (Q61-1, 2026-12-06): signed in, any role.** `security` is the same as every other operation (session cookie or bearer token), `x-required-role: kingres_readonly`, so the four cluster roles read it and a person without a login does not. Reasons: it reveals no more than the console already shows a signed-in person; it adds **no unauthenticated surface** to a server that is reachable on its port (the standing rule that nothing is opened without the owner's decision); a 1 MB answer to anyone is the one public endpoint that costs a megabyte, and the public rate limiter would have to carry it; and the revision in `info.version` is a fingerprint of the exact build that an attacker would otherwise read without signing in. The document itself is public on GitHub (the release page and the repository), so the secrecy of the shape is not the point; the point is not to add an open endpoint.

The alternative (question Q61-1, option B) is **no authentication**, `security: []`, like the probes, with the public rate limit: easier for a tool in a pipeline that has no login and for a developer who wants to point a generator at a server. The cost is the fingerprint and the open endpoint. A middle option (C) is signed-in by default and public by a switch of `kingresd` (a setting that is off by default): not recommended, because it adds a setting for a decision the owner can make once.

A server that is **not initialized** answers 503 `node_uninitialized` like every operation outside Health and Setup (F5): the document is available once the cluster is set up, and before that the release page is the source. A server whose instance is stopped on purpose also answers 503 (`system_database_stopped`) with the signed-in default, because every operation that takes a session needs the system database to check it (`gateStoppedInstance`, `httpapi/handlers_instance.go:251-262`; only start, `getSession` and the instance list work then); only the public option B would answer. In both cases the release page is the source.

## 5. How it is embedded, and why it is exactly the file of the running version

**One generator, the command that already exists.** `go generate ./internal/contract` (F2) also writes **`internal/apidoc/openapi.yaml.gz`**: the bytes of `kingres/api/openapi.yaml` compressed with gzip at level 9 with a fixed header (no file name, modification time zero, operating system unknown), so that the output is the same on every machine. The package `internal/apidoc` embeds that file with `//go:embed openapi.yaml.gz` and exposes `YAML() []byte` (decompressed once, on first use, and kept: about 1 MB), `Gzip() []byte` (the embedded bytes), `JSON() []byte` (converted once on first use) and `ETag(kind)`.

Why a compressed copy and not two plain ones: the YAML is 1 MB and the JSON more; committing both would add several megabytes to every commit that touches the contract, and the compressed file is about a fifth of that (about 195,000 bytes at gzip level 9, **[Needs verification]** by running it). The **cost** is a binary file in the repository that a person cannot read in a diff; the test below and the generator keep it honest, and the readable source stays `kingres/api/openapi.yaml`.

**The tests that make the copy the file of the version:**

| Test | Fails when |
|---|---|
| `TestEmbeddedDocumentIsCurrent` (package `apidoc`) | the decompressed embedded bytes differ from `kingres/api/openapi.yaml` (byte for byte, after the line-ending normalisation that `TestGeneratedTableIsCurrent` already uses on Windows checkouts): the same message "run go generate ./internal/contract" |
| `TestEmbeddedDocumentIsTheRevision` (in `cmd/kingresd`, beside `contractrev_test.go`) | `info.version` of the embedded bytes differs from `ops.ContractRevision` (F4) |
| `TestGeneratorIsDeterministic` | two runs of the generator write different bytes |
| `TestServedBytesAreTheEmbeddedBytes` (package `httpapi`, through the real handler) | the body of `GET /openapi.yaml`, with and without `Accept-Encoding: gzip`, is not equal to the embedded YAML; the JSON is not the converted YAML (T61-2) |

**The release.** The release script's gate gets one check: the file attached to the release page equals what the built `kingresd` serves. `kingresd` gets a flag **`-print-openapi`** (no configuration read, prints the embedded YAML to the standard output and exits, like `-version`), and the release step compares its SHA-256 with that of the attached `openapi.yaml` and with the line of `kingres-SHA256SUMS` if the file is listed there. This is the answer to "the exact file of the running version": the file on the release page, the file in the tag, and the file the server serves are one.

**A mixed cluster.** Each server serves **its own** build's document (F8), and during a rolling upgrade two servers can answer differently; `info.version` says which. The guide says so; a client that must know the contract of the cluster asks the leader (`GET /cluster` already says which server is the leader) or checks `info.version` against `versionMismatch`. No operation makes servers agree on a document: it describes the code of the server that answers.

## 6. Caching and the response

| Header | Value | Why |
|---|---|---|
| `ETag` | the SHA-256 of the bytes sent, hex, in quotes: `"sha256-<hex>"` for the plain YAML, `"sha256-<hex>-gzip"` for the gzip variant, and the same for the JSON | a strong validator per representation (RFC 9110); the digest is computed once at first use |
| `Cache-Control` | `private, no-cache` (signed-in default); `public, no-cache` if Q61-1 says public | `no-cache` means "revalidate", so a browser or a proxy reuses its copy after a `304` and never serves the document of an old build after an upgrade; no `max-age`, because a build that is replaced must be seen at once |
| `Vary` | `Accept-Encoding` (and `Cookie` is not needed for `private`) | the gzip variant |
| `Content-Encoding` | `gzip` when the request accepts it, serving the **embedded bytes as they are** (no compression at run time) | the cost of a request is a copy of the embedded bytes (about 200 KB), not a compression of 1 MB |
| `Content-Type` | `application/yaml` or `application/json`, with `charset=utf-8` where the type has the parameter | |
| `Content-Length`, `Accept-Ranges` | set by `http.ServeContent`, which also answers `If-None-Match` with 304 and `HEAD`; the modification time is not set (the build time is not a meaningful modification time of the document) | |
| `X-Content-Type-Options: nosniff` | as every response (F7) | |
| `Content-Disposition` | none; whether a browser shows or downloads `application/yaml` is **[Needs verification]**, and the console link opens the JSON, which a browser shows | |

The handler is about thirty lines: choose the representation, set the headers, `http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))`. **[Needs verification, test T61-3]** that `ServeContent` with a zero modification time and our `ETag` header answers `If-None-Match` with 304 and a `Range` request with 206 on both Go versions the module builds with, and that the writer wrapper of `headers.go` does not replace the `Cache-Control` we set (F7).

## 7. The contract and kingres-cli kept consistent

This is the standing rule (every change of the REST API also changes `kingres-cli`, in the same part):

- **Contract.** One revision (placeholder `0.x.0`): the tag `Reference`, the two operations (`getOpenApiYaml`, `getOpenApiJson`, `x-required-role: kingres_readonly`, the shared responses of an authenticated operation plus `304`, and the `ETag`, `Cache-Control` and `Content-Encoding` headers of the 200), no schema, no change to an existing operation. The description of `info` says the document is served at its own path and is the one of the release.
- **Regeneration.** `go generate ./internal/contract` (F2) also writes the embedded copy, so the bump of the revision, the table of operations and the served document are one command and one commit; the web client (`schema.d.ts`) is regenerated as for every revision.
- **kingres-cli.** A command `kingres-cli openapi [--format yaml|json] [--out FILE] [--check]`: it asks the server for the document (the command is the operation, signed in as every other, with the sign-in token the CLI holds), writes it to the standard output or to `--out` as the bytes it received, and with `--check` compares the server's `info.version` with the revision the CLI was built against (a new generated constant `contract.Revision`, written by the same generator from `info.version`) and exits non-zero with a plain message when they differ, so a script can tell that its CLI and its server are of different contracts. `TestEveryOperationIsCoveredOrListed`, `TestSpecsMatchTheContract`, `TestBodiesAndQueries` and a golden file cover it. The operations are **not** in `notCovered`: they are the daily need that the issue names. The command is a custom command (`commands_*.go`) with `Ops` naming both operations, like the download of a data export, because it returns raw bytes and not a table; `TestSpecsMatchTheContract` checks the operation names, and a test serves it from a test server.
- **Console.** A link "API description (OpenAPI)" in the footer or the Help area of the console that opens `/api/v1/openapi.yaml` (a signed-in browser has the cookie); no page.
- **Documents.** The operator guide's "The API reference (OpenAPI)" paragraph (0.3.1 text, [guide/operator-guide.md](../guide/operator-guide.md)) is rewritten to say the server serves it, how to fetch it with `curl` and with `kingres-cli openapi`, and that the release page has the same file; the README of `kingres/api/` gets the one sentence; the migration guide and the limitations lose the sentence "a server does not serve it".

## 8. Tests

- `apidoc`: the four tests of section 5, which **fail and do not skip** in the project's gate when `../../../api/openapi.yaml` is missing (unlike `contractrev_test.go`, which skips; a build from a tarball without `kingres/api` runs the tests of the package with the embedded copy only and skips the comparison, and says so); the embedded file is gzip of the right bytes; `ETag` is stable.
- `httpapi` (the real handler through the guard): 200 with a session in each of the four roles; 401 without a session (default) or 200 (if Q61-1 chooses public) and the rate limiter counted; 503 `node_uninitialized` on an uninitialized server; `HEAD`; `If-None-Match` gives 304 for each representation and 200 after a change of one byte; `Accept-Encoding: gzip` and without; a `Range` request; `Cache-Control` as set and not replaced; the method `POST` answers 405.
- `cmd/kingresd`: `-print-openapi` prints the embedded bytes and exits 0 without a configuration; `-version` and the document name the same revision.
- `kingres-cli`: the command against a test server; `--check` with equal and different revisions; the golden file.
- Contract: `check-contract.mjs` on the YAML and, as T61-2, on the JSON.
- Release gate: the attached file, the served file and the tag's file have one SHA-256 (T61-4, a step of the release script's dry run).

## 9. Owner question and what is not done

- **Q61-1**: authentication of the endpoint. **Default of this design: signed in** (any role). Option B: public like the probes; option C: signed in with a switch. The recommendation is the default (A).
- **Not done:** no Swagger UI or Redoc page (a tool the user brings; a hosted viewer is a larger surface and a decision of its own); no per-operation or filtered document (a role does not see a different document); no `/openapi` on the console's origin outside `/api/v1`; no negotiation by `Accept` on one path (two paths are simpler for a tool and for the contract's checker); no history of documents (the release pages are the history).

## 10. Relies on, and affects

| Design | What |
|---|---|
| The integration plan | an entry in 2.3 (contract revision, no migration, no exclusion row: the operation is a read), build order in 6.3; the contract generator is a file every phase's regeneration already runs |
| Phases 22 to 25 and the other issue designs | each adds operations to the contract: the regeneration writes the embedded copy, and the test of section 5 makes a forgotten regeneration fail at the first test run |
| 0.3.1 | the release page already carries the file (F10); this design adds the check of section 5, "The release" |

## Owner decisions of 2026-12-06 (Q61-1)

The owner answered the questions of this design on 2026-12-06, each as the design recommended. The ids are kept for traceability; where the text above says "default of this design", "proposal" or "question", the answer below is now the decision.

| Id | Decision |
|---|---|
| Q61-1 | **Decided: the endpoint needs a sign-in, any role** (`kingres_stats` and up: all four cluster roles, the lowest role is the monitoring one; the text above that says `kingres_readonly` was corrected when it was built); option B (public) and option C (a switch) are not built. |
