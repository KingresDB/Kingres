// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgernotary

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// tryClose decides a `close` transaction as the registry does for the cases the tests need: the statement is read from the note, the old size and root must
// be the registered head, the successor must have been declared for the log, and a closed log creates its successor. It reports whether it handled the body.
func (f *fakeNotary) tryClose(w http.ResponseWriter, body []byte) bool {
	var tx struct {
		V    int    `json:"v"`
		Kind string `json:"kind"`
		Note string `json:"note"`
	}
	if json.Unmarshal(body, &tx) != nil || tx.Kind != "close" {
		return false
	}
	refuse := func(code int, text string) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "log": text})
	}
	note, _ := base64.StdEncoding.DecodeString(tx.Note)
	text, err := witness.NoteText(note)
	if err != nil {
		refuse(400, "not a note")
		return true
	}
	c, err := witness.ParseClosing(text)
	if err != nil {
		refuse(400, "not a closing statement")
		return true
	}
	l := f.registered[c.Old]
	switch {
	case l == nil:
		refuse(404, "unknown log")
	case l.size != c.Size || l.root != base64.StdEncoding.EncodeToString(c.Root[:]):
		refuse(422, fmt.Sprintf("the statement names size %d, the registered head is %d", c.Size, l.size))
	case f.successors[c.Old] != c.New:
		refuse(403, "not a declared successor")
	default:
		l.closed = true
		l.successor, l.closedSize, l.closedRoot = c.New, c.Size, base64.StdEncoding.EncodeToString(c.Root[:])
		f.registered[c.New] = &regLog{}
		f.height++
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "height": f.height})
	}
	return true
}

// closeAggregate does what an accepted epoch start leaves in the store: the old log is closed, its row keeps the signed closing statement for the head of the
// checkpoint at size (the layout of ledgerround.closesDetail and ledgerpub.ClosingNote).
func (p *publisher) closeAggregate(size int64, successor string) {
	p.t.Helper()
	cp, err := p.store.Checkpoint(bg, p.log.ID, size)
	if err != nil {
		p.t.Fatal(err)
	}
	var c witness.Closing
	c.Old, c.Size, c.New, c.Epoch = p.log.Origin, uint64(size), successor, 2
	copy(c.Root[:], cp.Root)
	n, err := ledgerlog.SignNote(bg, []byte(c.Text()), c.Old, p.signer)
	if err != nil {
		p.t.Fatal(err)
	}
	b, err := n.Marshal()
	if err != nil {
		p.t.Fatal(err)
	}
	detail := ledgerpub.ClosedAggregatePrefix + c.Old + fmt.Sprintf(" %d ", size) + base64.StdEncoding.EncodeToString(c.Root[:]) + " " + base64.StdEncoding.EncodeToString(b)
	if err := p.store.SetState(bg, 1, p.log.ID, ledgerpub.StateClosed, detail); err != nil {
		p.t.Fatal(err)
	}
}

const successorOrigin = "ledger.test/kingres/successor"

func TestAClosedLogIsBroughtToItsClosingHeadAndClosedAtTheNotary(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(3, e.clk.Now())
	e.pass() // the notary holds 3
	e.pub.publish(2, e.clk.Now())
	e.notary.successors = map[string]string{e.pub.log.Origin: successorOrigin}
	e.pub.closeAggregate(5, successorOrigin)

	e.pass()
	old := e.notary.registered[e.pub.log.Origin]
	if old.size != 5 || !old.closed {
		t.Fatalf("the notary holds %+v: the head must be brought to the closing head and the log closed", old)
	}
	if _, ok := e.notary.registered[successorOrigin]; !ok {
		t.Fatal("the closing creates the successor at the notary")
	}
	// two transactions after the first submission: the head (from 3), then the statement; the statement is spelled as the registry accepts it
	if n := len(e.notary.txs); n != 3 {
		t.Fatalf("%d transactions", n)
	}
	if tx := string(e.notary.txs[1]); !strings.HasPrefix(tx, `{"v":1,"kind":"submit","old":3,"proof":["`) {
		t.Fatalf("the head: %s", tx)
	}
	if tx := string(e.notary.txs[2]); !strings.HasPrefix(tx, `{"v":1,"kind":"close","note":"`) || strings.Contains(tx, " ") {
		t.Fatalf("the statement: %s", tx)
	}
	if st := e.svc.Status(); len(st.Logs) != 0 {
		t.Fatalf("a closed log shows nothing once the notary closed it: %+v", st.Logs)
	}
	// nothing more is sent
	e.pass()
	if n := len(e.notary.txs); n != 3 {
		t.Fatalf("a pass after the closing sent %d transactions", n-3)
	}
}

