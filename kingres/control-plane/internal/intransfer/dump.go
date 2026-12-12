// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package intransfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/dumpnorm"
)

// The structure of an incoming transfer is the schema-only dump of the source (design section 11, "The structure"): pg_dump of this cluster's build, run by kingresd,
// with the arguments of the database export (K20), the connection in the environment and the password in a file of mode 0600 that is removed afterwards.

// MaxDumpBytes is the largest output of one run of pg_dump (the limit of the export).
const MaxDumpBytes = 64 << 20

// DumpTimeout is the longest one run of pg_dump may take.
var DumpTimeout = 10 * time.Minute

// The errors of the dump; none carries a text of the source.
var (
	ErrDumpTooOld    = errors.New("intransfer: pg_dump is older than the source")
	ErrDumpMissing   = errors.New("intransfer: pg_dump is not in the directory of the PostgreSQL programs")
	ErrDumpTooLarge  = errors.New("intransfer: the schema dump is too large")
	ErrDumpTimeout   = errors.New("intransfer: the schema dump took too long")
	ErrDumpFailed    = errors.New("intransfer: the schema dump did not finish")
	ErrDumpWorkDir   = errors.New("intransfer: the password file of pg_dump could not be written")
	ErrDumpNotParsed = errors.New("intransfer: the version of pg_dump is not understood")
)

// DumpParams describes the source for pg_dump. Nothing here is a client value that reaches an argument: the connection is in the environment.
type DumpParams struct {
	// BinDir is the directory of the PostgreSQL programs of the instance; pg_dump is taken from there and never from PATH.
	BinDir string
	// WorkDir is a directory of the service (mode 0700 is made) for the password file.
	WorkDir string
	// Host is the name of the source as the administrator wrote it (it is what the certificate is checked against); HostAddr is the address that the egress rule
	// checked, and is what is connected to.
	Host, HostAddr string
	Port           int
	Database, User string
	Password       string
	// SSLMode is verify-full or verify-ca; the files are the pinned root certificate and, when the login has one, the client certificate and key (written by the
	// caller into WorkDir, mode 0600).
	SSLMode                                     string
	RootCertFile, ClientCertFile, ClientKeyFile string
	// SourceMajor is the major version of the source; pg_dump must be of that major or a newer one.
	SourceMajor int
	// Snapshot, when not empty, is a snapshot exported by a session of the caller (--snapshot), so the dump and the copy agree.
	Snapshot string
	// Stderr receives the bounded tail of what pg_dump wrote on its error output when it failed (for the log of the server, never for a client).
	Stderr func(tail string)
}

func dumpArgs(section, snapshot string) []string {
	a := []string{"--schema-only", "--no-owner", "--no-tablespaces", "--no-publications", "--no-subscriptions", "--no-security-labels", "--no-privileges",
		"--section=" + section, "--lock-wait-timeout=60s"}
	if snapshot != "" {
		a = append(a, "--snapshot="+snapshot)
	}
	return a
}

func (p DumpParams) env(pass string) []string {
	e := []string{"PGHOST=" + p.Host, "PGPORT=" + strconv.Itoa(p.Port), "PGUSER=" + p.User, "PGPASSFILE=" + pass, "PGDATABASE=" + p.Database,
		"PGSSLMODE=" + p.SSLMode, "PGCONNECT_TIMEOUT=15", "PGAPPNAME=kingres-transfer", "PGOPTIONS=-c search_path=pg_catalog", "PGREQUIREAUTH=scram-sha-256",
		"PATH=" + os.Getenv("PATH")}
	if p.HostAddr != "" {
		e = append(e, "PGHOSTADDR="+p.HostAddr)
	}
	if p.RootCertFile != "" {
		e = append(e, "PGSSLROOTCERT="+p.RootCertFile)
	}
	if p.ClientCertFile != "" {
		e = append(e, "PGSSLCERT="+p.ClientCertFile)
	}
	if p.ClientKeyFile != "" {
		e = append(e, "PGSSLKEY="+p.ClientKeyFile)
	}
	return e
}

