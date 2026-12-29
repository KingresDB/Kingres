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
	"runtime"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/storeopen"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// The states of an instance's archive, in its state file (design 9.2).
const (
	StateActive = "active"
	StateHold   = "hold"
	StateOff    = "off"
	// StateAwaitGroup is the state of an instance that started before the catalog named its group (the home instance of a server that joins while backup is on): the lineage of
	// the archive needs the group, so every segment is refused (it stays in pg_wal, nothing is lost) until the group is known and the state is made active.
	StateAwaitGroup = "awaitGroup"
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
	// Refs are the ids of the secrets of the repository in the shared credential store (names, no secret); the helper opens them in its own process.
	Refs repocreds.Refs `json:"refs,omitempty"`
}

// Tunables are the settings of the archive that the helper reads at every push from the state file (design 7): the number of parts of an upload that are in flight
// (archive.pushParallelism) and the floor of free room below which a directory repository on the file system of the instances refuses a push
// (repository.hardFloorPercentFree). Zero means "not set": one part at a time and no floor.
type Tunables struct {
	PushParallelism  int `json:"pushParallelism,omitempty"`
	HardFloorPercent int `json:"hardFloorPercentFree,omitempty"`
}

// State is the state file of one instance (<data-dir>/backup/instances/<id>.json) or of one restored instance (<data-dir>/backup/restores/<restore>-<instance>.json, see
// RestoreStatePath), written by kingresd with a rename. The helper takes everything it needs from it and nothing from its command line but the ids and the file.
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
	// SecretsKeyFile is the key file of an external key provider (the setting secrets-key-file of kingresd; a path, no secret), written by WriteState from SetSecretsKeyFile: the
	// helper opens the store of the secrets with it. Empty is the key file in the store directory.
	SecretsKeyFile string `json:"secretsKeyFile,omitempty"`
	// SummariesOff is set by the local exit for a summarizer that holds WAL back (design 9.5, exit 2a): the monitor then leaves summarize_wal off in the primary,
	// whatever its role says, until the next full backup (or a new switch-on) clears it.
	SummariesOff bool `json:"summariesOff,omitempty"`
	// ScratchDir is set in the state file of a scratch restore: the directory that it restores into, so that the file goes when the directory does (SweepRestoreStates).
	ScratchDir string `json:"scratchDir,omitempty"`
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
	case StateActive, StateHold, StateOff, StateAwaitGroup:
	default:
		return State{}, fmt.Errorf("state file %s: unknown state %q", path, st.State)
	}
	return st, nil
}

// WriteState writes a state file with a rename.
func WriteState(path string, st State) error {
	st.Format = 1
	if secretsKeyFileSet || st.SecretsKeyFile == "" {
		st.SecretsKeyFile = secretsKeyFile
	}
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

// secretsKeyFile is the key file of an external key provider that kingresd gives every state file it writes (SetSecretsKeyFile).
var secretsKeyFile string

// secretsKeyFileSet is true once kingresd has said which key file it uses (also none): from then on every state file it writes carries that path, so a key file that was moved or
// taken away is not kept by an older state file (review M2 of 2026-12-08).
var secretsKeyFileSet bool

// SetSecretsKeyFile sets the path that WriteState records in the state files, so that the helper, which is a process of its own, finds the key of the store of the secrets.
func SetSecretsKeyFile(path string) { secretsKeyFile, secretsKeyFileSet = path, true }

// RefreshStateFiles rewrites the state files of the instances and of the restores of this server whose key file is not the one kingresd uses now (SetSecretsKeyFile), so that
// the helper, which reads nothing but its state file, finds the key of the store of the secrets after the setting secrets-key-file was set, changed or removed. It is called at
// the start of kingresd, before any backup task runs. It returns the number of files that it rewrote; a file that cannot be read or written is named in the error and the
// others are still done.
func RefreshStateFiles(dataDir string) (int, error) {
	if !secretsKeyFileSet {
		return 0, nil
	}
	var bad []string
	n := 0
	for _, restore := range []bool{false, true} {
		dir := filepath.Dir(StatePath(dataDir, restore, 0))
		files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
		for _, p := range files {
			st, err := ReadState(p)
			if err != nil {
				bad = append(bad, err.Error())
				continue
			}
			if st.SecretsKeyFile == secretsKeyFile {
				continue
			}
			st.SecretsKeyFile = secretsKeyFile
			if err := WriteState(p, st); err != nil {
				bad = append(bad, err.Error())
				continue
			}
			n++
		}
	}
	if len(bad) > 0 {
		return n, fmt.Errorf("state files that could not be refreshed: %s", strings.Join(bad, "; "))
	}
	return n, nil
}

// SecretsDir is the directory of the store of the secrets of the server whose data directory is dataDir.
func SecretsDir(dataDir string) string { return filepath.Join(dataDir, "secrets") }

// Open returns the archive that a state file names, for a server that holds no credentials (a directory repository that is not encrypted).
func (st State) Open() (Archive, repo.Store, error) { return st.OpenIn("") }

// OpenIn returns the archive that a state file names. dataDir is the data directory of kingresd, below which this server keeps the store of the secrets (the keys of S3 and of
// encrypted repositories are opened from it, in this process, with the binding of what the helper is about to do: design credential-store-040.md 11.1).
func (st State) OpenIn(dataDir string) (Archive, repo.Store, error) { return st.OpenWith(dataDir, "") }

// ReadPrivateKeyFile reads the private key of a public-key repository from the file that a restore gives its command (--private-key-file): the 32 bytes in hexadecimal. The
// file must be the owner's alone where the system has modes.
func ReadPrivateKeyFile(path string) (*ecdh.PrivateKey, error) {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, errors.New("the private key file of the restore cannot be read")
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("the private key file of the restore is readable by others")
	}
	b, err := os.ReadFile(path) //nolint:gosec // named by the restore of this server
	if err != nil {
		return nil, errors.New("the private key file of the restore cannot be read")
	}
	raw, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err == nil {
		var k *ecdh.PrivateKey
		if k, err = ecdh.X25519().NewPrivateKey(raw); err == nil {
			return k, nil
		}
	}
	return nil, errors.New("the private key of the repository in the file is not valid")
}

