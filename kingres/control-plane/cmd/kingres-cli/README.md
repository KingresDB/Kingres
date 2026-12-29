<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# kingres-cli

`kingres-cli` is the command-line client of the KingresDB REST API (`kingres/api/openapi.yaml`). It calls only that
API, the same one the console uses, so everything it does is subject to the cluster roles of the signed-in
PostgreSQL role and is written to the audit log. One static binary, standard library only (plus `golang.org/x/term`
for the password prompt). It is in the package as `/usr/bin/kingres-cli` (the Ubuntu 24.04 package and, from 0.4.0, the Debian 12 and 13 packages and the RPMs) and in the image; it also builds for
Windows and macOS (`go build ./cmd/kingres-cli` in `kingres/control-plane`).

The operator guide ([../../../docs/guide/operator-guide.md](../../../docs/guide/operator-guide.md), section 2a) shows it
in use. This file is the reference and the guide for whoever changes the REST API.

## Where it lives and why

The code is `kingres/control-plane/internal/cli` and the entry point `cmd/kingres-cli`, in the module of the control
plane, not in a module of its own. The CLI uses the generated operation table `internal/contract` (an internal
package: only this module can import it). So the CLI never copies a method or a path: it names an operation by its
`operationId`, and a request is built from the table that `go generate ./internal/contract` made from the contract.
The checks that keep the CLI in step with the contract (below) need the contract tests of the same module. The
binary imports no YAML parser; only the tests do.

## First steps

```
kingres-cli login --url https://db1.example.com:8091 --ca-file /etc/kingres/ca.pem --user root_admin
kingres-cli cluster status
kingres-cli server list
kingres-cli database create sales --sharded --buckets 64 --wait
kingres-cli table distribute sales/public.orders --column customer_id --wait
```

`login` asks for the password on the terminal, or reads it from `--password-file FILE` (`-` is the standard input) or
from the environment variable `KINGRES_PASSWORD`. **A password, a setup token or any other secret is never taken from
an argument**, so it is not in the process list or in the shell history. The answer holds a bearer token
(`issueToken`), which is stored in the config file together with the address and the TLS settings.

- **Config file**: `kingres/cli.json` in the user config directory (`~/.config` on Linux, `%AppData%` on Windows),
  or the path in `--config` or `KINGRES_CONFIG`. It holds the token, never the password. It is written through a
  temporary file in the same folder, flushed to disk, and then renamed over the old file, so it is never half
  written and never readable by others, not even for a moment. A config file that another user owns, or a symlink to such a
  file, is refused when it is read. What protects it depends on the system:
  **Linux and macOS**: mode 0600, and a file with any group or other bit is refused when it is read.
  **Windows**: Windows has no modes, so the file gets an access list that lets in the current user alone and
  inherits nothing from the folder (`icacls FILE` shows one entry); when the file is read, an access list that
  lets in anyone but you, SYSTEM and the administrators is refused, with the `icacls` command to repair it. The
  folder under `%AppData%` already has that form; for `--config` in a shared folder the file protects itself.
  Two logins at the same moment can overwrite each other's profile (there is no lock); the file is never corrupted.
  `logout` ends the session on the server and removes the stored token; when another token was in use (`KINGRES_TOKEN`,
  `--token-file`), it ends only that session and leaves the one stored in the profile (and says so). `--profile NAME` (or `KINGRES_PROFILE`) keeps
  several clusters side by side; the last login becomes the current profile.
- **A session belongs to the server that issued it.** The stored token is sent only to the address it was issued
  for. If that server is down, give `--url` of another server and sign in again.
- **TLS**: `--ca-file` (PEM file of the CA that signed the certificate of the server, added to the system roots)
  and `--server-name` (the name to check the certificate against, when the address differs). There is no flag that
  turns the check off. A certificate that is not trusted is exit code 3. Plain `http://` works only for a loopback
  address (`localhost`, `127.0.0.1`, `::1`); for any other address every command refuses before it sends anything,
  because the password and the token would cross the network in clear text, and there is no option to allow it. A
  proxy from the environment (`HTTPS_PROXY`) is used for `https://` addresses only, where it sees the host of the
  CONNECT and nothing of the content; `HTTP_PROXY` is ignored. The address is only scheme, host and port: a user
  name, a path, a query or a fragment in it is refused. The table and database transfers need HTTPS (the server
  refuses them otherwise). The CA file and the server name of a profile are used only for the server of that profile.
