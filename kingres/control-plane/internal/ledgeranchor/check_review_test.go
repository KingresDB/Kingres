// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgeranchor

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor/ots"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor/worm"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// The tests of the findings of the independent review of phase 18 task 1 (M1 to M4, L1, L2).

func problemCodes(c api.LedgerAnchorsCheck) string {
	var cs []string
	for _, it := range c.Items {
		cs = append(cs, codes(it))
	}
	return strings.Join(cs, " | ")
}

// M1: a record that is marked superseded with nothing that replaces it is a finding; one that was replaced is skipped.
func TestCheckASupersededRecordIsSkippedOnlyWhenSomethingReplacedIt(t *testing.T) {
	e := newEnv(t)
	e.addWorm("vault")
	e.putAgg("shop", 3)
	_ = e.runEnqueue()
	_ = e.runSubmit()
	e.withSources(nil)
	e.st.mu.Lock()
	for _, r := range e.st.rows {
		r.State = anchor.StateSuperseded
	}
	e.st.mu.Unlock()
	c := e.check(CheckOptions{})
	if OverallResult(c.Items) != api.CheckFailed || !strings.Contains(problemCodes(c), CodeRecordInconsistent) {
		t.Fatalf("%s", problemCodes(c))
	}
	// a newer checkpoint has its own record: the older one is superseded for a reason
	e.putAgg("shop", 4)
	_ = e.runEnqueue()
	_ = e.runSubmit()
	c = e.check(CheckOptions{})
	for _, it := range c.Items {
		if it.AggregateSize == 3 && it.Kind == "worm" && strings.Contains(codes(it), CodeRecordInconsistent) {
			t.Errorf("a superseded record with a successor was reported: %s", problemCodes(c))
		}
	}
}

// M1: anchor records that were deleted: the newest anchored size is lower than the one an earlier check verified.
func TestCheckDeletedAnchorRecordsAreFoundFromTheEarlierCheck(t *testing.T) {
	e := newEnv(t)
	e.anchoredWorm()
	e.withSources(nil)
	tg, _ := e.st.Targets(e.ctx())
	if c := e.check(CheckOptions{Previous: map[int64]int64{tg[0].ID: 3}}); OverallResult(c.Items) != api.CheckOK {
		t.Fatalf("what the earlier check saw is still there: %s", problemCodes(c))
	}
	c := e.check(CheckOptions{Previous: map[int64]int64{tg[0].ID: 9}})
	if OverallResult(c.Items) != api.CheckFailed || !strings.Contains(problemCodes(c), CodeRecordsMissing) {
		t.Errorf("%s", problemCodes(c))
	}
}

// M2: a target that was repointed proves nothing about the object that was anchored: it is not read back, and the problem has its own code.
func TestCheckATargetThatWasRepointedIsNotReadBack(t *testing.T) {
	e := newEnv(t)
	e.anchoredWorm()
	reads := 0
	e.withSources(func(c *CheckSources) {
		c.WORMPlace = func(TargetRow) (string, string, error) { return "https://other.example.com", "another-bucket", nil }
		c.ReadWORM = func(context.Context, TargetRow, anchor.WORMEvidence) (worm.ReadBack, error) {
			reads++
			return worm.ReadBack{}, nil
		}
	})
	it := wantItem(t, e.check(CheckOptions{}), api.CheckIncomplete, CodeWormTargetChanged)
	if reads != 0 || !strings.Contains(it.Problems[0].Detail, "another-bucket") {
		t.Errorf("reads %d, %+v", reads, it.Problems)
	}
	// the default reads the configuration of the target: it is the bucket and the endpoint of the evidence on an unchanged target
	e.withSources(nil)
	wantItem(t, e.check(CheckOptions{}), api.CheckOK, "")
	tg, _ := e.st.Targets(e.ctx())
	ep, bucket, err := wormPlace(tg[0])
	if err != nil || ep != e.s3.srv.URL || bucket != fakeBucket {
		t.Errorf("%q %q %v", ep, bucket, err)
	}
}

