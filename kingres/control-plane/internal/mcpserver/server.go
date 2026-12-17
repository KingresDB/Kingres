// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/mcpcatalog"
)

// ProtocolVersion is the newest revision of the Model Context Protocol this server speaks.
const ProtocolVersion = "2025-06-18"

// supportedVersions are the revisions it answers in; a client that asks for another gets the newest.
var supportedVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// maxMessage is the largest JSON-RPC message that is read: 1 MiB, far above any call of the REST API that is JSON (up to
// maxQueued messages wait in memory at once, so the bound is also a bound of the memory).
const maxMessage = 1 << 20

// maxConcurrent bounds the requests handled at once.
const maxConcurrent = 8

// maxQueued bounds the requests that run or wait for a place; a request beyond it is answered at once with an error.
const maxQueued = 64

// JSON-RPC error codes.
const (
	codeParse          = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternal       = -32603
	codeServerBusy     = -32000
	codeNotInitialized = -32002
)

// Options configure a server.
type Options struct {
	Policy  Policy
	Backend Backend
	// Version is the version of kingres-cli.
	Version string
	// ServerURL is the address of the kingresd the backend calls (shown to the agent).
	ServerURL string
	// Log receives one JSON line per tool call (never the arguments); nil writes none.
	Log io.Writer
	// Now is the clock (tests); nil is time.Now.
	Now func() time.Time
	// PollInterval is the wait between two reads of a task by kingres_wait_task; 0 means 2 seconds.
	PollInterval time.Duration
	// ElicitTimeout limits the wait for the person's answer to a confirmation; 0 means 10 minutes.
	ElicitTimeout time.Duration
}

// Server is one MCP session over a pair of streams.
type Server struct {
	o        Options
	cat      *mcpcatalog.Catalog
	ops      map[string]contract.Operation
	limiter  *rateLimiter
	confirms *confirmStore
	declines *declineTracker

	smu       sync.Mutex
	session   *sessionInfo
	sessionAt time.Time

	wmu sync.Mutex
	out io.Writer

	pmu      sync.Mutex
	pending  map[string]chan *message
	inflight map[string]context.CancelFunc
	nextID   atomic.Int64

	canElicit   atomic.Bool
	initialized atomic.Bool // set by a successful initialize; the other methods but ping wait for it
	logMu       sync.Mutex
	// elicitSlot lets one question to the person wait at a time.
	elicitSlot chan struct{}
	// queued counts the requests that run or wait for a place.
	queued atomic.Int64

	pgmu         sync.Mutex
	lastProgress float64
}

// New prepares a server.
func New(o Options) (*Server, error) {
	if o.Backend == nil {
		return nil, errors.New("mcpserver: no backend")
	}
	if err := o.Policy.Validate(); err != nil {
		return nil, err
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.PollInterval <= 0 {
		o.PollInterval = 2 * time.Second
	}
	if o.ElicitTimeout <= 0 {
		o.ElicitTimeout = 10 * time.Minute
	}
	cat, err := Catalog()
	if err != nil {
		return nil, err
	}
	ops := map[string]contract.Operation{}
	for _, op := range contract.Operations() {
		ops[op.ID] = op
	}
	return &Server{
		o: o, cat: cat, ops: ops,
		limiter:    &rateLimiter{n: o.Policy.callsPerMinute(), now: o.Now},
		confirms:   newConfirmStore(o.Now),
		declines:   newDeclineTracker(o.Now),
		pending:    map[string]chan *message{},
		inflight:   map[string]context.CancelFunc{},
		elicitSlot: make(chan struct{}, 1),
	}, nil
}

// message is any JSON-RPC 2.0 message.
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *rpcError) Error() string { return e.Message }

// Serve reads messages from in and writes answers to out until in ends or ctx is done.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.out = out
	r := bufio.NewReaderSize(in, 64<<10)
	sem := make(chan struct{}, maxConcurrent)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		line, err := readLine(r)
		if len(bytes.TrimSpace(line)) > 0 {
			s.receive(ctx, line, sem, &wg)
		}
		if err != nil {
			// The input ended: a question to the person can no longer be answered, but the calls that run finish and
			// their answers are written (a client may send its requests and then close its side).
			s.failPending()
			wg.Wait()
			cancel()
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
	}
}

// readLine reads one line of at most maxMessage bytes; a longer one is read to its end and reported.
func readLine(r *bufio.Reader) ([]byte, error) {
	var buf []byte
	tooLong := false
	for {
		chunk, isPrefix, err := r.ReadLine()
		switch {
		case tooLong:
			// the rest of a line already too long is read and dropped
		case len(buf)+len(chunk) <= maxMessage:
			buf = append(buf, chunk...)
		default:
			tooLong, buf = true, []byte("\x00too-long")
		}
		if err != nil || !isPrefix {
			return buf, err
		}
	}
}

