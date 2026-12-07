// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archive

import (
	"context"
	"crypto/ecdh"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/credstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/storeopen"
)

// The states of an instance's archive, in its state file (design 9.2).
const (
	StateActive = "active"
	StateHold   = "hold"
	StateOff    = "off"
)

// DefaultDataDir is where kingresd keeps its state when the helper is not told otherwise.
const DefaultDataDir = "/var/lib/kingres"

// RepoRef says where the repository is. Only a directory exists in this tree (no credentials are involved); an S3 repository adds its endpoint and the sealed
// credentials, which the helper reads itself (design 8.5).
type RepoRef struct {
	Kind string `json:"kind"`
	Path string `json:"path,omitempty"`
	// Base is the place a directory repository must lie below.
	Base string `json:"base,omitempty"`
	// S3 says where the bucket of an S3 repository is; RepositoryID names the credentials and the keys that this server holds in its sealed file, and Encryption is the
	// mode of the repository (none, shared-key or public-key). None of them is a secret.
	S3           *storeopen.S3Config `json:"s3,omitempty"`
	RepositoryID int64               `json:"repositoryId,omitempty"`
	Encryption   string              `json:"encryption,omitempty"`
}

// Tunables are the settings of the archive that the helper reads at every push from the state file (design 7): the number of parts of an upload that are in flight
// (archive.pushParallelism) and the floor of free room below which a directory repository on the file system of the instances refuses a push
// (repository.hardFloorPercentFree). Zero means "not set": one part at a time and no floor.
type Tunables struct {
	PushParallelism  int `json:"pushParallelism,omitempty"`
	HardFloorPercent int `json:"hardFloorPercentFree,omitempty"`
}

// State is the state file of one instance (<data-dir>/backup/instances/<id>.json) or of one restore (<data-dir>/backup/restores/<id>.json), written by kingresd with a
// rename. The helper takes everything it needs from it and nothing from its command line but the instance id and the file.
type State struct {
	Format          int          `json:"format"`
	Instance        int          `json:"instance"`
	State           string       `json:"state"`
	Repository      RepoRef      `json:"repository"`
	ClusterID       string       `json:"clusterId"`
	Lineage         repo.Lineage `json:"lineage"`
	Compression     string       `json:"compression,omitempty"`
	CompressionLvl  int          `json:"compressionLevel,omitempty"`
	DeadlineSeconds int          `json:"deadlineSeconds,omitempty"`
	Tunables
	// Abandoned is set by the abandon of the archive (design 9.5): only then does the state off drop segments and answer success for them.
	Abandoned bool `json:"abandoned,omitempty"`
	// SummariesOff is set by the local exit for a summarizer that holds WAL back (design 9.5, exit 2a): the monitor then leaves summarize_wal off in the primary,
	// whatever its role says, until the next full backup (or a new switch-on) clears it.
	SummariesOff bool `json:"summariesOff,omitempty"`
}

// DroppedPath is the file that keeps what an off state let go, one segment name a line, only ever appended to: the helper that drops a segment and the abandon that writes the
// state file never write one file (a read, a change and a write of the state file by two processes lost one of them), so that an off set by mistake shows as a list that grows.
func DroppedPath(dataDir string, id int) string {
	return filepath.Join(dataDir, "backup", "instances", fmt.Sprintf("%d.dropped", id))
}

// AppendDropped records one dropped segment.
func AppendDropped(dataDir string, id int, name string) error {
	p := DroppedPath(dataDir, id)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600) //nolint:gosec // below the data directory of kingresd
	if err != nil {
		return err
	}
	if _, err := f.WriteString(name + "\n"); err != nil { // one short write: appended whole
		_ = f.Close()
		return err
	}
	return f.Close()
}

// ReadDropped returns how many segments were dropped and the last 64 names.
func ReadDropped(dataDir string, id int) (int, []string) {
	b, err := os.ReadFile(DroppedPath(dataDir, id)) //nolint:gosec // below the data directory of kingresd
	if err != nil {
		return 0, nil
	}
	names := strings.Fields(string(b))
	n := len(names)
	if len(names) > 64 {
		names = names[len(names)-64:]
	}
	return n, names
}

