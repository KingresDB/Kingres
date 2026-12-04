// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package local

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// Conn is a session of the phase: the statements of this package and a close.
type Conn interface {
	Querier
	Close(ctx context.Context) error
}

// InstanceRef is one instance of this server.
type InstanceRef struct {
	ID    int
	Port  int
	Role  string // primary or standby
	Group int    // the shard group the instance serves (0: the map group)
}

// Instances is what the server needs from the cluster service: the instances of this server and a session to one of them with the startup
// parameters of the kind (cluster.Service.ServiceConnAtApp builds it; the tests give a plain connection).
type Instances interface {
	List() []InstanceRef
	Open(ctx context.Context, ref InstanceRef, db string, kind SessionKind, lock, statement time.Duration) (Conn, error)
}

// Server answers the internal calls POST /warmup/inspect, /warmup/slice and /warmup/stop on one server. It decides nothing: it resolves, reads and
// warms what the leader names, within the two sessions per instance that its semaphore allows. The leader checked the switches before it called; the
// server keeps no copy of them (rule 1).
type Server struct {
	Instances Instances
	// BusyWait is how long a call waits for its session before it answers busy.
	BusyWait time.Duration
	// MaxRelations is limits.maxRelationsPerPolicy (0: no cap).
	MaxRelations int
	// Memory gives the memory facts and the staged records of the instances (nil: this server cannot say or stage memory).
	Memory MemoryHost
	// DataDir gives the data directory of an instance (the stop of the automatic prewarm reads postmaster.pid there); nil: the stop fails with that reason.
	DataDir func(id int) (string, error)
	// Procs is the operating-system side of the stop (nil: the real one); Sleep replaces time.Sleep in the tests.
	Procs ProcTable
	Sleep func(time.Duration)

	mu       sync.Mutex
	sessions map[int]*Sessions
	// running are the slices that run now, with their token.
	running map[*atomic.Bool]string
	// baselines are the R7 baselines per instance (design section 12, M32); they live in the memory of the server only.
	baselines map[int]*Baselines
}

func (s *Server) baselinesOf(id int) *Baselines {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.baselines == nil {
		s.baselines = map[int]*Baselines{}
	}
	if s.baselines[id] == nil {
		s.baselines[id] = &Baselines{}
	}
	return s.baselines[id]
}

func (s *Server) sess(id int) *Sessions {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions == nil {
		s.sessions = map[int]*Sessions{}
	}
	if s.sessions[id] == nil {
		s.sessions[id] = NewSessions()
	}
	return s.sessions[id]
}

func (s *Server) wait() time.Duration {
	if s.BusyWait > 0 {
		return s.BusyWait
	}
	return 2 * time.Second
}

// register makes the slice of a token known to Stop for as long as it runs. The returned flag is read before every chunk; the function ends the
// registration, which is how the flag is forgotten when the slice ends (design section 8: a stop acts on the slices that run, never on one that starts
// later: the leader does not send a slice once it has decided to stop).
func (s *Server) register(token string) (*atomic.Bool, func()) {
	f := &atomic.Bool{}
	s.mu.Lock()
	if s.running == nil {
		s.running = map[*atomic.Bool]string{}
	}
	s.running[f] = token
	s.mu.Unlock()
	return f, func() {
		s.mu.Lock()
		delete(s.running, f)
		s.mu.Unlock()
	}
}

// Stop sets the stop flag of the running slices of a token (or of every running slice): they end before their next chunk, with the cursor they
// reached. It opens no session and cannot be answered busy.
func (s *Server) Stop(req wire.WarmStopRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for f, token := range s.running {
		if req.All || (req.Token != "" && token == req.Token) {
			f.Store(true)
		}
	}
}

func optionsOf(p wire.WarmPolicyRef, max int) Options {
	return Options{Indexes: p.Options.Indexes, Toast: p.Options.Toast, NewestN: p.Options.NewestPartitions, MaxRelations: max}
}

var inspectSettings = []string{"shared_buffers", "effective_cache_size", "maintenance_work_mem", "work_mem", "max_connections", "max_worker_processes",
	"huge_pages", "huge_pages_status", "shared_memory_size_in_huge_pages", "block_size", "max_wal_senders", "max_prepared_transactions", "max_locks_per_transaction", "wal_buffers"}

func failedState(p wire.WarmPolicyRef, db string, err error) wire.WarmPolicyState {
	st := wire.WarmPolicyState{PolicyID: p.PolicyID, Database: db, State: "failed", Reason: err.Error()}
	switch {
	case errors.Is(err, ErrNotWarmable):
		st.Code = "table_not_warmable"
	case errors.Is(err, ErrNewestNotSupported):
		st.Code = "newest_not_supported"
	case errors.Is(err, ErrTooManyRelations):
		st.Code = "too_many_relations"
	case errors.Is(err, ErrExtensionMissing):
		st.Code = "extension_missing"
	case errors.Is(err, ErrExtensionUntrusted):
		st.Code = "extension_untrusted"
	default:
		st.Code = "failed"
	}
	return st
}

// Inspect reads, on every instance of this server, the settings, the plan summary of each named policy and, when asked, the residency. The
// reading session is the one of the instance for the whole call; a busy instance is reported with Error, never as empty.
func (s *Server) Inspect(ctx context.Context, req wire.WarmInspectRequest) wire.WarmInspectResponse {
	var out wire.WarmInspectResponse
	if req.MemoryOnly {
		out.Memory = s.MemoryFacts()
		return out
	}
	for _, ref := range s.Instances.List() {
		out.Instances = append(out.Instances, s.inspectOne(ctx, ref, req))
	}
	if req.ReadMemory {
		out.Memory = s.MemoryFacts()
	}
	return out
}
