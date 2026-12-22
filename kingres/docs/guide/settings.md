<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Settings of `kingresd`

Every setting of the server can be given three ways, and a narrower one wins: a flag (`kingresd -listen 127.0.0.1:8091`), an environment variable (`KINGRES_LISTEN`, in `/etc/kingres/kingresd.env` for the packages, `-e` or `environment:` for the image), or a key of the JSON config file (`-config /etc/kingres/kingresd.json`, or `KINGRES_CONFIG`; the key is the flag name without the dash). `kingresd -h` prints the same list with the same texts. The defaults below are the built-in ones; the packages and the image set a few of their own, as noted. The tables are checked against the program by a test (`internal/config`, `TestEverySettingIsDocumented`), so a setting that is added without a line here fails the build.

Settings marked "file only" are read from the config file; an environment variable of that name is an error. Secrets (`pg-dsn`, `metrics-token`) belong in the environment file, not in `kingresd.json`.

The settings of the settings page of the console (PostgreSQL parameters) are not these; see [the operator guide](operator-guide.md), section 9.

Other variables that an operator may meet:

| Variable | Read by | Meaning |
|---|---|---|
| `KINGRES_CONFIG` | `kingresd`, `kingres-cli` | path of the JSON config file (`kingresd -config`); for `kingres-cli` the path of its own config file |
| `KINGRES_CDC_SOCKET` | `kingresd` | socket of the change-data-capture runner of the optional package `kingres-cdc` (default `/run/kingres-cdc/runner.sock`) |
| `KINGRES_LEDGER_MISSING_FOR` | `kingresd` | how long every group must say that a database does not exist before the publication of its ledger chains ends (a duration such as `90s`; default 30 minutes; no flag) |
| `KINGRES_URL`, `KINGRES_CA_FILE`, `KINGRES_TOKEN`, `KINGRES_PASSWORD`, `KINGRES_PROFILE`, `KINGRES_SERVER_NAME`, `KINGRES_ROLE_PASSWORD`, `KINGRES_CDC_PASSWORD` and others | `kingres-cli` | the command line client; each is described by `kingres-cli <command> --help` and in the [client reference](../../control-plane/cmd/kingres-cli/README.md) |

Variables whose names contain `TEST`, `CRASH`, `CHAOS`, `FIXTURE`, `BENCH`, `SEAL`, `REKEY`, `FAULT` and similar are hooks of the test suites and are not settings; the server does not need them and they are not supported.

