// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/release"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
)

// A signed list of registry digests (kingres-image-digests, first line the marker) is not the checksums of a release: the reader of the sums that a helper or a program uses to find files
// refuses it, even though its signature is good; normal sums still verify.
func TestVerifySumsRefusesASignedListOfImageDigests(t *testing.T) {
	priv := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	key, err := release.ParseKey(release.VKey(priv.Public().(ed25519.PublicKey)))
	if err != nil {
		t.Fatal(err)
	}
	keys := []signednote.Key{key}
	h := sha256.Sum256([]byte("a package"))
	normal := hex.EncodeToString(h[:]) + "  kingres_0.4.0+pg18-1_amd64.deb\n"
	m := sha256.Sum256([]byte(release.ImageDigestsMarkerText))
	list := hex.EncodeToString(m[:]) + "  " + release.ImageDigestsMarker + "\n" + normal
	sign := func(text string) []byte {
		n, err := release.Sign(priv, []byte(text))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if es, _, err := VerifySums([]byte(normal), sign(normal), keys); err != nil || len(es) != 1 {
		t.Fatalf("normal sums: %v %v", es, err)
	}
	_, _, err = VerifySums([]byte(list), sign(list), keys)
	if err == nil || !strings.Contains(err.Error(), "registry digests") {
		t.Fatalf("a signed digest list was accepted as sums: %v", err)
	}
}
