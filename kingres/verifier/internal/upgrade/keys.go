// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/edkey"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/release"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
)

// The set of trusted release keys (ADR 0037, ADR 0039).
//
//	shipped  ShippedDir/<fingerprint>.key      put there by the package; a package that is installed replaces them
//	         ShippedDir/<fingerprint>.retired  a retirement that the package ships (a signed release can retire a key for every server that installs it)
//	added    AddedDir/<fingerprint>.key        put there by this program: an endorsed key, or a key the local step accepted
//	retired  AddedDir/<fingerprint>.retired    a marker; a retired key verifies nothing and endorses nothing
//	seen     SeenDir/<fingerprint>             a record that a package shipped the key once (append only)
//
// trusted = (shipped + added) - retired. Everything is read only if it is a regular file owned by root that no other user can write, in
// a directory with the same property, and so are the parents of the directory; a file name that is not the fingerprint of the key in it is refused
// when it looks like a key file, and any other name is ignored and reported (Strays). A key that was retired, or that a package ever shipped, is not
// added again over the socket (review M3).
type KeyStore struct {
	ShippedDir string
	AddedDir   string
	SeenDir    string
	// CheckOwner refuses a file or directory that a user other than root could have written. The production value is OwnerRootOnly; a test sets its own.
	CheckOwner func(fs.FileInfo) error
	Now        func() time.Time
}

// Key sources and how an added key got in.
const (
	SourceShipped = "shipped"
	SourceAdded   = "added"
	HowEndorsed   = "endorsed"
	HowLocal      = "local"
)

// KeyInfo is one key of the set and what is known about it.
type KeyInfo struct {
	Fingerprint string         `json:"fingerprint"`
	Source      string         `json:"source"`
	How         string         `json:"how,omitempty"`
	EndorsedBy  string         `json:"endorsed_by,omitempty"`
	Added       string         `json:"added,omitempty"`
	Retired     bool           `json:"retired"`
	Key         signednote.Key `json:"-"`
	KeyString   string         `json:"-"`
}

// Errors of the key set; the helper maps them to the codes of the wire.
var (
	ErrKeyFile      = errors.New("a key file is malformed or not owned by root")
	ErrKeyInvalid   = errors.New("the key is not a release key (Ed25519, canonical, not of small order)")
	ErrKeyUnknown   = errors.New("no such key")
	ErrKeyExists    = errors.New("the key is in the set already")
	ErrKeyCollision = errors.New("another key of the set has the same key id")
	ErrLastKey      = errors.New("this would leave no trusted key")
	ErrFingerprint  = errors.New("the fingerprint is not the fingerprint of the key")
)

var (
	fingerprintRE = regexp.MustCompile(`^[0-9a-f]{64}$`)
	keyFileRE     = regexp.MustCompile(`^([0-9a-f]{64})\.(key|retired)$`)
)

// maxKeyFile bounds a key file, an endorsement and a retirement marker.
const maxKeyFile = 4096

// Fingerprint is the SHA-256 of the 32 byte public key, in lower case hex: what the project publishes next to the key.
func Fingerprint(k signednote.Key) string {
	sum := sha256.Sum256(k.Public)
	return hex.EncodeToString(sum[:])
}

// ParseKeyString reads a key as the project publishes it ("kingres-verify-release+<id>+<base64>"), and refuses a key that cannot be used (edkey).
func ParseKeyString(s string) (signednote.Key, error) {
	k, err := release.ParseKey(s)
	if err != nil {
		return signednote.Key{}, fmt.Errorf("%w: %v", ErrKeyInvalid, err)
	}
	if err := edkey.Check(k.Public); err != nil {
		return signednote.Key{}, fmt.Errorf("%w: %v", ErrKeyInvalid, err)
	}
	// The key string must be the full form, so that the id is checked against the name and the key (ParseKey checks it for the long form only).
	if release.VKey(k.Public) != strings.TrimSpace(s) {
		return signednote.Key{}, fmt.Errorf("%w: give the key string with its key id, as the project publishes it", ErrKeyInvalid)
	}
	return k, nil
}

func (s *KeyStore) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *KeyStore) checkOwner(fi fs.FileInfo) error {
	if s.CheckOwner == nil {
		return OwnerRootOnly(fi)
	}
	return s.CheckOwner(fi)
}