// StatePath is the path of the state file of an instance or, with restore, of a restore.
func StatePath(dataDir string, restore bool, id int) string {
	dir := "instances"
	if restore {
		dir = "restores"
	}
	return filepath.Join(dataDir, "backup", dir, fmt.Sprintf("%d.json", id))
}

// ReadState reads a state file. A missing file is an error, never a state: a segment that PostgreSQL believes archived is gone for ever (R4).
func ReadState(path string) (State, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return State{}, err
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return State{}, fmt.Errorf("state file %s: %w", path, err)
	}
	switch st.State {
	case StateActive, StateHold, StateOff:
	default:
		return State{}, fmt.Errorf("state file %s: unknown state %q", path, st.State)
	}
	return st, nil
}

// WriteState writes a state file with a rename.
func WriteState(path string, st State) error {
	st.Format = 1
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(st, "", "  ")
	// a temporary file of its own: two writers of one state file (a repeated switch-on) never share it
	tf, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tf.Name()) }()
	if _, err := tf.Write(b); err != nil {
		tf.Close()
		return err
	}
	if err := tf.Sync(); err != nil {
		tf.Close()
		return err
	}
	if err := tf.Close(); err != nil {
		return err
	}
	return os.Rename(tf.Name(), path)
}

// PrivateKeyEnv is the environment variable that a restore of a public-key repository gives the process of the restore command: the 32 bytes of the administrator's private key
// in hexadecimal. It lives in the environment of the processes of that one restore and in no file, no log and no state file.
const PrivateKeyEnv = "KINGRES_BACKUP_PRIVATE_KEY"

// Open returns the archive that a state file names, for a server that holds no credentials (a directory repository that is not encrypted).
func (st State) Open() (Archive, repo.Store, error) { return st.OpenIn("") }

// OpenIn returns the archive that a state file names. dataDir is the data directory of kingresd, where this server keeps the sealed credentials and keys of S3 and of encrypted
// repositories.
func (st State) OpenIn(dataDir string) (Archive, repo.Store, error) {
	var priv *ecdh.PrivateKey
	if h := os.Getenv(PrivateKeyEnv); h != "" && st.Repository.Encryption == "public-key" {
		b, err := hex.DecodeString(h)
		if err == nil {
			priv, err = ecdh.X25519().NewPrivateKey(b)
		}
		if err != nil {
			return Archive{}, nil, errors.New("the private key of the repository in the environment is not valid")
		}
	}
	d, err := storeopen.Open(storeopen.Params{Kind: st.Repository.Kind, Directory: st.Repository.Path, Base: st.Repository.Base, S3: st.Repository.S3, RepositoryID: st.Repository.RepositoryID,
		Encryption: st.Repository.Encryption, PrivateKey: priv, Creds: credstore.Store{Dir: dataDir}, Parallelism: st.PushParallelism})
	if err != nil {
		return Archive{}, nil, err
	}
	return Archive{Store: d, Lineage: st.Lineage, Compression: st.Compression, Level: st.CompressionLvl}, d, nil
}

// Helper is the helper kingres-backup as a library: the command line is parsed by Main and each command is a method, so that the tests drive them without a process.
type Helper struct {
	DataDir string
	Stderr  io.Writer
	Now     func() time.Time
}

func (h *Helper) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

