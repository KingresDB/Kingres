// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import "fmt"

// This file is the model of the protocol of docs/design/phase8-atomic-visibility.md
// (revision 6db41363bb): writers, readers, failover, the readiness flag, retention.
// Time is an integer counter "Now" that any event may follow; every clock of the
// model runs at the rate of Now (the design compares only durations of one node).

const (
	MG = 3 // most groups
	MD = 3 // most distributed transactions
)

// Participant statuses.
const (
	stNone = iota
	stRun
	stPrep
	stCommit
	stAbort
)

// Transaction phases.
const (
	phNone = iota
	phStarted
	phSent
	phDecided
	phRolled
)

// Reader phases.
const (
	rIdle = iota
	rAcq
	rWait
	rRan
	rRanBad
	rFailed
)

type Grp struct {
	Boot      uint8
	BootStart int8 // instant of the last start or promotion; -1: since before the model began
	Node      uint8
	LastPrep  int8 // last_prepare_mono; -1 none
	RecOn     bool
	Ready     bool
	GapEnd    int8
	Enf       bool // dtx_window_action = rollback at this node
	AnomT     int8 // instant of the last clock jump (suspend); -1 none
	ReadyAt   int8 // instant kingresd last marked the group ready; -1 none
}

type Txn struct {
	Parts, Origin, Phase uint8
	PNodes               uint8 // node ids of the participants when D started (mutant m16)
	TSend, Lost          int8
	OverT                int8 // instant a decision with an overrun prepare phase was made (count mode); -1 none
	EnfSend              bool // the origin's window action when it sent the first PREPARE (mutant m23 judges by it)
	St                   [MG]uint8
	PrepT                [MG]int8
	InsT                 [MG]int8 // -1: no row
	RowBoot              [MG]uint8
	RowDel               [MG]bool
}

type Snap struct {
	Taken, Lost bool
	Ready       bool // av_state.ready as read under the snapshot

	Xip, Vis [MD]bool
	RowVis   [MD]bool
}

type Rep struct {
	Done bool

	Ready, Young, RecNow, Anomaly bool
	InC                           [MD]bool
	CAge                          [MD]int8
	InP                           [MD]bool
}

type Reader struct {
	Phase, Round uint8
	T0, TStmt    int8
	Lost         int8
	Mask         uint8 // groups acquired in the current round
	StmtSnapped  bool
	S            [MG]Snap
	Rp           [MG]Rep
}

type State struct {
	Now                           int8
	Fails, RecOffs, Freezes, Caps uint8
	G                             [MG]Grp
	D                             [MD]Txn
	R                             Reader
}

// Cfg is one scenario plus the protocol variant under test.
type Cfg struct {
	Name        string
	Mut         uint32 // further mutants active at the same time (bit n: mutant n)
	NG, ND      int
	W, S        int
	R           int // retention (0: no garbage collection)
	MaxRounds   int
	GMask       uint8
	Fails       int  // failovers or restarts allowed
	RecGaps     int  // recording gaps (off then on) allowed
	Freezes     int  // clock freezes allowed
	Caps        int  // evidence rows removed by the row cap allowed
	GFreeze     bool // the clock freezes hit a group (clock_anomaly) instead of the origin or the reader
	NoHorizon   bool // retention ignores open snapshots that hold the transaction in xip (the design as written)
	TextHorizon bool // retention exactly as the text says: only the snapshots of the node of the row count
	NoReadyAge  bool // a group counts as ready at once when kingresd marks it (the design as written)
	NoLiveReady bool // the report reads ready only under its snapshot, not also at call time (the design as written)
	LiteralXip  bool // pending = prepared or committed-after transactions that are IN xip (the design as written)
	XmaxBlind   bool // with LiteralXip: transactions in progress have xid >= snapshot xmax, so xip is empty
	F           int  // ticks a freeze loses
	L3          bool
	Quiesce     bool // reader starts only after every transaction finished and every fault of the scenario happened
	Mutant      int  // 0: the protocol as designed; 1..23: a mutant
	Switch      bool // every group starts in count mode and not ready; the operator switches each to enforce
	// StrictReady: readiness waits until no transaction is in doubt anywhere
	// (a candidate repair of the design's readiness rule).
	StrictReady bool
	// PartsChoices: participant masks a transaction may have (default: all with two or more).
	PartsChoices []uint8
	// OriginMask: the groups that may originate (default: any participant).
	OriginMask uint8
	// SwitchMask: groups that start in count mode (default with Switch: all).
	SwitchMask uint8
	// FaultMask: groups that may fail over, have a recording gap or a clock jump (default: all).
	FaultMask uint8
}