- **For a script**: `KINGRES_URL`, `KINGRES_CA_FILE`, `KINGRES_SERVER_NAME` and `KINGRES_TOKEN` (or
  `--token-file`) replace the config file. `KINGRES_TOKEN=$(kingres-cli login --no-save --print-token ...)` makes a
  token for a CI job.

## Output

By default a table (a list) or a list of fields (one object); a value that the server does not know (`null`) is
shown as `-`, never as 0. `--json` prints the answer of the server as it came, indented, and nothing else on the
standard output, so `kingres-cli server list --json | jq` works. Progress lines and warnings go to the standard
error (`--quiet` hides them). A problem answer (RFC 9457) is printed to the standard error: the code, the detail,
the field errors, the blockers, `Retry-After` and the request id, and for a refusal that the client side can cure (`unauthenticated`, `insecure_transport`, `data_transfer_disabled`, `live_transfer_disabled`) a `remedy:` line; with `--json` the standard error holds the problem
document alone.

Lists that have pages take `--limit`, `--cursor` and `--all` (follow every page; with `--json` the pages are joined
into one document).

`cluster status` counts the open alerts over all servers (the set `alert list --state open` shows) and prints them as
`critical N, warning N, info N`. When the count of a server is missing (it did not answer in time, or it runs a
version before 0.4.0 during an upgrade) the line ends with `(partial: no count from SERVER)` and the numbers may be too
low; `--json` has `openAlerts.partial` and `openAlerts.missingServers`. A server before 0.4.0 shows a plain `0`, which
it always did (issue 66).

## Exit codes

| Code | Meaning |
|---|---|
| 0 | success |
| 1 | other failure (an unexpected answer, a local file that cannot be read) |
| 2 | usage error: unknown command, missing argument, bad flag |
| 3 | cannot connect, or the TLS certificate is not trusted |
| 4 | not signed in, bad credentials, expired session (HTTP 401) |
| 5 | not allowed for the role (HTTP 403) |
| 6 | not found (HTTP 404, 410) |
| 7 | conflict with the current state (HTTP 409) |
| 8 | request rejected as wrong or impossible (HTTP 400, 413, 416, 422) |
| 9 | server unavailable or rate limited (HTTP 429, 503, 5xx) |
| 10 | the task ended failed, or is paused and waits for an operator (`--wait`) |
| 11 | the `--wait-timeout` ran out; the task goes on |
| 12 | interrupted (Ctrl-C), or the question "continue?" was answered no |
| 13 | `config ready`: the change is `blocked` or `superseded`, which waiting does not fix |

The codes are stable: a value is never reused for another meaning.

## Long operations

An operation that cannot finish within a request answers 202 with a task. The command prints the task and how to
follow it. `--wait` follows the task until it is done, failed or paused (polling at 1 s growing to 5 s; progress
lines on the standard error), prints the final task and exits 0, 10 or 11. `--wait-timeout` (default 30 minutes,
must be longer than zero; use `24h` for a long wait) limits the wait; it never cancels the task. Ctrl-C ends the wait (exit 12), not the task. `task wait ID` does the
same for a task that was started earlier; `task cancel ID` asks it to stop.

`--retry N` repeats a call up to N times when the server answers 503 or 429 **with** `Retry-After` (a map group
that is failing over, a leader that cannot be reached), waiting as long as the header says (at most 5 minutes
each). Other answers are never repeated, and a chunk of an upload is not repeated this way (the upload has its own
rule below). A transfer that moves no byte for `--stall-timeout` (default 1 minute) is ended; an upload or a download
then continues from where it was when you run the command again.

Ctrl-C (or SIGTERM) ends a wait, a transfer or a question at a prompt, puts the terminal back as it was and exits with
12; a second Ctrl-C ends the process at once.

