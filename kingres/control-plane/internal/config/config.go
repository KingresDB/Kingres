// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package config parses the configuration of kingresd from, in increasing
// order of precedence: built-in defaults, an optional JSON config file,
// environment variables (KINGRES_*) and command-line flags.
//
// Every setting is declared once in the settings table, which drives the
// flag set, the environment lookup and the config file keys, so the three
// sources cannot drift apart.
package config

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// certDNSLabelRE is one label of a DNS name for certificate-dns-names: 1 to 63 letters, digits and hyphens, no hyphen at either end.
var certDNSLabelRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// validCertDNSName says that s is a DNS host name (labels as above, at most 253 characters in all) and not an IP address.
func validCertDNSName(s string) bool {
	if s == "" || len(s) > 253 || net.ParseIP(s) != nil {
		return false
	}
	for _, l := range strings.Split(s, ".") {
		if !certDNSLabelRE.MatchString(l) {
			return false
		}
	}
	return true
}

// Config is the complete runtime configuration of kingresd. It is parsed
// once in main and passed to constructors; nothing reads it globally.
type Config struct {
	// TestVersion is the version that a server of the cluster tests reports instead of its own (set by the flag -test-version, which only the build with the tag kingres_testhooks
	// knows: a release refuses it as an unknown flag).
	TestVersion string
	// ConfigFile is the path of the JSON file that the settings were read from, empty when there is none (not a setting: the upgrade reads its keys for the check of the release).
	ConfigFile string
	// Listen is the host:port the REST API and the panel listen on.
	Listen string
	// PostgresDSN is the connection string of the local map-group instance.
	// It may contain a password and must never be logged.
	PostgresDSN string
	// DataDir holds the node state, the setup token and the audit log.
	DataDir string
	// AuditFile is the path of the JSON-lines audit log; empty means
	// <DataDir>/audit.jsonl.
	AuditFile string
	// LogLevel is debug, info, warn or error.
	LogLevel string
	// LogFormat is text or json.
	LogFormat string
	// SessionTTL is the absolute lifetime of a session and of a token.
	SessionTTL time.Duration
	// MaxSessions bounds the number of live sessions.
	MaxSessions int
	// ReadHeaderTimeout bounds reading the request headers.
	ReadHeaderTimeout time.Duration
	// ReadTimeout bounds reading a whole request.
	ReadTimeout time.Duration
	// WriteTimeout bounds writing a response.
	WriteTimeout time.Duration
	// IdleTimeout bounds an idle keep-alive connection.
	IdleTimeout time.Duration
	// RequestTimeout bounds the processing time of one API request.
	RequestTimeout time.Duration
	// ShutdownTimeout bounds the graceful shutdown.
	ShutdownTimeout time.Duration
	// MaxBodyBytes is the largest accepted request body.
	MaxBodyBytes int64
	// LoginRateLimit is the number of login attempts per client address and
	// per user name in LoginRateWindow.
	LoginRateLimit int
	// LoginRateWindow is the window of LoginRateLimit.
	LoginRateWindow time.Duration
	// TLSCertFile and TLSKeyFile enable HTTPS when both are set.
	TLSCertFile string
	TLSKeyFile  string
	// PGBinDir is the directory with the PostgreSQL binaries; when set,
	// kingresd manages the local instance (initdb, pg_ctl).
	PGBinDir string
	// PGPort and PGListen are the port and listen_addresses of the managed
	// instance.
	PGPort   int
	PGListen string
	// SocketDir is the base directory of the instances' unix sockets;
	// empty means <DataDir>/run.
	SocketDir string
	// AllowRemoteSetup lets setup operations come from non-loopback
	// addresses while the node is uninitialized (default false: safe).
	AllowRemoteSetup bool
	// Orchestrator says whether a Kubernetes controller restarts and reschedules
	// this server's pod: "none" (default) or "kubernetes". It is set by the
	// chart and the operator of phase 21 and by nobody else. It changes nothing by
	// itself; the settings that depend on it (the refresh of peer addresses, the
	// trusted proxies of the console Ingress) are separate changes and are off
	// unless it says "kubernetes".
	Orchestrator string
	// PeerAddressRefresh is how often the addresses of the trusted peers are looked
	// up again (design K21-C3). 0 means the default of the deployment: 5 s when the
	// orchestrator is kubernetes, off otherwise. A value is 5 s to 1 h.
	PeerAddressRefresh time.Duration
	// TrustedProxies are the networks whose X-Forwarded-For is believed (K21-C10).
	// Only with orchestrator kubernetes; never 0.0.0.0/0 or ::/0 and no network wider than /8 (IPv4) or /32 (IPv6); at most 16.
	TrustedProxies []netip.Prefix
	// InternalListen is the address of the mutual-TLS listener of the internal
	// API; empty disables it.
	InternalListen string
	// MetricsToken is the optional scrape token of /metrics.
	MetricsToken string
	// StopInstances is not a setting: it is set by the -stop-instances mode.
	// ServerHost is the host name this server registers in the cluster
	// catalog; it is the server id. Empty means the machine's host name.
	ServerHost string
	// CertificateDNSNames are further DNS names that the PostgreSQL server certificate of every server carries besides its own name and localhost: on Kubernetes the names of the client Service,
	// so that sslmode=verify-full works through it. Only the server that holds the CA uses them (it signs); at most 8, each a host name.
	CertificateDNSNames []string
	// CertificateLifetime is the validity of the server certificates that the
	// CA of this server signs (it only matters on the server that holds the
	// CA). CertificateRenewFraction is the part of the lifetime that a
	// certificate must still have left when its server renews it;
	// CertificateCheckInterval is how often the renewal job looks, and
	// CertificateRetryInterval the pause after a failed renewal.
	CertificateLifetime      time.Duration
	CertificateRenewFraction float64
	CertificateCheckInterval time.Duration
	CertificateRetryInterval time.Duration
	// MonitorInterval is how often the health checks and the sampler run;
	// LedgerPendingMaxAge is the age of the oldest pending ledger transaction
	// that raises ledgerPendingTooOld; VersionCheckInterval how often the manager
	// leader compares the versions of the servers; GatherTimeout is the time one
	// server gets to answer the part it owes to a cluster-wide read.
	MonitorInterval      time.Duration
	LedgerPendingMaxAge  time.Duration
	VersionCheckInterval time.Duration
	// RebalanceRetryBackoff times the number of failures is how long a rebalance waits
	// before it tries a bucket move that failed again (default 30s).
	RebalanceRetryBackoff time.Duration
	GatherTimeout         time.Duration
	// PartitionSchedulerInterval is how often the manager leader asks which time-partitioning policies are due (default 1m).
	PartitionSchedulerInterval time.Duration
	// LedgerKeysDir is the directory of the private signing keys of the ledger (design ledger-phase7.md, 3.2.2); empty
	// means <DataDir>/ledger/keys. LedgerKeyPassphraseFile names the file with the passphrase that seals the key
	// files; empty keeps them in clear text, like ca.key. The passphrase is read from the file, never from the
	// environment or the command line.
	LedgerKeysDir string
	// SecretsKeyFile names the file that holds the root key of the secrets store of this server (the setting secrets.keyFile of the design, the key secrets-key-file of
	// the config file): a systemd credential, a Kubernetes Secret, a file on a volume of its own. Empty: the default file <data-dir>/secrets/store.key, made by the
	// server. A named file is never made by the server; if it is missing every secret is unreadable on this server. Config file only.
	SecretsKeyFile string
	// SecretsKeyFileOverridden is the value of secrets-key-file from the config file that the environment variable KINGRES_SECRETS_KEY_FILE replaced (orchestrator kubernetes); empty when nothing was replaced. kingresd says it at the start.
	SecretsKeyFileOverridden string
	LedgerKeyPassphraseFile  string
	// LedgerPublicationListen is the address of the HTTP listener that serves the publication of the ledger (design 4.5; empty: no listener).
	// With LedgerPublicationTLSCert and LedgerPublicationTLSKey it serves TLS; without them plain HTTP, and the console warns.
	LedgerPublicationListen  string
	LedgerPublicationTLSCert string
	LedgerPublicationTLSKey  string
	// The notary of the multi-node ledger (kingres-notary, design phase8-multinode-ledger.md 5.2 and 26). LedgerNotaryAPI is the address of the local API of the node that the
	// manager leader submits to; LedgerNotaryBinary and LedgerNotaryHome, with it, make kingresd run that node as a child process on this server; LedgerNotaryNoTrustPoint
	// adds -no-trust-point to its command (config file only).
	LedgerNotaryAPI          string
	LedgerNotaryBinary       string
	LedgerNotaryHome         string
	LedgerNotaryNoTrustPoint bool
	// TransferDir is the directory of the staged files of the data transfer (design data-export-import.md); empty means
	// <DataDir>/transfer. TransferKeyFile is the file with the master key that seals them; empty means <DataDir>/transfer.key
	// (never inside TransferDir). TransferMaxDuration bounds one transfer task (the statement_timeout of the COPY is the time
	// left of it). MaxAtomicBytes is the largest decompressed CSV that a table import accepts (the import is one transaction).
	TransferDir         string
	TransferKeyFile     string
	TransferMaxDuration time.Duration
	MaxAtomicBytes      int64
	// MaxImportBytes is the largest sum of the sizes of the entries of a database archive that an import accepts (design "Limits and timeouts", maxImportBytes).
	MaxImportBytes int64
	// HA are the settings of high availability (see ha.go).
	HA HAConfig
	// ExtensionsAllowUnlisted is the escape hatch of phase 15 (provisional): an extension that the registry does not list is accepted as unsupported. It is read
	// from the config file only (never from a flag or the environment), is off by default and needs a restart to change. It never overrides a refused entry or a
	// lock; every use is audited and the cluster status shows unsupported.
	ExtensionsAllowUnlisted bool
}

