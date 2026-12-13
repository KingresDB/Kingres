// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcframe

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// Writer writes the length-prefixed frames of the applier to the runner. It is safe for use by several goroutines (the Ack of the applier and the
// keepalive of the keeper share a connection).
type Writer struct {
	mu  sync.Mutex
	w   io.Writer
	max int
}

// NewWriter returns a writer with the bound max (zero means DefaultMaxFrame).
func NewWriter(w io.Writer, max int) *Writer {
	if max <= 0 {
		max = DefaultMaxFrame
	}
	return &Writer{w: w, max: max}
}

// Write sends one frame: v is marshalled to JSON.
func (w *Writer) Write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > w.max {
		return fmt.Errorf("%w: outgoing %d bytes, bound %d", ErrFrameTooLarge, len(b), w.max)
	}
	buf := make([]byte, 4+len(b))
	binary.BigEndian.PutUint32(buf, uint32(len(b)))
	copy(buf[4:], b)
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err = w.w.Write(buf)
	return err
}

// The frames of the applier. Each is a small struct with the wire names; Hello is the first frame and Start or Observe the second.

// HelloFrame opens the connection.
type HelloFrame struct {
	T          string `json:"t"`
	CCEVersion int    `json:"cceVersion"`
}

// NewHello returns the applier's Hello.
func NewHello() HelloFrame { return HelloFrame{T: "hello", CCEVersion: cce.Version} }

// StartFrame gives the runner its work. Properties is the closed list of the design (section 8); Token is the resume point (nil for a first start).
type StartFrame struct {
	T          string          `json:"t"`
	Kind       cce.Kind        `json:"kind"`
	MirrorID   string          `json:"mirrorId"`
	Token      json.RawMessage `json:"token,omitempty"`
	Properties map[string]any  `json:"properties"`
}

// NewStart returns a Start frame; token is the Position.Token of the last committed transaction (or nil).
func NewStart(kind cce.Kind, mirrorID string, token []byte, properties map[string]any) StartFrame {
	f := StartFrame{T: "start", Kind: kind, MirrorID: mirrorID, Properties: properties}
	if len(token) > 0 {
		f.Token = json.RawMessage(token)
	}
	return f
}

// ObserveFrame asks for read-only facts. In place of Start it opens an observer session (Kind, MirrorID and Properties are set, and the runner ends after
// the answers and Observed); inside a streaming session only ID, What and Tables are set and the answers come over the same connection.
type ObserveFrame struct {
	T          string         `json:"t"`
	ID         uint64         `json:"id"`
	Kind       cce.Kind       `json:"kind,omitempty"`
	MirrorID   string         `json:"mirrorId,omitempty"`
	Properties map[string]any `json:"properties,omitempty"`
	What       []string       `json:"what"`
	Tables     []string       `json:"tables,omitempty"`
	// Verify asks for the rows of one table (what: "verify"), the cutover only.
	Verify *VerifySpec `json:"verify,omitempty"`
}

// The things Observe can ask for.
const (
	ObserveRetention = "retention"
	ObserveHead      = "head"
	ObserveStructure = "structure"
)

// NewObserve returns an Observe frame for a streaming session (no properties).
func NewObserve(id uint64, what []string, tables []string) ObserveFrame {
	return ObserveFrame{T: "observe", ID: id, What: what, Tables: tables}
}

// NewObserveSession returns the Observe frame that opens an observer session.
func NewObserveSession(id uint64, kind cce.Kind, mirrorID string, properties map[string]any, what, tables []string) ObserveFrame {
	return ObserveFrame{T: "observe", ID: id, Kind: kind, MirrorID: mirrorID, Properties: properties, What: what, Tables: tables}
}

// AckFrame tells the runner that every transaction (and heartbeat) up to UpToSeq is committed.
type AckFrame struct {
	T       string `json:"t"`
	UpToSeq uint64 `json:"upToSeq"`
}

// NewAck returns an Ack.
func NewAck(upTo uint64) AckFrame { return AckFrame{T: "ack", UpToSeq: upTo} }

// LevelFrame asks the runner to say when its reading has passed Target (the cutover only).
type LevelFrame struct {
	T      string `json:"t"`
	Nonce  string `json:"nonce"`
	Target string `json:"target"`
}

// NewLevel returns a Level frame.
func NewLevel(nonce, target string) LevelFrame {
	return LevelFrame{T: "level", Nonce: nonce, Target: target}
}

// SignalFrame sends a snapshot signal (execute-snapshot, stop-snapshot, pause-snapshot, resume-snapshot) to the connector.
type SignalFrame struct {
	T    string          `json:"t"`
	ID   string          `json:"id"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
}

// NewSignal returns a Signal frame.
func NewSignal(id, typ string, data []byte) SignalFrame {
	return SignalFrame{T: "signal", ID: id, Type: typ, Data: json.RawMessage(data)}
}

// SimpleFrame is a frame with a type and nothing else: "keepalive" and "stop".
type SimpleFrame struct {
	T string `json:"t"`
}

// Keepalive and Stop are the two frames without fields. The runner exits after 60 s without a frame from the applier, so a quiet applier sends Keepalive.
var (
	Keepalive = SimpleFrame{T: "keepalive"}
	Stop      = SimpleFrame{T: "stop"}
)
