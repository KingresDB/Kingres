// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package registry

import "testing"

// The spelling of the transactions that kingresd builds by hand (control-plane/internal/ledgernotary, SubmitTx and CloseTx, which cannot import this
// package): these are the bytes the registry itself writes, so a change of the wire form fails here and in the tests of kingresd together.
func TestTransactionSpellingOfKingresd(t *testing.T) {
	if got := string(Tx{Kind: "close", Note: "YWJj"}.Encode()); got != `{"v":1,"kind":"close","note":"YWJj"}` {
		t.Errorf("close: %s", got)
	}
	if got := string(Tx{Kind: "submit", Old: 5, Proof: []string{"AQ=="}, Note: "YWJj"}.Encode()); got != `{"v":1,"kind":"submit","old":5,"proof":["AQ=="],"note":"YWJj"}` {
		t.Errorf("submit: %s", got)
	}
	if _, err := DecodeTx([]byte(`{"v":1,"kind":"close","note":"YWJj"}`)); err != nil {
		t.Errorf("the registry does not read what kingresd writes: %v", err)
	}
}