func (s *Server) receive(ctx context.Context, line []byte, sem chan struct{}, wg *sync.WaitGroup) {
	if bytes.Equal(line, []byte("\x00too-long")) {
		s.send(&message{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: codeInvalidRequest, Message: fmt.Sprintf("message larger than %d MiB", maxMessage>>20)}})
		return
	}
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		s.send(&message{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: codeInvalidRequest, Message: "batches are not supported"}})
		return
	}
	var m message
	if err := json.Unmarshal(trimmed, &m); err != nil {
		s.send(&message{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: codeParse, Message: "not JSON"}})
		return
	}
	if m.JSONRPC != "2.0" {
		id := m.ID
		if len(id) == 0 {
			id = json.RawMessage("null")
		}
		s.send(&message{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: codeInvalidRequest, Message: "jsonrpc must be \"2.0\""}})
		return
	}
	if string(m.ID) == "null" {
		s.send(&message{JSONRPC: "2.0", ID: m.ID, Error: &rpcError{Code: codeInvalidRequest, Message: "the id of a request must be a string or a number, not null"}})
		return
	}
	switch {
	case m.Method == "" && len(m.ID) == 0:
		s.send(&message{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: codeInvalidRequest, Message: "a message needs a method or an id"}})
	case m.Method == "ping" || m.Method == "initialize":
		// Answered at once, without a place: they must work while long calls run.
		s.answer(&m, func() (any, error) { return s.handle(ctx, &m) })
	case m.Method == "" && len(m.ID) > 0:
		s.deliver(&m) // the answer of the client to a request of this server
	case m.Method != "" && len(m.ID) == 0:
		s.notification(&m)
	case m.Method != "":
		key := string(m.ID)
		s.pmu.Lock()
		_, dup := s.inflight[key]
		s.pmu.Unlock()
		if dup {
			s.send(&message{JSONRPC: "2.0", ID: m.ID, Error: &rpcError{Code: codeInvalidRequest, Message: "a request with this id is still running"}})
			return
		}
		if s.queued.Load() >= maxQueued {
			s.send(&message{JSONRPC: "2.0", ID: m.ID, Error: &rpcError{Code: codeServerBusy, Message: fmt.Sprintf("too many requests at once (%d); wait for answers before sending more", maxQueued)}})
			return
		}
		s.queued.Add(1)
		wg.Add(1)
		rctx, rcancel := context.WithCancel(ctx)
		s.pmu.Lock()
		s.inflight[key] = rcancel
		s.pmu.Unlock()
		go func() {
			defer wg.Done()
			defer s.queued.Add(-1)
			// The slot is taken here and not in the read loop: a call that waits for the person's answer
			// (elicitation) needs the read loop to go on, or eight such calls would stop it for good.
			defer func() {
				s.pmu.Lock()
				delete(s.inflight, key)
				s.pmu.Unlock()
				rcancel()
			}()
			select {
			case sem <- struct{}{}:
			case <-rctx.Done():
				return // cancelled before it ran: no answer is owed
			}
			defer func() { <-sem }()
			s.answer(&m, func() (any, error) {
				res, err := s.handle(rctx, &m)
				if rctx.Err() != nil && ctx.Err() == nil {
					return nil, errCancelled
				}
				return res, err
			})
		}()
	}
}

// errCancelled marks a request the client cancelled: no answer is sent for it.
var errCancelled = errors.New("cancelled by the client")

// answer runs a request and sends its answer. A panic in it is answered as an internal error and does not end
// the server.
func (s *Server) answer(m *message, run func() (any, error)) {
	ans := &message{JSONRPC: "2.0", ID: m.ID}
	res, err := func() (res any, err error) {
		defer func() {
			if r := recover(); r != nil {
				res, err = nil, &rpcError{Code: codeInternal, Message: "internal error of the MCP server"}
			}
		}()
		return run()
	}()
	if errors.Is(err, errCancelled) {
		return
	}
	if err != nil {
		var re *rpcError
		if !errors.As(err, &re) {
			re = &rpcError{Code: codeInternal, Message: err.Error()}
		}
		ans.Error = re
	} else {
		b, merr := json.Marshal(res)
		if merr != nil {
			ans.Error = &rpcError{Code: codeInternal, Message: merr.Error()}
		} else {
			ans.Result = b
		}
	}
	s.send(ans)
}

func (s *Server) send(m *message) {
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, _ = s.out.Write(append(b, '\n'))
}

func (s *Server) notification(m *message) {
	switch m.Method {
	case "notifications/cancelled":
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(m.Params, &p) == nil {
			s.pmu.Lock()
			if c := s.inflight[string(p.RequestID)]; c != nil {
				c()
			}
			s.pmu.Unlock()
		}
	}
	// notifications/initialized and the others need no action.
}