func (c *Cfg) m(n int) bool { return c.Mutant == n || c.Mut&(1<<uint(n)) != 0 }

func (c *Cfg) Wt() int {
	if c.m(2) {
		return 2*(c.W+c.S) - 2
	}
	return 2 * (c.W + c.S)
}
func (c *Cfg) Half() int { return c.Wt() / 2 }

// off: the monotonic clock of boot b has an unrelated origin.
func off(b uint8) int { return -16 * int(b) }

func bit(m uint8, g int) bool { return m>>uint(g)&1 == 1 }

func (c *Cfg) nodeOf(s *State, g int) int { return g + 3*int(s.G[g].Node) }

func initial(c *Cfg) []State {
	var base State
	base.Now = nowConst
	for g := 0; g < c.NG; g++ {
		cnt := c.Switch && (c.SwitchMask == 0 || bit(c.SwitchMask, g))
		base.G[g] = Grp{BootStart: -1, LastPrep: -1, RecOn: true, Ready: !cnt, GapEnd: -1, Enf: !cnt, AnomT: -1, ReadyAt: -1}
	}
	for d := 0; d < MD; d++ {
		base.D[d].OverT = -1
		for g := 0; g < MG; g++ {
			base.D[d].PrepT[g] = -1
			base.D[d].InsT[g] = -1
		}
	}
	base.R.T0, base.R.TStmt = -1, -1
	out := []State{base}
	choices := c.PartsChoices
	if len(choices) == 0 {
		for m := 0; m < 1<<uint(c.NG); m++ {
			n := 0
			for g := 0; g < c.NG; g++ {
				n += m >> uint(g) & 1
			}
			if n >= 2 {
				choices = append(choices, uint8(m))
			}
		}
	}
	for d := 0; d < c.ND; d++ {
		var next []State
		for _, s := range out {
			for _, p := range choices {
				for o := 0; o < c.NG; o++ {
					if !bit(p, o) || (c.OriginMask != 0 && !bit(c.OriginMask, o)) {
						continue
					}
					t := s
					t.D[d].Parts = p
					t.D[d].Origin = uint8(o)
					next = append(next, t)
				}
			}
		}
		out = next
	}
	return out
}

type Move struct {
	Kind    uint8
	A, B, C int8
}

const (
	kTick = iota
	kStart
	kSend
	kPrep
	kDecide
	kRollback
	kCommit
	kAbortPrep
	kRestart
	kRecOff
	kRecOn
	kMakeReady
	kFreezeD
	kFreezeR
	kGC
	kFreezeG
	kCap
	kSwitch
	kStmtSnap
	kRStart
	kSnap
	kReport
	kGather
)

