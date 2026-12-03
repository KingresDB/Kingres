// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgernotary

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/verifier/notaryproof"
)

func valKey(n byte) []byte {
	seed := make([]byte, 32)
	seed[0] = n
	return ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
}

func proofWith(t *testing.T, chain string, vs ...notaryproof.Validator) []byte {
	t.Helper()
	b, err := json.Marshal(notaryproof.Proof{Format: notaryproof.Format, ChainID: chain, Origin: "o", Validators: vs})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func putProof(t *testing.T, e *env, logID int64, data []byte) {
	t.Helper()
	if err := e.store.PutProof(bg, e.term, Proof{LogID: logID, Size: 1, Height: 5, Data: data}); err != nil {
		t.Fatal(err)
	}
}

func isConflict(err error) bool {
	var p *problem.Problem
	return errors.As(err, &p) && p.Code == problem.Conflict
}

// The notary policy of a trust file comes from the stored registration proofs (choice I-8): the set of the newest, pinned now, with the default periods.
func TestPolicyIsTheValidatorSetOfTheStoredProof(t *testing.T) {
	e := newEnv(t)
	if _, err := e.svc.Policy(bg); !isConflict(err) {
		t.Fatalf("no proof yet: %v", err)
	}
	e.pub.publish(1, e.clk.Now())
	putProof(t, e, e.pub.log.ID, proofWith(t, "kingres-notary-test", notaryproof.Validator{PubKey: valKey(1), Power: 10}, notaryproof.Validator{PubKey: valKey(2), Power: 10}))
	e.clk.Add(time.Hour)

	got, err := e.svc.Policy(bg)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	want := `{"chain_id":"kingres-notary-test","independent_of_log_operator":false,"max_notary_age":"24h0m0s","pinned_at":"2026-12-01T11:00:00Z",` +
		`"trust_period":"720h0m0s","validators":[{"power":10,"pub_key":"` + base64.StdEncoding.EncodeToString(valKey(1)) + `"},{"power":10,"pub_key":"` +
		base64.StdEncoding.EncodeToString(valKey(2)) + `"}]}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

func TestPolicyRefusesWhatCannotBePinned(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(1, e.clk.Now())
	id := e.pub.log.ID
	ok := notaryproof.Validator{PubKey: valKey(1), Power: 10}
	for name, data := range map[string][]byte{
		"not a proof":       []byte(`{"x":1}`),
		"no validators":     proofWith(t, "c"),
		"no chain":          proofWith(t, "", ok),
		"zero power":        proofWith(t, "c", notaryproof.Validator{PubKey: valKey(1), Power: 0}),
		"short key":         proofWith(t, "c", notaryproof.Validator{PubKey: []byte{1, 2, 3}, Power: 1}),
		"a key twice":       proofWith(t, "c", ok, ok),
		"small-order key":   proofWith(t, "c", notaryproof.Validator{PubKey: append([]byte{1}, make([]byte, 31)...), Power: 1}),
		"power over limits": proofWith(t, "c", notaryproof.Validator{PubKey: valKey(1), Power: 1<<50 + 1}),
	} {
		putProof(t, e, id, data)
		if _, err := e.svc.Policy(bg); !isConflict(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Two aggregate logs whose proofs name different sets cannot give one policy; the same set is fine and the newest proof decides the pin.
func TestPolicyOfTwoLogsNeedsOneSet(t *testing.T) {
	e := newEnv(t)
	e.pub.publish(1, e.clk.Now())
	l2, err := e.pub.store.CreateLog(bg, 1, ledgerpub.LogRow{Kind: ledgerpub.KindAggregate, Database: "crm", Epoch: 1, Origin: "ledger.test/kingres/zz"})
	if err != nil {
		t.Fatal(err)
	}
	a := notaryproof.Validator{PubKey: valKey(1), Power: 10}
	b := notaryproof.Validator{PubKey: valKey(2), Power: 10}
	putProof(t, e, e.pub.log.ID, proofWith(t, "c", a, b))
	putProof(t, e, l2.ID, proofWith(t, "c", b, a)) // the same set in another order
	if _, err := e.svc.Policy(bg); err != nil {
		t.Fatalf("the same set in another order: %v", err)
	}
	putProof(t, e, l2.ID, proofWith(t, "c", a))
	if _, err := e.svc.Policy(bg); !isConflict(err) {
		t.Fatalf("different sets: %v", err)
	}
	putProof(t, e, l2.ID, proofWith(t, "other", a, b))
	if _, err := e.svc.Policy(bg); !isConflict(err) {
		t.Fatalf("different chains: %v", err)
	}
}
