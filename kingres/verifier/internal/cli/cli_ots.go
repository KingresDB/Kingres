// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/otsproof"
)

// otsMagic is the header of a detached timestamp file of the OpenTimestamps format.
const otsMagic = "\x00OpenTimestamps\x00\x00Proof\x00\xbf\x89\xe2\xe8\x84\xe8\x92\x94"

// maxOTSFile is the largest .ots file read (the fragment limit of the verifier, and the 1 MiB of the writers).
const maxOTSFile = 1 << 20

// maxTableFile is the largest table of block headers read (a line is about 180 bytes).
const maxTableFile = 1 << 20

// parseOTSFile reads the header of a detached timestamp file and returns the digest it stamps and the fragment.
func parseOTSFile(b []byte) (digest [32]byte, fragment []byte, err error) {
	if !bytes.HasPrefix(b, []byte(otsMagic)) {
		return digest, nil, errors.New("not a detached timestamp file (no OpenTimestamps magic)")
	}
	b = b[len(otsMagic):]
	if len(b) < 2+32 || b[0] != 1 {
		return digest, nil, errors.New("the file is truncated or is not version 1")
	}
	if b[1] != 0x08 {
		return digest, nil, fmt.Errorf("the file stamps a digest made with operation 0x%02x: only SHA-256 (0x08) is read here", b[1])
	}
	copy(digest[:], b[2:34])
	return digest, b[34:], nil
}

// parseHeaderTable reads lines "<height> <block id> <160 hex digits>": the table of real headers. Every header is
// parsed for its own proof of work and its double SHA-256 must be the block id.
func parseHeaderTable(text string) (map[uint64][]byte, error) {
	out := map[uint64][]byte{}
	for i, l := range strings.Split(strings.TrimSpace(text), "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		f := strings.Fields(l)
		if len(f) != 3 {
			return nil, fmt.Errorf("line %d: expected HEIGHT ID HEADER", i+1)
		}
		n, err := strconv.ParseUint(f[0], 10, 31)
		if err != nil {
			return nil, fmt.Errorf("line %d: the height: %w", i+1, err)
		}
		raw, err := hex.DecodeString(f[2])
		if err != nil || len(raw) != 80 {
			return nil, fmt.Errorf("line %d: the header is not 160 hex digits", i+1)
		}
		h, err := parseHeader(raw)
		if err != nil {
			return nil, fmt.Errorf("line %d: the header at %d: %w", i+1, n, err)
		}
		var be [32]byte
		for j := range be {
			be[j] = h.Hash[31-j]
		}
		if hex.EncodeToString(be[:]) != f[1] {
			return nil, fmt.Errorf("line %d: the header at %d does not hash to the block id %s", i+1, n, f[1])
		}
		if old, ok := out[n]; ok && !bytes.Equal(old, raw) {
			return nil, fmt.Errorf("line %d: two different headers for height %d", i+1, n)
		}
		out[n] = raw
	}
	return out, nil
}

// runOTS checks one detached OpenTimestamps file offline.
func (e *env) runOTS(args []string) int {
	fs, asJSON := e.newFlagsWithExit("ots", "--proof FILE.ots (--digest HEX | --file FILE) [--headers TABLE ...] [--btc-header HEIGHT:HEX80 ...] [--json]",
		"Check a detached OpenTimestamps file (what the reference client writes and what kingres-ots-run saves) offline. The file must\n"+
			"stamp the digest you name (--digest) or the SHA-256 of the file you give (--file); the operations from the digest are\n"+
			"recomputed here, never taken from the file. Each Bitcoin attestation is checked against the block header YOU supply: --headers\n"+
			"names a table of lines \"HEIGHT BLOCK-ID HEADER-HEX\" (the table of the project, testdata/headers.txt, is one; each line is\n"+
			"checked for its own work and its id), --btc-header gives one header. A header whose merkle root is not the one the tree\n"+
			"reaches, or that is not a mined header, is status 1. A file with no Bitcoin attestation (only pending ones), or with an\n"+
			"attestation for which you gave no header, is status 3: nothing was proved.", exitTextWith3)
	proofPath := fs.String("proof", "", "the .ots file")
	digestHex := fs.String("digest", "", "the SHA-256 the file must stamp, 64 hex digits")
	filePath := fs.String("file", "", "a file whose SHA-256 the proof must stamp")
	var tables, headers logListFlag
	fs.Var(&tables, "headers", "a table of block headers, lines HEIGHT BLOCK-ID HEADER-HEX (repeatable)")
	fs.Var(&headers, "btc-header", "HEIGHT:HEX of a Bitcoin block header (80 bytes, 160 hex digits) you obtained yourself (repeatable)")
	if code, done := e.parseFlags(fs, args); done {
		return code
	}
	const cmd = "ots"
	r := &result{cmd: cmd}
	o := otsRun(r, otsArgs{proof: *proofPath, digest: *digestHex, file: *filePath, tables: tables, headers: headers})
	switch o.kind {
	case outInput:
		return e.inputError(cmd, *asJSON, o.err)
	case outFailed:
		return e.finishFailed(r, *asJSON, o.step, o.err)
	case outIncomplete:
		return e.finishIncomplete(r, *asJSON, o.missing)
	}
	return e.finishOK(r, *asJSON)
}