func (m Move) String() string {
	switch m.Kind {
	case kTick:
		return "time passes (one tick)"
	case kStart:
		return fmt.Sprintf("D%d starts and the origin sends the first PREPARE (every participant has an xid)", m.A)
	case kSend:
		return fmt.Sprintf("D%d: the origin sends the first PREPARE", m.A)
	case kPrep:
		return fmt.Sprintf("D%d prepares at g%d (row inserted if recording)", m.A, m.B)
	case kDecide:
		return fmt.Sprintf("D%d: the origin decides (row inserted, local commit)", m.A)
	case kRollback:
		return fmt.Sprintf("D%d: the origin rolls back before any decision", m.A)
	case kCommit:
		return fmt.Sprintf("D%d: COMMIT PREPARED reaches g%d", m.A, m.B)
	case kAbortPrep:
		return fmt.Sprintf("D%d: ROLLBACK PREPARED reaches g%d", m.A, m.B)
	case kRestart:
		if m.B == 1 {
			return fmt.Sprintf("g%d fails over (new boot, new node id)", m.A)
		}
		return fmt.Sprintf("g%d restarts (new boot)", m.A)
	case kRecOff:
		return fmt.Sprintf("g%d: record switched off (a gap; not ready)", m.A)
	case kRecOn:
		return fmt.Sprintf("g%d: record switched on again", m.A)
	case kMakeReady:
		return fmt.Sprintf("g%d: kingresd marks the group ready again", m.A)
	case kFreezeD:
		return fmt.Sprintf("the origin clock of D%d loses %d ticks (suspend)", m.A, m.B)
	case kFreezeR:
		return fmt.Sprintf("the reader clock loses %d ticks (suspend)", m.A)
	case kGC:
		return fmt.Sprintf("D%d: the row at g%d is deleted by retention", m.A, m.B)
	case kFreezeG:
		return fmt.Sprintf("the clock of g%d jumps (suspend): clock_anomaly, then young", m.A)
	case kCap:
		return fmt.Sprintf("D%d: the row cap removes the row at g%d", m.A, m.B)
	case kSwitch:
		return fmt.Sprintf("g%d: dtx_window_action switched to rollback (enforce)", m.A)
	case kStmtSnap:
		return "reader (level 3): the local snapshot is taken at statement start"
	case kRStart:
		return "reader: a round starts (first send)"
	case kSnap:
		return fmt.Sprintf("reader: snapshot taken at g%d", m.A)
	case kReport:
		return fmt.Sprintf("reader: av_report runs at g%d", m.A)
	case kGather:
		return "reader: the last answer arrived; validate and run or retake"
	}
	return "?"
}

func finished(s *State, c *Cfg, d int) bool {
	t := &s.D[d]
	switch t.Phase {
	case phDecided:
		for g := 0; g < c.NG; g++ {
			if bit(t.Parts, g) && t.St[g] != stCommit {
				return false
			}
		}
		return true
	case phRolled:
		for g := 0; g < c.NG; g++ {
			if bit(t.Parts, g) && (t.St[g] == stRun || t.St[g] == stPrep) {
				return false
			}
		}
		return true
	}
	return false
}

type Succ struct {
	M Move
	S State
}

