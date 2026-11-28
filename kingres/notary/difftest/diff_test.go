// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package difftest ties the encodings of the verifier (package notaryproof of the verifier module, standard library only) to CometBFT v0.38.26: random
// headers, precommits and validator sets are hashed by both and must give the same bytes. It needs no network. If a move to another CometBFT version
// changes an encoding, this test fails first.
package difftest

import (
	"bytes"
	"crypto/ed25519"
	"math/rand"
	"testing"
	"time"

	"github.com/cometbft/cometbft/crypto"
	ced "github.com/cometbft/cometbft/crypto/ed25519"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	cmtver "github.com/cometbft/cometbft/proto/tendermint/version"
	cmttypes "github.com/cometbft/cometbft/types"

	np "github.com/KingresDB/Kingres/kingres/verifier/notaryproof"
)

func rb(r *rand.Rand, n int) []byte {
	if r.Intn(5) == 0 {
		return nil
	}
	b := make([]byte, n)
	r.Read(b)
	return b
}

func TestDiff(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for i := 0; i < 20000; i++ {
		tm := time.Unix(r.Int63n(4e9), int64(r.Intn(1e9))).UTC()
		if r.Intn(10) == 0 {
			tm = time.Unix(r.Int63n(4e9), 0).UTC()
		}
		bid := cmttypes.BlockID{Hash: rb(r, 32), PartSetHeader: cmttypes.PartSetHeader{Total: uint32(r.Intn(5)), Hash: rb(r, 32)}}
		h := cmttypes.Header{Version: cmtver.Consensus{Block: uint64(r.Intn(20)), App: uint64(r.Intn(3))}, ChainID: []string{"", "c", "kingres-notary-test"}[r.Intn(3)],
			Height: r.Int63n(1<<40) + 1, Time: tm, LastBlockID: bid, LastCommitHash: rb(r, 32), DataHash: rb(r, 32), ValidatorsHash: rb(r, 32), NextValidatorsHash: rb(r, 32),
			ConsensusHash: rb(r, 32), AppHash: rb(r, 32), LastResultsHash: rb(r, 32), EvidenceHash: rb(r, 32), ProposerAddress: rb(r, 20)}
		mine := np.Header{VersionBlock: h.Version.Block, VersionApp: h.Version.App, ChainID: h.ChainID, Height: h.Height, Time: np.Time{Seconds: tm.Unix(), Nanos: int32(tm.Nanosecond())},
			LastBlockID:    np.BlockID{Hash: bid.Hash, PartsTotal: bid.PartSetHeader.Total, PartsHash: bid.PartSetHeader.Hash},
			LastCommitHash: h.LastCommitHash, DataHash: h.DataHash, ValidatorsHash: h.ValidatorsHash, NextValidatorsHash: h.NextValidatorsHash, ConsensusHash: h.ConsensusHash,
			AppHash: h.AppHash, LastResultsHash: h.LastResultsHash, EvidenceHash: h.EvidenceHash, ProposerAddress: h.ProposerAddress}
		if !bytes.Equal(h.Hash(), np.HeaderHash(&mine)) {
			t.Fatalf("header hash differs at %d: %x vs %x", i, h.Hash(), np.HeaderHash(&mine))
		}
		// vote
		round := int32(r.Intn(4))
		if r.Intn(20) == 0 {
			round = int32(r.Intn(1 << 30))
		}
		vbid := cmtproto.BlockID{Hash: rb(r, 32), PartSetHeader: cmtproto.PartSetHeader{Total: uint32(r.Intn(5)), Hash: rb(r, 32)}}
		vt := time.Unix(r.Int63n(4e9), int64(r.Intn(1e9))).UTC()
		v := &cmtproto.Vote{Type: cmtproto.PrecommitType, Height: r.Int63n(1<<40) + 1, Round: round, BlockID: vbid, Timestamp: vt}
		cid := []string{"", "c", "kingres-notary-test"}[r.Intn(3)]
		want := cmttypes.VoteSignBytes(cid, v)
		have := np.VoteSignBytes(cid, v.Height, round, np.BlockID{Hash: vbid.Hash, PartsTotal: vbid.PartSetHeader.Total, PartsHash: vbid.PartSetHeader.Hash}, np.Time{Seconds: vt.Unix(), Nanos: int32(vt.Nanosecond())})
		if !bytes.Equal(want, have) {
			t.Fatalf("vote bytes differ at %d: bid=%+v\n%x\n%x", i, vbid, want, have)
		}
	}
	// validator sets
	for i := 0; i < 2000; i++ {
		n := r.Intn(12) + 1
		var vals []*cmttypes.Validator
		var mine []np.Validator
		for j := 0; j < n; j++ {
			_, pub := func() (ed25519.PrivateKey, ed25519.PublicKey) { pu, pr, _ := ed25519.GenerateKey(r); return pr, pu }()
			var pk crypto.PubKey = ced.PubKey(pub)
			p := int64(r.Intn(4)+1) * int64(r.Intn(1000)+1)
			vals = append(vals, cmttypes.NewValidator(pk, p))
			mine = append(mine, np.Validator{PubKey: pub, Power: p})
		}
		vs := cmttypes.NewValidatorSet(vals)
		if !bytes.Equal(vs.Hash(), np.SetHash(mine)) {
			t.Fatalf("set hash differs at %d", i)
		}
	}
}
