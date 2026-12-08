// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgoutput

import (
	"encoding/binary"
	"time"
)

// The two messages that the server of a replication connection sends inside CopyData, and the one that the client answers with.
const (
	// TagXLogData starts a message that carries WAL data.
	TagXLogData = 'w'
	// TagKeepalive starts a primary keepalive message.
	TagKeepalive = 'k'
	// TagStatusUpdate starts the standby status update that the client sends.
	TagStatusUpdate = 'r'
)

// XLogData is a message of WAL data. Data is one message of the output plugin (see Decoder.Decode); it is a copy.
type XLogData struct {
	// WALStart is the start of the data in the WAL, WALEnd the end of the WAL on the server when it was sent.
	WALStart LSN
	WALEnd   LSN
	// Sent is the time at which the server sent it.
	Sent time.Time
	Data []byte
}

// Keepalive is a primary keepalive message. The client answers it at once when ReplyRequested is true, and the stream is lost if it does
// not (the server ends it at wal_sender_timeout).
type Keepalive struct {
	WALEnd         LSN
	Sent           time.Time
	ReplyRequested bool
}

// ReplicationMessage is a XLogData or a Keepalive.
type ReplicationMessage interface{ replication() }

func (XLogData) replication()  {}
func (Keepalive) replication() {}

// ParseCopyData reads the payload of one CopyData message of a replication connection.
func ParseCopyData(b []byte) (ReplicationMessage, error) {
	if len(b) == 0 {
		return nil, corrupt("an empty copy message")
	}
	r := &reader{b: b[1:]}
	switch b[0] {
	case TagXLogData:
		v := XLogData{WALStart: LSN(r.u64()), WALEnd: LSN(r.u64())}
		v.Sent = Time(r.i64())
		if r.err != nil {
			return nil, r.err
		}
		v.Data = append([]byte(nil), r.b...)
		return v, nil
	case TagKeepalive:
		v := Keepalive{WALEnd: LSN(r.u64())}
		v.Sent = Time(r.i64())
		v.ReplyRequested = r.u8() != 0
		if r.err != nil {
			return nil, r.err
		}
		if len(r.b) != 0 {
			return nil, corrupt("%d bytes after the end of a keepalive", len(r.b))
		}
		return v, nil
	}
	return nil, corrupt("a copy message of type %q", b[0])
}

// StatusUpdate is the standby status update that tells the server how far the client has got. The slot of the transfer advances to
// Flushed, and not before: the applier acknowledges a position only when the transaction that ends there is committed on the cluster.
type StatusUpdate struct {
	// Written is the end of the WAL that was received, Flushed the end that is safe on disk (the position the slot may advance to) and
	// Applied the end that is applied.
	Written, Flushed, Applied LSN
	Time                      time.Time
	// ReplyRequested asks the server to answer at once.
	ReplyRequested bool
}

// Encode returns the payload of the CopyData message that carries the update.
func (s StatusUpdate) Encode() []byte {
	b := make([]byte, 1+8*4+1)
	b[0] = TagStatusUpdate
	binary.BigEndian.PutUint64(b[1:], uint64(s.Written))
	binary.BigEndian.PutUint64(b[9:], uint64(s.Flushed))
	binary.BigEndian.PutUint64(b[17:], uint64(s.Applied))
	binary.BigEndian.PutUint64(b[25:], uint64(Micros(s.Time)))
	if s.ReplyRequested {
		b[33] = 1
	}
	return b
}
