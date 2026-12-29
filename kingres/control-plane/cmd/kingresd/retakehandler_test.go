// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
)

// The answer to GET /failover/unpromoted: under the lifecycle lock, never "unpromoted" for an instance that is out of recovery, adopted for a
// promotion, or whose timeline a promotion raised before its first checkpoint.
func TestAnswerUnpromoted(t *testing.T) {
	ctx := context.Background()
	type facts struct {
		inRecovery        bool
		timeline, promote int64
		adopted, busy     bool
		unlisted          bool
	}
	answer := func(f facts) (failover.UnpromotedAnswer, error) {
		locked := false
		return answerUnpromoted(ctx, unpromotedSource{
			lock: func(context.Context) (func(), error) {
				if f.busy {
					return nil, errors.New("held")
				}
				locked = true
				return func() { locked = false }, nil
			},
			instances: func(context.Context) ([]unpromotedInstance, error) {
				if f.unlisted {
					return nil, errors.New("a role file cannot be read")
				}
				return []unpromotedInstance{{id: 7, standby: true, running: true}}, nil
			},
			query: func(context.Context, int) (bool, int64, int64, string, error) {
				if !locked {
					t.Fatal("asked without the lifecycle lock")
				}
				return f.inRecovery, f.timeline, f.promote, "sys", nil
			},
			adopted: func() bool {
				if !locked {
					t.Fatal("the adoption was read without the lifecycle lock")
				}
				return f.adopted
			},
		})
	}
	if a, err := answer(facts{inRecovery: true, timeline: 2}); err != nil || !a.Unpromoted || a.Timeline != 2 || a.SystemIdentifier != "sys" || a.Instances != 1 {
		t.Fatalf("a standby: %+v %v", a, err)
	}
	if a, _ := answer(facts{inRecovery: true, timeline: 2, promote: 3}); a.Timeline != 3 {
		t.Fatalf("the timeline a promotion wrote: %+v", a)
	}
	if a, _ := answer(facts{timeline: 2}); a.Unpromoted {
		t.Fatalf("out of recovery: %+v", a)
	}
	if a, _ := answer(facts{inRecovery: true, timeline: 2, adopted: true}); a.Unpromoted {
		t.Fatalf("adopted for a promotion: %+v", a)
	}
	var ce *internalapi.CallError
	if _, err := answer(facts{busy: true}); !errors.As(err, &ce) || ce.Code != "unavailable" {
		t.Fatalf("busy: %v", err)
	}
	if a, err := answer(facts{unlisted: true}); !errors.As(err, &ce) || ce.Code != "unavailable" || a.Instances != 0 {
		t.Fatalf("instances that are not all known: %+v %v", a, err)
	}
	for _, column := range []string{"pg_is_in_recovery()", "received_tli", "min_recovery_end_timeline", "system_identifier"} {
		if !strings.Contains(unpromotedQuery, column) {
			t.Errorf("the question does not ask for %s", column)
		}
	}
}

// POST /failover/retake claims only when the servers show that nothing was promoted.
func TestRetakeHeld(t *testing.T) {
	ctx := context.Background()
	standby := failover.UnpromotedAnswer{Unpromoted: true, Instances: 1, Timeline: 2, SystemIdentifier: "sys"}
	run := func(onlyOwner bool, answers map[string]failover.UnpromotedAnswer) error {
		claimed, err := retakeHeld(ctx, retakeSource{
			retakeUnused: func(ctx context.Context, group int32, epoch int64, unused func(context.Context, string, bool) error) (bool, error) {
				if group != 1 || epoch != 5 {
					t.Fatalf("asked for group %d epoch %d", group, epoch)
				}
				if err := unused(ctx, "b", onlyOwner); err != nil {
					return false, err
				}
				return true, nil
			},
			controlData: func(context.Context) (map[string]string, error) {
				return map[string]string{"Latest checkpoint's TimeLineID": "2", "Database system identifier": "sys"}, nil
			},
			members: func() []string { return []string{"a", "b", "c"} },
			self:    "a",
			ask: func(_ context.Context, server string, group int32) (failover.UnpromotedAnswer, error) {
				if group != 1 {
					t.Fatalf("asked %s about group %d", server, group)
				}
				if a, ok := answers[server]; ok {
					return a, nil
				}
				return failover.UnpromotedAnswer{}, errors.New("silent")
			},
		}, failover.RetakeRequest{Group: 1, Epoch: 5})
		if claimed != (err == nil) {
			t.Fatalf("claimed %t with %v", claimed, err)
		}
		return err
	}
	if err := run(false, map[string]failover.UnpromotedAnswer{"b": standby, "c": standby}); err != nil {
		t.Fatal(err)
	}
	if err := run(true, map[string]failover.UnpromotedAnswer{"b": standby}); err != nil {
		t.Fatalf("only the owner can have promoted: %v", err)
	}
	for name, answers := range map[string]map[string]failover.UnpromotedAnswer{
		"a silent server":  {"b": standby},
		"a silent owner":   {"c": standby},
		"a promoted copy":  {"b": standby, "c": {Instances: 1, Reason: "the instance is out of recovery"}},
		"a newer timeline": {"b": standby, "c": {Unpromoted: true, Instances: 1, Timeline: 3, SystemIdentifier: "sys"}},
		"another system":   {"b": standby, "c": {Unpromoted: true, Instances: 1, Timeline: 2, SystemIdentifier: "other"}},
	} {
		if err := run(false, answers); err == nil {
			t.Errorf("%s: claimed", name)
		}
	}
}

// POST /failover/retake first ends the hand-over of a group whose epoch is this server's own, and claims nothing then or when that fails.
func TestRetakeEndsItsOwnHandOverFirst(t *testing.T) {
	broken := errors.New("no majority")
	for name, c := range map[string]struct {
		ended          bool
		err            error
		wantEnd, claim bool
	}{
		"its own epoch":     {ended: true, wantEnd: true},
		"another's epoch":   {claim: true},
		"it cannot be read": {err: broken},
	} {
		t.Run(name, func(t *testing.T) {
			asked, claims := 0, 0
			ended, claimed, err := retakeGroup(context.Background(), retakeSource{
				endOwn: func(_ context.Context, group int32, epoch int64) (bool, error) {
					if asked++; group != 1 || epoch != 5 {
						t.Fatalf("asked for group %d epoch %d", group, epoch)
					}
					return c.ended, c.err
				},
				retakeUnused: func(context.Context, int32, int64, func(context.Context, string, bool) error) (bool, error) {
					claims++
					return true, nil
				},
			}, failover.RetakeRequest{Group: 1, Epoch: 5})
			if ended != c.wantEnd || claimed != c.claim || !errors.Is(err, c.err) || asked != 1 || (claims == 1) != c.claim {
				t.Fatalf("ended %t, claimed %t, %v; asked %d, claims %d", ended, claimed, err, asked, claims)
			}
		})
	}
}

// The answer that the instances are not all known says which one and why.
func TestTheUnknownInstanceIsNamedInTheAnswer(t *testing.T) {
	_, err := answerUnpromoted(context.Background(), unpromotedSource{
		lock: func(context.Context) (func(), error) { return func() {}, nil },
		instances: func(context.Context) ([]unpromotedInstance, error) {
			return nil, errors.New("directory 7 cannot be read")
		},
	})
	if err == nil || !strings.Contains(err.Error(), "directory 7 cannot be read") {
		t.Fatalf("%v", err)
	}
}
