// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	rpcclient "github.com/cometbft/cometbft/rpc/client"
	cmttypes "github.com/cometbft/cometbft/types"

	"github.com/KingresDB/Kingres/kingres/notary/internal/proof"
	"github.com/KingresDB/Kingres/kingres/notary/registry"
)

// The local HTTP API of a node. It has no authentication and listens on the loopback interface; whoever can reach it can submit
// transactions (which the registry verifies: a submission needs a note signed by the log's key) and read proofs (which are public).
//
//	GET  /v1/status                         chain id, heights, application hash, validator address
//	GET  /v1/logs                           the registered logs
//	GET  /v1/proof?origin=O[&min_size=N][&wait=30s]   a registration proof of the log O
//	POST /v1/tx                             a transaction (JSON); answers when it is in a block
func (i *Instance) startAPI(addr string) error {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", i.handleStatus)
	mux.HandleFunc("GET /v1/logs", i.handleLogs)
	mux.HandleFunc("GET /v1/state", i.handleState)
	mux.HandleFunc("GET /v1/proof", i.handleProof)
	mux.HandleFunc("POST /v1/tx", i.handleTx)
	i.api = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 90 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	i.APIAddr = l.Addr()
	go func() { _ = i.api.Serve(l) }()
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func (i *Instance) handleStatus(w http.ResponseWriter, r *http.Request) {
	st, err := i.Client.Status(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"chain_id": st.NodeInfo.Network, "node_id": st.NodeInfo.ID(), "height": st.SyncInfo.LatestBlockHeight, "app_hash": st.SyncInfo.LatestAppHash.String(),
		"catching_up": st.SyncInfo.CatchingUp, "validator_address": st.ValidatorInfo.Address.String(), "voting_power": st.ValidatorInfo.VotingPower,
		"app_height": i.App.Height()})
}

func (i *Instance) handleLogs(w http.ResponseWriter, r *http.Request) {
	q, err := i.Client.ABCIQueryWithOptions(r.Context(), "/logs", nil, rpcclient.ABCIQueryOptions{})
	if err != nil || q.Response.Code != 0 {
		fail(w, http.StatusInternalServerError, "the notary has no state yet")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(q.Response.Value)
}

func (i *Instance) handleProof(w http.ResponseWriter, r *http.Request) {
	origin := r.URL.Query().Get("origin")
	if origin == "" || len(origin) > 512 {
		fail(w, http.StatusBadRequest, "origin is required")
		return
	}
	var minSize uint64
	if s := r.URL.Query().Get("min_size"); s != "" {
		n, err := strconv.ParseUint(s, 10, 62)
		if err != nil {
			fail(w, http.StatusBadRequest, "min_size is not a number")
			return
		}
		minSize = n
	}
	wait := time.Duration(0)
	if s := r.URL.Query().Get("wait"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d < 0 || d > time.Minute {
			fail(w, http.StatusBadRequest, "wait is a duration up to 1m")
			return
		}
		wait = d
	}
	if !i.acquire(i.proofSem, w) {
		return
	}
	defer func() { <-i.proofSem }()
	ctx, cancel := context.WithTimeout(r.Context(), wait+20*time.Second)
	defer cancel()
	p, err := proof.Build(ctx, i.Client, origin, minSize, wait)
	switch {
	case errors.Is(err, proof.ErrNotYet):
		fail(w, http.StatusNotFound, err.Error())
	case err != nil:
		fail(w, http.StatusBadGateway, err.Error())
	default:
		writeJSON(w, http.StatusOK, p)
	}
}

func (i *Instance) handleTx(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, registry.MaxTxSize+1))
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "the transaction is too large")
		return
	}
	if !i.acquire(i.txSem, w) {
		return
	}
	defer func() { <-i.txSem }()
	res := i.App.CheckLatest(body)
	if !res.OK() {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"code": res.Code, "log": res.Log, "data": res.Data})
		return
	}
	if res.Kind == "noop" {
		// an idempotent repeat is a success that needs no block
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "log": res.Log, "noop": true})
		return
	}
	cr, err := i.Client.BroadcastTxCommit(r.Context(), cmttypes.Tx(body))
	if err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	code, log := cr.TxResult.Code, cr.TxResult.Log
	if cr.CheckTx.Code != 0 {
		code, log = cr.CheckTx.Code, cr.CheckTx.Log
	}
	writeJSON(w, http.StatusOK, map[string]any{"code": code, "log": log, "height": cr.Height, "hash": cr.Hash.String()})
}

// handleState answers the state hash of a height (the last one when the height is not given): nodes of one network must give the same.
func (i *Instance) handleState(w http.ResponseWriter, r *http.Request) {
	var h int64
	if s := r.URL.Query().Get("height"); s != "" {
		n, err := strconv.ParseInt(s, 10, 62)
		if err != nil || n < 0 {
			fail(w, http.StatusBadRequest, "height is not a number")
			return
		}
		h = n
	}
	q, err := i.Client.ABCIQueryWithOptions(r.Context(), "/state", nil, rpcclient.ABCIQueryOptions{Height: h})
	if err != nil || q.Response.Code != 0 {
		msg := "no state"
		if err != nil {
			msg = err.Error()
		} else {
			msg = q.Response.Log
		}
		fail(w, http.StatusNotFound, msg)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(q.Response.Value)
}

// maxConcurrent bounds the requests of one kind that run at once: each broadcast holds a subscription of CometBFT (which allows 100 in all) and
// each proof with a wait polls.
const maxConcurrent = 16

// acquire takes a place or answers 503 without waiting.
func (i *Instance) acquire(sem chan struct{}, w http.ResponseWriter) bool {
	select {
	case sem <- struct{}{}:
		return true
	default:
		w.Header().Set("Retry-After", "2")
		fail(w, http.StatusServiceUnavailable, "too many requests at once: try again")
		return false
	}
}