// checkChain refuses a directory whose parents are not directories of root that nobody else can write: a user who can rename a parent can take the
// key directory away (review L7). A link in the path is followed (review N4), the directories of the real path and the directories that hold a link
// are all checked (review P5), and the real path is returned: the later opens use it, not the name with the link.
func (s *KeyStore) checkChain(dir string) (string, error) {
	clean := filepath.Clean(dir)
	real, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %v", ErrKeyFile, dir, err)
	}
	for _, start := range []string{real, clean} {
		for d := start; ; d = filepath.Dir(d) {
			fi, err := os.Lstat(d)
			if err != nil {
				return "", fmt.Errorf("%w: %s: %v", ErrKeyFile, d, err)
			}
			if fi.Mode()&os.ModeSymlink == 0 { // a link is judged by what it leads to, which the walk of the real path covers; its parent is walked here
				if !fi.IsDir() {
					return "", fmt.Errorf("%w: %s is not a directory", ErrKeyFile, d)
				}
				if err := s.checkOwner(fi); err != nil {
					return "", fmt.Errorf("%w: %s: %v", ErrKeyFile, d, err)
				}
			}
			if p := filepath.Dir(d); p == d {
				break
			}
		}
	}
	return real, nil
}

// Limits of a key directory: key files (and the other names) at most maxKeyEntries, markers of retirement at most maxMarkers (they are not counted
// with the key files, so a flood of markers cannot make the directory unreadable, review P8).
const (
	maxKeyEntries = 256
	maxMarkers    = 1024
	// maxUnknownMarkers is how many retirements of keys that are not in the set the helper keeps (a statement for an unknown fingerprint is a marker).
	maxUnknownMarkers = 64
)

// readDir lists the key files of dir and returns the real path of the directory, which the caller uses to read the files. The directory of the added keys
// that does not exist is an empty one (nothing was added yet); the directory of the shipped keys must exist: a package that is installed has it, and a set
// that silently shrinks is not accepted (review L7). The directory is opened once, by its real path, and the opened handle is checked: the same object
// that was checked, owned by root (review P5).
func (s *KeyStore) readDir(dir string, mustExist bool) (string, []string, error) {
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) && !mustExist {
		return dir, nil, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil, fmt.Errorf("%w: %s does not exist", ErrKeyFile, dir)
	}
	if err != nil {
		return "", nil, err
	}
	if !fi.IsDir() {
		return "", nil, fmt.Errorf("%w: %s is not a directory", ErrKeyFile, dir)
	}
	real, err := s.checkChain(dir)
	if err != nil {
		return "", nil, err
	}
	f, err := os.Open(real)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	lfi, err := os.Lstat(real)
	if err != nil || !os.SameFile(opened, lfi) || !opened.IsDir() {
		return "", nil, fmt.Errorf("%w: %s changed while it was checked", ErrKeyFile, dir)
	}
	if err := s.checkOwner(opened); err != nil {
		return "", nil, fmt.Errorf("%w: %s: %v", ErrKeyFile, dir, err)
	}
	ents, err := f.ReadDir(-1)
	if err != nil {
		return "", nil, err
	}
	var names []string
	others, markers := 0, 0
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".retired") {
			markers++
		} else {
			others++
		}
		names = append(names, e.Name())
	}
	if others > maxKeyEntries || markers > maxMarkers {
		return "", nil, fmt.Errorf("%w: %s holds too many entries", ErrKeyFile, dir)
	}
	sort.Strings(names)
	return real, names, nil
}

// readFile reads one file of a key directory (a path below the real path of a directory that readDir returned): a regular file, opened without following
// a link, and the opened descriptor is the object that was checked: the same file, owned by root, not writable by others, small (review P5).
func (s *KeyStore) readFile(path string) ([]byte, error) {
	lfi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !lfi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrKeyFile, path)
	}
	if err := s.checkOwner(lfi); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrKeyFile, path, err)
	}
	f, err := openNoFollow(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrKeyFile, path, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(fi, lfi) {
		return nil, fmt.Errorf("%w: %s changed while it was checked", ErrKeyFile, path)
	}
	if err := s.checkOwner(fi); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrKeyFile, path, err)
	}
	if fi.Size() > maxKeyFile {
		return nil, fmt.Errorf("%w: %s is larger than %d bytes", ErrKeyFile, path, maxKeyFile)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxKeyFile+1))
	if err != nil || len(b) > maxKeyFile {
		return nil, fmt.Errorf("%w: %s cannot be read", ErrKeyFile, path)
	}
	return b, nil
}

// fields reads a file of "name: value" lines (exactly the names given, in this order, at the end an optional set), as text with a final newline.
func fields(b []byte, names ...string) (map[string]string, error) {
	text := string(b)
	if !strings.HasSuffix(text, "\n") || strings.ContainsAny(strings.TrimSuffix(text, "\n"), "\r\x00") {
		return nil, errors.New("not lines that end with a newline")
	}
	out := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		k, v, ok := strings.Cut(line, ": ")
		if !ok || k == "" || v == "" {
			return nil, fmt.Errorf("the line %q is not \"name: value\"", line)
		}
		if _, dup := out[k]; dup {
			return nil, fmt.Errorf("%q is given twice", k)
		}
		allowed := false
		for _, n := range names {
			if n == k {
				allowed = true
			}
		}
		if !allowed {
			return nil, fmt.Errorf("the name %q is not allowed", k)
		}
		out[k] = v
	}
	return out, nil
}