// setting describes one configuration key.
type setting struct {
	// key is the config file key and, with dashes, the flag name.
	key string
	// env is the environment variable name.
	env string
	// usage is the flag help text.
	usage string
	// secret hides the default and value in help and errors.
	secret bool
	// apply parses a string value into the config.
	apply func(c *Config, v string) error
	// fileOnly says that the key is read from the config file only: there is no flag and an environment variable is an error.
	fileOnly bool
	// envOnKubernetes lets a fileOnly key be given by its environment variable as well, but only with orchestrator kubernetes (the chart and the operator mount a Secret and name it
	// by environment; a deployment that is not on Kubernetes keeps the config file as the only place).
	envOnKubernetes bool
}

func str(dst func(*Config) *string) func(*Config, string) error {
	return func(c *Config, v string) error { *dst(c) = v; return nil }
}

func dur(dst func(*Config) *time.Duration) func(*Config, string) error {
	return func(c *Config, v string) error {
		d, err := time.ParseDuration(v)
		if err != nil {
			return fmt.Errorf("invalid duration %q: %w", v, err)
		}
		if d <= 0 {
			return fmt.Errorf("duration must be positive, got %q", v)
		}
		*dst(c) = d
		return nil
	}
}

func integer(dst func(*Config) *int64, minimum int64) func(*Config, string) error {
	return func(c *Config, v string) error {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid integer %q: %w", v, err)
		}
		if n < minimum {
			return fmt.Errorf("value %d is below the minimum %d", n, minimum)
		}
		*dst(c) = n
		return nil
	}
}

