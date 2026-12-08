// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package notaryproof

import "testing"

func TestClaimOfReadsTheEntryAndRefusesAnotherOrigin(t *testing.T) {
	leaf := []byte("L\x00o.example/a/1\x00" + `{"origin":"o.example/a/1","state":{"origin":"o.example/a/1","size":9,"root":"cm9vdA==","epoch":2,"closed":{"successor":"x"}},"height":5,"equivocation":{"a":1}}`)
	p := &Proof{Origin: "o.example/a/1", Registry: Registry{Leaf: leaf}}
	c, err := ClaimOf(p)
	if err != nil || c.Size != 9 || c.Root != "cm9vdA==" || c.Epoch != 2 || !c.Closed || !c.Equivocating {
		t.Fatalf("%+v %v", c, err)
	}
	p.Origin = "o.example/a/2"
	if _, err := ClaimOf(p); err == nil {
		t.Fatal("an entry of another origin was read")
	}
	leaf = []byte("L\x00o.example/a/1\x00" + `{"origin":"other","state":{"origin":"o.example/a/1"}}`)
	if _, err := ClaimOf(&Proof{Origin: "o.example/a/1", Registry: Registry{Leaf: leaf}}); err == nil {
		t.Fatal("an entry that names another origin was read")
	}
}