Commands that destroy data (`database drop`, `server remove`, `table undistribute`, `failover abandon`, `grant revoke`,
`table partition drop`, `ledger signing-key create`, `retire`, `revoke`, `ledger anchor-target delete`, `server certificates revoke`,
`ca-escrow set`, `rotate`, ...) ask `[y/N]` on a terminal and refuse without one; `--yes` answers for you.
Nine commands that asked nothing before release 0.5.2 (`backup expire`, `schema undistribute`, `export delete`, `upload delete`,
`upgrade upload delete`, `server failover`, `server drain`, `failover restore-primaries`, `upgrade state restore-primaries`) and
`api call` for an operation that may change the cluster (not a GET, not a dry run) ask on a terminal too and, without a terminal
and without `--yes`, refuse like the others (releases 0.5.2 to 0.5.6 only printed a warning and ran).
`--dry-run` asks nothing; `task cancel` and `atomic-visibility kill` never ask.

## Commands

`kingres-cli help` lists the groups, `kingres-cli help GROUP` the commands of a group, `kingres-cli help COMMAND` the
arguments and flags of one. A table is written `DATABASE/SCHEMA.TABLE`, a schema `DATABASE/SCHEMA`.

| Group | Commands |
|---|---|
| session | `login`, `logout`, `whoami`, `version` |
| AI agents | `mcp serve` (the MCP server for AI agents, on the standard input and output, as the signed-in role), `mcp operations` (what a policy offers, without a server), `mcp config` (the entry of an MCP client); see [docs/guide/mcp.md](../../../docs/guide/mcp.md) |
| cluster | `cluster status`, `cluster summary`, `cluster topology`, `cluster settings`, `settings trusted-owners list`, `add`, `remove`, `health live`, `health ready`, `node state` |
| servers | `server list`, `show`, `add`, `update`, `drain-preview`, `drain`, `remove`, `failover` (graceful is the switchover), `packages`, `server-group list`, `create`, `delete` |
| databases | `database list`, `show`, `create` (`--lc-collate` and `--lc-ctype` choose the locale, default C), `create-options` (the locales the cluster offers), `drop` (refused with 409 `mirror_targets_database`, the mirrors named, while a change-data-capture mirror targets the database: `cdc mirror stop` and `cdc mirror delete` it first), `export`, `import`, `validate-archive`; adoption of a database that SQL made (issue 59): `database unmanaged`, `adopt-check` (exit status 7 when the database cannot be adopted) and `adopt` (`--confirm` the name again, `--ack CODE` for each warning, `--ledger-mode optIn`, `--durability`, `--owner`) |
| schemas, tables | `schema list`, `show`, `distribute`, `undistribute`, `move`; `table list`, `show`, `related`, `partitions`, `distribute`, `reference`, `undistribute`, `alter`, `export`, `import` |
| rebalance, buckets | `rebalance status`, `plan`, `start`, `stop`, `reports`, `report`; `bucket list`, `distribution`, `split-preview`, `split`; `colocation list` |
| standbys, failover | `cluster topology`, `failover status`, `reports`, `report`, `restore-primaries`, `abandon`, `reset-counter` |
| tasks | `task list`, `show`, `wait`, `cancel` |
| alerts, audit | `alert list`, `ack`; `audit list` |
| configuration | `config summary`, `params`, `param`, `changes`, `servers`, `time`, `time-zones`, `preview`, `apply`, `revert`, `restart`, `ready` |
| ledger | `ledger status`, `overview`, `digests`, `digest`, `checkpoints`, `blocks`, `verify`, `verifications`, `verification show`, `proof`, `anchors`, `anchor-now`, `anchor-retry`, `anchor-targets`, `anchor-target-test`, `client-keys`, `settings`, `signing`, `trust-file` (`--with-witness-policy` adds the witness policy member, `--with-notary-policy` the notary policy member), `publication`, `check-reports`, `check-report`, `audit`, `audit-set`, `audit-now`, `audit-ack`, `witness list`, `witness add`, `witness update`, `witness remove`, `witness settings`, `witness policy`, `notary status`, `notary on`, `notary off`, `epoch show`, `epoch start`, `epoch resend`, `epoch abandon` (the witnesses and the epoch of the aggregate log: a witness key is the public verifier key, given as text, `@file` or `@-`; `epoch start` and `epoch abandon` take the database name as their confirmation and ask first, or need `--yes`) |
| clone and snapshots (phase 23; off until `settings clone-snapshot set` turns a part on) | `database clone plan`, `clone`, `reopen`; `database snapshot create`, `list`, `show`, `update`, `delete`, `clone`, `go-back plan`, `go-back`, `orphans`; `table snapshot plan`, `create`, `list`, `show`, `update`, `delete`, `go-back plan`, `go-back`; `settings clone-snapshot show`, `set` (see the operator guide, section 19) |
| atomic visibility (phase 8, off by default) | `atomic-visibility status DATABASE`, `set DATABASE --mode off|record|observe|enforce`, `kill`, `unkill` (the kill switch is cluster-wide); see the operator guide, section 20 |
| stored secrets (the credential store, 0.4.0) | `secret list`, `show`, `rekey`, `confirm-rotated`, `discard`; `ldap-secret list`, `show`, `set`, `activate`, `confirm-changed`, `delete` (a secret value is read from a file or the standard input, never from an argument; see [credential-store.md](../../../docs/guide/credential-store.md)) |
| change data capture (phase 25, off until `cdc enable`) | `cdc settings`, `enable`, `disable`, `set`; `cdc source list`, `show`, `create`, `update`, `delete`, `test` (a password is read from `--password-file`, keys and certificates from files, never from an argument); `cdc mirror list`, `show`, `create`, `update`, `delete`, `preflight`, `start`, `pause`, `resume`, `stop`, `stop-all`, `resnapshot`, `repair-guard`, `resume-after-restore`, `release`, `settings get`, `settings set`; `cdc table list`, `retry`, `exclude`, `apply-truncate`; `cdc events`, `servers`, `driver confirm`; `cdc cutover plan`, `run`, `cancel`, `show`; `cdc finish` (the commands that end or change a mirror ask for a confirmation, or `--yes`, and send the text the server requires) |
| live transfer (phase 24) | `live-transfer settings`, `enable`, `disable`, `set`; `live-transfer connection list`, `show`, `create`, `update`, `delete`, `test`; `live-transfer list`, `show`, `start`, `abandon`, `rotate-secret`, `set-sequences`; incoming: `live-transfer preview-incoming`, `start-incoming`, `report`, `cutover`, `pause`, `resume` |
| transfers | `table export`, `table import`, `database export`, `database import`, `database validate-archive`, `export list`, `show`, `download`, `delete`, `upload show`, `upload delete` |
| roles | `role list`, `show`, `create`, `delete`, `set-cluster-roles`, `set-members`, `grant list`, `cluster-roles`, `network show`, `network set` |
| this server | `instance list`, `show`, `start`, `stop`, `restart` (the server the CLI talks to) |
| SQL | `query` (runs as the signed-in role) |
| API description | `openapi [--format yaml|json] [--out FILE] [--check]` (the OpenAPI document of the server; `--check` compares its revision with the one this program was built against) |
| Warm-up (phase 20, off until an administrator switches it on) | `warmup show`, `settings`, `settings-set` (the only way to switch the feature or a part on), `pause-all`, `server-set`, `report`, `report-refresh`, `databases`, `database-set`, `tables`, `policy show`, `set`, `delete`, `preview`, `adopt`, `run`, `runs`, `run-show`, `run-pause`, `run-resume`, `advice`, `memory-calculate`, `advice-apply`, `memory-revert`, `autoprewarm`, `autoprewarm-stop`, `hosts`, `hosts-refresh`; `server wal-directory`, `server wal-move`; and for the server the command is sent to (`--url`): `this-server settings` and `this-server memory-set` (the memory quota and profile, staged for every instance and checked by the memory calculator). An operation whose part is off answers 409 `warmup_disabled`; one that is not built in this version answers 422 `unsupported_operation` |
| upgrade (phase 19, contract 0.39.0; the image run of 0.48.0, adds the variant and the awaited server to `upgrade status` and the refusal of `upgrade start` on a cluster that runs from the container image) | `upgrade status`, `check`, `settings show`, `settings set`, `release list`, `release fetch`, `preflight`, `start`, `show`, `pause`, `resume`, `cancel`, `state clear`, `state restore-primaries`, `key list`, `key add`, `key retire`, `upload add` (the chunked upload of the files of a release to the manager leader), `upload show`, `upload delete` (the local commands of the helper, run by root, are not part of this tool) |
| extensions (phase 15) | `extension catalog`, `extension show` (with the description and the conflicts with other extensions), `extension packages`; `database extension list`, `install`, `update`, `remove`, `plan-switch`; `database extension-catalogue`, `database feature-set`; `preload show`, `servers`, `plan`, `check`, `set` |
| backup and restore (phase 22) | `backup enable`, `disable`, `status [--local]`, `settings show`, `settings set`; `backup key generate` (the key pair of a public-key repository, made on this machine; nothing is sent); `backup repository list`, `show`, `create`, `create-s3`, `credentials`, `check-key`, `probe`; `backup retention show`, `set`; `backup server-settings show`, `set`; `backup archive status`, `archive abandon --local`, `summaries off --local`, `restore rollback-local`, `restore resume-local`; `backup lineage list`, `backup list`, `show`, `run`, `expire`, `verify`; `backup run list`, `run show`; `backup schedule list`, `show`, `create`, `update`, `delete`; `backup restore-point list`, `show`, `create`; `backup catalog rebuild`; `backup restore plan`, `table`, `database`, `instance`, `cluster`, `resume`, `rollback`, `takeover`, `cleanup`, `list`, `show` |
| grants | `grant create`, `grant revoke` (asks first), `grant apply-template` (`readOnly`, `readWrite` or `owner`): on every shard group, as the GrantRequest of the contract (`--grantee`, `--level database|schema|table`, `--database`, `--schema`, `--table`, `--privileges select,insert`) |
| migration assessment (0.6.0) | `distribution assess DB --tables JSON|@file [--statements JSON|@file] [--default-schema S]`: one read-only report for a set of proposed distribution keys and planned statements (blockers by table and object, options with what they weaken, a verdict for each statement); exit status 7 unless the verdict is `ready` (`needsChanges`, or `needsReview` when something was left undecided); `--json` prints the report with `reportVersion` 1 |
| table administration | `table partition create` (`--bound` is the text after FOR VALUES, or `DEFAULT`), `partition attach` (`--from-schema`, `--from-table`), `partition detach`, `partition drop` (both ask first), `partition storage`; `table storage` (`heap` or `columnar`, `--dry-run` shows the preview); `table preview-change`; `table partition-policy show`, `set` (replaces the whole policy: a member left out goes back to its default; durations in ISO 8601: `--partition-every P1M --create-ahead P3M --retention P2Y`), `remove`, `plan`, `run`, `runs`, `run-show`; `table ledger enable` (asks first: a table cannot leave the ledger); `table ledger repair-restored` (a table of a database restored from a dump: drops its orphaned ledger triggers, keeps or drops the restored history table with `--history rename|drop`, and puts it under a new chain; asks first); `table signature-policy` (requires a client signature on every new row; asks first, it cannot be turned off) |
| database settings | `database update DB --data JSON` (the DatabaseUpdateRequest; only the members given change), `database approximate-aggregates show`, `set` |
| ledger administration | `ledger signing-key create`, `retire`, `revoke` (the fingerprint is sent again as the confirmation); `ledger client-key register`, `revoke`; `ledger anchor-target show`, `create`, `update`, `delete` (`--target-config` is the JSON of the kind; credentials come only from `--credentials-file`, never from the command line); `ledger bundle create [--include-anchors]` (the evidence of anchors is added only with the flag; the bundle itself is downloaded with `api call getLedgerBundle --out FILE`); `ledger aggregate`; `ledger settings-set`; `ledger upgrade-extension`; `ledger acknowledge-divergence DB SHARD-GROUP --kind restore|failoverLoss|other` (the database name is sent as the confirmation) |
| certificates | `server certificates renew`, `server certificates revoke` (asks first); `ca-escrow show`, `set` (`--enabled` or `--enabled=false`), `rotate` |
| any operation | `api list`, `api call OPERATION` |

