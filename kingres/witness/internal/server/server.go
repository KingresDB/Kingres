// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package server is the HTTP service of the witness (C2SP tlog-witness: add-checkpoint and the monitoring call; the project's own
// close-log call for epoch changes). Every decision is the library's (kingres/verifier/witness); this package adds what a decision does
// not have: the lock of the log, the durable write before the answer, the limits, the evidence log and the signature of the witness.
package server

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/witness"
	"github.com/KingresDB/Kingres/kingres/witness/internal/config"
	"github.com/KingresDB/Kingres/kingres/witness/internal/limit"
	"github.com/KingresDB/Kingres/kingres/witness/internal/store"
)

// Options configure a Service.
type Options struct {
	Config *config.Config
	Key    ed25519.PrivateKey
	Store  *store.Store
	Log    *slog.Logger
	// Now is the clock (default time.Now); its seconds are the time of a cosignature.
	Now func() time.Time
	// AfterPersist is called after a state was made durable and before the answer is written; tests use it to drop the answer.
	AfterPersist func()
}

// Service answers the calls.
type Service struct {
	cfg    *config.Config
	key    ed25519.PrivateKey
	st     *store.Store
	log    *slog.Logger
	now    func() time.Time
	after  func()
	logs   map[string]*witness.Log
	ipAdd  *limit.Buckets
	origin *limit.Buckets
	ipCls  *limit.Buckets
	dayCls *limit.Daily
	// closeMu serialises the closing statements: one creates a second log, and two at once must not race for the same successor.
	closeMu sync.Mutex
}

// New builds a service.
func New(o Options) (*Service, error) {
	if o.Config == nil || o.Key == nil || o.Store == nil {
		return nil, errors.New("server: Config, Key and Store are required")
	}
	s := &Service{cfg: o.Config, key: o.Key, st: o.Store, log: o.Log, now: o.Now, after: o.AfterPersist, logs: map[string]*witness.Log{}}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	if s.now == nil {
		s.now = time.Now
	}
	for _, l := range o.Config.Logs {
		keys, err := l.PublicKeys()
		if err != nil {
			return nil, err
		}
		lg := &witness.Log{Origin: l.Origin, Epochs: l.Epochs}
		for _, k := range keys {
			lg.Keys = append(lg.Keys, ed25519.PublicKey(k))
		}
		s.logs[l.Origin] = lg
	}
	r := o.Config.Rate
	s.ipAdd = limit.New(r.PerIPPerMinute, time.Minute)
	s.origin = limit.New(r.PerOriginPerMinute, time.Minute)
	s.ipCls = limit.New(r.CloseLogPerHour, time.Hour)
	s.dayCls = limit.NewDaily(r.CloseLogPerDay)
	return s, nil
}

// Handler is the HTTP handler.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+witness.PathAddCheckpoint, s.addCheckpoint)
	mux.HandleFunc("POST "+witness.PathCloseLog, s.closeLog)
	mux.HandleFunc("GET /{hash}/checkpoint", s.monitor)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, "ok\n")
	})
	return mux
}

// logFor is the configuration of a log: the configured one, or the one that exists through a closing statement.
func (s *Service) logFor(origin string) *witness.Log {
	if l := s.logs[origin]; l != nil {
		return l
	}
	if st := s.st.Get(origin); st != nil {
		if l, err := witness.LogOf(st); err == nil {
			return l
		}
	}
	return nil
}

func remoteIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

func reply(w http.ResponseWriter, status int, ctype string, body []byte) {
	if ctype == "" {
		ctype = "text/plain; charset=utf-8"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	w.Write(body)
}

func text(w http.ResponseWriter, status int, msg string) { reply(w, status, "", []byte(msg+"\n")) }

func (s *Service) limited(w http.ResponseWriter, b *limit.Buckets, key string) bool {
	ok, wait := b.Allow(key, s.now())
	if ok {
		return false
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
	text(w, http.StatusTooManyRequests, "too many requests")
	return true
}

func readBody(w http.ResponseWriter, r *http.Request, max int) ([]byte, bool) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(max)))
	if err != nil {
		var mb *http.MaxBytesError
		if errors.As(err, &mb) {
			text(w, http.StatusRequestEntityTooLarge, "the request is too large")
		} else {
			text(w, http.StatusBadRequest, "the request could not be read")
		}
		return nil, false
	}
	return b, true
}