type otsArgs struct {
	proof, digest, file string
	tables, headers     []string
}

func otsRun(r *result, a otsArgs) outcome {
	if err := requireFlag("proof", a.proof); err != nil {
		return inputOut(err)
	}
	if (a.digest == "") == (a.file == "") {
		return inputOut(errors.New("give exactly one of --digest and --file"))
	}
	var want [32]byte
	if a.digest != "" {
		b, err := hex.DecodeString(a.digest)
		if err != nil || len(b) != 32 || strings.ToLower(a.digest) != a.digest {
			return inputOut(errors.New("--digest is 64 lower case hex digits"))
		}
		copy(want[:], b)
	} else {
		b, err := readArg(a.file, maxFileSize)
		if err != nil {
			return inputOut(err)
		}
		want = sha256.Sum256(b)
	}
	raw, err := readArg(a.proof, maxOTSFile)
	if err != nil {
		return inputOut(err)
	}
	hdrs := map[uint64][]byte{}
	for _, t := range a.tables {
		b, err := readArg(t, maxTableFile)
		if err != nil {
			return inputOut(err)
		}
		m, err := parseHeaderTable(string(b))
		if err != nil {
			return inputOut(fmt.Errorf("--headers %s: %w", t, err))
		}
		for k, v := range m {
			if old, ok := hdrs[k]; ok && !bytes.Equal(old, v) {
				return inputOut(fmt.Errorf("--headers: two different headers for height %d", k))
			}
			hdrs[k] = v
		}
	}
	for _, h := range a.headers {
		m := btcHeaderRE.FindStringSubmatch(h)
		if m == nil {
			return inputOut(fmt.Errorf("--btc-header %q is not HEIGHT:<160 hex digits>", h))
		}
		n, _ := strconv.ParseUint(m[1], 10, 64)
		b, _ := hex.DecodeString(m[2])
		if old, ok := hdrs[n]; ok && !bytes.Equal(old, b) {
			return inputOut(fmt.Errorf("--btc-header: two different headers for height %d", n))
		}
		hdrs[n] = b
	}
	digest, fragment, err := parseOTSFile(raw)
	if err != nil {
		return failedOut("parse", err)
	}
	if digest != want {
		return failedOut("digest", fmt.Errorf("the file stamps %x and not the digest you named (%x)", digest[:8], want[:8]))
	}
	r.ok("digest", fmt.Sprintf("the file stamps the digest %x", digest[:8]))
	atts, err := otsproof.Walk(fragment, digest[:])
	if err != nil {
		return failedOut("walk", err)
	}
	pending := 0
	var best *otsproof.Header
	var bestH uint64
	var missing []string
	for _, at := range atts {
		switch at.Kind {
		case otsproof.Pending:
			pending++
		case otsproof.Bitcoin:
			rawH, ok := hdrs[at.Height]
			if !ok {
				missing = append(missing, strconv.FormatUint(at.Height, 10))
				continue
			}
			h, err := parseHeader(rawH)
			if err != nil {
				return failedOut("header", fmt.Errorf("the header you gave for height %d: %w", at.Height, err))
			}
			if !h.Matches(at.Message) {
				return failedOut("merkle-root", fmt.Errorf("the tree reaches the merkle root %x at height %d and the header you gave for that height has the merkle root %x", at.Message[:8], at.Height, h.MerkleRoot[:8]))
			}
			r.ok(fmt.Sprintf("bitcoin %d", at.Height), fmt.Sprintf("the operation tree from the digest reaches the merkle root %x of the header you gave for block %d, which meets its own target; the digest existed no later than %s (the miner's time field, an error of the order of hours)", h.MerkleRoot[:8], at.Height, h.Time.Format("2006-01-02T15:04:05Z")))
			if best == nil || h.Time.Before(best.Time) {
				best, bestH = h, at.Height
			}
		}
	}
	r.notProved = []string{
		"that the time is true: it is the miner's time field, within hours",
		"that the header is on the best chain (a work check only: you obtained it yourself)",
	}
	r.info = map[string]any{"digest": hex.EncodeToString(digest[:]), "pending": pending}
	if best != nil {
		r.info["earliest_height"] = bestH
		r.headline = fmt.Sprintf("the file proves the digest existed no later than %s (block %d).", best.Time.Format("2006-01-02T15:04:05Z"), bestH)
		if len(missing) > 0 {
			r.notes = append(r.notes, "attestation(s) at height(s) "+strings.Join(missing, ", ")+" had no header and were not checked")
		}
		return outcome{}
	}
	if len(missing) > 0 {
		return incompleteOut("the file reaches Bitcoin attestation(s) at height(s) " + strings.Join(missing, ", ") + " and you gave no header for them: not checked against Bitcoin")
	}
	return incompleteOut(fmt.Sprintf("no Bitcoin attestation yet (%d pending): the calendars had not confirmed when the file was written; upgrade it and check again", pending))
}