func succ(c *Cfg, s *State) []Succ {
	var out []Succ
	add := func(m Move, n State) { out = append(out, Succ{m, n}) }
	if s.R.Phase == rRan || s.R.Phase == rRanBad || s.R.Phase == rFailed {
		return nil
	}
	now := int(s.Now)
	{
		n := *s
		c.tick(&n)
		if n != *s {
			add(Move{Kind: kTick}, n)
		}
	}
	// ---- writers
	for d := 0; d < c.ND; d++ {
		t := &s.D[d]
		o := int(t.Origin)
		switch t.Phase {
		case phNone:
			if d > 0 && s.D[d-1].Phase == phNone {
				break
			}
			n := *s
			nt := &n.D[d]
			nt.Phase = phSent
			nt.TSend = s.Now
			nt.EnfSend = s.G[o].Enf
			for g := 0; g < c.NG; g++ {
				if bit(t.Parts, g) {
					nt.St[g] = stRun
					nt.PNodes |= 1 << uint(c.nodeOf(s, g))
				}
			}
			add(Move{Kind: kStart, A: int8(d)}, n)
		}
		if t.Phase == phSent {
			for g := 0; g < c.NG; g++ {
				if bit(t.Parts, g) && g != o && t.St[g] == stRun {
					n := *s
					nt := &n.D[d]
					nt.St[g] = stPrep
					nt.PrepT[g] = s.Now
					if s.G[g].RecOn {
						nt.InsT[g] = s.Now
						nt.RowBoot[g] = s.G[g].Boot
						if !c.m(12) || n.G[g].LastPrep < 0 {
							n.G[g].LastPrep = s.Now
						}
					}
					add(Move{Kind: kPrep, A: int8(d), B: int8(g)}, n)
				}
			}
			ok := t.St[o] == stRun
			for g := 0; g < c.NG; g++ {
				if bit(t.Parts, g) && g != o && t.St[g] != stPrep {
					ok = false
				}
			}
			if ok {
				measured := now - int(t.TSend)
				if c.m(20) {
					measured -= int(t.Lost)
					if measured < 0 {
						measured = 0
					}
				}
				// enforce: the origin rolls back instead of deciding
				if (!c.m(5) && (s.G[o].Enf && !c.m(23) || t.EnfSend && c.m(23)) && measured > c.W) || (!c.m(20) && t.Lost > 0) {
					ok = false
				}
			}
			if ok {
				n := *s
				nt := &n.D[d]
				nt.Phase = phDecided
				nt.TSend = -1
				nt.St[o] = stCommit
				if c.Switch && now-int(t.TSend) > c.W {
					nt.OverT = s.Now
				}
				if s.G[o].RecOn && !c.m(9) {
					nt.InsT[o] = s.Now
					nt.RowBoot[o] = s.G[o].Boot
					if !c.m(21) {
						if !c.m(12) || n.G[o].LastPrep < 0 {
							n.G[o].LastPrep = s.Now
						}
					}
				}
				add(Move{Kind: kDecide, A: int8(d)}, n)
			}
		}
		forced := false
		for g := 0; g < c.NG; g++ {
			if bit(t.Parts, g) && t.St[g] == stAbort {
				forced = true
			}
		}
		if t.Phase == phSent && (now-int(t.TSend) > c.W || t.Lost > 0) {
			forced = true
		}
		if (t.Phase == phStarted || t.Phase == phSent) && forced {
			n := *s
			nt := &n.D[d]
			nt.Phase = phRolled
			nt.TSend = -1
			for g := 0; g < c.NG; g++ {
				if bit(t.Parts, g) && t.St[g] == stRun {
					nt.St[g] = stAbort
				}
			}
			add(Move{Kind: kRollback, A: int8(d)}, n)
		}
		if t.Phase == phDecided {
			for g := 0; g < c.NG; g++ {
				if bit(t.Parts, g) && g != o && t.St[g] == stPrep {
					n := *s
					n.D[d].St[g] = stCommit
					n.D[d].PrepT[g] = -1
					add(Move{Kind: kCommit, A: int8(d), B: int8(g)}, n)
				}
			}
		}
		if t.Phase == phRolled {
			for g := 0; g < c.NG; g++ {
				if bit(t.Parts, g) && t.St[g] == stPrep {
					n := *s
					n.D[d].St[g] = stAbort
					n.D[d].PrepT[g] = -1
					add(Move{Kind: kAbortPrep, A: int8(d), B: int8(g)}, n)
				}
			}
		}
	}
	// ---- failover or restart
	if int(s.Fails) < c.Fails {
		for g := 0; g < c.NG; g++ {
			for fo := 0; fo < 2; fo++ {
				if c.FaultMask != 0 && !bit(c.FaultMask, g) {
					continue
				}
				if fo == 1 && s.G[g].Node == 1 {
					continue
				}
				n := *s
				n.Fails++
				gg := &n.G[g]
				gg.Boot++
				gg.BootStart = s.Now
				gg.LastPrep = -1
				if fo == 1 {
					gg.Node = 1
					if !c.m(26) {
						// the failover task marks the promoted group not ready
						gg.Ready = false
						gg.GapEnd = s.Now
					} else if !s.G[g].Ready {
						gg.Ready = true // stale av_state of a lagging standby
						gg.RecOn = true
					}
				}
				for d := 0; d < c.ND; d++ {
					if n.D[d].St[g] == stRun {
						n.D[d].St[g] = stAbort
					}
				}
				if s.R.Phase == rAcq && s.R.S[g].Taken {
					n.R.S[g].Lost = true
				}
				add(Move{Kind: kRestart, A: int8(g), B: int8(fo)}, n)
			}
		}
	}
	// ---- recording gaps and readiness
	if int(s.RecOffs) < c.RecGaps {
		for g := 0; g < c.NG; g++ {
			if s.G[g].RecOn && (c.FaultMask == 0 || bit(c.FaultMask, g)) {
				n := *s
				n.RecOffs++
				n.G[g].RecOn = false
				n.G[g].Ready = false
				add(Move{Kind: kRecOff, A: int8(g)}, n)
			}
		}
	}
	if c.Switch {
		for g := 0; g < c.NG; g++ {
			if !s.G[g].Enf {
				n := *s
				n.G[g].Enf = true
				n.G[g].GapEnd = s.Now
				add(Move{Kind: kSwitch, A: int8(g)}, n)
			}
		}
	}
	for g := 0; g < c.NG; g++ {
		if !s.G[g].RecOn {
			n := *s
			n.G[g].RecOn = true
			n.G[g].GapEnd = s.Now
			add(Move{Kind: kRecOn, A: int8(g)}, n)
		}
		if s.G[g].RecOn && s.G[g].Enf && !s.G[g].Ready && now-int(s.G[g].GapEnd) >= c.Wt() {
			okr := true
			if c.Switch && !c.m(23) {
				// N2: no overrun counted in the last Wt+W, and no prepared transaction
				// older than dtx_window anywhere
				for d := 0; d < c.ND; d++ {
					t := &s.D[d]
					if t.OverT >= 0 && now-int(t.OverT) < c.Wt()+c.W {
						okr = false
					}
					for p := 0; p < c.NG; p++ {
						if t.St[p] == stPrep && now-int(t.PrepT[p]) > c.W {
							okr = false
						}
					}
				}
			}
			if c.Switch {
				for p := 0; p < c.NG; p++ {
					if !s.G[p].Enf {
						okr = false // cluster-wide settings
					}
				}
			}
			for d := 0; d < c.ND && okr; d++ {
				for p := 0; p < c.NG; p++ {
					if s.D[d].St[p] != stPrep {
						continue
					}
					if c.StrictReady || int(s.D[d].PrepT[p]) <= int(s.G[g].GapEnd) {
						okr = false
						break
					}
				}
			}
			if okr {
				n := *s
				n.G[g].Ready = true
				n.G[g].ReadyAt = s.Now
				n.G[g].GapEnd = -1
				add(Move{Kind: kMakeReady, A: int8(g)}, n)
			}
		}
	}
	// ---- clock freezes (a suspend: CLOCK_MONOTONIC does not count it)
	if !c.GFreeze && int(s.Freezes) < c.Freezes {
		for d := 0; d < c.ND; d++ {
			t := &s.D[d]
			if t.Phase == phSent && now-int(t.TSend) >= int(t.Lost)+c.F {
				n := *s
				n.Freezes++
				n.D[d].Lost += int8(c.F)
				add(Move{Kind: kFreezeD, A: int8(d), B: int8(c.F)}, n)
			}
		}
		if s.R.Phase == rAcq && now-int(s.R.T0) >= int(s.R.Lost)+c.F {
			n := *s
			n.Freezes++
			n.R.Lost += int8(c.F)
			add(Move{Kind: kFreezeR, A: int8(c.F)}, n)
		}
	}
	if c.GFreeze && int(s.Freezes) < c.Freezes {
		for g := 0; g < c.NG; g++ {
			n := *s
			n.Freezes++
			n.G[g].AnomT = s.Now
			add(Move{Kind: kFreezeG, A: int8(g)}, n)
		}
	}
	if int(s.Caps) < c.Caps {
		for d := 0; d < c.ND; d++ {
			for g := 0; g < c.NG; g++ {
				if s.D[d].InsT[g] >= 0 && !s.D[d].RowDel[g] && s.D[d].St[g] == stCommit {
					n := *s
					n.Caps++
					n.D[d].RowDel[g] = true
					if !c.m(25) {
						for p := 0; p < c.NG; p++ { // the cluster becomes not ready
							n.G[p].Ready = false
							n.G[p].GapEnd = s.Now
						}
					}
					add(Move{Kind: kCap, A: int8(d), B: int8(g)}, n)
				}
			}
		}
	}
	// ---- retention
	if c.R > 0 {
		for d := 0; d < c.ND; d++ {
			t := &s.D[d]
			for g := 0; g < c.NG; g++ {
				if t.InsT[g] < 0 || t.RowDel[g] || now-int(t.InsT[g]) < c.R {
					continue
				}
				ok := true
				if !c.NoHorizon && s.R.Phase == rAcq {
					for q := 0; q < c.NG; q++ {
						if c.TextHorizon && q != g {
							continue
						}
						if s.R.S[q].Taken && s.R.S[q].Xip[d] {
							ok = false // the horizon: an open snapshot has the transaction in xip
						}
					}
				}
				if !c.m(19) && ok {
					for p := 0; p < c.NG; p++ {
						if t.St[p] == stPrep || t.St[p] == stRun {
							ok = false
						}
					}
				} else if t.St[g] == stPrep {
					ok = false // only "not prepared on this node" is checked
				}
				if ok {
					n := *s
					n.D[d].RowDel[g] = true
					add(Move{Kind: kGC, A: int8(d), B: int8(g)}, n)
				}
			}
		}
	}
	// ---- reader
	r := &s.R
	if c.L3 && r.Phase == rIdle && !r.StmtSnapped {
		n := *s
		n.R.StmtSnapped = true
		n.R.TStmt = s.Now
		takeSnap(c, &n, 0)
		add(Move{Kind: kStmtSnap}, n)
	}
	if (r.Phase == rIdle && (!c.L3 || r.StmtSnapped)) || r.Phase == rWait {
		okStart := true
		if r.Phase == rIdle && c.Quiesce {
			if int(s.Fails) < c.Fails || int(s.Freezes) < c.Freezes || int(s.RecOffs) < c.RecGaps || int(s.Caps) < c.Caps {
				okStart = false
			}
			for d := 0; d < c.ND; d++ {
				if !finished(s, c, d) {
					okStart = false
				}
			}
		}
		if okStart {
			n := *s
			nr := &n.R
			if nr.Phase == rIdle {
				nr.Round = 1
				nr.Mask = c.GMask
			}
			nr.Phase = rAcq
			nr.T0 = s.Now
			nr.Lost = 0
			for g := 0; g < c.NG; g++ {
				if !bit(c.GMask, g) || !bit(nr.Mask, g) {
					continue
				}
				if c.L3 && g == 0 && nr.Round == 1 {
					nr.Rp[g] = Rep{} // the snapshot of statement start stays
					continue
				}
				nr.S[g] = Snap{}
				nr.Rp[g] = Rep{}
			}
			add(Move{Kind: kRStart}, n)
		}
	}
	if r.Phase == rAcq {
		for g := 0; g < c.NG; g++ {
			if !bit(c.GMask, g) || !bit(r.Mask, g) {
				continue
			}
			if !r.S[g].Taken {
				n := *s
				takeSnap(c, &n, g)
				add(Move{Kind: kSnap, A: int8(g)}, n)
			} else if !r.Rp[g].Done {
				n := *s
				doReport(c, &n, g)
				add(Move{Kind: kReport, A: int8(g)}, n)
			}
		}
		all := true
		for g := 0; g < c.NG; g++ {
			if bit(c.GMask, g) && !r.Rp[g].Done {
				all = false
			}
		}
		if all {
			n := *s
			gather(c, &n)
			add(Move{Kind: kGather}, n)
		}
	}
	return out
}

