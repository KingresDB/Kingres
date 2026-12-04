// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package monitor

import (
	"log/slog"
	"time"
)

// MaxKeptOutages bounds the outages that wait for a writable system database; the oldest are dropped.
const MaxKeptOutages = 16

type outage struct{ since, until time.Time }

// outageList keeps the outages that ended but could not be written because the system database is read-only. Each has
// the time the instance came back as its end, not the time of the write.
type outageList struct {
	list    []outage
	dropped bool
}

// add keeps an ended outage; past the bound the oldest is dropped and that is logged once for each spell.
func (o *outageList) add(log *slog.Logger, since, until time.Time) {
	o.list = append(o.list, outage{since, until})
	if len(o.list) > MaxKeptOutages {
		o.list = o.list[len(o.list)-MaxKeptOutages:]
		if !o.dropped {
			o.dropped = true
			log.Warn("outages are not recorded while the system database is read-only; the oldest are dropped", "kept", MaxKeptOutages)
		}
	}
}

// flush writes the kept outages, oldest first, with write. It stops at a read-only refusal (the rest stay kept and the
// refusal is returned); an outage that fails for another reason is dropped with its error returned after the others.
func (o *outageList) flush(write func(since, until time.Time) error) (readOnly bool, other error) {
	n := 0
	for ; n < len(o.list); n++ {
		err := write(o.list[n].since, o.list[n].until)
		if IsReadOnly(err) {
			readOnly = true
			break
		}
		if err != nil && other == nil {
			other = err
		}
	}
	o.list = append(o.list[:0], o.list[n:]...)
	if len(o.list) == 0 {
		o.dropped = false
	}
	return readOnly, other
}