func TestACloseThatIsRefusedStaysVisibleWithTheWayOut(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(4, e.clk.Now())
	e.pass()
	e.pub.closeAggregate(4, successorOrigin) // the members declared no successor
	e.pass()
	ls := e.logState()
	if ls.Phase != PhaseBehind || !strings.Contains(ls.LastError, "code 403") || !strings.Contains(ls.LastError, "must have been declared when the members registered this log") {
		t.Fatalf("%+v", ls)
	}
	if e.notary.registered[e.pub.log.Origin].closed {
		t.Fatal("closed without a declared successor")
	}
	// the refusal backs off; after the grace the alert of a refused log is raised
	n := len(e.notary.txs)
	e.pass()
	if len(e.notary.txs) != n {
		t.Fatal("a refused closing was sent again at once")
	}
	e.clk.Add(RefusedAfter + BackoffMax)
	e.pass()
	if e.alerts.severity(AlertRefused) != "warning" {
		t.Fatal("a closing that stays refused must raise the alert of a refused log")
	}
}

func TestAClosedLogThatTheNotaryCannotCloseIsShownNotSent(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(4, e.clk.Now())
	e.pass()
	e.pub.publish(2, e.clk.Now())
	e.pass() // the notary holds 6
	e.pub.closeAggregate(4, successorOrigin)
	n := len(e.notary.txs)
	e.pass()
	if ls := e.logState(); ls.Phase != PhaseAhead || len(e.notary.txs) != n {
		t.Fatalf("the notary holds a larger tree than the closing head: %+v, %d new transactions", ls, len(e.notary.txs)-n)
	}
	if e.alerts.severity(AlertEquivocation) != "critical" {
		t.Fatal("a disagreement must raise the alert")
	}
}

func TestClosedLogsThatNeedNothingAreIgnored(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(4, e.clk.Now())
	// closed by an older version: no statement in the detail
	if err := e.pub.store.SetState(bg, 1, e.pub.log.ID, ledgerpub.StateClosed, "retired: aggregate-epoch closes x 4 AAAA"); err != nil {
		t.Fatal(err)
	}
	e.pass()
	if len(e.notary.txs) != 0 || len(e.svc.Status().Logs) != 0 {
		t.Fatalf("%d transactions, %+v", len(e.notary.txs), e.svc.Status().Logs)
	}
	// a closed log the notary never knew
	e2 := newEnv(t)
	e2.pub.publish(4, e2.clk.Now())
	delete(e2.notary.registered, e2.pub.log.Origin)
	e2.pub.closeAggregate(4, successorOrigin)
	e2.pass()
	if len(e2.notary.txs) != 0 || len(e2.svc.Status().Logs) != 0 {
		t.Fatalf("%d transactions, %+v", len(e2.notary.txs), e2.svc.Status().Logs)
	}
}

func TestCloseTxSpelling(t *testing.T) {
	if got := string(CloseTx([]byte("abc"))); got != `{"v":1,"kind":"close","note":"YWJj"}` {
		t.Fatal(got)
	}
}