// PrivateKeyFileEnv names the environment variable that may carry the PATH of the private key file to the restore command (the path is no secret; the key is never in the environment).
const PrivateKeyFileEnv = "KINGRES_BACKUP_PRIVATE_KEY_FILE"

// OpenWith is OpenIn with the file that holds the administrator's private key of a public-key repository (a restore that has it; "" when there is none). The key is never in
// the environment.
func (st State) OpenWith(dataDir, privateKeyFile string) (Archive, repo.Store, error) {
	var priv *ecdh.PrivateKey
	if privateKeyFile == "" {
		privateKeyFile = os.Getenv(PrivateKeyFileEnv)
	}
	if privateKeyFile != "" && st.Repository.Encryption == "public-key" {
		k, err := ReadPrivateKeyFile(privateKeyFile)
		if err != nil {
			return Archive{}, nil, err
		}
		priv = k
	}
	var src repocreds.Source
	var openErr error
	if st.Repository.Kind == "s3" || (st.Repository.Encryption != "" && st.Repository.Encryption != "none") {
		if dataDir == "" {
			dataDir = DefaultDataDir
		}
		if s, err := secretstore.OpenWith(SecretsDir(dataDir), secretstore.Options{KeyFile: st.SecretsKeyFile}); err != nil {
			openErr = err // no secret is in it: it names the key file and what is wrong with it
		} else {
			src = repocreds.StoreSource{Store: s}
		}
	}
	d, err := storeopen.Open(storeopen.Params{Kind: st.Repository.Kind, Directory: st.Repository.Path, Base: st.Repository.Base, S3: st.Repository.S3, RepositoryID: st.Repository.RepositoryID,
		Encryption: st.Repository.Encryption, PrivateKey: priv, Creds: src, Refs: st.Repository.Refs, Parallelism: st.PushParallelism})
	if err != nil {
		if openErr != nil && errors.Is(err, repocreds.ErrMissing) {
			return Archive{}, nil, fmt.Errorf("%w (the store of the secrets could not be opened: %v)", err, openErr)
		}
		return Archive{}, nil, err
	}
	return Archive{Store: d, Lineage: st.Lineage, Compression: st.Compression, Level: st.CompressionLvl}, d, nil
}

