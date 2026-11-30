// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import "testing"

func TestDecodeRequestIsStrict(t *testing.T) {
	good := `{"op":"status"}`
	if r, err := DecodeRequest([]byte(good)); err != nil || r.Op != "status" {
		t.Fatal(r, err)
	}
	if _, err := DecodeRequest([]byte(" {\"op\":\"install\",\"files\":[\"a\"],\"request_key\":\"abcdefgh\"}\n")); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"a closing brace after the object":  `{"op":"status"}}`,
		"a closing bracket after":           `{"op":"status"}]`,
		"a second object":                   `{"op":"status"}{"op":"status"}`,
		"garbage after":                     `{"op":"status"} x`,
		"a field name in upper case":        `{"OP":"status"}`,
		"a field name in mixed case":        `{"Op":"status"}`,
		"a field twice":                     `{"op":"status","op":"verify"}`,
		"an unknown field":                  `{"op":"status","path":"/etc/shadow"}`,
		"a field with the name of another":  `{"op":"status","file_name":"x"}`,
		"not an object":                     `["op"]`,
		"empty":                             ``,
		"an unclosed object":                `{"op":"status"`,
		"a number where a text is expected": `{"op":1}`,
	} {
		if _, err := DecodeRequest([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The decoder of the wire knows the field of the check and reads it byte for byte: the first cluster run found that the field was in the struct and not in the list of names,
// which the tests that build a request in memory cannot see.
func TestTheWireDecoderKnowsTheCheck(t *testing.T) {
	r, err := DecodeRequest([]byte(`{"op":"verify","files":["a"],"check":true}`))
	if err != nil || !r.Check || r.Op != "verify" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := DecodeRequest([]byte(`{"op":"verify","Check":true}`)); err == nil {
		t.Error("a field name in another case was accepted")
	}
	if _, err := DecodeRequest([]byte(`{"op":"verify","check":true,"check":false}`)); err == nil {
		t.Error("a name twice was accepted")
	}
}
