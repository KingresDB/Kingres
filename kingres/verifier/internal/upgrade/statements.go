// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/release"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
)

// The statements of the project about keys (ADR 0039): signed notes of the same format as the sums note, signed by a key that servers trust now. A
// statement names what it is about, says what it is for in its first line, and has a creation date and a last day, so that an old one cannot be
// replayed for ever (review M3).
//
//	kingres-release-key-endorsement/1        kingres-release-key-retirement/1
//	key: <key string>                        fingerprint: <fingerprint>
//	fingerprint: <fingerprint>               created: YYYY-MM-DD
//	created: YYYY-MM-DD                      not-after: YYYY-MM-DD
//	not-after: YYYY-MM-DD
const (
	endorsementHeader = "kingres-release-key-endorsement/1"
	retirementHeader  = "kingres-release-key-retirement/1"
	dateLayout        = "2006-01-02"
	// MaxStatementDays is the longest validity of a statement.
	MaxStatementDays = 400
)

// Errors of the statements and of the withdrawn keys.
var (
	ErrNoStatement      = errors.New("the statement is not signed by a trusted key that is not retired")
	ErrStatementFor     = errors.New("the statement is not about this key or this purpose")
	ErrStatementExpired = errors.New("the statement is not valid today")
	ErrKeyWithdrawn     = errors.New("the key was retired or was shipped by a package once, and is not added again over the socket")
)

// EndorsementText is the text that the endorsing key signs for key k.
func EndorsementText(k signednote.Key, created, notAfter time.Time) []byte {
	return []byte(endorsementHeader + "\nkey: " + release.VKey(k.Public) + "\nfingerprint: " + Fingerprint(k) +
		"\ncreated: " + created.UTC().Format(dateLayout) + "\nnot-after: " + notAfter.UTC().Format(dateLayout) + "\n")
}

// RetirementText is the text that a trusted key signs to retire the key with the given fingerprint.
func RetirementText(fingerprint string, created, notAfter time.Time) []byte {
	return []byte(retirementHeader + "\nfingerprint: " + fingerprint + "\ncreated: " + created.UTC().Format(dateLayout) +
		"\nnot-after: " + notAfter.UTC().Format(dateLayout) + "\n")
}

func signNote(priv ed25519.PrivateKey, text []byte) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("the private key is not an Ed25519 key")
	}
	pub := priv.Public().(ed25519.PublicKey)
	sig := ed25519.Sign(priv, text)
	line := make([]byte, 4, 4+len(sig))
	binary.BigEndian.PutUint32(line, signednote.KeyID(release.KeyName, pub))
	line = append(line, sig...)
	return append(append([]byte{}, text...), []byte("\n— "+release.KeyName+" "+base64.StdEncoding.EncodeToString(line)+"\n")...), nil
}

// SignEndorsement makes the signed note by which the key of priv endorses the key next, valid from created to notAfter. It is for the release tool and
// for tests; the helper only verifies.
func SignEndorsement(priv ed25519.PrivateKey, next signednote.Key, created, notAfter time.Time) ([]byte, error) {
	return signNote(priv, EndorsementText(next, created, notAfter))
}

// SignRetirement makes the signed note by which the key of priv retires the key with the fingerprint.
func SignRetirement(priv ed25519.PrivateKey, fingerprint string, created, notAfter time.Time) ([]byte, error) {
	return signNote(priv, RetirementText(fingerprint, created, notAfter))
}

// parseValidity reads the last two lines of a statement text and checks the dates against now.
func parseValidity(created, notAfter string, now time.Time) (time.Time, time.Time, error) {
	c, err1 := time.Parse(dateLayout, strings.TrimPrefix(created, "created: "))
	n, err2 := time.Parse(dateLayout, strings.TrimPrefix(notAfter, "not-after: "))
	if err1 != nil || err2 != nil || !strings.HasPrefix(created, "created: ") || !strings.HasPrefix(notAfter, "not-after: ") {
		return c, n, ErrStatementFor
	}
	if n.Before(c) || n.Sub(c) > MaxStatementDays*24*time.Hour {
		return c, n, ErrStatementExpired
	}
	if c.After(now.Add(24*time.Hour)) || now.After(n.Add(48*time.Hour)) {
		return c, n, ErrStatementExpired
	}
	return c, n, nil
}

// verifyStatement parses and verifies a note and returns its text lines and the keys that signed it.
func verifyStatement(note []byte, trusted []signednote.Key) ([]string, []signednote.Key, error) {
	n, err := signednote.Parse(note)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrNoStatement, err)
	}
	signers, err := signednote.Verify(n, trusted)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrNoStatement, err)
	}
	return strings.Split(strings.TrimSuffix(string(n.Text), "\n"), "\n"), signers, nil
}

// checkEndorsement verifies that note endorses key today and returns the fingerprints of the trusted keys that signed it.
func checkEndorsement(note []byte, key signednote.Key, trusted []signednote.Key, now time.Time) ([]string, error) {
	lines, signers, err := verifyStatement(note, trusted)
	if err != nil {
		return nil, err
	}
	if len(lines) != 5 || lines[0] != endorsementHeader {
		return nil, ErrStatementFor
	}
	c, n, err := parseValidity(lines[3], lines[4], now)
	if err != nil && !errors.Is(err, ErrStatementExpired) {
		return nil, err
	}
	// the text must be exactly the canonical text for this key and these dates
	if string(EndorsementText(key, c, n)) != strings.Join(lines, "\n")+"\n" {
		return nil, ErrStatementFor
	}
	if err != nil {
		return nil, err
	}
	var fps []string
	for _, k := range signers {
		fps = append(fps, Fingerprint(k))
	}
	sort.Strings(fps)
	return fps, nil
}

