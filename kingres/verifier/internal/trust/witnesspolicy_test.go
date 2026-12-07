// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package trust

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

func policyDoc(t testing.TB, n int, policyTail string) (string, []witness.Cosigner) {
	t.Helper()
	seed := make([]byte, ed25519.SeedSize)
	seed[0] = 1
	pub := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	var cs []witness.Cosigner
	var members []string
	for i := 0; i < n; i++ {
		s := make([]byte, ed25519.SeedSize)
		s[0], s[1] = 9, byte(i)
		c, err := witness.NewCosigner(fmt.Sprintf("w%d.example", i+1), ed25519.NewKeyFromSeed(s).Public().(ed25519.PublicKey))
		if err != nil {
			t.Fatal(err)
		}
		cs = append(cs, c)
		members = append(members, fmt.Sprintf(`{"name":%q,"key":%q,"operator":"op %d","independent_of_log_operator":%v}`, c.Name, c.VKey(), i, i == 0))
	}
	return fmt.Sprintf(`{"format":1,"origin_prefix":"p.example","keys":[{"name":"k","public_key":%q,"fingerprint":%q}],"witness_policy":{"witnesses":[%s],%s}}`,
		base64.StdEncoding.EncodeToString(pub), Fingerprint(pub), strings.Join(members, ","), policyTail), cs
}

func TestWitnessPolicyParsesAndRoundTrips(t *testing.T) {
	doc, cs := policyDoc(t, 4, `"threshold":3,"max_cosignature_age":"36h","max_cosignature_skew":120,"assumed_colluding":1`)
	f, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	w := f.Witness
	if w == nil || w.Threshold != 3 || w.MaxAge != 36*time.Hour || w.MaxSkew != 2*time.Minute || w.AssumedColluding != 1 || len(w.Witnesses) != 4 {
		t.Fatalf("%+v", w)
	}
	if !w.Witnesses[0].Independent || w.Witnesses[1].Independent || w.Witnesses[0].Operator != "op 0" || w.Witnesses[2].Name != cs[2].Name {
		t.Fatalf("%+v", w.Witnesses)
	}
	out, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	g, err := Parse(out)
	if err != nil || g.Witness == nil || g.Witness.MaxAge != 36*time.Hour || g.Witness.MaxSkew != 2*time.Minute || g.Witness.Threshold != 3 {
		t.Fatalf("%v %+v", err, g.Witness)
	}
	out2, _ := g.Marshal()
	if string(out) != string(out2) {
		t.Fatal("the written form is not stable")
	}
	if c := f.Clone(); c.Witness != f.Witness {
		t.Fatal("a clone lost the policy")
	}
}

func TestFileWithoutAPolicyIsWrittenWithoutOne(t *testing.T) {
	doc, _ := policyDoc(t, 3, `"threshold":3,"max_cosignature_age":3600`)
	f, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	f.Witness = nil
	out, _ := f.Marshal()
	if strings.Contains(string(out), "witness_policy") {
		t.Fatalf("%s", out)
	}
}