// M2: only a missing key or version is a missing object; a missing bucket and a 404 that says nothing are not.
func TestCheckTheCodeOf404DecidesWhetherTheVersionIsGone(t *testing.T) {
	for _, c := range []struct {
		code   string
		result string
		want   string
	}{
		{"s3_nosuchkey", api.CheckFailed, CodeWormMissing},
		{"s3_nosuchversion", api.CheckFailed, CodeWormMissing},
		{"s3_nosuchbucket", api.CheckIncomplete, CodeWormNotFetched},
		{"http_status", api.CheckIncomplete, CodeWormNotFetched},
	} {
		e := newEnv(t)
		e.anchoredWorm()
		e.withSources(func(cs *CheckSources) {
			cs.ReadWORM = func(context.Context, TargetRow, anchor.WORMEvidence) (worm.ReadBack, error) {
				return worm.ReadBack{}, &anchor.Error{Target: anchor.KindWORM, Op: "check-get", Status: http.StatusNotFound, Code: c.code, Text: "unexpected answer"}
			}
		})
		wantItem(t, e.check(CheckOptions{}), c.result, c.want)
	}
}

// M3: a lock that has ended is not ok: the object can be deleted or replaced now.
func TestCheckALockThatHasExpiredIsIncompleteNeverOk(t *testing.T) {
	e := newEnv(t)
	e.anchoredWorm()
	e.withSources(nil)
	e.clock.Advance(40 * 24 * time.Hour) // retentionDays is 30
	it := wantItem(t, e.check(CheckOptions{}), api.CheckIncomplete, CodeWormLockExpired)
	if !strings.Contains(it.Problems[0].Detail, "no longer protects") {
		t.Errorf("%s", it.Problems[0].Detail)
	}
	if !strings.Contains(strings.Join(it.Checked, " "), "read back from the store") {
		t.Errorf("the object was not read back: %v", it.Checked)
	}
}

// M4: more records than a run reads is not ok, whatever the records that were read say, and a target whose newest anchor is outside the cap is not called unanchored.
func TestCheckMoreRecordsThanARunReadsIsIncompleteAndNamesNoFalseGap(t *testing.T) {
	e := newEnv(t)
	e.addWorm("vault")
	e.addWorm("vault2")
	for _, size := range []int64{3, 4} {
		e.putAgg("shop", size)
		_ = e.runEnqueue()
		_ = e.runSubmit()
	}
	e.withSources(func(c *CheckSources) { c.MaxRecords = 1 })
	c := e.check(CheckOptions{})
	if !c.Truncated || OverallResult(c.Items) != api.CheckIncomplete || !strings.Contains(problemCodes(c), CodeRecordsNotRead) {
		t.Fatalf("%v %s", c.Truncated, problemCodes(c))
	}
	if strings.Contains(problemCodes(c), CodeNewestNotAnchored) {
		t.Errorf("a target that anchored the newest checkpoint was said not to have: %s", problemCodes(c))
	}
	// the one record that was read is ok: the result is incomplete only because of what was not read
	for _, it := range c.Items {
		if it.Kind == "worm" && it.Result != api.CheckOK {
			t.Errorf("%s", codes(it))
		}
	}
}

// L1: an attestation of the evidence that failed its checks is said, though another one carries the result.
func TestCheckAnOkOtsSaysWhatOtherClaimsFailed(t *testing.T) {
	e := newEnv(t)
	a := newOTSCal(t)
	id := e.otsRecord(nil, a)
	_ = e.runSubmit()
	a.set(func(c *otsCal) { c.upgrade, c.height = true, plausibleHeight(e) })
	e.clock.Advance(15 * time.Minute)
	_ = e.runUpgrade()
	_ = id
	e.withSources(func(c *CheckSources) {
		c.OTSCheck = func(ev anchor.OTSEvidence, now time.Time) (*ots.EvidenceCheck, error) {
			res, err := ots.CheckEvidence(ev, now, nil)
			if err != nil {
				return nil, err
			}
			res.Status, res.Best = anchor.BitcoinHeaderChecked, 0
			res.Claims[0].HeaderChecked, res.Claims[0].HeaderTime = true, e.clock.Now()
			bad := res.Claims[0]
			bad.Problem, bad.HeaderChecked = "the height is implausible", false
			res.Claims = append(res.Claims, bad)
			return res, nil
		}
	})
	it := wantItem(t, e.check(CheckOptions{}), api.CheckOK, "")
	if !strings.Contains(strings.Join(it.NotChecked, " "), "failed its checks (the height is implausible)") {
		t.Errorf("%v", it.NotChecked)
	}
}