// request sends a request to the client and waits for its answer.
func (s *Server) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := "kingres-" + strconv.FormatInt(s.nextID.Add(1), 10)
	raw, _ := json.Marshal(id)
	ch := make(chan *message, 1)
	s.pmu.Lock()
	s.pending[string(raw)] = ch
	s.pmu.Unlock()
	defer func() {
		s.pmu.Lock()
		delete(s.pending, string(raw))
		s.pmu.Unlock()
	}()
	p, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	s.send(&message{JSONRPC: "2.0", ID: raw, Method: method, Params: p})
	select {
	case ans, ok := <-ch:
		if !ok || ans == nil {
			return nil, errors.New("the client went away")
		}
		if ans.Error != nil {
			return nil, ans.Error
		}
		return ans.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Server) deliver(m *message) {
	s.pmu.Lock()
	ch := s.pending[string(m.ID)]
	s.pmu.Unlock()
	if ch != nil {
		select {
		case ch <- m:
		default:
		}
	}
}

func (s *Server) failPending() {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	for k, ch := range s.pending {
		close(ch)
		delete(s.pending, k)
	}
}

func (s *Server) handle(ctx context.Context, m *message) (any, error) {
	switch m.Method {
	case "initialize":
		return s.initialize(m.Params)
	case "ping":
		return map[string]any{}, nil
	}
	if !s.initialized.Load() {
		return nil, &rpcError{Code: codeNotInitialized, Message: "server not initialized: send initialize first"}
	}
	switch m.Method {
	case "tools/list":
		return map[string]any{"tools": toolDefinitions()}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			Meta      struct {
				ProgressToken json.RawMessage `json:"progressToken"`
			} `json:"_meta"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil || p.Name == "" {
			return nil, &rpcError{Code: codeInvalidParams, Message: "tools/call needs a name"}
		}
		if !knownTool(p.Name) {
			return nil, &rpcError{Code: codeInvalidParams, Message: "unknown tool " + truncate(p.Name, 80)}
		}
		return s.callTool(ctx, p.Name, p.Arguments, p.Meta.ProgressToken), nil
	case "resources/list":
		return map[string]any{"resources": resourceList()}, nil
	case "resources/templates/list":
		return map[string]any{"resourceTemplates": []any{}}, nil
	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil || p.URI == "" {
			return nil, &rpcError{Code: codeInvalidParams, Message: "resources/read needs a uri"}
		}
		return s.readResource(ctx, p.URI)
	case "prompts/list":
		return map[string]any{"prompts": []any{}}, nil
	case "logging/setLevel":
		return map[string]any{}, nil
	}
	return nil, &rpcError{Code: codeMethodNotFound, Message: "unknown method " + m.Method}
}

func (s *Server) initialize(params json.RawMessage) (any, error) {
	var p struct {
		ProtocolVersion string         `json:"protocolVersion"`
		Capabilities    map[string]any `json:"capabilities"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpcError{Code: codeInvalidParams, Message: "initialize needs its parameters"}
	}
	version := ProtocolVersion
	for _, v := range supportedVersions {
		if v == p.ProtocolVersion {
			version = v
		}
	}
	_, elicit := p.Capabilities["elicitation"]
	s.canElicit.Store(elicit && version == "2025-06-18")
	s.initialized.Store(true)
	return map[string]any{
		"protocolVersion": version,
		"capabilities": map[string]any{
			"tools":     map[string]any{"listChanged": false},
			"resources": map[string]any{"listChanged": false, "subscribe": false},
			"logging":   map[string]any{},
		},
		"serverInfo":   map[string]any{"name": "kingres", "title": "KingresDB", "version": s.o.Version},
		"instructions": instructions,
	}, nil
}

// instructions tell the agent how to use the tools.
const instructions = `This server works with a KingresDB cluster through its REST API, as the person who signed in with kingres-cli, and never with more than that role may do.

How to work:
1. Call kingres_session first: it says who you act as, the cluster roles, the access level of this server and how many operations you may call.
2. Find an operation with kingres_search_operations (words of what you want: "failover", "backup repository", "grant"), then read it with kingres_describe_operation (its parameters, body schema and what it answers) before you call it with kingres_call_operation.
3. An operation that answers 202 started a task: follow it with kingres_wait_task. A task that is paused waits for a person.
4. A call that destroys data or changes who may do what needs a confirmation. The person is asked by the client when it can ask; otherwise you get a confirmationToken: tell the person exactly what the call will do, and call again with the same arguments and the token only after they agree.
5. Never write a password or a private key in the arguments. Put {"$secret": "NAME"} where the secret goes; the person keeps the secret in the file NAME of the secret directory.
6. Uploads and downloads of files are not offered here; say that kingres-cli does them.
7. Errors are problem documents of the server: read their code and detail; a 403 means the role may not do it, a 409 that the state does not allow it now.`
