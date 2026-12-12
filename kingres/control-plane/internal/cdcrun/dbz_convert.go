// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmap"
)

// The one place where the canonical text of a source value becomes the text that the target takes (design E7): the forward function of the column's mapping (a MySQL zero
// date, a MySQL TIME as an interval, a truncated fraction, a DECFLOAT) and the input form of bytea. It runs between the runner's session and the applier, so the applier
// sees only the target's text.

type colConv struct {
	name     string
	m        cdcmap.Mapping
	nullable bool
	active   bool
}

type tableConv struct {
	table string
	cols  []colConv
	any   bool
}

func buildConv(kind cce.Kind, st *cce.Structure) *tableConv {
	tc := &tableConv{table: st.Table.String(), cols: make([]colConv, len(st.Columns))}
	for i, c := range st.Columns {
		mp := cdcmap.Map(cdcmap.Kind(kind), cdcmap.Column{Name: c.Name, SourceType: c.SourceType, Length: c.Length, Precision: c.Precision, Scale: c.Scale, Unsigned: c.Unsigned, Charset: c.Charset, Nullable: c.Nullable}, cdcmap.Options{})
		cc := colConv{name: c.Name, m: mp, nullable: c.Nullable}
		if mp.Outcome != cdcmap.Refused && (mp.Forward != cdcmap.FwdNone || mp.Family == cdcmap.FamBytes) {
			cc.active = true
			tc.any = true
		}
		tc.cols[i] = cc
	}
	return tc
}

// row converts a row; the error names the table and the column, never the value.
func (tc *tableConv) row(r cce.Row) (cce.Row, error) {
	if r == nil {
		return nil, nil
	}
	out := make(cce.Row, len(r))
	copy(out, r)
	for i := range out {
		if i >= len(tc.cols) || !tc.cols[i].active || out[i].State != cce.Text {
			continue
		}
		cc := tc.cols[i]
		v, err := cc.m.Convert(&out[i].S, cc.nullable)
		if err != nil {
			return nil, fmt.Errorf("table %s column %s: %w", tc.table, cc.name, err)
		}
		if v == nil {
			out[i] = cce.N
			continue
		}
		out[i] = cce.T(cdcmap.TargetInput(cc.m.Family, *v))
	}
	return out, nil
}

func (tc *tableConv) event(e *cce.Event) error {
	var err error
	if e.Before, err = tc.row(e.Before); err != nil {
		return err
	}
	e.After, err = tc.row(e.After)
	return err
}

// txn converts the events of a transaction in place (the events of a spooled one as they are read).
func (s *DbzSession) convertTxn(t *cce.Txn) error {
	s.mu.Lock()
	convs := s.conv
	s.mu.Unlock()
	if len(convs) == 0 {
		return nil
	}
	if t.Spooled != nil {
		t.Spooled = &convSpooled{inner: t.Spooled, convs: convs}
		return nil
	}
	for i := range t.Events {
		if tc := convs[t.Events[i].StructureID]; tc != nil && tc.any {
			if err := tc.event(&t.Events[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

type convSpooled struct {
	inner cce.SpooledEvents
	convs map[int]*tableConv
}

func (c *convSpooled) Open() (cce.EventStream, error) {
	st, err := c.inner.Open()
	if err != nil {
		return nil, err
	}
	return &convStream{inner: st, convs: c.convs}, nil
}
func (c *convSpooled) Len() int       { return c.inner.Len() }
func (c *convSpooled) Release() error { return c.inner.Release() }

type convStream struct {
	inner cce.EventStream
	convs map[int]*tableConv
}

func (s *convStream) Next() (cce.Event, error) {
	e, err := s.inner.Next()
	if err != nil {
		return e, err
	}
	if tc := s.convs[e.StructureID]; tc != nil && tc.any {
		if err := tc.event(&e); err != nil {
			return e, err
		}
	}
	return e, nil
}
func (s *convStream) Close() error { return s.inner.Close() }