// L2: after a store did not answer for one record, the other records of the target are not tried one by one.
func TestCheckAStoreThatDoesNotAnswerIsTriedOncePerTarget(t *testing.T) {
	e := newEnv(t)
	e.addWorm("vault")
	for _, size := range []int64{3, 4, 5} {
		e.putAgg("shop", size)
		_ = e.runEnqueue()
		_ = e.runSubmit()
	}
	calls := 0
	e.withSources(func(c *CheckSources) {
		c.ReadWORM = func(context.Context, TargetRow, anchor.WORMEvidence) (worm.ReadBack, error) {
			calls++
			return worm.ReadBack{}, &anchor.Error{Target: anchor.KindWORM, Op: "check-head", Class: anchor.ClassRetryable, Code: "timeout", Text: "timeout"}
		}
	})
	c := e.check(CheckOptions{})
	if calls != 1 || len(c.Items) != 3 {
		t.Fatalf("%d calls, %d items", calls, len(c.Items))
	}
	if !strings.Contains(problemCodes(c), "not asked for again") && !strings.Contains(strings.Join(allDetails(c), " "), "not asked for again") {
		t.Errorf("%s", problemCodes(c))
	}
	if OverallResult(c.Items) != api.CheckIncomplete {
		t.Error("an unreachable store is not ok")
	}
}

func allDetails(c api.LedgerAnchorsCheck) []string {
	var out []string
	for _, it := range c.Items {
		for _, p := range it.Problems {
			out = append(out, p.Detail)
		}
	}
	return out
}

// N6: two spellings of one endpoint are the same endpoint.
func TestEndpointsAreComparedNormalised(t *testing.T) {
	same := [][2]string{
		{"https://S3.Example.com/", "https://s3.example.com"},
		{"https://s3.example.com:443", "https://s3.example.com"},
		{"http://store:80/base/", "http://store/base"},
		{"", ""},
		{"http://127.0.0.1:9000", "http://127.0.0.1:9000/"},
	}
	for _, c := range same {
		if normEndpoint(c[0]) != normEndpoint(c[1]) {
			t.Errorf("%q and %q differ: %q %q", c[0], c[1], normEndpoint(c[0]), normEndpoint(c[1]))
		}
	}
	differ := [][2]string{
		{"https://s3.example.com", "http://s3.example.com"},
		{"https://s3.example.com:8443", "https://s3.example.com"},
		{"https://s3.example.com/a", "https://s3.example.com/b"},
		{"https://one.example.com", "https://two.example.com"},
		{"", "https://s3.example.com"},
	}
	for _, c := range differ {
		if normEndpoint(c[0]) == normEndpoint(c[1]) {
			t.Errorf("%q and %q are the same: %q", c[0], c[1], normEndpoint(c[0]))
		}
	}
}

// N6: a cosmetic change of the endpoint of the target does not make the record unreadable.
func TestCheckACosmeticChangeOfTheEndpointStillReadsBack(t *testing.T) {
	e := newEnv(t)
	e.anchoredWorm()
	e.withSources(func(c *CheckSources) {
		real := c.WORMPlace
		c.WORMPlace = func(t TargetRow) (string, string, error) {
			ep, b, err := wormPlace(t)
			_ = real
			return strings.ToUpper(ep[:7]) + ep[7:] + "/", b, err
		}
	})
	wantItem(t, e.check(CheckOptions{}), api.CheckOK, "")
}