func (s *Service) evidence(r *http.Request, kind, origin, reason string, note []byte) {
	err := s.st.AppendEvidence(store.Evidence{Time: s.now().UTC(), Kind: kind, Origin: origin, Reason: reason, Remote: remoteIP(r), Note: base64.StdEncoding.EncodeToString(note)})
	if err != nil {
		s.log.Error("the evidence log could not be written", "kind", kind, "origin", origin, "error", err.Error())
	}
	s.log.Warn("a validly signed request was refused", "kind", kind, "origin", origin, "reason", reason)
}

func (s *Service) addCheckpoint(w http.ResponseWriter, r *http.Request) {
	if s.limited(w, s.ipAdd, remoteIP(r)) {
		return
	}
	body, ok := readBody(w, r, witness.MaxRequestSize)
	if !ok {
		return
	}
	req, err := witness.ParseAddRequest(body)
	if err != nil {
		text(w, http.StatusBadRequest, "the request is not valid")
		return
	}
	origin := req.Origin()
	if s.logFor(origin) == nil {
		text(w, http.StatusNotFound, "the origin is not followed by this witness")
		return
	}
	if s.limited(w, s.origin, origin) {
		return
	}
	unlock := s.st.Lock(origin)
	defer unlock()
	// read the log and the state under the lock: a closing statement may have created the log a moment ago
	lg, st := s.logFor(origin), s.st.Get(origin)
	dec := witness.AddCheckpoint(lg, st, req, s.now())
	if dec.Evidence != "" {
		s.evidence(r, dec.Evidence, origin, dec.Reason, req.Raw)
	}
	if !dec.Cosign {
		if dec.Status != http.StatusConflict {
			s.log.Info("add-checkpoint refused", "origin", origin, "status", dec.Status)
		}
		body := dec.Body
		if body == nil {
			body = []byte(dec.Reason + "\n")
		}
		reply(w, dec.Status, dec.ContentType, body)
		return
	}
	c, err := witness.Sign(s.key, s.cfg.Name, dec.Text, dec.Next.CosignedAt)
	if err != nil {
		s.log.Error("signing failed", "origin", origin)
		text(w, http.StatusInternalServerError, "the witness could not sign")
		return
	}
	full, err := witness.Attach(req.Raw, []witness.Cosignature{c})
	if err != nil {
		text(w, http.StatusUnprocessableEntity, "the checkpoint has too many signatures to add a cosignature")
		return
	}
	dec.Next.Note = string(full)
	if err := s.st.Put(dec.Next); err != nil {
		// nothing was made durable, so nothing is answered: the client may ask again
		s.log.Error("the state could not be made durable", "origin", origin, "error", err.Error())
		text(w, http.StatusInternalServerError, "the witness could not store the checkpoint")
		return
	}
	if s.after != nil {
		s.after()
	}
	s.log.Info("cosigned", "origin", origin, "size", dec.Next.Size)
	reply(w, http.StatusOK, "", []byte(c.Line()))
}