var settings = []setting{
	{key: "listen", env: "KINGRES_LISTEN", usage: "listen address (host:port) of the REST API and panel",
		apply: str(func(c *Config) *string { return &c.Listen })},
	{key: "pg-dsn", env: "KINGRES_PG_DSN", secret: true,
		usage: "PostgreSQL connection string of the local map-group instance (may contain a password)",
		apply: str(func(c *Config) *string { return &c.PostgresDSN })},
	{key: "data-dir", env: "KINGRES_DATA_DIR", usage: "directory for node state, setup token and audit log",
		apply: str(func(c *Config) *string { return &c.DataDir })},
	{key: "audit-file", env: "KINGRES_AUDIT_FILE", usage: "audit log file (default <data-dir>/audit.jsonl)",
		apply: str(func(c *Config) *string { return &c.AuditFile })},
	{key: "log-level", env: "KINGRES_LOG_LEVEL", usage: "log level: debug, info, warn or error",
		apply: str(func(c *Config) *string { return &c.LogLevel })},
	{key: "log-format", env: "KINGRES_LOG_FORMAT", usage: "log format: text or json",
		apply: str(func(c *Config) *string { return &c.LogFormat })},
	{key: "session-ttl", env: "KINGRES_SESSION_TTL", usage: "absolute lifetime of sessions and tokens",
		apply: dur(func(c *Config) *time.Duration { return &c.SessionTTL })},
	{key: "max-sessions", env: "KINGRES_MAX_SESSIONS", usage: "maximum number of live sessions",
		apply: func(c *Config, v string) error {
			n := int64(0)
			if err := integer(func(*Config) *int64 { return &n }, 1)(c, v); err != nil {
				return err
			}
			c.MaxSessions = int(n)
			return nil
		}},
	{key: "read-header-timeout", env: "KINGRES_READ_HEADER_TIMEOUT", usage: "HTTP read header timeout",
		apply: dur(func(c *Config) *time.Duration { return &c.ReadHeaderTimeout })},
	{key: "read-timeout", env: "KINGRES_READ_TIMEOUT", usage: "HTTP read timeout",
		apply: dur(func(c *Config) *time.Duration { return &c.ReadTimeout })},
	{key: "write-timeout", env: "KINGRES_WRITE_TIMEOUT", usage: "HTTP write timeout",
		apply: dur(func(c *Config) *time.Duration { return &c.WriteTimeout })},
	{key: "idle-timeout", env: "KINGRES_IDLE_TIMEOUT", usage: "HTTP idle timeout",
		apply: dur(func(c *Config) *time.Duration { return &c.IdleTimeout })},
	{key: "request-timeout", env: "KINGRES_REQUEST_TIMEOUT", usage: "processing timeout of one API request",
		apply: dur(func(c *Config) *time.Duration { return &c.RequestTimeout })},
	{key: "shutdown-timeout", env: "KINGRES_SHUTDOWN_TIMEOUT", usage: "graceful shutdown timeout",
		apply: dur(func(c *Config) *time.Duration { return &c.ShutdownTimeout })},
	{key: "max-body-bytes", env: "KINGRES_MAX_BODY_BYTES", usage: "maximum request body size in bytes",
		apply: integer(func(c *Config) *int64 { return &c.MaxBodyBytes }, 1)},
	{key: "login-rate-limit", env: "KINGRES_LOGIN_RATE_LIMIT", usage: "login attempts per client address, and failed attempts per user name, per window",
		apply: func(c *Config, v string) error {
			n := int64(0)
			if err := integer(func(*Config) *int64 { return &n }, 1)(c, v); err != nil {
				return err
			}
			c.LoginRateLimit = int(n)
			return nil
		}},
	{key: "login-rate-window", env: "KINGRES_LOGIN_RATE_WINDOW", usage: "window of the login rate limit",
		apply: dur(func(c *Config) *time.Duration { return &c.LoginRateWindow })},
	{key: "tls-cert-file", env: "KINGRES_TLS_CERT_FILE", usage: "TLS certificate file (enables HTTPS with tls-key-file)",
		apply: str(func(c *Config) *string { return &c.TLSCertFile })},
	{key: "tls-key-file", env: "KINGRES_TLS_KEY_FILE", usage: "TLS private key file",
		apply: str(func(c *Config) *string { return &c.TLSKeyFile })},
	{key: "pg-bin-dir", env: "KINGRES_PG_BIN_DIR", usage: "directory with the PostgreSQL binaries; enables managing the local instance",
		apply: str(func(c *Config) *string { return &c.PGBinDir })},
	{key: "ledger-keys-dir", env: "KINGRES_LEDGER_KEYS_DIR", usage: "directory of the private signing keys of the ledger (default <data-dir>/ledger/keys); it may be on another volume, and is to be backed up off the cluster",
		apply: str(func(c *Config) *string { return &c.LedgerKeysDir })},
	{key: "ledger-key-passphrase-file", env: "KINGRES_LEDGER_KEY_PASSPHRASE_FILE", usage: "file (mode 0600) with the passphrase that seals the signing key files of the ledger; without it the key files are in clear text",
		apply: str(func(c *Config) *string { return &c.LedgerKeyPassphraseFile })},
	{key: "secrets-key-file", env: "KINGRES_SECRETS_KEY_FILE", fileOnly: true, envOnKubernetes: true, usage: "config file only (the environment variable too, with orchestrator kubernetes only): file that holds the root key of the secrets store of this server (the setting secrets.keyFile; a systemd credential, a mounted Secret, a file on another volume; mode 0600 owned by the service user, or a root file of mode 0640 in its group). Default: <data-dir>/secrets/store.key, made by the server. A named file is never made",
		apply: str(func(c *Config) *string { return &c.SecretsKeyFile })},
	{key: "ledger-publication-listen", env: "KINGRES_LEDGER_PUBLICATION_LISTEN", usage: "address (host:port) of the listener that serves the published ledger (tiles, checkpoints; public, no authentication); empty: no listener",
		apply: str(func(c *Config) *string { return &c.LedgerPublicationListen })},
	{key: "ledger-publication-tls-cert", env: "KINGRES_LEDGER_PUBLICATION_TLS_CERT", usage: "TLS certificate file of the publication listener (with ledger-publication-tls-key)",
		apply: str(func(c *Config) *string { return &c.LedgerPublicationTLSCert })},
	{key: "ledger-publication-tls-key", env: "KINGRES_LEDGER_PUBLICATION_TLS_KEY", usage: "TLS private key file of the publication listener",
		apply: str(func(c *Config) *string { return &c.LedgerPublicationTLSKey })},
	{key: "ledger-notary-api", env: "KINGRES_LEDGER_NOTARY_API", usage: "address (http://host:port) of the local API of the notary node (kingres-notary) that the manager leader submits the aggregate checkpoints to; http only for a loopback address (it has no authentication), https for another host; empty: no notary on this server",
		apply: str(func(c *Config) *string { return &c.LedgerNotaryAPI })},
	{key: "ledger-notary-binary", env: "KINGRES_LEDGER_NOTARY_BINARY", usage: "path of kingres-notary: with ledger-notary-home and ledger-notary-api, kingresd starts it, restarts it when it exits and stops it with itself",
		apply: str(func(c *Config) *string { return &c.LedgerNotaryBinary })},
	{key: "ledger-notary-home", env: "KINGRES_LEDGER_NOTARY_HOME", usage: "home directory of the notary node (its keys, configuration and data; mode 0700; never part of a backup of the signing state)",
		apply: str(func(c *Config) *string { return &c.LedgerNotaryHome })},
	{key: "ledger-notary-no-trust-point", env: "KINGRES_LEDGER_NOTARY_NO_TRUST_POINT", fileOnly: true, usage: "config file only: true starts the supervised notary with -no-trust-point (the genesis document is the only anchor, for a validator that starts from the genesis; default false)",
		apply: func(c *Config, v string) error {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return fmt.Errorf("invalid boolean %q", v)
			}
			c.LedgerNotaryNoTrustPoint = b
			return nil
		}},
	{key: "transfer-dir", env: "KINGRES_TRANSFER_DIR", usage: "directory of the staged files of the data transfer (default <data-dir>/transfer; put it on a volume with room, not on the one of the database); kingresd refuses a directory that is not empty and not its own, or that is or holds a data directory",
		apply: str(func(c *Config) *string { return &c.TransferDir })},
	{key: "transfer-key-file", env: "KINGRES_TRANSFER_KEY_FILE", usage: "file (mode 0600) with the master key that encrypts the staged files of the data transfer (default <data-dir>/transfer.key; created at first use; part of file-level backups of the data directory)",
		apply: str(func(c *Config) *string { return &c.TransferKeyFile })},
	{key: "transfer-max-duration", env: "KINGRES_TRANSFER_MAX_DURATION", usage: "longest time of one data transfer task (default 24h); a COPY carries the time left as its statement_timeout",
		apply: dur(func(c *Config) *time.Duration { return &c.TransferMaxDuration })},
	{key: "max-atomic-bytes", env: "KINGRES_MAX_ATOMIC_BYTES", usage: "largest decompressed CSV file that a table import accepts, in bytes (default 2 GiB); the import is one transaction, a larger file is split by the user",
		apply: integer(func(c *Config) *int64 { return &c.MaxAtomicBytes }, 1)},
	{key: "max-import-bytes", env: "KINGRES_MAX_IMPORT_BYTES", usage: "largest sum of the sizes of the entries of a database archive that an import accepts, in bytes (default 100 GiB)",
		apply: integer(func(c *Config) *int64 { return &c.MaxImportBytes }, 1)},
	{key: "pg-port", env: "KINGRES_PG_PORT", usage: "TCP port of the managed instance",
		apply: func(c *Config, v string) error {
			n := int64(0)
			if err := integer(func(*Config) *int64 { return &n }, 1024)(c, v); err != nil {
				return err
			}
			if n > 65535 {
				return fmt.Errorf("port %d is above 65535", n)
			}
			c.PGPort = int(n)
			return nil
		}},
	{key: "pg-listen", env: "KINGRES_PG_LISTEN", usage: "listen_addresses of the managed instance",
		apply: str(func(c *Config) *string { return &c.PGListen })},
	{key: "socket-dir", env: "KINGRES_SOCKET_DIR", usage: "base directory of the instances' unix sockets (default <data-dir>/run; never /tmp)",
		apply: str(func(c *Config) *string { return &c.SocketDir })},
	{key: "allow-remote-setup", env: "KINGRES_ALLOW_REMOTE_SETUP", usage: "true lets the setup operations be called from non-local addresses while the node is uninitialized (default false)",
		apply: func(c *Config, v string) error {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return fmt.Errorf("invalid boolean %q", v)
			}
			c.AllowRemoteSetup = b
			return nil
		}},
	{key: "orchestrator", env: "KINGRES_ORCHESTRATOR", usage: "none (default) or kubernetes: whether a Kubernetes controller restarts and reschedules this server's pod; set by the Helm chart and the operator",
		apply: str(func(c *Config) *string { return &c.Orchestrator })},
	{key: "peer-address-refresh", env: "KINGRES_PEER_ADDRESS_REFRESH", usage: "how often the addresses of the trusted peers are looked up again, 5s to 1h; 0 is the default of the deployment: 5s when orchestrator is kubernetes, off otherwise",
		apply: func(c *Config, v string) error {
			d, err := time.ParseDuration(v)
			if err != nil {
				return fmt.Errorf("invalid duration %q: %w", v, err)
			}
			c.PeerAddressRefresh = d
			return nil
		}},
	{key: "trusted-proxies", env: "KINGRES_TRUSTED_PROXIES", usage: "networks (CIDR, comma-separated, at most 16) whose X-Forwarded-For is believed for the client address; only with orchestrator kubernetes, never 0.0.0.0/0 or ::/0 and no network wider than /8 (IPv4) or /32 (IPv6); empty: a forwarded header is never believed",
		apply: func(c *Config, v string) error {
			c.TrustedProxies = nil
			for _, f := range strings.Split(v, ",") {
				if f = strings.TrimSpace(f); f == "" {
					continue
				}
				p, err := netip.ParsePrefix(f)
				if err != nil {
					return fmt.Errorf("invalid network %q in trusted-proxies", f)
				}
				c.TrustedProxies = append(c.TrustedProxies, p.Masked())
			}
			return nil
		}},
	{key: "extensions-allow-unlisted", env: "KINGRES_EXTENSIONS_ALLOW_UNLISTED", fileOnly: true, usage: "config file only: true accepts extensions that the registry does not list as unsupported (default false; a restart changes it; it never overrides a refused extension or a lock)",
		apply: func(c *Config, v string) error {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return fmt.Errorf("invalid boolean %q", v)
			}
			c.ExtensionsAllowUnlisted = b
			return nil
		}},
	{key: "metrics-token", env: "KINGRES_METRICS_TOKEN", secret: true, usage: "bearer token that may scrape /metrics (default none: a session token of a kingres_stats account is required)",
		apply: str(func(c *Config) *string { return &c.MetricsToken })},
	{key: "internal-listen", env: "KINGRES_INTERNAL_LISTEN", usage: "host:port of the mutual-TLS listener of the internal server-to-server API (empty: off)",
		apply: str(func(c *Config) *string { return &c.InternalListen })},
	{key: "server-host", env: "KINGRES_SERVER_HOST", usage: "host name this server registers in the cluster catalog (default: the machine's host name)",
		apply: str(func(c *Config) *string { return &c.ServerHost })},
	{key: "certificate-dns-names", env: "KINGRES_CERTIFICATE_DNS_NAMES", usage: "further DNS names (comma-separated, at most 8) that the PostgreSQL server certificates signed by this server carry besides the server id and localhost, for example the names of a Kubernetes client Service so that a client that verifies the server name (verify-full) works through it (default none)",
		apply: func(c *Config, v string) error {
			c.CertificateDNSNames = nil
			for _, f := range strings.Split(v, ",") {
				if f = strings.TrimSpace(f); f == "" {
					continue
				}
				if !validCertDNSName(f) {
					return fmt.Errorf("invalid DNS name %q in certificate-dns-names", f)
				}
				c.CertificateDNSNames = append(c.CertificateDNSNames, strings.ToLower(f))
			}
			if len(c.CertificateDNSNames) > 8 {
				return fmt.Errorf("at most 8 names in certificate-dns-names")
			}
			return nil
		}},
	{key: "certificate-lifetime", env: "KINGRES_CERTIFICATE_LIFETIME", usage: "validity of the server certificates this server's CA signs (default 8760h; at least 5s, shorter values are for tests)",
		apply: func(c *Config, v string) error {
			if err := dur(func(c *Config) *time.Duration { return &c.CertificateLifetime })(c, v); err != nil {
				return err
			}
			if c.CertificateLifetime < 5*time.Second {
				return fmt.Errorf("certificate lifetime %s is below 5s", v)
			}
			return nil
		}},
	{key: "certificate-renew-fraction", env: "KINGRES_CERTIFICATE_RENEW_FRACTION", usage: "renew the certificates of this server when less than this part of their lifetime is left (0 to 0.9, default 0.3333)",
		apply: func(c *Config, v string) error {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil || f <= 0 || f > 0.9 {
				return fmt.Errorf("certificate renew fraction %q must be a number above 0 and at most 0.9", v)
			}
			c.CertificateRenewFraction = f
			return nil
		}},
	{key: "certificate-check-interval", env: "KINGRES_CERTIFICATE_CHECK_INTERVAL", usage: "how often the certificate renewal job looks at the certificates of this server (default 1h)",
		apply: dur(func(c *Config) *time.Duration { return &c.CertificateCheckInterval })},
	{key: "certificate-retry-interval", env: "KINGRES_CERTIFICATE_RETRY_INTERVAL", usage: "pause after a failed certificate renewal before it is tried again (default 1m)",
		apply: dur(func(c *Config) *time.Duration { return &c.CertificateRetryInterval })},
	{key: "monitor-interval", env: "KINGRES_MONITOR_INTERVAL", usage: "how often the health checks and the metric sampler run (default 10s)",
		apply: dur(func(c *Config) *time.Duration { return &c.MonitorInterval })},
	{key: "ledger-pending-max-age", env: "KINGRES_LEDGER_PENDING_MAX_AGE", usage: "age of the oldest pending ledger transaction that raises the alert ledgerPendingTooOld (default 5m)",
		apply: dur(func(c *Config) *time.Duration { return &c.LedgerPendingMaxAge })},
	{key: "rebalance-retry-backoff", env: "KINGRES_REBALANCE_RETRY_BACKOFF", usage: "wait before a failed bucket move is tried again, times the number of failures (default 30s)",
		apply: dur(func(c *Config) *time.Duration { return &c.RebalanceRetryBackoff })},
	{key: "version-check-interval", env: "KINGRES_VERSION_CHECK_INTERVAL", usage: "how often the manager leader compares the versions of the servers (default 1m)",
		apply: dur(func(c *Config) *time.Duration { return &c.VersionCheckInterval })},
	{key: "gather-timeout", env: "KINGRES_GATHER_TIMEOUT", usage: "time one server gets to answer its part of a cluster-wide read of logs, alerts or metrics (default 3s)",
		apply: dur(func(c *Config) *time.Duration { return &c.GatherTimeout })},
	{key: "partition-scheduler-interval", env: "KINGRES_PARTITION_SCHEDULER_INTERVAL", usage: "how often the manager leader asks which time-partitioning policies are due (default 1m)",
		apply: dur(func(c *Config) *time.Duration { return &c.PartitionSchedulerInterval })},
}