Examples:

```
kingres-cli server drain-preview 10.0.0.3
kingres-cli server drain 10.0.0.3 --remove-when-done --wait --wait-timeout 2h --yes
kingres-cli server failover 10.0.0.2 --mode graceful --dry-run
kingres-cli config apply --set cluster:max_connections=300 --set server@10.0.0.2:work_mem=64MB --wait
kingres-cli failover recovery 41                                # service, redundancy and client observations of a failover, apart
kingres-cli replication redundancy --open true                 # groups that have fewer standbys streaming than requested
kingres-cli recovery observe --subject restore --id 3 --kind dataCheck --result pass --observed-at 2026-12-22T11:30:00Z --name reconcile   # after the restore finished; a read or write needs --result and, for a failover, --group
kingres-cli backup restore drill 3                             # untested, completed but unchecked, passed or failed
kingres-cli config ready --task 41 --wait --wait-timeout 5m   # exit 0 only when every server runs the change
kingres-cli table export sales/public.orders --out orders.csv
kingres-cli table import sales/public.orders2 --file orders.csv --header skip --wait
kingres-cli database export sales --out sales.kdb && kingres-cli database validate-archive --file sales.kdb --wait
kingres-cli database extension plan-switch sales pg_trgm --state on
kingres-cli database extension install sales pg_trgm --wait
kingres-cli preload plan --libraries auto_explain
kingres-cli upgrade preflight 0.3.0
kingres-cli upgrade start 0.3.0 --confirm 0.3.0 --confirm-backup --wait
kingres-cli ledger proof sales --schema public --table acc --key id=1 --out proof.json   # --out refuses a file that already exists
kingres-cli openapi --out openapi.yaml && kingres-cli openapi --check
kingres-cli --json task list --state failed | jq '.items[].id'
```

