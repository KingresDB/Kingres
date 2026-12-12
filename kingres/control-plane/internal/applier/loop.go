// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package applier

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// Loop reads a cce.Source and applies it with an Applier: the transactions that are queued when the last commit ends are one group (at most MaxTxns, and no longer than
// MaxWait after the first of them arrived), so a loaded stream gets large groups by itself and a quiet one small groups at once (trial S1: the rate is the size of the
// group divided by the cost of a cluster transaction).
type Loop struct {
	A    *Applier
	Conn Conn
	Src  cce.Source
	// MaxTxns is the largest group in source transactions (default 1000); MaxWait the longest a group waits for more (default 100 ms).
	MaxTxns int
	MaxWait time.Duration
	// Retries is how many times a group is tried again after a retryable error (default 5); the pause grows from 100 ms.
	Retries int
	// OnStructure is called, between two groups, for every structure the source announces; it returns the table of the plan (target name, types, path), or an error
	// that stops the loop (a changed structure stops the stream at the boundary of the transaction, rule C8).
	OnStructure func(*cce.Structure) (*Table, error)
	// OnGroup is called after every committed group (metrics, the state of the transfer).
	OnGroup func(Result)
}

func (l *Loop) defaults() {
	if l.MaxTxns <= 0 {
		l.MaxTxns = 1000
	}
	if l.MaxWait <= 0 {
		l.MaxWait = 100 * time.Millisecond
	}
	if l.Retries <= 0 {
		l.Retries = 5
	}
}

type item struct {
	it  cce.Item
	err error
}

// Run applies the stream until the source ends (io.EOF: nil), the context ends, or an error that is not retryable.
func (l *Loop) Run(ctx context.Context) error {
	l.defaults()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch := make(chan item, 2*l.MaxTxns)
	go func() {
		defer close(ch)
		for {
			it, err := l.Src.Next(ctx)
			select {
			case ch <- item{it, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	var group []*cce.Txn
	var frags []*cce.Txn
	flush := func() error {
		if len(group) == 0 {
			return nil
		}
		err := l.apply(ctx, group)
		group = nil
		return err
	}
	take := func(it item) (stop bool, err error) {
		if it.err != nil {
			if errors.Is(it.err, io.EOF) {
				return true, flush()
			}
			if ferr := flush(); ferr != nil {
				return true, ferr
			}
			return true, it.err
		}
		switch v := it.it.(type) {
		case *cce.Structure:
			if err := flush(); err != nil {
				return true, err
			}
			if l.OnStructure != nil {
				t, err := l.OnStructure(v)
				if err != nil {
					return true, err
				}
				if t != nil {
					if l.A.Planner.Tables == nil {
						l.A.Planner.Tables = map[int]*Table{}
					}
					l.A.Planner.Tables[v.ID] = t
				}
			}
		case *cce.Txn:
			if !v.Final { // a large transaction arrives in fragments in order; it is applied at the last one
				frags = append(frags, v)
				return false, nil
			}
			if len(frags) > 0 {
				whole := *v
				var evs []cce.Event
				for _, f := range frags {
					evs = append(evs, f.Events...)
				}
				whole.Events = append(evs, v.Events...)
				frags = nil
				v = &whole
			}
			group = append(group, v)
		case *cce.Heartbeat:
			group = append(group, &cce.Txn{ID: "heartbeat", Position: v.Position, CommitTime: v.CommitTime, Seq: v.Seq, Final: true})
		}
		return false, nil
	}
	for {
		var first item
		select {
		case it, ok := <-ch:
			if !ok {
				return flush()
			}
			first = it
		case <-ctx.Done():
			return ctx.Err()
		}
		if stop, err := take(first); stop || err != nil {
			return err
		}
		deadline := time.NewTimer(l.MaxWait)
	collect:
		for len(group) < l.MaxTxns {
			select {
			case it, ok := <-ch:
				if !ok {
					deadline.Stop()
					return flush()
				}
				if stop, err := take(it); stop || err != nil {
					deadline.Stop()
					return err
				}
			case <-deadline.C:
				break collect
			case <-ctx.Done():
				deadline.Stop()
				return ctx.Err()
			default:
				// nothing is queued: apply what there is
				break collect
			}
		}
		deadline.Stop()
		if err := flush(); err != nil {
			return err
		}
	}
}

// apply runs one group with the retries, then acknowledges the source up to the last transaction of the group.
func (l *Loop) apply(ctx context.Context, group []*cce.Txn) error {
	pause := 100 * time.Millisecond
	var err error
	for try := 0; ; try++ {
		var res Result
		res, err = l.A.ApplyGroup(ctx, l.Conn, group)
		if err == nil {
			if l.OnGroup != nil {
				l.OnGroup(res)
			}
			var seq uint64
			for _, t := range group {
				seq = max(seq, t.Seq)
			}
			return l.Src.Ack(ctx, seq)
		}
		if errors.Is(err, ErrStale) && try < l.Retries {
			l.A.Known = nil
			continue
		}
		if !Retryable(err) || try >= l.Retries {
			return fmt.Errorf("applier: a group of %d transactions failed: %w", len(group), err)
		}
		l.A.Known = nil
		select {
		case <-time.After(pause):
		case <-ctx.Done():
			return ctx.Err()
		}
		pause *= 2
	}
}