// Defaults returns the built-in configuration.
func Defaults() Config {
	return Config{
		Listen:              "127.0.0.1:8091",
		PostgresDSN:         "host=127.0.0.1 port=5432 dbname=postgres",
		DataDir:             "kingresd-data",
		LogLevel:            "info",
		LogFormat:           "text",
		Orchestrator:        "none",
		SessionTTL:          8 * time.Hour,
		MaxSessions:         10000,
		ReadHeaderTimeout:   10 * time.Second,
		ReadTimeout:         30 * time.Second,
		WriteTimeout:        60 * time.Second,
		IdleTimeout:         120 * time.Second,
		RequestTimeout:      30 * time.Second,
		ShutdownTimeout:     15 * time.Second,
		MaxBodyBytes:        1 << 20,
		LoginRateLimit:      10,
		LoginRateWindow:     time.Minute,
		PGPort:              5432,
		PGListen:            "127.0.0.1",
		CertificateLifetime: 365 * 24 * time.Hour, CertificateRenewFraction: 1.0 / 3.0,
		CertificateCheckInterval: time.Hour, CertificateRetryInterval: time.Minute,
		MonitorInterval: 10 * time.Second, LedgerPendingMaxAge: 5 * time.Minute, VersionCheckInterval: time.Minute, RebalanceRetryBackoff: 30 * time.Second, GatherTimeout: 3 * time.Second, PartitionSchedulerInterval: time.Minute,
		TransferMaxDuration: 24 * time.Hour, MaxAtomicBytes: 2 << 30, MaxImportBytes: 100 << 30,
		HA: DefaultHA(),
	}
}