`config apply` and `config preview` take changes as `LEVEL[@SCOPE]:NAME=VALUE`; levels are `cluster`, `serverGroup`,
`server` and `database`.

**Is a change effective everywhere? (`config ready`, issue 117).** The task of `config apply` can end while a server is still behind or down, so a script that routes work through any entry node asks `config ready (--task ID | --change ID | --revision N) [--servers a,b] [--database DB]`. It reads every server now and answers `ready`, `notReady` (a server is expected to catch up), `blocked` (a server needs an action: a failed apply, a narrower value that wins, a restart), `unknown` (a server did not answer or lacks the data) or `superseded` (a later change touched the same value; the answer names it). With `--wait` it asks again until the result is `ready`, cannot become ready by waiting (exit 13) or `--wait-timeout` runs out (exit 11, with the outstanding servers listed). It checks connections made now; the answer also says whether sessions that are open already follow (`followReload`) or must be renewed (`newConnectionsOnly`), and what it does not read (sessions that ran `SET`, role level settings, poolers). A server that did not answer is never counted as ready.

**Trusted table owners.** `settings trusted-owners list` shows the roles whose tables the analytics operations (conversion between heap and columnar, partition policies and their runs) may touch, whether each still exists, can log in and is still the role that was listed, and who can become it. `add ROLE...` asks you to type each role name (`--yes` is not accepted; a script repeats the names with `--confirm a,b`; `--allow-group-role` confirms a role that cannot log in) and `remove ROLE...` asks a plain confirmation. A listed role is as good as the rights of the service role, a superuser: list only a role that you would give superuser access to. The global setting `analytics.allowNonSuperuserOwners` is deprecated and trusts every role; `cluster settings` shows both. The other members of `updateClusterSettings` are reached with `api call`.