func (s *Service) closeLog(w http.ResponseWriter, r *http.Request) {
	if s.limited(w, s.ipAdd, remoteIP(r)) || s.limited(w, s.ipCls, remoteIP(r)) {
		return
	}
	body, ok := readBody(w, r, witness.MaxAnswerSize)
	if !ok {
		return
	}
	i := bytes.LastIndex(body, []byte("\n\n"))
	if i < 0 {
		text(w, http.StatusBadRequest, "the closing statement is not a signed note")
		return
	}
	cl, err := witness.ParseClosing(body[:i+1])
	if err != nil {
		text(w, http.StatusBadRequest, "the closing statement is not valid")
		return
	}
	if s.logFor(cl.Old) == nil {
		text(w, http.StatusNotFound, "the origin is not followed by this witness")
		return
	}
	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	unlock := s.st.Lock(cl.Old)
	defer unlock()
	lg, st := s.logFor(cl.Old), s.st.Get(cl.Old)
	if st != nil && st.Closed != nil && st.Closed.Successor == cl.New {
		// a repeat of an accepted statement does not count against the cap, and may complete a successor lost in a crash
		dec := witness.CloseLog(lg, st, s.st.Get(cl.New), body, s.now())
		if dec.Status == http.StatusOK && s.ensureSuccessor(st, lg) {
			reply(w, http.StatusOK, "", []byte(dec.Reason+"\n"))
			return
		}
		if dec.Status != http.StatusOK {
			reply(w, dec.Status, "", []byte(dec.Reason+"\n"))
			return
		}
		text(w, http.StatusInternalServerError, "the successor could not be stored")
		return
	}
	if !s.dayCls.Allow(cl.Old, s.now()) {
		w.Header().Set("Retry-After", "86400")
		text(w, http.StatusTooManyRequests, "too many epoch changes for this log today")
		return
	}
	dec := witness.CloseLog(lg, st, s.st.Get(cl.New), body, s.now())
	if dec.Evidence != "" {
		s.evidence(r, dec.Evidence, cl.Old, dec.Reason, body)
	}
	if dec.Next == nil {
		reply(w, dec.Status, "", []byte(dec.Reason+"\n"))
		return
	}
	// the closed log first, then the successor: a crash between them leaves "closed" and the repeat of the statement completes it
	if err := s.st.Put(dec.Next); err != nil {
		s.log.Error("the state could not be made durable", "origin", cl.Old, "error", err.Error())
		text(w, http.StatusInternalServerError, "the witness could not store the closing")
		return
	}
	if s.after != nil {
		s.after()
	}
	if dec.Also != nil {
		if err := s.st.Put(dec.Also); err != nil {
			s.log.Error("the successor could not be made durable", "origin", cl.New, "error", err.Error())
			text(w, http.StatusInternalServerError, "the witness could not store the successor")
			return
		}
	}
	s.log.Info("epoch closed", "old", cl.Old, "new", cl.New, "size", cl.Size)
	reply(w, http.StatusOK, "", []byte(dec.Reason+"\n"))
}

// ensureSuccessor creates the successor state of a closed log when it is missing (the crash described in closeLog).
func (s *Service) ensureSuccessor(st *witness.State, lg *witness.Log) bool {
	if s.st.Get(st.Closed.Successor) != nil {
		return true
	}
	epoch := st.Epoch
	if epoch < 1 {
		epoch = 1
	}
	child := &witness.State{Origin: st.Closed.Successor, Epoch: epoch + 1,
		Predecessor: &witness.Predecessor{Origin: st.Origin, Size: st.Closed.Size, Root: st.Closed.Root}}
	for _, k := range lg.Keys {
		child.Keys = append(child.Keys, base64.StdEncoding.EncodeToString(k))
	}
	if err := s.st.Put(child); err != nil {
		s.log.Error("the successor could not be made durable", "origin", child.Origin, "error", err.Error())
		return false
	}
	return true
}

func (s *Service) monitor(w http.ResponseWriter, r *http.Request) {
	if s.limited(w, s.ipAdd, remoteIP(r)) {
		return
	}
	origin, ok := s.st.OriginOf(r.PathValue("hash"))
	if !ok {
		text(w, http.StatusNotFound, "the witness has never cosigned a checkpoint of this log")
		return
	}
	unlock := s.st.Lock(origin)
	st := s.st.Get(origin)
	unlock()
	if st == nil || st.Note == "" {
		text(w, http.StatusNotFound, "the witness has never cosigned a checkpoint of this log")
		return
	}
	reply(w, http.StatusOK, "", []byte(st.Note))
}
