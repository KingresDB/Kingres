// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/anchortest"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/otsproof"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/testdir"
)

// otsFile is a detached timestamp file: the magic, version 1, SHA-256, the digest and the fragment.
func otsFile(digest [32]byte, fragment []byte) []byte {
	b := append([]byte(otsMagic), 1, 0x08)
	b = append(b, digest[:]...)
	return append(b, fragment...)
}

// tableLine is a line of a table of headers for a header made by anchortest (easy work, so easyHeaders is needed).
func tableLine(t *testing.T, height uint64, h []byte) string {
	t.Helper()
	p, err := parseHeader(h)
	if err != nil {
		t.Fatal(err)
	}
	var be [32]byte
	for i := range be {
		be[i] = p.Hash[31-i]
	}
	return fmt.Sprintf("%d %s %s\n", height, hex.EncodeToString(be[:]), hex.EncodeToString(h))
}

type otsCase struct {
	dir      string
	proof    string
	digest   [32]byte
	root     [32]byte
	header   []byte
	height   uint64
	table    string
	tableTxt string
}

func newOTSCase(t *testing.T) *otsCase {
	easyHeaders(t)
	c := &otsCase{dir: testdir.New(t), digest: sha256.Sum256([]byte("a checkpoint text")), height: 978834}
	frag, root := anchortest.Fragment(c.digest, []byte("nonce"), []byte("sibling"), anchortest.BitcoinAttestation(c.height))
	c.root = root
	c.header = anchortest.Header(root, time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC), 0x207fffff)
	c.proof = writeTemp(t, c.dir, "p.ots", string(otsFile(c.digest, frag)))
	c.tableTxt = tableLine(t, c.height, c.header)
	c.table = writeTemp(t, c.dir, "headers.txt", c.tableTxt)
	return c
}

func (c *otsCase) args(more ...string) []string {
	return append([]string{"ots", "--proof", c.proof, "--digest", hex.EncodeToString(c.digest[:])}, more...)
}

func TestOTSVerifiesAFileAgainstTheHeaderOfTheAuditor(t *testing.T) {
	c := newOTSCase(t)
	out := wantRun(t, 0, c.args("--headers", c.table), "VERIFIED:", "bitcoin 978834", "no later than 2026-12-06T08:00:00Z", "not proved: ", "best chain")
	if strings.Contains(out, "INCOMPLETE") {
		t.Fatal(out)
	}
	// the header may come from --btc-header as well
	wantRun(t, 0, c.args("--btc-header", fmt.Sprintf("%d:%s", c.height, hex.EncodeToString(c.header))), "VERIFIED:")
	// --file: the digest is the SHA-256 of a file
	data := writeTemp(t, c.dir, "note.txt", "a checkpoint text")
	wantRun(t, 0, []string{"ots", "--proof", c.proof, "--file", data, "--headers", c.table}, "VERIFIED:")
	wantRun(t, 0, c.args("--headers", c.table, "--json"), `"verified": true`, `"earliest_height": 978834`)
}

func TestOTSRefusesWhatDoesNotMatch(t *testing.T) {
	c := newOTSCase(t)
	// another digest
	other := sha256.Sum256([]byte("another text"))
	wantRun(t, 1, []string{"ots", "--proof", c.proof, "--digest", hex.EncodeToString(other[:]), "--headers", c.table}, "FAILED", "not the digest you named")
	// a header of another merkle root at the height
	h2 := anchortest.Header(sha256.Sum256([]byte("other root")), time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC), 0x207fffff)
	bad := writeTemp(t, c.dir, "bad.txt", tableLine(t, c.height, h2))
	wantRun(t, 1, c.args("--headers", bad), "merkle root")
	// a header that is not mined (changed nonce) is refused as an input of the auditor
	h3 := append([]byte(nil), c.header...)
	h3[0] ^= 0x40
	h3[76] ^= 0xff
	wantRun(t, 1, c.args("--btc-header", fmt.Sprintf("%d:%s", c.height, hex.EncodeToString(h3))), "header")
	// a table line whose id is not the hash of its header is an input error, status 2
	f := strings.Fields(c.tableTxt)
	wrong := writeTemp(t, c.dir, "wrong.txt", f[0]+" "+strings.Repeat("0", 64)+" "+f[2]+"\n")
	wantRun(t, 2, c.args("--headers", wrong), "block id")
	// two different headers for one height
	wantRun(t, 2, c.args("--headers", c.table, "--btc-header", fmt.Sprintf("%d:%s", c.height, hex.EncodeToString(h2))), "two different headers")
	// the file is not a timestamp file
	junk := writeTemp(t, c.dir, "junk.ots", "junk")
	wantRun(t, 1, []string{"ots", "--proof", junk, "--digest", hex.EncodeToString(c.digest[:]), "--headers", c.table}, "magic")
}

func TestOTSSaysIncompleteWhenNothingWasProved(t *testing.T) {
	c := newOTSCase(t)
	// no header for the height: status 3, never VERIFIED
	wantRun(t, 3, c.args(), "INCOMPLETE", "978834")
	// a file with only a pending attestation
	frag, _ := anchortest.Fragment(c.digest, []byte("nonce"), []byte("sibling"), anchortest.PendingAttestation("https://alice.btc.calendar.opentimestamps.org"))
	pend := writeTemp(t, c.dir, "pend.ots", string(otsFile(c.digest, frag)))
	wantRun(t, 3, []string{"ots", "--proof", pend, "--digest", hex.EncodeToString(c.digest[:]), "--headers", c.table}, "INCOMPLETE", "no Bitcoin attestation yet (1 pending)")
}

func TestOTSUsage(t *testing.T) {
	c := newOTSCase(t)
	wantRun(t, 2, []string{"ots"}, "--proof")
	wantRun(t, 2, []string{"ots", "--proof", c.proof}, "exactly one of")
	wantRun(t, 2, []string{"ots", "--proof", c.proof, "--digest", "AB"}, "64 lower case hex")
	wantRun(t, 2, []string{"ots", "--proof", filepath.Join(c.dir, "missing"), "--digest", hex.EncodeToString(c.digest[:])})
	wantRun(t, 2, c.args("--btc-header", "x"), "HEIGHT")
	if _, err := os.Stat(c.proof); err != nil {
		t.Fatal(err)
	}
	// the header table of the project parses with the verifier's own code (every real row checked for work and id)
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "control-plane", "internal", "anchor", "ots", "testdata", "headers.txt"))
	if err != nil {
		t.Skip("the control plane is not beside the verifier here")
	}
	m, err := parseHeaderTable(string(b))
	if err != nil || len(m) < 7 {
		t.Fatalf("%d rows: %v", len(m), err)
	}
	if _, err := otsproof.ParseHeader(m[0]); err != nil {
		t.Fatal(err)
	}
}