func takeSnap(c *Cfg, s *State, g int) {
	sn := &s.R.S[g]
	*sn = Snap{Taken: true, Ready: s.G[g].Ready && (c.NoReadyAge || s.G[g].ReadyAt < 0 || int(s.Now)-int(s.G[g].ReadyAt) > c.S)}
	for d := 0; d < c.ND; d++ {
		t := &s.D[d]
		if c.LiteralXip {
			sn.Xip[d] = !c.XmaxBlind && (t.St[g] == stRun || t.St[g] == stPrep)
		} else {
			sn.Xip[d] = t.St[g] != stCommit && t.St[g] != stAbort // invisible in the snapshot (pg_visible_in_snapshot)
		}
		sn.Vis[d] = t.St[g] == stCommit
		sn.RowVis[d] = sn.Vis[d] && t.InsT[g] >= 0 && !t.RowDel[g]
	}
}

func doReport(c *Cfg, s *State, g int) {
	rp := &s.R.Rp[g]
	sn := &s.R.S[g]
	gg := &s.G[g]
	*rp = Rep{Done: true}
	rp.Ready = sn.Ready && (c.NoLiveReady || gg.Ready)
	rp.RecNow = gg.RecOn
	rp.Young = gg.BootStart >= 0 && int(s.Now)-int(gg.BootStart) < c.Wt()+c.W
	if gg.AnomT >= 0 {
		if c.m(24) || int(s.Now)-int(gg.AnomT) < c.Wt() {
			rp.Anomaly = true // m24: sticky, never recovers
		}
		if int(s.Now)-int(gg.AnomT) < c.Wt()+c.W {
			rp.Young = true
		}
	}
	win := c.Wt()
	scan := gg.LastPrep >= 0 && int(s.Now)-int(gg.LastPrep) <= win
	if scan {
		for d := 0; d < c.ND; d++ {
			t := &s.D[d]
			vis := sn.RowVis[d]
			if c.m(7) {
				vis = t.St[g] == stCommit && t.InsT[g] >= 0 && !t.RowDel[g]
			}
			if !vis {
				continue
			}
			if !c.m(11) && t.RowBoot[g] != gg.Boot {
				continue
			}
			age := (int(s.Now) + off(gg.Boot)) - (int(t.InsT[g]) + off(t.RowBoot[g]))
			if age <= win {
				rp.InC[d] = true
				rp.CAge[d] = int8(min(age, c.Half()+1))
			}
		}
	}
	for d := 0; d < c.ND; d++ {
		t := &s.D[d]
		if !sn.Xip[d] {
			continue
		}
		switch t.St[g] {
		case stPrep:
			rp.InP[d] = true // (a) pg_prepared_xacts: no row needed
		case stCommit:
			if !c.m(4) && t.InsT[g] >= 0 && !t.RowDel[g] {
				rp.InP[d] = true // (b) the lookup by xid with the latest snapshot
			}
		}
	}
}