// ErrHelp is returned by Load when -help was requested; the usage text has
// already been written to the output.
var ErrHelp = flag.ErrHelp

// Env is the source of environment variables (os.LookupEnv in production).
type Env func(key string) (string, bool)

// Load builds the configuration. args are the command-line arguments without
// the program name, env looks up environment variables, and usageOut receives
// the usage text for -help and flag errors.
func Load(args []string, env Env, usageOut io.Writer) (Config, error) {
	cfg := Defaults()

	fs := flag.NewFlagSet("kingresd", flag.ContinueOnError)
	fs.SetOutput(usageOut)
	configFile := fs.String("config", "", "path of a JSON config file (env KINGRES_CONFIG)")
	flagVals := make(map[string]*string, len(settings))
	for _, s := range settings {
		if s.fileOnly {
			continue
		}
		flagVals[s.key] = fs.String(s.key, "", s.usage+" (env "+s.env+")")
	}
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	path := *configFile
	if !set["config"] {
		if v, ok := env("KINGRES_CONFIG"); ok {
			path = v
		}
	}
	if path != "" {
		if err := applyFile(&cfg, path); err != nil {
			return Config{}, err
		}
		cfg.ConfigFile = path
	}
	var fromEnvKube []setting
	for _, s := range settings {
		if s.fileOnly {
			if v, ok := env(s.env); ok && v != "" {
				if !s.envOnKubernetes {
					return Config{}, fmt.Errorf("environment %s: the setting %s is read from the config file only", s.env, s.key)
				}
				fromEnvKube = append(fromEnvKube, s)
				if s.key == "secrets-key-file" && cfg.SecretsKeyFile != "" && cfg.SecretsKeyFile != v {
					cfg.SecretsKeyFileOverridden = cfg.SecretsKeyFile
				}
				if err := s.apply(&cfg, v); err != nil {
					return Config{}, fmt.Errorf("environment %s: %w", s.env, err)
				}
			}
			continue
		}
		if v, ok := env(s.env); ok && v != "" {
			if err := s.apply(&cfg, v); err != nil {
				return Config{}, fmt.Errorf("environment %s: %w", s.env, err)
			}
		}
	}
	for _, s := range settings {
		if !s.fileOnly && set[s.key] {
			if err := s.apply(&cfg, *flagVals[s.key]); err != nil {
				return Config{}, fmt.Errorf("flag -%s: %w", s.key, err)
			}
		}
	}
	if cfg.Orchestrator != "kubernetes" && len(fromEnvKube) > 0 {
		s := fromEnvKube[0]
		return Config{}, fmt.Errorf("environment %s: the setting %s is read from the config file only unless orchestrator is kubernetes", s.env, s.key)
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// applyFile reads a JSON object whose keys are the setting keys.
func applyFile(cfg *Config, path string) error {
	data, err := os.ReadFile(path) //nolint:gosec // the path is operator configuration
	if err != nil {
		return fmt.Errorf("reading config file: %w", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("parsing config file %s: %w", path, err)
	}
	byKey := make(map[string]setting, len(settings))
	for _, s := range settings {
		byKey[s.key] = s
	}
	for k, rawVal := range raw {
		s, ok := byKey[k]
		if !ok {
			return fmt.Errorf("config file %s: unknown key %q", path, k)
		}
		var v string
		if err := json.Unmarshal(rawVal, &v); err != nil {
			// Numbers and other scalars are accepted in their JSON text form.
			v = strings.TrimSpace(string(rawVal))
		}
		if err := s.apply(cfg, v); err != nil {
			return fmt.Errorf("config file %s: key %q: %w", path, k, err)
		}
	}
	return nil
}

// Validate checks cross-field constraints and fills derived defaults.
func (c *Config) Validate() error {
	var errs []error
	if c.SecretsKeyFile != "" && !filepath.IsAbs(c.SecretsKeyFile) && !strings.HasPrefix(c.SecretsKeyFile, "/") {
		errs = append(errs, fmt.Errorf("secrets-key-file %q must be an absolute path", c.SecretsKeyFile))
	}
	for _, n := range c.CertificateDNSNames {
		if c.ServerHost != "" && strings.EqualFold(n, c.ServerHost) {
			errs = append(errs, fmt.Errorf("certificate-dns-names names %q, which is this server's own id: the certificate carries it already", n))
		}
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		errs = append(errs, fmt.Errorf("listen %q is not host:port: %w", c.Listen, err))
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, fmt.Errorf("log-level %q must be debug, info, warn or error", c.LogLevel))
	}
	switch c.LogFormat {
	case "text", "json":
	default:
		errs = append(errs, fmt.Errorf("log-format %q must be text or json", c.LogFormat))
	}
	switch c.Orchestrator {
	case "none", "kubernetes":
	default:
		errs = append(errs, fmt.Errorf("orchestrator %q must be none or kubernetes", c.Orchestrator))
	}
	if d := c.PeerAddressRefresh; d != 0 && (d < 5*time.Second || d > time.Hour) {
		errs = append(errs, errors.New("peer-address-refresh must be 0 or between 5s and 1h"))
	}
	if len(c.TrustedProxies) > 16 {
		errs = append(errs, errors.New("trusted-proxies has more than 16 networks"))
	}
	for _, p := range c.TrustedProxies {
		if p.Bits() == 0 {
			errs = append(errs, fmt.Errorf("trusted-proxies may not hold %s: it would let every sender choose its address", p))
		} else if min := map[bool]int{true: 8, false: 32}[p.Addr().Unmap().Is4()]; p.Bits() < min {
			errs = append(errs, fmt.Errorf("trusted-proxies: %s is wider than /8 (IPv4) or /32 (IPv6): name the network of the proxies", p))
		}
	}
	if len(c.TrustedProxies) > 0 && c.Orchestrator != "kubernetes" {
		errs = append(errs, errors.New("trusted-proxies is only for orchestrator kubernetes: a deployment that is not on Kubernetes never believes a forwarded header"))
	}
	if c.DataDir == "" {
		errs = append(errs, errors.New("data-dir must not be empty"))
	}
	if c.PostgresDSN == "" {
		errs = append(errs, errors.New("pg-dsn must not be empty"))
	}
	if (c.TLSCertFile == "") != (c.TLSKeyFile == "") {
		errs = append(errs, errors.New("tls-cert-file and tls-key-file must be set together"))
	}
	if (c.LedgerPublicationTLSCert == "") != (c.LedgerPublicationTLSKey == "") {
		errs = append(errs, errors.New("ledger-publication-tls-cert and ledger-publication-tls-key must be set together"))
	}
	if c.LedgerPublicationListen == "" && c.LedgerPublicationTLSCert != "" {
		errs = append(errs, errors.New("ledger-publication-tls-cert needs ledger-publication-listen"))
	}
	if (c.LedgerNotaryBinary == "") != (c.LedgerNotaryHome == "") {
		errs = append(errs, errors.New("ledger-notary-binary and ledger-notary-home must be set together"))
	}
	if c.LedgerNotaryBinary != "" && c.LedgerNotaryAPI == "" {
		errs = append(errs, errors.New("ledger-notary-binary needs ledger-notary-api (the address the supervised node listens on)"))
	}
	if c.LedgerNotaryNoTrustPoint && c.LedgerNotaryBinary == "" {
		errs = append(errs, errors.New("ledger-notary-no-trust-point needs ledger-notary-binary"))
	}
	if c.LedgerNotaryAPI != "" {
		if err := checkNotaryAPI(c.LedgerNotaryAPI); err != nil {
			errs = append(errs, fmt.Errorf("ledger-notary-api: %w", err))
		}
	}
	if c.SocketDir == "" {
		c.SocketDir = filepath.Join(c.DataDir, "run")
	}
	if c.AuditFile == "" {
		c.AuditFile = filepath.Join(c.DataDir, "audit.jsonl")
	}
	if c.TransferDir == "" {
		c.TransferDir = filepath.Join(c.DataDir, "transfer")
	}
	if c.TransferKeyFile == "" {
		c.TransferKeyFile = filepath.Join(c.DataDir, "transfer.key")
	}
	if rel, err := filepath.Rel(filepath.Clean(c.TransferDir), filepath.Clean(c.TransferKeyFile)); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
		errs = append(errs, errors.New("transfer-key-file must not be inside transfer-dir"))
	}
	if err := c.HA.validate(); err != nil {
		errs = append(errs, err)
	}
	// The first port tried for a standby is standby-port-base, or pg-port plus 1000 when it is not set: the end must not lie below it.
	if base := c.HA.EffectiveStandbyPortBase(c.PGPort); c.HA.StandbyPortEnd != 0 && c.HA.StandbyPortEnd < base {
		errs = append(errs, fmt.Errorf("standby-port-end %d is below the first standby port %d (standby-port-base, or pg-port plus 1000)", c.HA.StandbyPortEnd, base))
	}
	return errors.Join(errs...)
}

// SlogLevel converts LogLevel to a slog.Level.
func (c Config) SlogLevel() slog.Level {
	switch c.LogLevel {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// LogValue implements slog.LogValuer and omits the DSN so that the
// configuration can be logged without leaking a password.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("listen", c.Listen),
		slog.String("data_dir", c.DataDir),
		slog.String("audit_file", c.AuditFile),
		slog.String("log_level", c.LogLevel),
		slog.String("log_format", c.LogFormat),
		slog.Duration("session_ttl", c.SessionTTL),
		slog.Bool("tls", c.TLSCertFile != ""),
	)
}

// ListenIsLoopback reports whether the listen address only accepts local
// connections.
func (c Config) ListenIsLoopback() bool {
	host, _, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// PlaintextOnNetwork reports whether the REST API is served without TLS on an
// address that other machines can reach. Passwords and bearer tokens then cross
// the network in clear text (CP2-21); kingresd starts anyway, because a TLS
// terminating proxy in front of it is a valid set-up, but says so at every start.
func (c Config) PlaintextOnNetwork() bool {
	return c.TLSCertFile == "" && !c.ListenIsLoopback()
}

// checkNotaryAPI validates the address of the local API of the notary: http or https, a host and a port, nothing else. (internal/ledgernotary checks the
// same again where it uses it; the configuration package imports nothing of the ledger.)
func checkNotaryAPI(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.Port() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("must be http://HOST:PORT or https://HOST:PORT")
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return errors.New("has no user, path, query or fragment")
	}
	if u.Scheme == "http" {
		if a, perr := netip.ParseAddr(u.Hostname()); u.Hostname() != "localhost" && (perr != nil || !a.IsLoopback()) {
			return errors.New("the API has no authentication: http is for a loopback address only (127.0.0.1, ::1, localhost); another host needs https")
		}
	}
	return nil
}

// PeerRefreshInterval is the interval of the refresh of peer addresses (K21-C3):
// the setting, or 5 s on Kubernetes and off (0) elsewhere.
func (c *Config) PeerRefreshInterval() time.Duration {
	if c.PeerAddressRefresh != 0 {
		return c.PeerAddressRefresh
	}
	if c.Orchestrator == "kubernetes" {
		return 5 * time.Second
	}
	return 0
}