// Load reads the whole set, retired keys included, and checks it as a set: no two keys with the same key id.
func (s *KeyStore) Load() ([]KeyInfo, error) {
	keys, _, err := s.loadAll()
	return keys, err
}

// Strays lists the names in the key directories that are not key files; they are ignored (one stray file must not make the set unreadable, review L8).
func (s *KeyStore) Strays() []string {
	_, strays, _ := s.loadAll()
	return strays
}

func (s *KeyStore) loadAll() ([]KeyInfo, []string, error) {
	var strays []string
	byFP := map[string]*KeyInfo{}
	var order []string
	load := func(dir, source string) error {
		real, names, err := s.readDir(dir, source == SourceShipped)
		if err != nil {
			return err
		}
		for _, n := range names {
			if strings.HasPrefix(n, ".tmp-") {
				continue // what a run that died left; it holds nothing that is trusted
			}
			m := keyFileRE.FindStringSubmatch(n)
			if m == nil {
				strays = append(strays, filepath.Base(dir)+"/"+cleanLine(n))
				continue
			}
			fp, kind := m[1], m[2]
			b, err := s.readFile(filepath.Join(real, n))
			if err != nil {
				return err
			}
			if kind == "retired" {
				if _, err := fields(b, "retired", "by"); err != nil {
					return fmt.Errorf("%w: %s: %v", ErrKeyFile, n, err)
				}
				if byFP[fp] == nil {
					byFP[fp] = &KeyInfo{Fingerprint: fp}
					order = append(order, fp)
				}
				byFP[fp].Retired = true
				continue
			}
			var f map[string]string
			var ks string
			if source == SourceShipped {
				// a shipped file is the key string and nothing else
				ks = strings.TrimSuffix(string(b), "\n")
				f = map[string]string{}
				if !strings.HasSuffix(string(b), "\n") || strings.ContainsAny(ks, "\n\r ") {
					return fmt.Errorf("%w: %s is not one key string and a newline", ErrKeyFile, n)
				}
			} else {
				f, err = fields(b, "key", "added", "how", "endorsed-by")
				if err != nil || f["key"] == "" {
					return fmt.Errorf("%w: %s: %v", ErrKeyFile, n, err)
				}
				ks = f["key"]
			}
			k, err := ParseKeyString(ks)
			if err != nil {
				return fmt.Errorf("%w: %s: %v", ErrKeyFile, n, err)
			}
			if Fingerprint(k) != fp {
				return fmt.Errorf("%w: the name of %s is not the fingerprint of the key in it", ErrKeyFile, n)
			}
			info := byFP[fp]
			if info == nil {
				info = &KeyInfo{Fingerprint: fp}
				byFP[fp] = info
				order = append(order, fp)
			}
			if info.KeyString == "" || source == SourceShipped {
				info.Source, info.How, info.EndorsedBy, info.Added = source, f["how"], f["endorsed-by"], f["added"]
			}
			info.Key, info.KeyString = k, ks
		}
		return nil
	}
	if err := load(s.ShippedDir, SourceShipped); err != nil {
		return nil, nil, err
	}
	if err := load(s.AddedDir, SourceAdded); err != nil {
		return nil, nil, err
	}
	var out []KeyInfo
	seen := map[uint32]string{}
	for _, fp := range order {
		info := byFP[fp]
		if info.KeyString == "" {
			continue // a marker of a key that is not (or no longer) in the set
		}
		if other, dup := seen[info.Key.ID()]; dup && other != fp {
			return nil, nil, fmt.Errorf("%w: %s and %s", ErrKeyCollision, other, fp)
		}
		seen[info.Key.ID()] = fp
		out = append(out, *info)
	}
	return out, strays, nil
}

// Trusted returns the keys that are not retired. An empty set is an error: nothing can be verified.
func (s *KeyStore) Trusted() ([]signednote.Key, error) {
	all, err := s.Load()
	if err != nil {
		return nil, err
	}
	var keys []signednote.Key
	for _, k := range all {
		if !k.Retired {
			keys = append(keys, k.Key)
		}
	}
	if len(keys) == 0 {
		return nil, errors.New("no trusted release key")
	}
	return keys, nil
}

func (s *KeyStore) find(all []KeyInfo, fp string) (KeyInfo, bool) {
	for _, k := range all {
		if k.Fingerprint == fp {
			return k, true
		}
	}
	return KeyInfo{}, false
}