// partsInG: the groups of G that D's row names as participants.
func partsInG(c *Cfg, s *State, d int) []int {
	var out []int
	for g := 0; g < c.NG; g++ {
		if !bit(c.GMask, g) {
			continue
		}
		if c.m(16) {
			if bit(s.D[d].PNodes, c.nodeOf(s, g)) {
				out = append(out, g)
			}
		} else if bit(s.D[d].Parts, g) {
			out = append(out, g)
		}
	}
	return out
}

func gather(c *Cfg, s *State) {
	r := &s.R
	retry := func(mask uint8) {
		if int(r.Round) >= c.MaxRounds || c.L3 {
			r.Phase = rFailed
			return
		}
		r.Round++
		r.Phase = rWait
		r.Mask = mask
	}
	for g := 0; g < c.NG; g++ {
		if bit(c.GMask, g) && r.S[g].Lost {
			retry(c.GMask) // the helper session died
			return
		}
	}
	first := int(r.T0)
	if c.L3 && !c.m(18) && r.TStmt >= 0 {
		first = int(r.TStmt)
	}
	span := int(s.Now) - first
	if c.m(20) {
		span -= int(r.Lost)
		if span < 0 {
			span = 0
		}
	} else if r.Lost > 0 {
		retry(c.GMask) // clock_anomaly: BOOTTIME and MONOTONIC diverge
		return
	}
	if span > c.S && !c.m(6) {
		retry(c.GMask)
		return
	}
	for g := 0; g < c.NG; g++ {
		if !bit(c.GMask, g) {
			continue
		}
		rp := &r.Rp[g]
		if !c.m(10) && !rp.RecNow {
			retry(c.GMask)
			return
		}
		if !c.m(10) && !c.m(17) && !rp.Ready {
			retry(c.GMask)
			return
		}
		if !c.m(15) && !c.m(10) && rp.Young {
			// the young wait has its own budget (av_young_wait): the round count is not consumed
			r.Phase = rWait
			r.Mask = c.GMask
			return
		}
		if !c.m(10) && rp.Anomaly {
			r.Phase = rWait
			r.Mask = c.GMask
			return
		}
	}
	if !c.m(22) && !c.m(10) {
		for g := 0; g < c.NG; g++ {
			if !bit(c.GMask, g) && (!s.G[g].Ready || !s.G[g].RecOn) {
				retry(c.GMask) // readiness is cluster-wide: a node outside the statement can originate
				return
			}
		}
	}
	var viol uint8
	half := c.Half()
	skip := c.m(8) && r.Round > 1
	if !skip {
		for d := 0; d < c.ND; d++ {
			ps := partsInG(c, s, d)
			for _, g1 := range ps {
				if r.Rp[g1].InC[d] && int(r.Rp[g1].CAge[d]) <= half {
					for _, g2 := range ps {
						if g2 == g1 || (c.m(1) && g1 > g2) {
							continue
						}
						if !r.Rp[g2].InC[d] {
							viol |= 1 << uint(g2)
						}
					}
				}
			}
			if !c.m(3) {
				for _, g2 := range ps {
					if !r.Rp[g2].InP[d] {
						continue
					}
					for _, g1 := range ps {
						if g1 == g2 || (c.m(1) && g2 > g1) {
							continue
						}
						if r.Rp[g1].InC[d] {
							viol |= 1 << uint(g2)
						} else if !c.m(13) && r.S[g1].RowVis[d] {
							viol |= 1 << uint(g2) // unresolved lookup at g1 under its snapshot
						}
						// a miss at a ready group is a true "invisible"
					}
				}
			}
		}
	}
	if viol != 0 {
		if c.L3 {
			r.Phase = rFailed
			return
		}
		mask := c.GMask
		if c.m(8) || c.m(14) {
			mask = viol // keep the snapshots of the other groups
		}
		retry(mask)
		return
	}
	r.Phase = rRan
	for d := 0; d < c.ND; d++ {
		var seen, vis bool
		for g := 0; g < c.NG; g++ {
			if bit(c.GMask, g) && bit(s.D[d].Parts, g) {
				if !seen {
					vis = r.S[g].Vis[d]
					seen = true
				} else if r.S[g].Vis[d] != vis {
					r.Phase = rRanBad
				}
			}
		}
	}
}

