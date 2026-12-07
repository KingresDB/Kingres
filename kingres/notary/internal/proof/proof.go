// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package proof builds registration proofs (package notaryproof of the verifier module) from a CometBFT node: the entry of the registry as of
// the state after block H-1 with its audit path, and the header, commit and validator set of block H, which a light client checks without
// the notary.
package proof

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/cometbft/cometbft/libs/bytes"
	rpcclient "github.com/cometbft/cometbft/rpc/client"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"

	"github.com/KingresDB/Kingres/kingres/notary/internal/app"
	"github.com/KingresDB/Kingres/kingres/verifier/notaryproof"
)

// Source is the part of a CometBFT RPC client the builder needs (the in-process client and the HTTP client both have it).
type Source interface {
	Status(ctx context.Context) (*ctypes.ResultStatus, error)
	ABCIQueryWithOptions(ctx context.Context, path string, data bytes.HexBytes, opts rpcclient.ABCIQueryOptions) (*ctypes.ResultABCIQuery, error)
	Commit(ctx context.Context, height *int64) (*ctypes.ResultCommit, error)
	Validators(ctx context.Context, height *int64, page, perPage *int) (*ctypes.ResultValidators, error)
}

// ErrNotYet is returned when no proof with the wanted registered size exists yet within the wait.
var ErrNotYet = errors.New("the notary has not registered that size yet")

// Build makes the proof of origin. The state it proves is the one after block H-1 where H is the newest block with a commit, so the proof
// is available one block after a registration. With minSize > 0 it waits (up to wait) until the registered size is at least minSize.
func Build(ctx context.Context, src Source, origin string, minSize uint64, wait time.Duration) (*notaryproof.Proof, error) {
	deadline := time.Now().Add(wait)
	var last error = ErrNotYet
	for {
		p, err := buildOnce(ctx, src, origin, minSize)
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, ErrNotYet) {
			return nil, err
		}
		last = err
		if time.Now().After(deadline) {
			return nil, last
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func buildOnce(ctx context.Context, src Source, origin string, minSize uint64) (*notaryproof.Proof, error) {
	st, err := src.Status(ctx)
	if err != nil {
		return nil, err
	}
	l := st.SyncInfo.LatestBlockHeight
	if l < 2 {
		return nil, fmt.Errorf("%w: the chain is at height %d", ErrNotYet, l)
	}
	q, err := src.ABCIQueryWithOptions(ctx, "/entry", []byte(origin), rpcclient.ABCIQueryOptions{Height: l - 1})
	if err != nil {
		return nil, err
	}
	if q.Response.Code == 1 {
		// the state of that height is not kept (above the last height, or this node was restarted and keeps only the latest): one block later it is
		return nil, fmt.Errorf("%w: %s", ErrNotYet, q.Response.Log)
	}
	if q.Response.Code != 0 {
		return nil, fmt.Errorf("the notary answers: %s", q.Response.Log)
	}
	var ans app.EntryAnswer
	if err := json.Unmarshal(q.Response.Value, &ans); err != nil {
		return nil, err
	}
	var size struct {
		State struct {
			Size uint64 `json:"size"`
		} `json:"state"`
	}
	if i := indexAfterOrigin(ans.Leaf, origin); i > 0 {
		_ = json.Unmarshal(ans.Leaf[i:], &size)
	}
	if size.State.Size < minSize {
		return nil, fmt.Errorf("%w: it holds size %d of %q at height %d", ErrNotYet, size.State.Size, origin, l-1)
	}
	hdr := l
	c, err := src.Commit(ctx, &hdr)
	if err != nil {
		return nil, err
	}
	if c.Header.Height != l || c.Commit.Height != l {
		return nil, errors.New("the node answered for another height")
	}
	var vals []*cmttypes.Validator
	for page := 1; ; page++ {
		pg, per := page, 100
		vr, err := src.Validators(ctx, &hdr, &pg, &per)
		if err != nil {
			return nil, err
		}
		vals = append(vals, vr.Validators...)
		if len(vals) >= vr.Total || len(vr.Validators) == 0 {
			break
		}
	}
	p := &notaryproof.Proof{Format: notaryproof.Format, ChainID: c.Header.ChainID, Origin: origin,
		Registry: notaryproof.Registry{Leaf: ans.Leaf, Index: ans.Index, Size: ans.Size, Path: ans.Path},
		Header:   convertHeader(c.Header), Commit: convertCommit(c.Commit)}
	for _, v := range vals {
		if v.PubKey.Type() != "ed25519" {
			return nil, fmt.Errorf("a validator has a key of type %q; the proof format knows Ed25519 only", v.PubKey.Type())
		}
		p.Validators = append(p.Validators, notaryproof.Validator{PubKey: v.PubKey.Bytes(), Power: v.VotingPower})
	}
	if string(p.Header.AppHash) == "" {
		return nil, errors.New("the header has no application hash")
	}
	return p, nil
}

// indexAfterOrigin is the offset of the JSON in a leaf: "L", 0, origin, 0.
func indexAfterOrigin(leaf []byte, origin string) int {
	n := 2 + len(origin) + 1
	if len(leaf) <= n {
		return 0
	}
	return n
}

func toTime(t time.Time) notaryproof.Time {
	return notaryproof.Time{Seconds: t.Unix(), Nanos: int32(t.Nanosecond())} //nolint:gosec // below 1e9
}

func convertBlockID(b cmttypes.BlockID) notaryproof.BlockID {
	return notaryproof.BlockID{Hash: b.Hash, PartsTotal: b.PartSetHeader.Total, PartsHash: b.PartSetHeader.Hash}
}

func convertHeader(h *cmttypes.Header) notaryproof.Header {
	return notaryproof.Header{VersionBlock: h.Version.Block, VersionApp: h.Version.App, ChainID: h.ChainID, Height: h.Height, Time: toTime(h.Time),
		LastBlockID: convertBlockID(h.LastBlockID), LastCommitHash: h.LastCommitHash, DataHash: h.DataHash, ValidatorsHash: h.ValidatorsHash,
		NextValidatorsHash: h.NextValidatorsHash, ConsensusHash: h.ConsensusHash, AppHash: h.AppHash, LastResultsHash: h.LastResultsHash,
		EvidenceHash: h.EvidenceHash, ProposerAddress: h.ProposerAddress}
}

func convertCommit(c *cmttypes.Commit) notaryproof.Commit {
	out := notaryproof.Commit{Height: c.Height, Round: c.Round, BlockID: convertBlockID(c.BlockID)}
	for _, s := range c.Signatures {
		out.Signatures = append(out.Signatures, notaryproof.CommitSig{Flag: int(s.BlockIDFlag), Address: s.ValidatorAddress, Time: toTime(s.Timestamp), Signature: s.Signature})
	}
	return out
}
