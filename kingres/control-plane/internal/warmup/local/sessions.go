// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
)

// The sessions of the phase on one instance (design section 10, point 2). At most two at any time, one of each kind, enforced by a semaphore
// that every call shares; one more is reserved for the stop of M25, outside that semaphore and used by nothing else, so the stop is never
// answered "busy" because an inspect or a report holds the other two.

// SessionKind is the kind of a session.
type SessionKind int

// The kinds.
const (
	// Chunk is the session of the chunks (application_name kingres-warmup, statement_timeout of a chunk).
	Chunk SessionKind = iota
	// Read is the reading session (kingres-warmup-read, the longer statement_timeout of a reading).
	Read
	// Stop is the reserved session of the stop action.
	Stop
	// Install is the session of the task warmup.install: the only one of the phase that writes (the schema and the extensions of a database). It is
	// outside the two of the semaphore, used by one task at a time.
	Install
)

// Application names of the sessions.
const (
	AppChunk = "kingres-warmup"
	AppRead  = "kingres-warmup-read"
	// AppInstall names the session of the install of the extensions.
	AppInstall = "kingres-warmup-install"
)

// ErrBusy: a session of that kind is taken and none came free within the deadline of the call (503 warmup_busy, Retry-After).
var ErrBusy = errors.New("warmup_busy")

// Sessions is the semaphore of one instance.
type Sessions struct {
	slots [4]chan struct{}
}

// NewSessions makes the semaphore of one instance.
func NewSessions() *Sessions {
	s := &Sessions{}
	for i := range s.slots {
		s.slots[i] = make(chan struct{}, 1)
	}
	return s
}

// Acquire takes the slot of the kind, waiting at most wait (0: do not wait). The returned function releases it once.
func (s *Sessions) Acquire(ctx context.Context, k SessionKind, wait time.Duration) (func(), error) {
	slot := s.slots[k]
	select {
	case slot <- struct{}{}:
	default:
		if wait <= 0 {
			return nil, ErrBusy
		}
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case slot <- struct{}{}:
		case <-t.C:
			return nil, ErrBusy
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	var once sync.Once
	return func() { once.Do(func() { <-slot }) }, nil
}

// Held says how many sessions of the phase are taken now (the two of the semaphore; the stop session is counted apart).
func (s *Sessions) Held() (n int, stop bool) {
	return len(s.slots[Chunk]) + len(s.slots[Read]), len(s.slots[Stop]) > 0
}

// StartupParams are the startup parameters of a session of the kind, on top of the safe session of the service (search_path = pg_catalog): read
// only, a short idle-in-transaction timeout, the lock timeout of the limits and the statement timeout of the kind. The cluster service opens the
// session with them (ServiceConnAtApp).
func StartupParams(k SessionKind, lockTimeout, statementTimeout time.Duration) (app string, params map[string]string) {
	ms := func(d time.Duration) string { return strconv.FormatInt(d.Milliseconds(), 10) }
	p := map[string]string{
		"default_transaction_read_only":       "on",
		"idle_in_transaction_session_timeout": "5000",
		"lock_timeout":                        ms(lockTimeout),
		"statement_timeout":                   ms(statementTimeout),
	}
	switch k {
	case Read:
		return AppRead, p
	case Install:
		p["default_transaction_read_only"] = "off"
		return AppInstall, p
	}
	return AppChunk, p
}

// Trust is the verified schemas of the two extensions in one database.
type Trust struct {
	PrewarmSchema     string // quoted as an identifier, ready for a statement
	BuffercacheSchema string // empty when it was not asked for
}

// Errors of the trust check; the reason of an untrusted extension is the failed check.
var (
	ErrExtensionMissing   = errors.New("extension_missing")
	ErrExtensionUntrusted = errors.New("extension_untrusted")
)

// UntrustedReason names the failed check of an ErrExtensionUntrusted (the error wraps it).
type UntrustedReason struct {
	Extension string
	Reason    string
}

func (e *UntrustedReason) Error() string {
	return "extension_untrusted: " + e.Extension + ": " + e.Reason
}

// Unwrap lets errors.Is find ErrExtensionUntrusted.
func (e *UntrustedReason) Unwrap() error { return ErrExtensionUntrusted }

// Quote quotes an identifier.
func Quote(id string) string {
	out := []byte{'"'}
	for i := 0; i < len(id); i++ {
		if id[i] == '"' {
			out = append(out, '"')
		}
		out = append(out, id[i])
	}
	return string(append(out, '"'))
}

// VerifyTrust is the check of design point 2a, made at the start of every inspect and slice and never cached: pg_prewarm in the database of the
// policy and, when withBuffercache, pg_buffercache in the reading database, each through extguard. An absent extension is ErrExtensionMissing; an
// untrusted one is ErrExtensionUntrusted with the failed check, and nothing of it is read or called.
func VerifyTrust(ctx context.Context, q extguard.Querier, withBuffercache bool) (Trust, error) {
	names := []string{"pg_prewarm"}
	if withBuffercache {
		names = append(names, "pg_buffercache")
	}
	rs, err := extguard.VerifyAll(ctx, q, names...)
	if err != nil {
		return Trust{}, err
	}
	var t Trust
	for i, r := range rs {
		info := r.Info
		info.Name = names[i]
		if r.Err != nil {
			var ue *extguard.UntrustedError
			if errors.As(r.Err, &ue) {
				return Trust{}, &UntrustedReason{Extension: ue.Extension, Reason: string(ue.Reason)}
			}
			return Trust{}, r.Err
		}
		if !info.Present {
			return Trust{}, errors.Join(ErrExtensionMissing, errors.New(info.Name))
		}
		switch info.Name {
		case "pg_prewarm":
			t.PrewarmSchema = Quote(info.Schema)
		case "pg_buffercache":
			t.BuffercacheSchema = Quote(info.Schema)
		}
	}
	return t, nil
}