// checkRetirement verifies that note retires the key with fingerprint today. The key itself may not sign its own retirement (a key that is
// compromised would not), so the signer must be another trusted key.
func checkRetirement(note []byte, fingerprint string, trusted []signednote.Key, now time.Time) error {
	lines, signers, err := verifyStatement(note, trusted)
	if err != nil {
		return err
	}
	if len(lines) != 4 || lines[0] != retirementHeader {
		return ErrStatementFor
	}
	c, n, verr := parseValidity(lines[2], lines[3], now)
	if verr != nil && !errors.Is(verr, ErrStatementExpired) {
		return verr
	}
	if string(RetirementText(fingerprint, c, n)) != strings.Join(lines, "\n")+"\n" {
		return ErrStatementFor
	}
	if verr != nil {
		return verr
	}
	for _, k := range signers {
		if Fingerprint(k) != fingerprint {
			return nil
		}
	}
	return ErrNoStatement
}

// withdrawn says that a key was retired (a marker in either directory) or was shipped once (the seen record): the socket does not add it again.
func (s *KeyStore) withdrawn(fp string, local bool) bool {
	paths := []string{filepath.Join(s.AddedDir, fp+".retired"), filepath.Join(s.ShippedDir, fp+".retired")}
	// root may add a key that a package shipped once and dropped (the record of the socket does not bind root); a key that is marked retired needs "keys unretire"
	if s.SeenDir != "" && !local {
		paths = append(paths, filepath.Join(s.SeenDir, fp))
	}
	for _, p := range paths {
		if _, err := os.Lstat(p); err == nil {
			return true
		}
	}
	return false
}

// RecordShipped writes a record for every key that the installed package ships now, so that a key that a later package stops shipping is not added
// again by an old endorsement. The caller holds the lock; it is called before an install and before a key is added.
func (s *KeyStore) RecordShipped() error {
	if s.SeenDir == "" {
		return nil
	}
	all, err := s.Load()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.SeenDir, 0o755); err != nil {
		return err
	}
	for _, k := range all {
		if k.Source != SourceShipped {
			continue
		}
		p := filepath.Join(s.SeenDir, k.Fingerprint)
		if _, err := os.Lstat(p); err == nil {
			continue
		}
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		f.Close()
	}
	return nil
}

// RetireSigned retires a key on the strength of a retirement statement of the project, the only way a retirement comes over the socket. The caller
// holds the lock; the rule that the last trusted key stays is checked here, after the set was read under that lock.
func (s *KeyStore) RetireSigned(fingerprint string, statement []byte) error {
	if !fingerprintRE.MatchString(fingerprint) {
		return ErrKeyUnknown
	}
	trusted, err := s.Trusted()
	if err != nil {
		return err
	}
	if err := checkRetirement(statement, fingerprint, trusted, s.now()); err != nil {
		return err
	}
	err = s.Retire(fingerprint, "statement")
	if errors.Is(err, ErrKeyUnknown) {
		if s.unknownMarkers() >= maxUnknownMarkers {
			return ErrKeyUnknown // the helper keeps a bounded number of retirements of keys it does not know (review P8)
		}
		// a retirement of a key that is not in the set is kept as a marker, so that an endorsement of it shown later is refused (review N9)
		if werr := s.writeNew(fingerprint+".retired", []byte("retired: "+s.now().Format(time.RFC3339)+"\nby: statement\n")); werr != nil && !errors.Is(werr, ErrKeyExists) {
			return werr
		}
		return nil
	}
	return err
}

// Unretire removes the marker of a retirement that root wrote in the added directory. It is a local, root only command; a retirement that a package
// ships is undone by a package.
func (s *KeyStore) Unretire(fingerprint string) error {
	if !fingerprintRE.MatchString(fingerprint) {
		return ErrKeyUnknown
	}
	if _, err := os.Lstat(filepath.Join(s.ShippedDir, fingerprint+".retired")); err == nil {
		return fmt.Errorf("%w: the retirement is shipped by the package", ErrKeyFile)
	}
	if err := os.Remove(filepath.Join(s.AddedDir, fingerprint+".retired")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrKeyUnknown
		}
		return err
	}
	return nil
}

// unknownMarkers counts the markers of retirement in the added directory that belong to no key of the set.
func (s *KeyStore) unknownMarkers() int {
	ents, err := os.ReadDir(s.AddedDir)
	if err != nil {
		return 0
	}
	keys := map[string]bool{}
	var markers []string
	for _, e := range ents {
		if fp, ok := strings.CutSuffix(e.Name(), ".key"); ok {
			keys[fp] = true
		}
	}
	for _, e := range ents {
		if fp, ok := strings.CutSuffix(e.Name(), ".retired"); ok && !keys[fp] {
			markers = append(markers, fp)
		}
	}
	return len(markers)
}