// checkAddable refuses a key that is in the set, or whose key id another key has.
func (s *KeyStore) checkAddable(all []KeyInfo, k signednote.Key, local bool) error {
	for _, o := range all {
		if o.Fingerprint == Fingerprint(k) {
			return ErrKeyExists
		}
		if o.Key.ID() == k.ID() {
			return ErrKeyCollision
		}
	}
	if s.withdrawn(Fingerprint(k), local) {
		return ErrKeyWithdrawn
	}
	return nil
}

// AddEndorsed adds a key that a trusted key that is not retired has endorsed.
func (s *KeyStore) AddEndorsed(keyString string, endorsement []byte) (KeyInfo, error) {
	k, err := ParseKeyString(keyString)
	if err != nil {
		return KeyInfo{}, err
	}
	all, err := s.Load()
	if err != nil {
		return KeyInfo{}, err
	}
	if err := s.checkAddable(all, k, false); err != nil {
		return KeyInfo{}, err
	}
	trusted, err := s.Trusted()
	if err != nil {
		return KeyInfo{}, err
	}
	by, err := checkEndorsement(endorsement, k, trusted, s.now())
	if err != nil {
		return KeyInfo{}, err
	}
	info := KeyInfo{Fingerprint: Fingerprint(k), Source: SourceAdded, How: HowEndorsed, EndorsedBy: strings.Join(by, ","),
		Added: s.now().Format(time.RFC3339), Key: k, KeyString: release.VKey(k.Public)}
	return info, s.writeKey(info)
}

// AddLocal adds a key without an endorsement. It is the local step of decision U8: the caller is the root command, which has shown the
// fingerprint and read it back from the operator. fingerprint must be the fingerprint of the key.
func (s *KeyStore) AddLocal(keyString, fingerprint string) (KeyInfo, error) {
	k, err := ParseKeyString(keyString)
	if err != nil {
		return KeyInfo{}, err
	}
	if !fingerprintRE.MatchString(fingerprint) || fingerprint != Fingerprint(k) {
		return KeyInfo{}, ErrFingerprint
	}
	all, err := s.Load()
	if err != nil {
		return KeyInfo{}, err
	}
	if err := s.checkAddable(all, k, true); err != nil {
		return KeyInfo{}, err
	}
	info := KeyInfo{Fingerprint: Fingerprint(k), Source: SourceAdded, How: HowLocal,
		Added: s.now().Format(time.RFC3339), Key: k, KeyString: release.VKey(k.Public)}
	return info, s.writeKey(info)
}

// Retire marks a key as retired. It is the same again for a key that is retired already. It refuses to retire the last trusted key.
func (s *KeyStore) Retire(fingerprint, by string) error {
	if !fingerprintRE.MatchString(fingerprint) {
		return ErrKeyUnknown
	}
	all, err := s.Load()
	if err != nil {
		return err
	}
	k, ok := s.find(all, fingerprint)
	if !ok {
		return ErrKeyUnknown
	}
	if k.Retired {
		return nil
	}
	left := 0
	for _, o := range all {
		if !o.Retired && o.Fingerprint != fingerprint {
			left++
		}
	}
	if left == 0 {
		return ErrLastKey
	}
	return s.writeNew(fingerprint+".retired", []byte("retired: "+s.now().Format(time.RFC3339)+"\nby: "+cleanLine(by)+"\n"))
}

// cleanLine makes text safe for one line of a record: printable ASCII only.
func cleanLine(s string) string {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s) && len(b) < 64; i++ {
		if s[i] >= 0x21 && s[i] <= 0x7e {
			b = append(b, s[i])
		} else {
			b = append(b, '_')
		}
	}
	if len(b) == 0 {
		return "unknown"
	}
	return string(b)
}

func (s *KeyStore) writeKey(info KeyInfo) error {
	text := "key: " + info.KeyString + "\nadded: " + info.Added + "\nhow: " + info.How + "\n"
	if info.EndorsedBy != "" {
		text += "endorsed-by: " + info.EndorsedBy + "\n"
	}
	return s.writeNew(info.Fingerprint+".key", []byte(text))
}

// writeNew writes a file of the added directory that does not exist yet: to a temporary name, flushed, then linked to the final name (a link fails when the
// name exists, so a file is never replaced), and the directory flushed.
func (s *KeyStore) writeNew(name string, data []byte) error {
	if err := os.MkdirAll(s.AddedDir, 0o755); err != nil {
		return err
	}
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmp := filepath.Join(s.AddedDir, ".tmp-"+hex.EncodeToString(rnd[:]))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Link(tmp, filepath.Join(s.AddedDir, name)); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return ErrKeyExists
		}
		return err
	}
	if d, err := os.Open(s.AddedDir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}