| Flag | Environment variable | Where | Default | Meaning |
|---|---|---|---|---|
| `-listen` | `KINGRES_LISTEN` | flag, env, file | 127.0.0.1:8091 | listen address (host:port) of the REST API and panel |
| `-pg-dsn` | `KINGRES_PG_DSN` | flag, env, file | `host=127.0.0.1 port=5432 dbname=postgres` | PostgreSQL connection string of the local map-group instance (may contain a password) |
| `-data-dir` | `KINGRES_DATA_DIR` | flag, env, file | `kingresd-data` (the packages and the image set `/var/lib/kingres`) | directory for node state, setup token and audit log |
| `-audit-file` | `KINGRES_AUDIT_FILE` | flag, env, file | `<data-dir>/audit.jsonl` | audit log file (default `<data-dir>/audit.jsonl) |
| `-log-level` | `KINGRES_LOG_LEVEL` | flag, env, file | info | log level: debug, info, warn or error |
| `-log-format` | `KINGRES_LOG_FORMAT` | flag, env, file | text (the image sets `json`) | log format: text or json |
| `-session-ttl` | `KINGRES_SESSION_TTL` | flag, env, file | 8h0m0s | absolute lifetime of sessions and tokens |
| `-max-sessions` | `KINGRES_MAX_SESSIONS` | flag, env, file | 10000 | maximum number of live sessions |
| `-read-header-timeout` | `KINGRES_READ_HEADER_TIMEOUT` | flag, env, file | 10s | HTTP read header timeout |
| `-read-timeout` | `KINGRES_READ_TIMEOUT` | flag, env, file | 30s | HTTP read timeout |
| `-write-timeout` | `KINGRES_WRITE_TIMEOUT` | flag, env, file | 1m0s | HTTP write timeout |
| `-idle-timeout` | `KINGRES_IDLE_TIMEOUT` | flag, env, file | 2m0s | HTTP idle timeout |
| `-request-timeout` | `KINGRES_REQUEST_TIMEOUT` | flag, env, file | 30s | processing timeout of one API request |
| `-shutdown-timeout` | `KINGRES_SHUTDOWN_TIMEOUT` | flag, env, file | 15s | graceful shutdown timeout |
| `-max-body-bytes` | `KINGRES_MAX_BODY_BYTES` | flag, env, file | 1048576 | maximum request body size in bytes |
| `-login-rate-limit` | `KINGRES_LOGIN_RATE_LIMIT` | flag, env, file | 10 | login attempts per client address and user name per window |
| `-login-rate-window` | `KINGRES_LOGIN_RATE_WINDOW` | flag, env, file | 1m0s | window of the login rate limit |
| `-tls-cert-file` | `KINGRES_TLS_CERT_FILE` | flag, env, file | empty | TLS certificate file (enables HTTPS with tls-key-file) |
| `-tls-key-file` | `KINGRES_TLS_KEY_FILE` | flag, env, file | empty | TLS private key file |
| `-pg-bin-dir` | `KINGRES_PG_BIN_DIR` | flag, env, file | empty | directory with the PostgreSQL binaries; enables managing the local instance |
| `-ledger-keys-dir` | `KINGRES_LEDGER_KEYS_DIR` | flag, env, file | empty | directory of the private signing keys of the ledger (default `<data-dir>/ledger/keys); it may be on another volume, and is to be backed up off the cluster |
| `-ledger-key-passphrase-file` | `KINGRES_LEDGER_KEY_PASSPHRASE_FILE` | flag, env, file | empty | file (mode 0600) with the passphrase that seals the signing key files of the ledger; without it the key files are in clear text |
| `-secrets-key-file` | `KINGRES_SECRETS_KEY_FILE` | file; env with orchestrator kubernetes | empty | config file only (the environment variable too, with orchestrator kubernetes only: the chart and the operator mount a Secret and name it that way): file that holds the root key of the secrets store of this server (the setting secrets.keyFile; a systemd credential, a mounted Secret, a file on another volume; mode 0600 owned by the service user, or a root file of mode 0640 in its group). Default: `<data-dir>/secrets/store.key, made by the server. A named file is never made |
| `-ledger-publication-listen` | `KINGRES_LEDGER_PUBLICATION_LISTEN` | flag, env, file | empty | address (host:port) of the listener that serves the published ledger (tiles, checkpoints; public, no authentication); empty: no listener |
| `-ledger-publication-tls-cert` | `KINGRES_LEDGER_PUBLICATION_TLS_CERT` | flag, env, file | empty | TLS certificate file of the publication listener (with ledger-publication-tls-key) |
| `-ledger-publication-tls-key` | `KINGRES_LEDGER_PUBLICATION_TLS_KEY` | flag, env, file | empty | TLS private key file of the publication listener |
| `-ledger-notary-api` | `KINGRES_LEDGER_NOTARY_API` | flag, env, file | empty | address (http://host:port) of the local API of the notary node (kingres-notary) that the manager leader submits the aggregate checkpoints to; http only for a loopback address (it has no authentication), https for another host; empty: no notary on this server |
| `-ledger-notary-binary` | `KINGRES_LEDGER_NOTARY_BINARY` | flag, env, file | empty | path of kingres-notary: with ledger-notary-home and ledger-notary-api, kingresd starts it, restarts it when it exits and stops it with itself |
| `-ledger-notary-home` | `KINGRES_LEDGER_NOTARY_HOME` | flag, env, file | empty | home directory of the notary node (its keys, configuration and data; mode 0700; never part of a backup of the signing state) |
| `-ledger-notary-no-trust-point` | `KINGRES_LEDGER_NOTARY_NO_TRUST_POINT` | file only | empty | config file only: true starts the supervised notary with -no-trust-point (the genesis document is the only anchor, for a validator that starts from the genesis; default false) |
| `-transfer-dir` | `KINGRES_TRANSFER_DIR` | flag, env, file | empty | directory of the staged files of the data transfer (default `<data-dir>/transfer; put it on a volume with room, not on the one of the database); kingresd refuses a directory that is not empty and not its own, or that is or holds a data directory |
| `-transfer-key-file` | `KINGRES_TRANSFER_KEY_FILE` | flag, env, file | empty | file (mode 0600) with the master key that encrypts the staged files of the data transfer (default `<data-dir>/transfer.key; created at first use; part of file-level backups of the data directory) |
| `-transfer-max-duration` | `KINGRES_TRANSFER_MAX_DURATION` | flag, env, file | 24h0m0s | longest time of one data transfer task (default 24h); a COPY carries the time left as its statement_timeout |
| `-max-atomic-bytes` | `KINGRES_MAX_ATOMIC_BYTES` | flag, env, file | 2147483648 | largest decompressed CSV file that a table import accepts, in bytes (default 2 GiB); the import is one transaction, a larger file is split by the user |
| `-max-import-bytes` | `KINGRES_MAX_IMPORT_BYTES` | flag, env, file | 107374182400 | largest sum of the sizes of the entries of a database archive that an import accepts, in bytes (default 100 GiB) |
| `-pg-port` | `KINGRES_PG_PORT` | flag, env, file | 5432 | TCP port of the managed instance |
| `-pg-listen` | `KINGRES_PG_LISTEN` | flag, env, file | 127.0.0.1 (the image sets `0.0.0.0`) | listen_addresses of the managed instance |
| `-socket-dir` | `KINGRES_SOCKET_DIR` | flag, env, file | empty | base directory of the instances' unix sockets (default `<data-dir>/run; never /tmp) |
| `-allow-remote-setup` | `KINGRES_ALLOW_REMOTE_SETUP` | flag, env, file | empty | true lets the setup operations be called from non-local addresses while the node is uninitialized (default false) |
| `-orchestrator` | `KINGRES_ORCHESTRATOR` | flag, env, file | none | none (default) or kubernetes: whether a Kubernetes controller restarts and reschedules this server's pod; set by the Helm chart and the operator |
| `-peer-address-refresh` | `KINGRES_PEER_ADDRESS_REFRESH` | flag, env, file | empty | how often the addresses of the trusted peers are looked up again, 5s to 1h; 0 is the default of the deployment: 5s when orchestrator is kubernetes, off otherwise |
| `-trusted-proxies` | `KINGRES_TRUSTED_PROXIES` | flag, env, file | empty | networks (CIDR, comma-separated, at most 16) whose X-Forwarded-For is believed for the client address; only with orchestrator kubernetes, never 0.0.0.0/0 or ::/0 and no network wider than /8 (IPv4) or /32 (IPv6); empty: a forwarded header is never believed |
| `-extensions-allow-unlisted` | `KINGRES_EXTENSIONS_ALLOW_UNLISTED` | file only | empty | config file only: true accepts extensions that the registry does not list as unsupported (default false; a restart changes it; it never overrides a refused extension or a lock) |
| `-metrics-token` | `KINGRES_METRICS_TOKEN` | flag, env, file | empty | bearer token that may scrape /metrics (default none: a session token of a kingres_stats account is required). Refused tokens are counted per client address (an IPv6 address by its /64; behind a proxy, the proxy unless it is in `-trusted-proxies`) and the address gets 429 after ten in a minute; while an address is blocked, every request from it that carries a scrape token (the right one or a wrong one) waits the same fixed 2 seconds before its answer (the right token is served, a wrong one gets 429), so a guesser gets at most a few guesses per second per address and the timing shows nothing; at most 4 requests per address and 64 in all wait, the others get 429 at once. A shared address (a NAT, a proxy that is not listed) can therefore see an occasional 429 for a scraper while a guesser is busy. A valid session is served at once. The real protection of the token is its length: use a long random token of at least 32 characters (kingresd warns at start when it is shorter) |
| `-internal-listen` | `KINGRES_INTERNAL_LISTEN` | flag, env, file | empty | host:port of the mutual-TLS listener of the internal server-to-server API (empty: off) |
| `-server-host` | `KINGRES_SERVER_HOST` | flag, env, file | empty | host name this server registers in the cluster catalog (default: the machine's host name) |
| `-certificate-dns-names` | `KINGRES_CERTIFICATE_DNS_NAMES` | flag, env, file | empty | further DNS names (comma-separated, at most 8) that the PostgreSQL server certificates signed by this server carry besides the server id and localhost, for example the names of a Kubernetes client Service so that a client that verifies the server name (verify-full) works through it (default none) |
| `-certificate-lifetime` | `KINGRES_CERTIFICATE_LIFETIME` | flag, env, file | 8760h0m0s | validity of the server certificates this server's CA signs (default 8760h; at least 5s, shorter values are for tests) |
| `-certificate-renew-fraction` | `KINGRES_CERTIFICATE_RENEW_FRACTION` | flag, env, file | 0.3333 | renew the certificates of this server when less than this part of their lifetime is left (0 to 0.9, default 0.3333) |
| `-certificate-check-interval` | `KINGRES_CERTIFICATE_CHECK_INTERVAL` | flag, env, file | 1h0m0s | how often the certificate renewal job looks at the certificates of this server (default 1h) |
| `-certificate-retry-interval` | `KINGRES_CERTIFICATE_RETRY_INTERVAL` | flag, env, file | 1m0s | pause after a failed certificate renewal before it is tried again (default 1m) |
| `-monitor-interval` | `KINGRES_MONITOR_INTERVAL` | flag, env, file | 10s | how often the health checks and the metric sampler run (default 10s) |
| `-ledger-pending-max-age` | `KINGRES_LEDGER_PENDING_MAX_AGE` | flag, env, file | 5m0s | age of the oldest pending ledger transaction that raises the alert ledgerPendingTooOld (default 5m) |
| `-rebalance-retry-backoff` | `KINGRES_REBALANCE_RETRY_BACKOFF` | flag, env, file | 30s | wait before a failed bucket move is tried again, times the number of failures (default 30s) |
| `-version-check-interval` | `KINGRES_VERSION_CHECK_INTERVAL` | flag, env, file | 1m0s | how often the manager leader compares the versions of the servers (default 1m) |
| `-gather-timeout` | `KINGRES_GATHER_TIMEOUT` | flag, env, file | 3s | time one server gets to answer its part of a cluster-wide read of logs, alerts or metrics (default 3s) |
| `-partition-scheduler-interval` | `KINGRES_PARTITION_SCHEDULER_INTERVAL` | flag, env, file | 1m0s | how often the manager leader asks which time-partitioning policies are due (default 1m) |
| `-heartbeat-interval` | `KINGRES_HEARTBEAT_INTERVAL` | flag, env, file | 1s | how often this server sends a heartbeat to every other server (default 1s) |
| `-suspect-timeout` | `KINGRES_SUSPECT_TIMEOUT` | flag, env, file | 5s | silence after which a server is shown as suspect (default 5s) |
| `-failure-timeout` | `KINGRES_FAILURE_TIMEOUT` | flag, env, file | 10s | silence after which a server is shown as dead (default 10s) |
| `-leader-loss-bound` | `KINGRES_LEADER_LOSS_BOUND` | flag, env, file | 30s | how long a server that cannot reach the leader trusts its cached view for decisions that need the leader (default 30s) |
| `-lease-duration` | `KINGRES_LEASE_DURATION` | flag, env, file | 10s | validity of a group lease from the start of the renewal round (default 10s) |
| `-lease-renew` | `KINGRES_LEASE_RENEW` | flag, env, file | 2s | how often the holder of a group lease renews it (default 2s) |
| `-lease-margin` | `KINGRES_LEASE_MARGIN` | flag, env, file | 3s | safety margin of the lease protocol (default 3s) |
| `-standby-sync-grace` | `KINGRES_STANDBY_SYNC_GRACE` | flag, env, file | 30s | how long the last streaming standby may be unreachable before the group stops waiting for it (default 30s) |
| `-standby-replace-after` | `KINGRES_STANDBY_REPLACE_AFTER` | flag, env, file | 30m0s | how long an old primary that cannot be reached counts as a planned standby before a replacement is made on another server (default 30m) |
| `-slot-retention-warn-bytes` | `KINGRES_SLOT_RETENTION_WARN_BYTES` | flag, env, file | 1073741824 | WAL a standby's slot may retain before an alert is raised (default 1073741824) |
| `-standby-port-base` | `KINGRES_STANDBY_PORT_BASE` | flag, env, file | empty | first port tried for a new standby instance (default: pg-port plus 1000) |
| `-standby-port-end` | `KINGRES_STANDBY_PORT_END` | flag, env, file | empty | last port tried for a new standby instance (default: 499 ports from standby-port-base) |
| `-slot-retention-limit-bytes` | `KINGRES_SLOT_RETENTION_LIMIT_BYTES` | flag, env, file | 4294967296 | WAL a standby's slot may retain before it is dropped (default 4294967296) |
| `-admin-keys-max-age` | `KINGRES_ADMIN_KEYS_MAX_AGE` | flag, env, file | 72h0m0s | how old the cache of the administrators' keys may be before a declaration that a server is lost refuses it (default 72h; must be positive, there is no unbounded mode) |
| `-allow-no-watchdog` | `KINGRES_ALLOW_NO_WATCHDOG` | flag, env, file | empty | true lets kingresd start without the lease watchdog program kingres-watchdog (default false; for tests and development only: a hung kingresd then leaves a primary that lost its lease running) |
| `-client-listen` | `KINGRES_CLIENT_LISTEN` | flag, env, file | empty | host:port of the client entry point that forwards PostgreSQL connections to the group primary (empty: off) |
| `-client-standby-listen` | `KINGRES_CLIENT_STANDBY_LISTEN` | flag, env, file | empty | host:port of the entry point that forwards to a local standby for reads (empty: off) |
| `-client-max-connections` | `KINGRES_CLIENT_MAX_CONNECTIONS` | flag, env, file | 1000 | cap on the connections the client entry points forward at once (default 1000) |
| `-client-connect-timeout` | `KINGRES_CLIENT_CONNECT_TIMEOUT` | flag, env, file | 5s | time the client entry point gets to connect to the destination (default 5s) |
| `-client-idle-timeout` | `KINGRES_CLIENT_IDLE_TIMEOUT` | flag, env, file | 1h0m0s | a forwarded connection without traffic for this long is closed (default 1h) |
