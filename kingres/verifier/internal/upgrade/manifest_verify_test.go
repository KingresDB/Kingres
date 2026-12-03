// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"context"
	"os"
	"strings"
	"testing"
)

// H2: a verify may carry the upgrade manifest of the release as its last file. The helper checks it against the signed sums and reads it as a manifest; nothing is installed.

func manifestFor(version string) []byte {
	m := goodManifest()
	m.Version = version
	m.MinFrom = "0.1.0"
	m.Packages = map[string]map[string]ManifestPlatform{"pg18": {"deb-amd64": {Main: "kingres_" + version + "+pg18-1_amd64.deb"}}}
	b, err := m.Marshal()
	if err != nil {
		panic(err)
	}
	return b
}

func (e *env) manifestRelease(version string, body []byte) (rel, string) {
	name := ManifestName(version)
	return e.release(e.signer, map[string][]byte{debName: []byte("package bytes of 0.2.0"), name: body}), name
}

func (e *env) verifyWith(r rel, names ...string) *Response {
	req, fs := e.req(OpVerify, "", r, names...)
	return e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, fs)
}

func TestVerifyAcceptsTheManifestOfTheRelease(t *testing.T) {
	e := newEnv(t)
	r, name := e.manifestRelease("0.2.0", manifestFor("0.2.0"))
	mustCode(t, e.verifyWith(r, debName, name), CodeOK)
	if e.run.installCalls() != 0 {
		t.Fatalf("verify installed: %q", e.run.commands())
	}
}

func TestVerifyRefusesAWrongManifest(t *testing.T) {
	e := newEnv(t)
	good := manifestFor("0.2.0")
	// not the listed bytes
	r, name := e.manifestRelease("0.2.0", good)
	req, _ := e.req(OpVerify, "", r, debName, name)
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, []*os.File{e.open(r.files[debName]), e.open(append(append([]byte{}, good...), ' '))}), CodeHash)
	// not listed in the sums
	r2 := e.release(e.signer, map[string][]byte{debName: []byte("package bytes of 0.2.0")})
	r2.files[name] = good
	mustCode(t, e.verifyWith(r2, debName, name), CodeNotListed)
	// listed, but not a manifest
	r3, name3 := e.manifestRelease("0.2.0", []byte("{\"format\":1}"))
	mustCode(t, e.verifyWith(r3, debName, name3), CodeMetadata)
	// a manifest of another format
	r4, name4 := e.manifestRelease("0.2.0", []byte(strings.Replace(string(good), "\"format\": 1", "\"format\": 2", 1)))
	mustCode(t, e.verifyWith(r4, debName, name4), CodeMetadata)
	// the version of the manifest is not the version of the packages
	r5, name5 := e.manifestRelease("0.2.0", manifestFor("0.3.0"))
	mustCode(t, e.verifyWith(r5, debName, name5), CodeMetadata)
	// empty
	r6, name6 := e.manifestRelease("0.2.0", nil)
	req, _ = e.req(OpVerify, "", r6, debName)
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpVerify, Files: []string{debName, name6}, Sums: r6.sums, Note: r6.note},
		[]*os.File{e.open(r6.files[debName]), e.open(nil)}), CodeFile)
	if e.run.installCalls() != 0 {
		t.Fatalf("a verify installed: %q", e.run.commands())
	}
}

// The manifest is for a verify only: an install that names it is refused as any file that is not a package, and a manifest anywhere but last is not one either.
func TestTheManifestIsNeverInstalled(t *testing.T) {
	e := newEnv(t)
	r, name := e.manifestRelease("0.2.0", manifestFor("0.2.0"))
	mustCode(t, e.install(r, "upgrade-1-s0-a", debName, name), CodeName)
	mustCode(t, e.verifyWith(r, name, debName), CodeName)
	if e.run.installCalls() != 0 {
		t.Fatalf("%q", e.run.commands())
	}
}

// The check and the manifest together, as the control plane asks: the set, the manifest last, and the package manager's check on the set (the manifest is never copied or
// installed).
func TestVerifyWithTheCheckAndTheManifest(t *testing.T) {
	e := newEnv(t)
	r, name := e.manifestRelease("0.2.0", manifestFor("0.2.0"))
	req, fs := e.req(OpVerify, "", r, debName, name)
	req.Check = true
	resp := e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, fs)
	mustCode(t, resp, CodeOK)
	if e.run.installCalls() != 0 {
		t.Fatalf("the check installed: %q", e.run.commands())
	}
	for _, c := range e.run.commands() {
		if strings.Contains(c, name) {
			t.Errorf("the manifest was given to the package manager: %q", c)
		}
	}
}