// Review of p8-int, M2a: switching the notary off does not close the alert of a disagreement with it.
func TestADisagreementAlertSurvivesTheSwitchOffUntilANotaryPassFindsItFine(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(3, e.clk.Now())
	e.pass()
	good := e.notary.registered[e.pub.log.Origin].root
	e.notary.mu.Lock()
	e.notary.registered[e.pub.log.Origin].root = "b3RoZXI=" // another root for the same size
	e.notary.mu.Unlock()
	e.pass()
	if e.alerts.severity(AlertEquivocation) != "critical" {
		t.Fatal("no alert of the disagreement")
	}
	if err := e.store.SetEnabled(bg, 1, false); err != nil {
		t.Fatal(err)
	}
	e.pass()
	if e.alerts.severity(AlertEquivocation) != "critical" {
		t.Fatal("switching the notary off closed an alert of a disagreement that nothing has shown to be gone")
	}
	// no node configured, switch on: still nothing was read
	if err := e.store.SetEnabled(bg, 1, true); err != nil {
		t.Fatal(err)
	}
	e.svc.cfg.Client = func() *Client { return nil }
	e.pass()
	if e.alerts.severity(AlertEquivocation) != "critical" {
		t.Fatal("a pass without a node closed the alert")
	}
	// a pass that reads the notary and finds the same root closes it
	e.svc.cfg.Client = func() *Client { return e.notary.client() }
	e.notary.mu.Lock()
	e.notary.registered[e.pub.log.Origin].root = good
	e.notary.mu.Unlock()
	e.pass()
	if e.alerts.severity(AlertEquivocation) != "" {
		t.Fatal("the alert stayed after a pass that read the notary and found the heads equal")
	}
}

// Review of p8-int, M2b: a log the notary closed that the cluster still runs is a disagreement unless it is the same head.
func TestAClosedLogThatIsStillActiveIsJudgedByItsHeadFirst(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(5, e.clk.Now())
	e.pass()
	l := e.notary.registered[e.pub.log.Origin]
	// the notary closed it at a smaller head than the cluster has now
	e.notary.mu.Lock()
	l.closed, l.size = true, 3
	e.notary.mu.Unlock()
	e.pass()
	if ls := e.logState(); ls.Phase != PhaseDiverged || !strings.Contains(ls.LastError, "not this cluster's epoch change") {
		t.Fatalf("%+v", ls)
	}
	if e.alerts.severity(AlertEquivocation) != "critical" {
		t.Fatal("a closing at another head must raise the critical alert")
	}
	// at a larger head: ahead
	e.notary.mu.Lock()
	l.size = 9
	e.notary.mu.Unlock()
	e.pass()
	if ls := e.logState(); ls.Phase != PhaseAhead {
		t.Fatalf("%+v", ls)
	}
	// closed at exactly the head of the cluster: the old answer
	e.notary.mu.Lock()
	l.size = 5
	e.notary.mu.Unlock()
	e.pass()
	if ls := e.logState(); ls.Phase != PhaseClosed {
		t.Fatalf("%+v", ls)
	}
}

// Review of p8-int, M2c: when the notary reports the log closed, what it recorded must be what the cluster's closing statement says.
func TestAClosingTheNotaryRecordedWithAnotherSuccessorIsShownAndAlerted(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(4, e.clk.Now())
	e.pass()
	e.pub.closeAggregate(4, successorOrigin)
	l := e.notary.registered[e.pub.log.Origin]
	e.notary.mu.Lock()
	l.closed, l.successor, l.closedSize, l.closedRoot = true, "ledger.test/kingres/someone-else", 4, l.root
	e.notary.mu.Unlock()
	n := len(e.notary.txs)
	e.pass()
	ls := e.logState()
	if ls.Phase != PhaseDiverged || !strings.Contains(ls.LastError, "someone-else") || len(e.notary.txs) != n {
		t.Fatalf("%+v, %d new transactions", ls, len(e.notary.txs)-n)
	}
	if e.alerts.severity(AlertEquivocation) != "critical" {
		t.Fatal("no critical alert for a closing with another successor")
	}
	// the same closing as the statement: forgotten, and the alert goes
	e.notary.mu.Lock()
	l.successor = successorOrigin
	e.notary.mu.Unlock()
	e.pass()
	if len(e.svc.Status().Logs) != 0 || e.alerts.severity(AlertEquivocation) != "" {
		t.Fatalf("%+v, alert %q", e.svc.Status().Logs, e.alerts.severity(AlertEquivocation))
	}
	// a notary that does not report what it recorded is not trusted to have closed it as said
	e.notary.mu.Lock()
	l.successor, l.closedSize, l.closedRoot = "", 0, ""
	e.notary.mu.Unlock()
	e.pass()
	if ls := e.logState(); ls.Phase != PhaseDiverged {
		t.Fatalf("%+v", ls)
	}
}