**Transfers.** `table export --out FILE` starts the export, waits for it, downloads the file and compares its
SHA-256 with the one the server recorded. The whole download happens in `FILE.part`; the name `FILE` appears only
after the size and the SHA-256 were checked, and never replaces a file that is there already. A download that
breaks is continued by running the command again (the partial file is extended with a range request, whose answer
must start where the file ends and name the size of the export; `export download ID --out FILE`). An export whose
record has no SHA-256 cannot be verified: it is refused unless you say `--allow-unverified`, which checks the size
only and says so. With `--out -` the file goes to the standard output while it is hashed; a short body or a wrong
hash is a non-zero exit, but the bytes already written cannot be taken back, so a script must not use the output
of a failed command. An upload (`table
import`, `database import`, `database validate-archive`) hashes the file, sends it in chunks of 64 MiB (a multiple of
65536 bytes, at most the `chunkBytesMax` of the server) without holding the file in memory, sends a chunk that broke
again from the offset the server reports (up to three times in a row without progress; an answer whose offset does
not move forward counts as a failure), and can be continued with `--resume-upload ID`.
The cluster setting `dataTransfer.enabled` must be on.

**Backup and restore.** The commands of the group `backup` are described in the operator guide, section 7a. A secret is never an argument: `backup repository credentials` reads the secret key of a bucket from `--secret-key-file` (`-` is the standard input) or `KINGRES_S3_SECRET_ACCESS_KEY`, and `backup repository check-key` reads the key of the recovery sheet from `--key-file` or `KINGRES_BACKUP_KEY`, or asks on a terminal. A restore starts from `backup restore plan`, whose digest the start command takes with the typed words (`--confirm-word restore`, and the group, or the cluster and the restore point) and the acknowledgements; `restore rollback`, `takeover` and `cleanup` ask to confirm (`--yes` skips the question). `backup archive abandon --local`, `backup summaries off --local`, `backup restore rollback-local` and `backup restore resume-local` run on the server as the service user and need no sign-in. The first three need no system database (`rollback-local` also needs kingresd stopped on that server); `resume-local` runs on the server of the map group's primary, beside a running kingresd. The commands that start a task take `--wait`.