func writePassfile(dir string, p DumpParams) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	esc := strings.NewReplacer(`\`, `\\`, `:`, `\:`)
	f, err := os.CreateTemp(dir, "pgpass-")
	if err != nil {
		return "", err
	}
	name := f.Name()
	if err := os.Chmod(name, 0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(name)
		return "", err
	}
	line := strings.Join([]string{esc.Replace(p.Host), strconv.Itoa(p.Port), esc.Replace(p.Database), esc.Replace(p.User), esc.Replace(p.Password)}, ":") + "\n"
	if _, err := f.WriteString(line); err != nil {
		_ = f.Close()
		_ = os.Remove(name)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

var dumpVersionRE = regexp.MustCompile(`^pg_dump \(PostgreSQL\) ([0-9]+)`)

// DumpMajor asks pg_dump of the directory for its major version.
func DumpMajor(ctx context.Context, prog string) (int, error) {
	out, err := exec.CommandContext(ctx, prog, "--version").Output() //nolint:gosec // a fixed program and argument
	if err != nil {
		return 0, err
	}
	m := dumpVersionRE.FindStringSubmatch(strings.TrimSpace(string(out)))
	if m == nil {
		return 0, ErrDumpNotParsed
	}
	return strconv.Atoi(m[1])
}

// DumpStructure runs pg_dump twice (pre-data and post-data) and returns both texts, which dumpnorm.Normalise takes (NormaliseSource). pg_dump must be of the major
// of the source or a newer one (a newer pg_dump reads an older server; an older one refuses a newer server).
func DumpStructure(ctx context.Context, p DumpParams) (pre, post string, err error) {
	prog := filepath.Join(p.BinDir, "pg_dump")
	if _, e := os.Stat(prog); e != nil {
		return "", "", ErrDumpMissing
	}
	ctx, cancel := context.WithTimeout(ctx, DumpTimeout)
	defer cancel()
	major, e := DumpMajor(ctx, prog)
	if e != nil {
		return "", "", ErrDumpNotParsed
	}
	if p.SourceMajor > 0 && major < p.SourceMajor {
		return "", "", fmt.Errorf("%w (pg_dump %d, source %d)", ErrDumpTooOld, major, p.SourceMajor)
	}
	pass, e := writePassfile(p.WorkDir, p)
	if e != nil {
		return "", "", ErrDumpWorkDir
	}
	defer func() { _ = os.Remove(pass) }()
	run := func(section string) (string, error) {
		cmd := exec.CommandContext(ctx, prog, dumpArgs(section, p.Snapshot)...) //nolint:gosec // a fixed program and fixed arguments
		cmd.Env = p.env(pass)
		cmd.Dir = p.BinDir
		out := &capBuffer{max: MaxDumpBytes}
		tail := &tailBuffer{max: 2048}
		cmd.Stdout, cmd.Stderr = out, tail
		runErr := cmd.Run()
		if runErr != nil && p.Stderr != nil {
			p.Stderr(tail.String())
		}
		switch {
		case out.over:
			return "", ErrDumpTooLarge
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return "", ErrDumpTimeout
		case ctx.Err() != nil:
			return "", ctx.Err()
		case runErr != nil:
			return "", ErrDumpFailed
		}
		return out.b.String(), nil
	}
	if pre, err = run("pre-data"); err != nil {
		return "", "", err
	}
	if post, err = run("post-data"); err != nil {
		return "", "", err
	}
	return pre, post, nil
}

// NormaliseSource normalises the dump of a source that is not a cluster of this product: there are no bucket partitions, history tables or hash-distributed tables to
// remove, so the facts of the normaliser are empty. When the normaliser refuses a construct, the kind is returned in refused (for InInput.RefusedSchema) and err is nil;
// any other error is returned as is.
func NormaliseSource(pre, post string) (out dumpnorm.Output, refused []string, err error) {
	out, err = dumpnorm.Normalise(pre, post, dumpnorm.Facts{})
	if r, ok := dumpnorm.IsRefusal(err); ok {
		return dumpnorm.Output{}, []string{r.Kind}, nil
	}
	return out, nil, err
}

type tailBuffer struct {
	b   []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string { return string(t.b) }

type capBuffer struct {
	b    bytes.Buffer
	max  int
	over bool
}

func (c *capBuffer) Write(p []byte) (int, error) {
	if c.b.Len()+len(p) > c.max {
		c.over = true
		return 0, errors.New("the output is larger than the cap")
	}
	return c.b.Write(p)
}