// Helper is the helper kingres-backup as a library: the command line is parsed by Main and each command is a method, so that the tests drive them without a process.
type Helper struct {
	DataDir string
	// PrivateKeyFile is the file that holds the private key of a public-key repository for a fetch (--private-key-file); never an environment value.
	PrivateKeyFile string
	Stderr         io.Writer
	// Stdout is where check-archive writes its list (nil: os.Stdout).
	Stdout io.Writer
	Now    func() time.Time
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
//	fetch --restore N [--instance M] [--data-dir D] NAME DEST  the restore_command (NAME is %f and DEST is %p) of the restored instance M; only given by a restore
//
// A push exits 0 only after the repository confirmed the object, and 1 otherwise (PostgreSQL retries it). A fetch exits 0 for a file it fetched and checked, 1 only
// when the repository answered authoritatively that the file does not exist, and 126 for everything else (design 9.2, P14).
func (h *Helper) Main(ctx context.Context, args []string) int {
	if h.Stderr == nil {
		h.Stderr = io.Discard
	}
	if len(args) == 0 {
		fmt.Fprintln(h.Stderr, "usage: kingres-backup push --instance N PATH | fetch --restore N NAME DEST | check-archive --instance N")
		return 2
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(h.Stderr)
	dataDir := fs.String("data-dir", "", "the data directory of kingresd")
	inst := fs.Int("instance", -1, "the instance id (push; fetch: the restored instance)")
	rst := fs.Int("restore", -1, "the restore id (fetch)")
	pkf := fs.String("private-key-file", "", "the file of the private key of a public-key repository (fetch)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *pkf != "" {
		h.PrivateKeyFile = *pkf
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
		return h.FetchFor(ctx, *rst, max(*inst, 0), fs.Arg(0), fs.Arg(1))
	}
	if args[0] == "check-archive" {
		if *inst < 0 || fs.NArg() != 0 {
			fmt.Fprintln(h.Stderr, "usage: kingres-backup check-archive --instance N [--data-dir D]")
			return 2
		}
		return h.CheckArchive(ctx, *inst)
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
	case StateAwaitGroup:
		h.logf(id, "push %s: the group of the instance is not known yet: refused, the segment stays", name)
		return 1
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
	// A segment of another database system must never reach the archive of this lineage (a restore would end there, and the lineage's own segment of that name could never
	// be archived). The first page names its writer; history files name none and are not judged here.
	if sid, ok := FileSystemIdentifier(path, name); ok && sid != st.Lineage.SystemIdentifier {
		h.logf(id, "push %s: refused: the segment was written by the database system %s and this instance archives into the lineage of %s (shard group %d): the archive settings of the instance are wrong; kingresd corrects them when it starts and every five minutes", name, sid, st.Lineage.SystemIdentifier, st.Lineage.GroupID)
		return 1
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
		if errors.Is(err, repo.ErrConflict) {
			// the last segment of a timeline that was left: what the archive holds may be all that any history takes from it
			at, covered, cerr := a.CoveredUpToSwitch(c, path, name, filepath.Join(h.DataDir, "backup"))
			if cerr != nil {
				h.logf(id, "push %s: comparing with the archive up to the switch of its timeline: %v", name, cerr)
			}
			if covered {
				h.clearConflict(id)
				h.logf(id, "push %s: not stored: the archive holds the segment with the same content up to %s, where its timeline was left; what differs after it belongs to no recorded timeline", name, repo.FormatLSN(at))
				return 0
			}
			h.noteConflict(c, a, st, id, name)
		}
		return 1
	}
	h.clearConflict(id)
	if res.AlreadyThere {
		h.logf(id, "push %s: already in the repository with the same content", name)
	} else {
		h.logf(id, "push %s: stored %d bytes as %s", name, res.Bytes, res.Key)
	}
	return 0
}

// ConflictPath is the file that says why the last push of an instance met an object of its name with other content.
func ConflictPath(dataDir string, id int) string {
	return filepath.Join(dataDir, "backup", "instances", fmt.Sprintf("%d.conflict", id))
}

// noteConflict writes what stands in the way of a segment or history file, for the alert of the archiver (package archmon) and the log.
func (h *Helper) noteConflict(ctx context.Context, a Archive, st State, id int, name string) {
	text := fmt.Sprintf("The archive of the lineage %s already holds %s with other content, so this server cannot archive past it.", st.Lineage.Dir(), name)
	if w, err := repo.ParseWALName(name); err == nil && w.Kind == repo.WALHistory {
		text = fmt.Sprintf("The archive of the lineage %s already holds the timeline history file %s with other content, so this server cannot archive past it. A history file names no writer, so it cannot be told here which database system wrote the one in the archive (see the backup guide, \"WAL of another database system in an archive\").", st.Lineage.Dir(), name)
	} else if w, err := repo.ParseWALName(name); err == nil {
		if oi, err := a.existing(ctx, w); err == nil {
			if sid, ok, err := a.ObjectSystemIdentifier(ctx, oi.Key); err == nil && ok && sid != st.Lineage.SystemIdentifier {
				text = fmt.Sprintf("The object %s of the archive was written by the database system %s, not by %s: it is foreign to this lineage and blocks the archive (see the backup guide, \"WAL of another database system in an archive\").", oi.Key, sid, st.Lineage.SystemIdentifier)
			} else if err == nil && ok {
				text = fmt.Sprintf("The object %s of the archive differs from the file of this server, and the same database system wrote both (see the backup guide, \"An archive object with other content\").", oi.Key)
			} else {
				text = fmt.Sprintf("The object %s of the archive differs from the file of this server, and it could not be read to tell which database system wrote it (a server cannot read a repository that is encrypted to a public key; see the backup guide, \"An archive object with other content\").", oi.Key)
			}
		}
	}
	h.logf(id, "push %s: %s", name, text)
	_ = os.WriteFile(ConflictPath(h.DataDir, id), []byte(text), 0o600)
}

func (h *Helper) clearConflict(id int) { _ = os.Remove(ConflictPath(h.DataDir, id)) }

// ReadConflict is the text of the last unresolved conflict of an instance, "" when there is none.
func ReadConflict(dataDir string, id int) string {
	b, err := os.ReadFile(ConflictPath(dataDir, id)) //nolint:gosec // below the data directory of kingresd
	if err != nil {
		return ""
	}
	return string(b)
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

// CheckArchive lists the objects of the lineage of instance id that another database system wrote, and its history files. It only reads. It exits 0 when no segment is
// foreign or unreadable, 3 when one is and 1 when the archive cannot be read.
func (h *Helper) CheckArchive(ctx context.Context, id int) int {
	st, err := ReadState(StatePath(h.DataDir, false, id))
	if err != nil {
		fmt.Fprintf(h.Stderr, "check-archive: %v\n", err)
		return 1
	}
	a, _, err := st.OpenIn(h.DataDir)
	if err != nil {
		fmt.Fprintf(h.Stderr, "check-archive: %v\n", err)
		return 1
	}
	found, n, err := a.Foreigners(ctx)
	if err != nil {
		fmt.Fprintf(h.Stderr, "check-archive: %v\n", err)
		return 1
	}
	code := 0
	for _, f := range found {
		switch {
		case f.History:
			fmt.Fprintf(h.out(), "history  %s\n", f.Key)
		case f.Unread:
			fmt.Fprintf(h.out(), "unread   %s\n", f.Key)
			code = 3
		default:
			fmt.Fprintf(h.out(), "foreign  %s  written by %s\n", f.Key, f.SystemIdentifier)
			code = 3
		}
	}
	if st.Repository.Kind == "directory" {
		left, err := repo.OrphanSidecars(st.Repository.Path, repo.ArchivePrefix(st.Lineage))
		if err != nil {
			fmt.Fprintf(h.Stderr, "check-archive: %v\n", err)
			return 1
		}
		for _, k := range left {
			fmt.Fprintf(h.out(), "sidecar  %s  has no object\n", k)
		}
	}
	fmt.Fprintf(h.out(), "lineage %s: %d segments read\n", st.Lineage.Dir(), n)
	return code
}

func (h *Helper) out() io.Writer {
	if h.Stdout != nil {
		return h.Stdout
	}
	return os.Stdout
}

// Fetch is FetchFor without an instance: a scratch restore, or a restore that was started by a release up to 0.5.6.
func (h *Helper) Fetch(ctx context.Context, id int, name, dest string) int {
	return h.FetchFor(ctx, id, 0, name, dest)
}

// FetchFor is the restore command of restore id, for its restored instance, for the file name, to be written at dest. A segment that another database system than that of
// the lineage wrote is never handed to PostgreSQL: the fetch fails and recovery stops.
func (h *Helper) FetchFor(ctx context.Context, id, instance int, name, dest string) int {
	st, err := ReadState(RestoreStatePath(h.DataDir, id, instance))
	if err != nil {
		h.logf(id, "fetch %s: %v", name, err)
		return ExitFatal
	}
	a, store, err := st.OpenWith(h.DataDir, h.PrivateKeyFile)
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
	if code == ExitOK && st.Lineage.SystemIdentifier != "" {
		// history files name no writer and are not judged; neither is a file whose first bytes are not the first page of a segment
		if sid, ok := FileSystemIdentifier(dest, name); ok && sid != st.Lineage.SystemIdentifier {
			_ = os.Remove(dest)
			h.logf(id, "fetch %s: refused: the segment in the archive of the lineage %s (shard group %d) was written by the database system %s, not by %s: the archive or the state file of this restore is wrong; roll the restore back", name, st.Lineage.Dir(), st.Lineage.GroupID, sid, st.Lineage.SystemIdentifier)
			return ExitFatal
		}
	}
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
