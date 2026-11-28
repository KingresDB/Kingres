// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package keyfile reads and creates the key file of the witness: the base64 of the 32 byte Ed25519 seed and a newline, mode 0600. The
// seed is never returned in an error, a log line or a message; only the public part is ever shown.
package keyfile

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
)

// Generate makes a new key and writes it to path, which must not exist (a witness key is never overwritten: a new key is a new witness).
// It returns the public key only.
func Generate(path string) (ed25519.PublicKey, error) {
	seed := make([]byte, ed25519.SeedSize)
	if _, err := io.ReadFull(rand.Reader, seed); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("the key file cannot be created (it must not exist): %w", err)
	}
	line := []byte(base64.StdEncoding.EncodeToString(seed) + "\n")
	_, werr := f.Write(line)
	if werr == nil {
		werr = f.Sync()
	}
	cerr := f.Close()
	clear(line)
	if werr != nil || cerr != nil {
		os.Remove(path)
		return nil, errors.New("the key file could not be written")
	}
	priv := ed25519.NewKeyFromSeed(seed)
	clear(seed)
	return priv.Public().(ed25519.PublicKey), nil
}

// Load reads the key file. On a system that has file modes it refuses a file that is not a regular file (a link is refused) or that
// group or others can access.
func Load(path string) (ed25519.PrivateKey, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("the key file cannot be read: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("the key file is not a regular file")
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("the key file has the mode %04o, expected 0600: group and others must not have access", fi.Mode().Perm())
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("the key file cannot be read: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 256))
	if err != nil {
		return nil, errors.New("the key file cannot be read")
	}
	defer clear(b)
	s := string(b)
	if n := len(s); n > 0 && s[n-1] == '\n' {
		s = s[:n-1]
	}
	seed, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("the key file does not hold the base64 of a 32 byte seed")
	}
	defer clear(seed)
	return ed25519.NewKeyFromSeed(seed), nil
}