func (c *Cfg) describe(s *State) string {
	str := fmt.Sprintf("now=%d reader=%d round=%d", s.Now, s.R.Phase, s.R.Round)
	for d := 0; d < c.ND; d++ {
		t := &s.D[d]
		str += fmt.Sprintf(" | D%d ph=%d org=g%d st=", d, t.Phase, t.Origin)
		for g := 0; g < c.NG; g++ {
			str += fmt.Sprintf("%d", t.St[g])
		}
	}
	return str
}

// nowConst is the fixed value of Now: time passing is modelled by moving every stored
// instant one step into the past (saturating at the oldest age that any rule can tell
// apart), so that the state space is finite and independent of absolute time.
const nowConst = 64

// K is the age at which an instant is "old enough that no rule distinguishes it".
func (c *Cfg) K() int {
	k := c.Wt() + c.W + 2
	if c.R+1 > k {
		k = c.R + 1
	}
	if c.F+c.Wt()+c.W+2 > k && c.Freezes > 0 {
		k = c.F + c.Wt() + c.W + 2
	}
	return k
}

func (c *Cfg) tick(n *State) {
	fl := int8(nowConst - c.K())
	up := func(p *int8) {
		if *p >= 0 && *p > fl {
			*p--
		}
	}
	// drop an instant once no rule can tell it from "long ago" (keeps the state space small)
	drop := func(p *int8, limit int) {
		if *p >= 0 && nowConst-int(*p) > limit {
			*p = -1
		}
	}
	for g := 0; g < MG; g++ {
		gg := &n.G[g]
		up(&gg.BootStart)
		drop(&gg.BootStart, c.Wt()+c.W)
		up(&gg.GapEnd)
		up(&gg.LastPrep)
		drop(&gg.LastPrep, c.Wt())
		up(&gg.AnomT)
		if !c.m(24) {
			drop(&gg.AnomT, c.Wt()+c.W)
		}
		up(&gg.ReadyAt)
		drop(&gg.ReadyAt, c.S)
	}
	for d := 0; d < MD; d++ {
		t := &n.D[d]
		up(&t.TSend)
		up(&t.OverT)
		for g := 0; g < MG; g++ {
			up(&t.PrepT[g])
			up(&t.InsT[g])
		}
	}
	up(&n.R.T0)
	up(&n.R.TStmt)
	if c.Freezes == 0 {
		// the span only matters up to slop
		for _, p := range []*int8{&n.R.T0, &n.R.TStmt} {
			if *p >= 0 && nowConst-int(*p) > c.S+1 {
				*p = int8(nowConst - c.S - 1)
			}
		}
	}
}
