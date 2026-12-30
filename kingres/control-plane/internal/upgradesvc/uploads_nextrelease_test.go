// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradetest"
)

// The sums files of every release have the same names. The files of the next release are accepted while the completed uploads of the last one are still kept, in whichever
// order the two halves of a pair come; a note over other sums stays refused.
func TestTheSumsOfTheNextReleaseReplaceThePairOfTheLastOne(t *testing.T) {
	ctx := context.Background()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyString, fp := upgradetest.KeyOf(pub)
	const sums, note = "kingres-SHA256SUMS-pg18-deb", "kingres-SHA256SUMS-pg18-deb.note"
	pair := func(version string) map[string]string {
		h := sha256.Sum256([]byte(version))
		text := hex.EncodeToString(h[:]) + "  kingres_" + version + "+pg18-1_amd64.deb\n"
		return map[string]string{sums: text, note: string(upgradetest.SignNote([]byte(text), priv))}
	}
	for name, order := range map[string][]string{"the sums first": {sums, note}, "the note first": {note, sums}} {
		t.Run(name, func(t *testing.T) {
			s, _, _, repo, _ := jobService(t)
			if err := repo.PutKey(ctx, KeyRec{Fingerprint: fp, KeyString: keyString, State: "trusted"}); err != nil {
				t.Fatal(err)
			}
			send := func(name, body string) error {
				up, err := s.Uploads.Create(CreateUploadRequest{FileName: name, SizeBytes: int64(len(body))})
				if err != nil {
					return err
				}
				_, err = s.Uploads.Chunk(up.UploadID, 0, int64(len(body)), strings.NewReader(body))
				return err
			}
			for _, v := range []string{"0.6.0", "0.6.1", "0.6.1", "0.6.2"} { // 0.6.1 twice: the same files again
				files := pair(v)
				for _, n := range order {
					if err := send(n, files[n]); err != nil {
						t.Fatalf("%s of %s: %v", n, v, err)
					}
				}
				entries, _, ok := s.signed(ctx)
				if !ok || len(entries) != 1 || entries[0].Name != "kingres_"+v+"+pg18-1_amd64.deb" {
					t.Fatalf("after %s the signed sums are %v %v", v, entries, ok)
				}
			}
			// the halves of two releases do not make a pair
			if err := send(sums, pair("0.6.3")[sums]); err != nil {
				t.Fatal(err)
			}
			if err := send(note, pair("0.6.4")[note]); err == nil || !strings.Contains(err.Error(), "not a signed note over these sums") {
				t.Fatalf("a note over other sums: %v", err)
			}
		})
	}
}