func TestWitnessPolicyRefusals(t *testing.T) {
	for name, tail := range map[string]string{
		"k = n/2":             `"threshold":2,"max_cosignature_age":"1h"`,
		"k = 0":               `"threshold":0,"max_cosignature_age":"1h"`,
		"k above n":           `"threshold":5,"max_cosignature_age":"1h"`,
		"no age":              `"threshold":3`,
		"age zero":            `"threshold":3,"max_cosignature_age":0`,
		"age negative":        `"threshold":3,"max_cosignature_age":"-1h"`,
		"age of two years":    `"threshold":3,"max_cosignature_age":"17520h"`,
		"age not a duration":  `"threshold":3,"max_cosignature_age":"soon"`,
		"age with a space":    `"threshold":3,"max_cosignature_age":" 1h"`,
		"skew above a day":    `"threshold":3,"max_cosignature_age":"1h","max_cosignature_skew":"25h"`,
		"f = 2 with 3 of 4":   `"threshold":3,"max_cosignature_age":"1h","assumed_colluding":2`,
		"unknown member":      `"threshold":3,"max_cosignature_age":"1h","quorum":1`,
		"threshold as string": `"threshold":"3","max_cosignature_age":"1h"`,
	} {
		doc, _ := policyDoc(t, 4, tail)
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	good, _ := policyDoc(t, 4, `"threshold":3,"max_cosignature_age":"1h"`)
	for name, doc := range map[string]string{
		"a key of another type": strings.Replace(good, `"key":"w1.example+`, `"key":"w1.example+00000000+AQ==","x":"`, 1),
		"duplicate witness":     strings.Replace(good, "w2.example", "w1.example", 2),
		"unknown witness field": strings.Replace(good, `"operator"`, `"owner"`, 1),
		"not an object":         strings.Replace(good, `"witness_policy":{`, `"witness_policy":[`, 1),
	} {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestWitnessPolicyWarnsBelowTheRecommendedThreshold(t *testing.T) {
	doc, _ := policyDoc(t, 3, `"threshold":2,"max_cosignature_age":"1h"`)
	f, err := Parse([]byte(doc))
	if err != nil || len(f.Witness.Warnings) != 1 || !strings.Contains(f.Witness.Warnings[0], "recommended") {
		t.Fatalf("%v %v", err, f)
	}
}

func FuzzWitnessPolicyMember(f *testing.F) {
	doc, _ := policyDoc(f, 4, `"threshold":3,"max_cosignature_age":"24h"`)
	_, after, _ := strings.Cut(doc, `"witness_policy":`)
	f.Add(strings.TrimSuffix(after, "}"))
	f.Add(`{"witnesses":[],"threshold":1,"max_cosignature_age":1}`)
	seed := make([]byte, ed25519.SeedSize)
	pub := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	f.Fuzz(func(t *testing.T, policy string) {
		d := fmt.Sprintf(`{"format":1,"origin_prefix":"p.example","keys":[{"name":"k","public_key":%q,"fingerprint":%q}],"witness_policy":%s}`,
			base64.StdEncoding.EncodeToString(pub), Fingerprint(pub), policy)
		if g, err := Parse([]byte(d)); err == nil && g.Witness != nil {
			if _, err := g.Witness.Policy.Validate(); err != nil {
				t.Fatalf("parsed a policy that does not validate: %v", err)
			}
			out, err := g.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Parse(out); err != nil {
				t.Fatalf("a written policy does not read back: %v", err)
			}
		}
	})
}

// The member that kingresd writes for the notary policy of a trust file (control-plane/internal/ledgernotary/policy.go, choice I-8) is read by the
// verifier: the same members, the durations spelled by time.Duration.String and no name or operator.
func TestNotaryPolicyAsKingresdWritesIt(t *testing.T) {
	doc, _ := policyDoc(t, 1, `"threshold":1,"max_cosignature_age":"36h","max_cosignature_skew":120`)
	key := base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(make([]byte, 32)).Public().(ed25519.PublicKey))
	member := `,"notary_policy":{"chain_id":"kingres-notary","independent_of_log_operator":false,"max_notary_age":"24h0m0s","pinned_at":"2026-12-03T10:00:00Z",` +
		`"trust_period":"720h0m0s","validators":[{"pub_key":"` + key + `","power":10}]}}`
	f, err := Parse([]byte(strings.TrimSuffix(doc, "}") + member))
	if err != nil {
		t.Fatal(err)
	}
	n := f.Notary
	if n == nil || n.ChainID != "kingres-notary" || n.TrustPeriod != 720*time.Hour || n.MaxAge != 24*time.Hour || n.Independent || len(n.Validators) != 1 || n.Validators[0].Power != 10 {
		t.Fatalf("%+v", n)
	}
}
