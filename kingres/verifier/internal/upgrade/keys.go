// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/edkey"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/release"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/safefile"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
)

// The set of trusted release keys (ADR 0037, ADR 0039).
//
//	shipped  ShippedDir/<fingerprint>.key   put there by the package; a package that is installed replaces them
//	added    AddedDir/<fingerprint>.key     put there by this program: an endorsed key, or a key the local step accepted
//	retired  AddedDir/<fingerprint>.retired a marker; a retired key verifies nothing and endorses nothing
//
// trusted = (shipped + added) - retired. Everything is read only if it is a regular file owned by root that no other user can write, in
// a directory with the same property; a file name that is not the fingerprint of the key in it is refused.
type KeyStore struct {
	ShippedDir string
	AddedDir   string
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
	ErrKeyFile        = errors.New("a key file is malformed or not owned by root")
	ErrKeyInvalid     = errors.New("the key is not a release key (Ed25519, canonical, not of small order)")
	ErrNoEndorsement  = errors.New("the endorsement is not signed by a trusted key that is not retired")
	ErrEndorsementFor = errors.New("the endorsement is not for this key")
	ErrKeyUnknown     = errors.New("no such key")
	ErrKeyExists      = errors.New("the key is in the set already")
	ErrKeyCollision   = errors.New("another key of the set has the same key id")
	ErrLastKey        = errors.New("this would leave no trusted key")
	ErrFingerprint    = errors.New("the fingerprint is not the fingerprint of the key")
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

// readDir lists the key files of dir. A directory that does not exist is an empty one (nothing was added yet).
func (s *KeyStore) readDir(dir string) ([]string, error) {
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%w: %s is not a directory", ErrKeyFile, dir)
	}
	if err := s.checkOwner(fi); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrKeyFile, dir, err)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if len(ents) > 256 {
		return nil, fmt.Errorf("%w: %s holds more than 256 entries", ErrKeyFile, dir)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names, nil
}

// readFile reads one file of a key directory: owned by root, not a link, regular, small.
func (s *KeyStore) readFile(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrKeyFile, path)
	}
	if err := s.checkOwner(fi); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrKeyFile, path, err)
	}
	b, err := safefile.ReadArg(path, maxKeyFile)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrKeyFile, path, err)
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
	byFP := map[string]*KeyInfo{}
	var order []string
	load := func(dir, source string) error {
		names, err := s.readDir(dir)
		if err != nil {
			return err
		}
		for _, n := range names {
			if strings.HasPrefix(n, ".tmp-") {
				continue // what a run that died left; it holds nothing that is trusted
			}
			m := keyFileRE.FindStringSubmatch(n)
			if m == nil {
				return fmt.Errorf("%w: %s has the file %q, which is not <fingerprint>.key or .retired", ErrKeyFile, dir, n)
			}
			fp, kind := m[1], m[2]
			b, err := s.readFile(filepath.Join(dir, n))
			if err != nil {
				return err
			}
			if kind == "retired" {
				if _, err := fields(b, "retired", "by"); err != nil {
					return fmt.Errorf("%w: %s: %v", ErrKeyFile, n, err)
				}
				if source == SourceShipped {
					return fmt.Errorf("%w: %s: a package does not ship a retirement", ErrKeyFile, n)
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
		return nil, err
	}
	if err := load(s.AddedDir, SourceAdded); err != nil {
		return nil, err
	}
	var out []KeyInfo
	seen := map[uint32]string{}
	for _, fp := range order {
		info := byFP[fp]
		if info.KeyString == "" {
			continue // a marker of a key that is not (or no longer) in the set
		}
		if other, dup := seen[info.Key.ID()]; dup && other != fp {
			return nil, fmt.Errorf("%w: %s and %s", ErrKeyCollision, other, fp)
		}
		seen[info.Key.ID()] = fp
		out = append(out, *info)
	}
	return out, nil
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

// The endorsement of a key (a key transition statement): a signed note whose text is these three lines, signed by a key that is trusted now.
const endorsementHeader = "kingres-release-key-endorsement/1"

// EndorsementText is the text that the endorsing key signs for key k.
func EndorsementText(k signednote.Key) []byte {
	return []byte(endorsementHeader + "\nkey: " + release.VKey(k.Public) + "\nfingerprint: " + Fingerprint(k) + "\n")
}

// checkEndorsement verifies that note endorses key and returns the fingerprints of the trusted keys that signed it.
func checkEndorsement(note []byte, key signednote.Key, trusted []signednote.Key) ([]string, error) {
	n, err := signednote.Parse(note)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNoEndorsement, err)
	}
	signers, err := signednote.Verify(n, trusted)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNoEndorsement, err)
	}
	if !bytes.Equal(n.Text, EndorsementText(key)) {
		return nil, ErrEndorsementFor
	}
	var fps []string
	for _, k := range signers {
		fps = append(fps, Fingerprint(k))
	}
	sort.Strings(fps)
	return fps, nil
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
func (s *KeyStore) checkAddable(all []KeyInfo, k signednote.Key) error {
	for _, o := range all {
		if o.Fingerprint == Fingerprint(k) {
			return ErrKeyExists
		}
		if o.Key.ID() == k.ID() {
			return ErrKeyCollision
		}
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
	if err := s.checkAddable(all, k); err != nil {
		return KeyInfo{}, err
	}
	trusted, err := s.Trusted()
	if err != nil {
		return KeyInfo{}, err
	}
	by, err := checkEndorsement(endorsement, k, trusted)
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
	if err := s.checkAddable(all, k); err != nil {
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

// SignEndorsement makes the signed note by which the key of priv endorses the key next: the text of EndorsementText, a blank line and one signature
// line, in the format of the release's own notes. It is for the release tool and for tests; the helper only verifies.
func SignEndorsement(priv ed25519.PrivateKey, next signednote.Key) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("the private key is not an Ed25519 key")
	}
	text := EndorsementText(next)
	pub := priv.Public().(ed25519.PublicKey)
	sig := ed25519.Sign(priv, text)
	line := make([]byte, 4, 4+len(sig))
	binary.BigEndian.PutUint32(line, signednote.KeyID(release.KeyName, pub))
	line = append(line, sig...)
	return append(append([]byte{}, text...), []byte("\n— "+release.KeyName+" "+base64.StdEncoding.EncodeToString(line)+"\n")...), nil
}
