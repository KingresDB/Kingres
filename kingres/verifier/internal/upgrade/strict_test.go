// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"reflect"
	"strings"
	"testing"
)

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

// Every field of the struct is in the list of names. A field that is in the struct only is refused on the wire although the tests that build a request in memory pass: that
// happened to "check" once and to "more" (the further signed sums of a release of 0.5.0 and later), which stopped every automatic upgrade of packages to such a release.
func TestTheWireDecoderKnowsEveryFieldOfARequest(t *testing.T) {
	names := func(v any) map[string]bool {
		out := map[string]bool{}
		for i, ty := 0, reflect.TypeOf(v); i < ty.NumField(); i++ {
			n, _, _ := strings.Cut(ty.Field(i).Tag.Get("json"), ",")
			out[n] = true
		}
		return out
	}
	if got := names(Request{}); !reflect.DeepEqual(got, requestFields) {
		t.Errorf("the fields of a request are %v, the wire knows %v", got, requestFields)
	}
	if got := names(SignedSums{}); !reflect.DeepEqual(got, moreFields) {
		t.Errorf("the fields of a further part are %v, the wire knows %v", got, moreFields)
	}
}

func TestTheWireDecoderIsStrictInTheFurtherParts(t *testing.T) {
	r, err := DecodeRequest([]byte(`{"op":"verify","files":["a"],"sums":"YQ==","note":"Yg==","more":[{"sums":"Yw==","note":"ZA=="}]}`))
	if err != nil || len(r.More) != 1 || string(r.More[0].Sums) != "c" || string(r.More[0].Note) != "d" {
		t.Fatalf("%+v %v", r, err)
	}
	for name, more := range map[string]string{
		"an unknown field":           `[{"sums":"Yw==","note":"ZA==","path":"/etc/shadow"}]`,
		"a field name in mixed case": `[{"Sums":"Yw==","note":"ZA=="}]`,
		"a field twice":              `[{"sums":"Yw==","sums":"YQ==","note":"ZA=="}]`,
		"not a list":                 `{"sums":"Yw==","note":"ZA=="}`,
		"not an object in the list":  `["Yw=="]`,
		"null in the list":           `[null]`,
	} {
		if _, err := DecodeRequest([]byte(`{"op":"verify","more":` + more + `}`)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