**Every other operation.** `kingres-cli api list [FILTER]` lists all operations of the contract this binary was
built from, with the command that calls each. `kingres-cli api call OPERATION --path NAME=VALUE --query NAME=VALUE
--data JSON|@file [--header NAME=VALUE] [--secret-header NAME=FILE] [--out FILE]` calls any of them (method, path and
allowed query parameters come from the contract; `--wait` follows a task). An operation that changes the cluster
asks first, as the commands do (`--yes` in a script); the rule is the one of the MCP server: every change but the few
that only check, preview, pause or add a copy. The first-run setup operations are done
this way: `kingres-cli api call initCluster --data @init.json --secret-header X-Setup-Token=token.txt` (the setup token is read
from a file or `-`; the sign-in token is never sent to an operation that does not take it). Text in an answer that
is not JSON is printed without control characters; `--out FILE` saves the bytes as they are. Do not write a secret
into `--data` on the command line: use `@file` or `@-`, which reads the standard input.

## Keeping the CLI in step with the REST API

The rule of the project: **every change of the REST API goes through the contract and also gets its command in the
CLI.** The tests make a forgotten step fail.

When you add, rename or change an operation in `kingres/api/openapi.yaml`:

1. Bump the contract version and run `go generate ./internal/contract` (the table of operations).
2. Run `go test ./internal/cli`. `TestEveryOperationIsCoveredOrListed` fails for each new operation until it is
   handled in step 3.
3. Add the command in `internal/cli/commands.go`: a `Spec` with the operation id, the positional arguments (path
   parameters; `ArgDatabase`, `ArgSchema`, `ArgTable` for the common forms), the flags (`Query` fills a query
   parameter, `Body` a member of the request, with a dotted path for nested members), the columns of the table
   (`Cols`) and `Async`/`Confirm`/`Paged`/`Secret` as needed. A secret member (a password, a token) is a `Secret`:
   read from a file, from an environment variable or from a prompt, never from a flag. Code that does more than
   one call goes in `commands_*.go` or `transfer.go`, with `Ops` naming every operation it calls.
   If the operation deliberately has no command, add it to `notCovered` in `internal/cli/coverage.go` with one of
   the reasons (or a new one); `kingres-cli api call` still reaches it.
4. `TestSpecsMatchTheContract` checks every `Spec` against the contract: that the arguments fill exactly the path
   parameters of the operation, that the query parameters, the request members and the table columns exist in the
   schemas. A renamed member, a removed query parameter or a column that no longer exists fails there.
5. Add the case to `TestBodiesAndQueries` (the request the command makes) and, for a new table or a new way of
   showing an answer, a golden file (`go test ./internal/cli -run TestGoldenOutputs -update`, then read the diff).
6. For a change of behaviour that an operator sees (a new task kind, a new refusal), the operator guide and the
   CHANGELOG say it as for any change; the CLI shows the problem `code` and the `detail` of the server as they are.
7. Check the new or changed flag appears in `kingres-cli help COMMAND`, and that a secret never does.

A change of the **shape of an answer** (a renamed member shown in a table) is a change of the contract and shows up
in step 4. A change of an **exit code** is a change of the interface: it needs a new value, never a reused one.

## Tests

`go test ./internal/cli` runs against a fake server (`httptest`): every command makes the request of its operation,
bodies and queries of the flags, golden files of the tables and JSON (`internal/cli/testdata/golden`), problem
answers and exit codes, retries, `--wait` (done, failed, paused, timeout, interrupt), login and the config file
(mode 0600, no password, a token is never sent to another server), TLS trust with a CA file and a server name,
uploads in chunks with a break, downloads that continue and checksum errors. The integration test
`internal/clustertest/cli_test.go` (`TestCLIEndToEnd`) runs the main commands against a real cluster of three
servers over HTTPS, through a follower.