// Main runs the helper with the arguments after the program name and returns its exit status:
//
//	push  --instance N [--data-dir D] PATH       the archive_command (PATH is PostgreSQL's %p, relative to the data directory the archiver runs in)
//	fetch --restore N  [--data-dir D] NAME DEST  the restore_command (NAME is %f and DEST is %p); only ever given as a start option of a restore
//
// A push exits 0 only after the repository confirmed the object, and 1 otherwise (PostgreSQL retries it). A fetch exits 0 for a file it fetched and checked, 1 only
// when the repository answered authoritatively that the file does not exist, and 126 for everything else (design 9.2, P14).
func (h *Helper) Main(ctx context.Context, args []string) int {
	if h.Stderr == nil {
		h.Stderr = io.Discard
	}
	if len(args) == 0 {
		fmt.Fprintln(h.Stderr, "usage: kingres-backup push --instance N PATH | fetch --restore N NAME DEST")
		return 2
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(h.Stderr)
	dataDir := fs.String("data-dir", "", "the data directory of kingresd")
	inst := fs.Int("instance", -1, "the instance id (push)")
	rst := fs.Int("restore", -1, "the restore id (fetch)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *dataDir != "" {
		h.DataDir = *dataDir
	}
	if h.DataDir == "" {
		h.DataDir = os.Getenv("KINGRES_DATA_DIR")
	}
	if h.DataDir == "" {
		h.DataDir = DefaultDataDir
	}
	switch args[0] {
	case "push":
		if *inst < 0 || fs.NArg() != 1 {
			fmt.Fprintln(h.Stderr, "usage: kingres-backup push --instance N PATH")
			return 2
		}
		return h.Push(ctx, *inst, fs.Arg(0))
	case "fetch":
		if *rst < 0 || fs.NArg() != 2 {
			fmt.Fprintln(h.Stderr, "usage: kingres-backup fetch --restore N NAME DEST")
			return ExitFatal
		}
		return h.Fetch(ctx, *rst, fs.Arg(0), fs.Arg(1))
	}
	fmt.Fprintf(h.Stderr, "unknown command %q\n", args[0])
	return 2
}

func deadline(ctx context.Context, st State) (context.Context, context.CancelFunc) {
	d := st.DeadlineSeconds
	if d <= 0 {
		d = 120
	}
	return context.WithTimeout(ctx, time.Duration(d)*time.Second)
}

// Push is the archive command of instance id for the file at path.
func (h *Helper) Push(ctx context.Context, id int, path string) int {
	name := filepath.Base(path)
	st, err := ReadState(StatePath(h.DataDir, false, id))
	if err != nil {
		h.logf(id, "push %s: %v", name, err)
		return 1
	}
	if _, err := repo.ParseWALName(name); err != nil {
		h.logf(id, "push %s: %v", name, err)
		return 1
	}
	switch st.State {
	case StateOff:
		if !st.Abandoned {
			h.logf(id, "push %s: the archive is off and was not abandoned: refused, the segment stays", name)
			return 1
		}
		if err := AppendDropped(h.DataDir, id, name); err != nil {
			h.logf(id, "push %s: counting the dropped segment: %v", name, err)
			return 1
		}
		h.logf(id, "push %s: dropped (the archive was abandoned)", name)
		return 0
	}
	a, _, err := st.OpenIn(h.DataDir)
	if err != nil {
		h.logf(id, "push %s: %v", name, err)
		return 1
	}
	c, cancel := deadline(ctx, st)
	defer cancel()
	if st.State == StateHold {
		// a restored instance until its restore releases it: a name that is already in the repository with the same content is drained (the segments a restore
		// fetched come back with .ready); every other name, the files of the new timeline above all, stays where it is without being read.
		ok, err := a.Has(c, name, "")
		if err != nil || !ok {
			h.logf(id, "push %s: held (not in the repository, or not readable: %v)", name, err)
			return 1
		}
		plain, _, err := FileDigest(path)
		if err != nil {
			h.logf(id, "push %s: %v", name, err)
			return 1
		}
		same, err := a.Has(c, name, plain)
		if err != nil || !same {
			h.logf(id, "push %s: held (the repository has other content under this name: %v)", name, err)
			return 1
		}
		h.logf(id, "push %s: drained (already in the repository)", name)
		return 0
	}
	if why := h.belowFloor(st); why != "" {
		// the archive of an instance must not fill the file system that the instances live on (design 11.3): a repository that is a directory on that file system refuses a push
		// under the floor, which is the same case as an unreachable repository and has the same exits (9.5)
		h.logf(id, "push %s: refused: %s", name, why)
		return 1
	}
	res, err := a.Push(c, path, name)
	if err != nil {
		h.logf(id, "push %s: %v", name, err)
		return 1
	}
	if res.AlreadyThere {
		h.logf(id, "push %s: already in the repository with the same content", name)
	} else {
		h.logf(id, "push %s: stored %d bytes as %s", name, res.Bytes, res.Key)
	}
	return 0
}

// belowFloor says, in words, why a push is refused for lack of room: the repository is a directory on the file system of this server's data directory (the instances) and
// less than repository.hardFloorPercentFree of that file system is free. A repository on another file system, a bucket, no floor, or a file system that cannot be read
// never refuses.
func (h *Helper) belowFloor(st State) string {
	if st.HardFloorPercent <= 0 || st.Repository.Kind != "directory" {
		return ""
	}
	repoFS, err := repo.StatFS(st.Repository.Path)
	if err != nil || repoFS.TotalBytes == 0 {
		return ""
	}
	dataFS, err := repo.StatFS(h.DataDir)
	if err != nil || dataFS.Dev != repoFS.Dev {
		return ""
	}
	pct := float64(repoFS.FreeBytes) * 100 / float64(repoFS.TotalBytes)
	if pct >= float64(st.HardFloorPercent) {
		return ""
	}
	return fmt.Sprintf("the repository shares the file system of the instances and only %.1f percent of it is free (repository.hardFloorPercentFree is %d)", pct, st.HardFloorPercent)
}

// Fetch is the restore command of restore id for the file name, to be written at dest.
func (h *Helper) Fetch(ctx context.Context, id int, name, dest string) int {
	st, err := ReadState(StatePath(h.DataDir, true, id))
	if err != nil {
		h.logf(id, "fetch %s: %v", name, err)
		return ExitFatal
	}
	a, store, err := st.OpenIn(h.DataDir)
	if err != nil {
		h.logf(id, "fetch %s: %v", name, err)
		return ExitFatal
	}
	c, cancel := deadline(ctx, st)
	defer cancel()
	err = a.Fetch(c, name, dest)
	if errors.Is(err, repo.ErrNotExist) {
		// "does not exist" ends a recovery as if the archive were at its end: it is said only by a repository that is still the repository of this cluster
		ident, ierr := repo.ReadIdentity(c, store)
		if ierr != nil || ident.ClusterID != st.ClusterID {
			h.logf(id, "fetch %s: not found, and the repository does not prove it is the repository of this cluster (%v): failing", name, ierr)
			return ExitFatal
		}
	}
	code := FetchExit(err)
	switch code {
	case ExitOK:
		h.logf(id, "fetch %s: ok", name)
	case ExitNotThere:
		h.logf(id, "fetch %s: does not exist", name)
	default:
		h.logf(id, "fetch %s: failed: %v", name, err)
	}
	return code
}

// logf writes one line to <data-dir>/backup/log/<id>.log, rotated at 1 MiB; a line holds a name and a reason and never a secret or the path of a data file.
func (h *Helper) logf(id int, format string, a ...any) {
	if h.Stderr == nil {
		h.Stderr = io.Discard
	}
	dir := filepath.Join(h.DataDir, "backup", "log")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintf(h.Stderr, format+"\n", a...)
		return
	}
	p := filepath.Join(dir, fmt.Sprintf("%d.log", id))
	if fi, err := os.Stat(p); err == nil && fi.Size() > 1<<20 {
		_ = os.Rename(p, p+".1")
	}
	line := h.now().UTC().Format(time.RFC3339) + " " + strings.ReplaceAll(fmt.Sprintf(format, a...), "\n", " ") + "\n"
	if f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = f.WriteString(line)
		_ = f.Close()
	}
	fmt.Fprint(h.Stderr, line)
}
