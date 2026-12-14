// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradestore

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
)

func setKey(b byte) (ed25519.PrivateKey, Key) {
	seed := make([]byte, ed25519.SeedSize)
	seed[0] = b
	priv := ed25519.NewKeyFromSeed(seed)
	return priv, Key{Public: priv.Public().(ed25519.PublicKey)}
}

func setSign(text string, priv ed25519.PrivateKey) []byte {
	k := Key{Public: priv.Public().(ed25519.PublicKey)}
	line := binary.BigEndian.AppendUint32(nil, k.id())
	line = append(line, ed25519.Sign(priv, []byte(text))...)
	return []byte(text + "\n— " + KeyName + " " + base64.StdEncoding.EncodeToString(line) + "\n")
}

func sumLine(name string) string {
	h := sha256.Sum256([]byte(name))
	return fmt.Sprintf("%s  %s\n", hex.EncodeToString(h[:]), name)
}

func TestSumsNames(t *testing.T) {
	for n, want := range map[string]bool{
		"kingres-SHA256SUMS": true, "kingres-SHA256SUMS-pg18-deb": true, "kingres-SHA256SUMS-manifest": true,
		"kingres-SHA256SUMS.note": false, "kingres-SHA256SUMS-pg18-deb.note": false, "kingres-SHA256SUMS-": false,
		"kingres-verify-SHA256SUMS": false, "kingres-charts-SHA256SUMS": false, "x": false,
	} {
		if IsSumsName(n) != want {
			t.Errorf("IsSumsName(%q) = %v", n, !want)
		}
	}
	if !IsNoteName("kingres-SHA256SUMS.note") || !IsNoteName("kingres-SHA256SUMS-pg19-rpm.note") || IsNoteName("kingres-SHA256SUMS-pg19-rpm") || IsNoteName("other.note") {
		t.Error("IsNoteName")
	}
}

func TestSelectSums(t *testing.T) {
	got, err := SelectSums([]string{"a.deb", "kingres-SHA256SUMS", "kingres-SHA256SUMS.note", "kingres-SHA256SUMS-pg18-deb", "kingres-SHA256SUMS-pg18-deb.note", "kingres-SHA256SUMS-manifest", "kingres-SHA256SUMS-manifest.note"})
	if err != nil || strings.Join(got, ",") != "kingres-SHA256SUMS-manifest,kingres-SHA256SUMS-pg18-deb" {
		t.Errorf("the parts win over the legacy file: %v %v", got, err)
	}
	got, err = SelectSums([]string{"kingres-SHA256SUMS", "kingres-SHA256SUMS.note", "a.deb"})
	if err != nil || strings.Join(got, ",") != "kingres-SHA256SUMS" {
		t.Errorf("legacy only: %v %v", got, err)
	}
	if got, err = SelectSums([]string{"a.deb"}); err != nil || len(got) != 0 {
		t.Errorf("none: %v %v", got, err)
	}
	if _, err = SelectSums([]string{"kingres-SHA256SUMS-pg18-deb"}); err == nil {
		t.Error("a part without its note")
	}
	if _, err = SelectSums([]string{"kingres-SHA256SUMS-pg18-deb.note", "kingres-SHA256SUMS-manifest", "kingres-SHA256SUMS-manifest.note"}); err == nil {
		t.Error("a note without its part")
	}
}

func TestVerifySetJoinsPartsAndRefusesWhatDoesNotFit(t *testing.T) {
	priv, key := setKey(1)
	otherPriv, _ := setKey(2)
	deb, man := sumLine("a.deb")+sumLine("b.deb"), sumLine("kingres-upgrade-1.0.0.json")
	parts := []Signed{
		{Name: "kingres-SHA256SUMS-pg18-deb", Sums: []byte(deb), Note: setSign(deb, priv)},
		{Name: "kingres-SHA256SUMS-manifest", Sums: []byte(man), Note: setSign(man, priv)},
	}
	set, err := VerifySet(parts, []Key{key})
	if err != nil || len(set.Entries) != 3 || len(set.Signers) != 1 {
		t.Fatalf("%+v %v", set, err)
	}
	if _, ok := Find(set.Entries, "kingres-upgrade-1.0.0.json"); !ok {
		t.Error("the entries are the union")
	}
	got, err := set.PartsFor("b.deb", "kingres-upgrade-1.0.0.json", "a.deb")
	if err != nil || len(got) != 2 || got[0].Name != "kingres-SHA256SUMS-pg18-deb" || got[1].Name != "kingres-SHA256SUMS-manifest" {
		t.Errorf("PartsFor: %v %v", got, err)
	}
	if _, err := set.PartsFor("c.deb"); err == nil {
		t.Error("a file that no part lists")
	}
	dup := []Signed{parts[0], {Name: "kingres-SHA256SUMS-x", Sums: []byte(sumLine("a.deb")), Note: setSign(sumLine("a.deb"), priv)}}
	if _, err := VerifySet(dup, []Key{key}); err == nil || !strings.Contains(err.Error(), "exactly one part") {
		t.Errorf("a duplicate across parts: %v", err)
	}
	bad := []Signed{parts[0], {Name: parts[1].Name, Sums: parts[1].Sums, Note: setSign(man, otherPriv)}}
	if _, err := VerifySet(bad, []Key{key}); err == nil || !strings.Contains(err.Error(), parts[1].Name) {
		t.Errorf("a part signed by another key: %v", err)
	}
	if _, err := VerifySet([]Signed{{Name: parts[0].Name, Sums: parts[0].Sums, Note: setSign(man, priv)}}, []Key{key}); err == nil {
		t.Error("a note over other text")
	}
	if _, err := VerifySet(nil, []Key{key}); err == nil {
		t.Error("no part")
	}
}

func TestOnlyTheKnownPartNamesAreSums(t *testing.T) {
	for _, n := range []string{"kingres-SHA256SUMS", "kingres-SHA256SUMS-pg18-deb", "kingres-SHA256SUMS-pg19-rpm", "kingres-SHA256SUMS-pg18-image", "kingres-SHA256SUMS-manifest"} {
		if !IsSumsName(n) {
			t.Errorf("%s is a sums name", n)
		}
	}
	for _, n := range []string{"kingres-SHA256SUMS-x", "kingres-SHA256SUMS-pg18-deb.note", "kingres-SHA256SUMS-pg1-deb", "kingres-SHA256SUMS-pg18-exe", "kingres-SHA256SUMS-", "kingres-SHA256SUMS-manifest-2"} {
		if IsSumsName(n) {
			t.Errorf("%s is not a sums name", n)
		}
	}
	// a junk asset next to a legacy file does not hide it
	got, err := SelectSums([]string{"kingres-SHA256SUMS", "kingres-SHA256SUMS.note", "kingres-SHA256SUMS-evil", "kingres-SHA256SUMS-evil.note"})
	if err != nil || len(got) != 1 || got[0] != "kingres-SHA256SUMS" {
		t.Errorf("SelectSums with a junk part: %v %v", got, err)
	}
}
