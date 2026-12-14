// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradepeer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

type fakeHelper struct {
	verified, installed []string // the names of the last call, in order
	contents            map[string]string
	sums, note          string
	key                 string
	err                 error
	status              *helperclient.Response
	statusErr           error
	did                 []helperclient.Request
	checked             int
	more                []helperclient.SignedSums
}

func (h *fakeHelper) read(names []string, files []*os.File, sums, note []byte) {
	h.contents = map[string]string{}
	for i, f := range files {
		b, _ := io.ReadAll(f)
		h.contents[names[i]] = string(b)
	}
	h.sums, h.note = string(sums), string(note)
}
func (h *fakeHelper) Status(_ context.Context, key string) (*helperclient.Response, error) {
	h.key = key
	return h.status, h.statusErr
}
func (h *fakeHelper) Verify(_ context.Context, names []string, files []*os.File, sums, note []byte, more ...helperclient.SignedSums) (*helperclient.Response, error) {
	h.more = more
	h.verified = names
	h.read(names, files, sums, note)
	if h.err != nil {
		return nil, h.err
	}
	return &helperclient.Response{OK: true, Installed: "0.2.0", Candidate: "0.3.0", SignedBy: []string{"ab"}}, nil
}
func (h *fakeHelper) Check(ctx context.Context, names []string, files []*os.File, sums, note []byte, more ...helperclient.SignedSums) (*helperclient.Response, error) {
	h.checked++
	return h.Verify(ctx, names, files, sums, note, more...)
}
func (h *fakeHelper) Install(_ context.Context, key string, names []string, files []*os.File, sums, note []byte, more ...helperclient.SignedSums) (*helperclient.Response, error) {
	h.more = more
	h.installed, h.key = names, key
	h.read(names, files, sums, note)
	if h.err != nil {
		return nil, h.err
	}
	return &helperclient.Response{OK: true}, nil
}
func (h *fakeHelper) Do(_ context.Context, r helperclient.Request, _ []*os.File) (*helperclient.Response, error) {
	h.did = append(h.did, r)
	if h.err != nil {
		return nil, h.err
	}
	return &helperclient.Response{OK: true}, nil
}

const pkg = "kingres_0.3.0+pg18-1_amd64.deb"

func newAgent(t *testing.T) (*Agent, *fakeHelper) {
	t.Helper()
	h := &fakeHelper{}
	return &Agent{Helper: h, Store: &upgradestore.Store{Root: t.TempDir()}, Platform: "deb-amd64",
		Space: func() Space {
			return Space{FreeStore: 1 << 30, FreeOpt: 2 << 30, FreeData: 3 << 30, DataBytes: 4 << 20}
		}}, h
}

func sumHex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func frame(name string, b []byte) internalapi.UpgradeFrame {
	return internalapi.UpgradeFrame{Version: "0.3.0", Major: 18, Name: name, Size: int64(len(b)), SHA256: sumHex(b)}
}

func code(err error) (int, string) {
	var ce *internalapi.CallError
	if errors.As(err, &ce) {
		return ce.Status, ce.Code
	}
	return 0, ""
}

func put(t *testing.T, a *Agent, name, content string) {
	t.Helper()
	if _, err := a.Receive(context.Background(), frame(name, []byte(content)), strings.NewReader(content)); err != nil {
		t.Fatalf("receive %s: %v", name, err)
	}
}

func TestReceiveStoresChecksAndRepeats(t *testing.T) {
	a, _ := newAgent(t)
	ctx := context.Background()
	b := []byte("package bytes")
	res, err := a.Receive(ctx, frame(pkg, b), bytes.NewReader(b))
	if err != nil || res.(ReceiveResult).Skipped {
		t.Fatalf("first receive: %v %v", res, err)
	}
	// the same file again is not written again
	res, err = a.Receive(ctx, frame(pkg, b), bytes.NewReader(nil))
	if err != nil || !res.(ReceiveResult).Skipped {
		t.Fatalf("repeat: %v %v", res, err)
	}
	// the same name with another hash is a conflict, and what is stored stays
	other := []byte("other bytes!!")
	if _, err = a.Receive(ctx, frame(pkg, other), bytes.NewReader(other)); err == nil {
		t.Fatal("a file of the same name and another hash was accepted")
	} else if st, c := code(err); st != http.StatusConflict || c != "file_differs" {
		t.Errorf("conflict: %d %s", st, c)
	}
	// bytes that are not the hash are never kept
	f := frame("kingres_other.deb", []byte("expected"))
	if _, err = a.Receive(ctx, f, strings.NewReader("tampered")); err == nil {
		t.Fatal("tampered bytes were accepted")
	} else if st, c := code(err); st != http.StatusUnprocessableEntity {
		t.Errorf("tampered: %d %s", st, c)
	}
	if names, _ := a.Store.List("0.3.0", 18); len(names) != 1 {
		t.Errorf("the store holds %v", names)
	}
	// a body that is shorter than the frame says is refused
	f = frame("kingres_short.deb", []byte("0123456789"))
	if _, err = a.Receive(ctx, f, strings.NewReader("0123")); err == nil {
		t.Error("a short body was accepted")
	}
	// names and numbers that are not the store's
	for _, bad := range []internalapi.UpgradeFrame{
		{Version: "0.3.0", Major: 18, Name: "../x", Size: 1, SHA256: sumHex([]byte("x"))},
		{Version: "0.3.0", Major: 17, Name: "x", Size: 1, SHA256: sumHex([]byte("x"))},
		{Version: "latest", Major: 18, Name: "x", Size: 1, SHA256: sumHex([]byte("x"))},
		{Version: "0.3.0", Major: 18, Name: "x", Size: 1, SHA256: "ABC"},
		{Version: "0.3.0", Major: 18, Name: "x", Size: -1, SHA256: sumHex([]byte("x"))},
		{Version: "0.3.0", Major: 18, Name: "x", Size: upgradestore.MaxFile + 1, SHA256: sumHex([]byte("x"))},
	} {
		if _, err := a.Receive(ctx, bad, strings.NewReader("x")); err == nil {
			t.Errorf("%+v was accepted", bad)
		} else if st, _ := code(err); st != http.StatusBadRequest {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

func TestReceiveRespectsTheQuota(t *testing.T) {
	a, _ := newAgent(t)
	a.Store.Quota = 100
	b := bytes.Repeat([]byte("a"), 200)
	_, err := a.Receive(context.Background(), frame(pkg, b), bytes.NewReader(b))
	if st, c := code(err); st != http.StatusInsufficientStorage || c != "store_full" {
		t.Errorf("a file over the quota: %v", err)
	}
}

func setBody(names ...string) []byte {
	b, _ := json.Marshal(SetRequest{ReleaseRef: ReleaseRef{"0.3.0", 18}, Names: names})
	return b
}

func TestVerifyGivesTheHelperTheSetThenTheManifest(t *testing.T) {
	a, h := newAgent(t)
	put(t, a, SumsName, "sums text")
	put(t, a, NoteName, "note text")
	put(t, a, upgradestore.ManifestName("0.3.0"), "{manifest}")
	put(t, a, pkg, "main")
	put(t, a, "kingres-jit_0.3.0+pg18-1_amd64.deb", "jit")
	got, err := a.Handle(context.Background(), CallVerify, setBody(pkg, "kingres-jit_0.3.0+pg18-1_amd64.deb"))
	if err != nil {
		t.Fatal(err)
	}
	if ans := got.(HelperAnswer); ans.Installed != "0.2.0" || ans.Candidate != "0.3.0" || len(ans.SignedBy) != 1 {
		t.Errorf("answer %+v", ans)
	}
	want := []string{pkg, "kingres-jit_0.3.0+pg18-1_amd64.deb", "kingres-upgrade-0.3.0.json"}
	if strings.Join(h.verified, ",") != strings.Join(want, ",") {
		t.Errorf("the helper got %v, want %v", h.verified, want)
	}
	if h.contents[pkg] != "main" || h.contents["kingres-upgrade-0.3.0.json"] != "{manifest}" || h.sums != "sums text" || h.note != "note text" {
		t.Errorf("the helper read %v sums %q note %q", h.contents, h.sums, h.note)
	}
}

func TestVerifyRefusals(t *testing.T) {
	a, h := newAgent(t)
	ctx := context.Background()
	// nothing sent yet: the signed files are missing
	if _, err := a.Handle(ctx, CallVerify, setBody(pkg)); err == nil {
		t.Fatal("verify without files")
	} else if st, c := code(err); st != http.StatusConflict || c != "file_missing" {
		t.Errorf("missing: %d %s", st, c)
	}
	put(t, a, SumsName, "s")
	put(t, a, NoteName, "n")
	put(t, a, upgradestore.ManifestName("0.3.0"), "m")
	if _, err := a.Handle(ctx, CallVerify, setBody(pkg)); err == nil {
		t.Error("verify of a package that was not sent")
	}
	put(t, a, pkg, "main")
	for name, body := range map[string][]byte{
		"empty set":      setBody(),
		"too many":       setBody("a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8", "a9"),
		"the sums":       setBody(SumsName),
		"the manifest":   setBody(upgradestore.ManifestName("0.3.0")),
		"twice":          setBody(pkg, pkg),
		"a path":         setBody("../" + pkg),
		"not json":       []byte("{"),
		"unknown member": []byte(`{"version":"0.3.0","major":18,"names":["` + pkg + `"],"path":"/x"}`),
		"a version":      []byte(`{"version":"x","major":18,"names":["` + pkg + `"]}`),
		"a key":          []byte(`{"version":"0.3.0","major":18,"names":["` + pkg + `"],"requestKey":"k"}`),
	} {
		if _, err := a.Handle(ctx, CallVerify, body); err == nil {
			t.Errorf("%s was accepted", name)
		} else if st, _ := code(err); st != http.StatusBadRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
	if h.verified != nil {
		t.Errorf("the helper was asked for a refused request: %v", h.verified)
	}
	// the refusal of the helper keeps its code
	h.err = &helperclient.Error{Server: "x", Code: "E_HASH", Message: "damaged"}
	_, err := a.Handle(ctx, CallVerify, setBody(pkg))
	if st, c := code(err); st != http.StatusUnprocessableEntity || c != "E_HASH" {
		t.Errorf("helper refusal: %v", err)
	}
	// a helper that does not answer
	h.err = errors.New("dial unix: no such file")
	if _, err = a.Handle(ctx, CallVerify, setBody(pkg)); err == nil {
		t.Error("no helper answer")
	} else if st, c := code(err); st != http.StatusServiceUnavailable || c != "helper_unreachable" {
		t.Errorf("unreachable: %d %s", st, c)
	}
	// no helper installed
	a.Helper = nil
	if _, err = a.Handle(ctx, CallVerify, setBody(pkg)); err == nil {
		t.Error("no helper")
	} else if st, c := code(err); st != http.StatusServiceUnavailable || c != "helper_absent" {
		t.Errorf("absent: %d %s", st, c)
	}
}

func TestInstallNeedsARequestKey(t *testing.T) {
	a, h := newAgent(t)
	for _, n := range []string{SumsName, NoteName, upgradestore.ManifestName("0.3.0"), pkg} {
		put(t, a, n, "x")
	}
	ctx := context.Background()
	body := func(key string) []byte {
		b, _ := json.Marshal(SetRequest{ReleaseRef: ReleaseRef{"0.3.0", 18}, Names: []string{pkg}, RequestKey: key})
		return b
	}
	for _, bad := range []string{"", "has space", strings.Repeat("a", 129), "a/b"} {
		if _, err := a.Handle(ctx, CallInstall, body(bad)); err == nil {
			t.Errorf("key %q was accepted", bad)
		}
	}
	if _, err := a.Handle(ctx, CallInstall, body("upgrade-12-10.0.0.1:8443")); err != nil {
		t.Fatal(err)
	}
	if h.key != "upgrade-12-10.0.0.1:8443" || len(h.installed) != 1 {
		t.Errorf("the helper got key %q and %v", h.key, h.installed)
	}
}

func TestStatus(t *testing.T) {
	a, h := newAgent(t)
	ctx := context.Background()
	put(t, a, pkg, "x")
	h.status = &helperclient.Response{OK: true, Helper: "0.3.0", Installed: "0.2.0", State: "done", Keys: []helperclient.KeyInfo{{Fingerprint: "ab"}}, Strays: []string{"s"}}
	got, err := a.Handle(ctx, CallStatus, []byte("key=k1&version=0.3.0&major=18"))
	if err != nil {
		t.Fatal(err)
	}
	st := got.(StatusResult)
	if !st.HelperPresent || st.HelperVersion != "0.3.0" || st.Installed != "0.2.0" || st.State != "done" || len(st.Keys) != 1 || len(st.Strays) != 1 ||
		st.Platform != "deb-amd64" || len(st.Files) != 1 || st.Files[0] != pkg || st.Space.FreeData != 3<<30 || h.key != "k1" {
		t.Errorf("status %+v (key %q)", st, h.key)
	}
	// the helper refuses (it is there) and does not answer (it is not)
	h.status, h.statusErr = nil, &helperclient.Error{Code: "E_BUSY"}
	got, _ = a.Handle(ctx, CallStatus, nil)
	if !got.(StatusResult).HelperPresent {
		t.Error("a helper that answers with a refusal is present")
	}
	h.statusErr = errors.New("connect: no such file")
	got, _ = a.Handle(ctx, CallStatus, nil)
	if got.(StatusResult).HelperPresent {
		t.Error("a helper that does not answer is not present")
	}
	a.Helper = nil
	a.FromImage = true
	got, err = a.Handle(ctx, CallStatus, nil)
	if err != nil || got.(StatusResult).HelperPresent || !got.(StatusResult).FromImage {
		t.Errorf("without a helper: %+v %v", got, err)
	}
	for _, q := range []string{"key=a b", "version=0.3.0", "version=0.3.0&major=x", "version=../&major=18", "other=1", "key=%zz"} {
		if _, err := a.Handle(ctx, CallStatus, []byte(q)); err == nil {
			t.Errorf("the query %q was accepted", q)
		}
	}
}

func TestKeys(t *testing.T) {
	a, h := newAgent(t)
	ctx := context.Background()
	fp := strings.Repeat("a", 64)
	ok := func(r KeysRequest) error {
		b, _ := json.Marshal(r)
		_, err := a.Handle(ctx, CallKeys, b)
		return err
	}
	if err := ok(KeysRequest{Op: "add", Key: "kingres-verify-release:abc", Endorsement: []byte("e")}); err != nil {
		t.Fatal(err)
	}
	if err := ok(KeysRequest{Op: "retire", Fingerprint: fp, Statement: []byte("s")}); err != nil {
		t.Fatal(err)
	}
	if len(h.did) != 2 || h.did[0].Op != helperclient.OpKeyAdd || h.did[1].Op != helperclient.OpKeyRetire || h.did[1].Fingerprint != fp {
		t.Errorf("the helper got %+v", h.did)
	}
	for name, r := range map[string]KeysRequest{
		"add without a key":        {Op: "add"},
		"add with a fingerprint":   {Op: "add", Key: "k", Fingerprint: fp},
		"retire without statement": {Op: "retire", Fingerprint: fp},
		"retire bad fingerprint":   {Op: "retire", Fingerprint: "xyz", Statement: []byte("s")},
		"retire with a key":        {Op: "retire", Fingerprint: fp, Statement: []byte("s"), Key: "k"},
		"another op":               {Op: "wipe"},
	} {
		if err := ok(r); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if len(h.did) != 2 {
		t.Errorf("a refused request reached the helper: %d", len(h.did))
	}
}

func TestAnUnknownKeyIsNotFound(t *testing.T) {
	a, _ := newAgent(t)
	if _, err := a.Handle(context.Background(), "POST /upgrade/other", nil); err == nil {
		t.Error("accepted")
	} else if st, _ := code(err); st != http.StatusNotFound {
		t.Error(err)
	}
}

func TestPlatformFromOSRelease(t *testing.T) {
	cases := []struct {
		text, arch, want string
		ok               bool
	}{
		{"ID=debian\nVERSION_ID=\"13\"\n", "amd64", "deb13-amd64", true},
		{"ID=debian\nVERSION_ID=\"12\"\n", "amd64", "deb12-amd64", true},
		{"ID=debian\nVERSION_ID=\"11\"\n", "amd64", "deb11-amd64", true},
		{"ID=debian\n", "amd64", "deb-amd64", true},
		{"ID=debian\nVERSION_ID=\"x\"\n", "amd64", "deb-amd64", true},
		{"ID=linuxmint\nID_LIKE=\"ubuntu debian\"\nVERSION_ID=\"22\"\n", "amd64", "deb-amd64", true},
		{"ID=raspbian\nID_LIKE=debian\nVERSION_ID=\"12\"\n", "amd64", "deb-amd64", true},
		{"ID=ubuntu\nID_LIKE=debian\nVERSION_ID=\"24.04\"\n", "amd64", "deb-amd64", true},
		{"ID=\"rocky\"\nID_LIKE=\"rhel centos fedora\"\nVERSION_ID=\"9.4\"\n", "amd64", "el9-amd64", true},
		{"ID=\"rhel\"\nVERSION_ID=\"10.0\"\n", "amd64", "el10-amd64", true},
		{"ID=fedora\nVERSION_ID=45\n", "amd64", "fc45-amd64", true},
		{"ID=alpine\nVERSION_ID=3.20.0\n", "amd64", "", false},
		{"ID=debian\n", "arm64", "", false},
		{"ID=rocky\nID_LIKE=\"rhel\"\nVERSION_ID=\"x\"\n", "amd64", "", false},
		{"", "amd64", "", false},
	}
	for _, c := range cases {
		got, ok := PlatformFromOSRelease(c.text, c.arch)
		if got != c.want || ok != c.ok {
			t.Errorf("%q on %s: %q %v, want %q %v", c.text, c.arch, got, ok, c.want, c.ok)
		}
	}
}

// loop is the transport of the leader that calls an agent directly and turns a refusal into what the peer client would have made of the HTTP answer.
type loop struct {
	a    *Agent
	seen []string
}

func (l *loop) convert(err error) error {
	var ce *internalapi.CallError
	if errors.As(err, &ce) {
		return &peerclient.APIError{Status: ce.Status, Code: ce.Code, Message: ce.Message}
	}
	return err
}

func (l *loop) Do(ctx context.Context, _ string, method, path string, in, out any) error {
	l.seen = append(l.seen, method+" "+path)
	key := method + " " + path
	var body []byte
	if q, ok := strings.CutPrefix(path, "/upgrade/status?"); ok {
		key, body = CallStatus, []byte(q)
	} else if path == "/upgrade/status" {
		key = CallStatus
	}
	if in != nil {
		body, _ = json.Marshal(in)
	}
	res, err := l.a.Handle(ctx, key, body)
	if err != nil {
		return l.convert(err)
	}
	b, _ := json.Marshal(res)
	return json.Unmarshal(b, out)
}

func (l *loop) UpgradeReceive(ctx context.Context, _ string, f internalapi.UpgradeFrame, body io.Reader, out any) error {
	res, err := l.a.Receive(ctx, f, io.LimitReader(body, f.Size+1))
	if err != nil {
		return l.convert(err)
	}
	b, _ := json.Marshal(res)
	return json.Unmarshal(b, out)
}

func TestTheLeaderSideReadsTheRefusalsOfTheHelperBack(t *testing.T) {
	a, h := newAgent(t)
	l := &loop{a: a}
	c := Client{Peer: l}
	ctx := context.Background()
	for _, n := range []string{SumsName, NoteName, upgradestore.ManifestName("0.3.0")} {
		b := []byte("c-" + n)
		if _, err := c.Receive(ctx, "s1", frame(n, b), bytes.NewReader(b)); err != nil {
			t.Fatal(err)
		}
	}
	b := []byte("main")
	if res, err := c.Receive(ctx, "s1", frame(pkg, b), bytes.NewReader(b)); err != nil || res.Skipped {
		t.Fatal(res, err)
	}
	if res, _ := c.Receive(ctx, "s1", frame(pkg, b), bytes.NewReader(b)); !res.Skipped {
		t.Error("the repeat was not skipped")
	}
	set := SetRequest{ReleaseRef: ReleaseRef{"0.3.0", 18}, Names: []string{pkg}}
	if ans, err := c.Verify(ctx, "s1", set); err != nil || ans.Candidate != "0.3.0" {
		t.Fatalf("verify: %+v %v", ans, err)
	}
	h.err = &helperclient.Error{Code: "E_HASH", Message: "damaged"}
	_, err := c.Verify(ctx, "s1", set)
	var he *helperclient.Error
	if !errors.As(err, &he) || he.Code != "E_HASH" || he.Server != "s1" {
		t.Errorf("the refusal came back as %v", err)
	}
	// a refusal that is not the helper's stays what it is
	h.err = nil
	set.Names = []string{"missing.deb"}
	_, err = c.Verify(ctx, "s1", set)
	var ae *peerclient.APIError
	if !errors.As(err, &ae) || ae.Code != "file_missing" {
		t.Errorf("a refusal of the agent: %v", err)
	}
	set.Names, set.RequestKey = []string{pkg}, "k-1"
	if _, err := c.Install(ctx, "s1", set); err != nil {
		t.Fatal(err)
	}
	h.status = &helperclient.Response{OK: true, State: "running"}
	st, err := c.Status(ctx, "s1", &ReleaseRef{"0.3.0", 18}, "k-1")
	if err != nil || st.State != "running" || !st.HelperPresent || len(st.Files) != 4 {
		t.Errorf("status %+v %v", st, err)
	}
	if st, err = c.Status(ctx, "s1", nil, ""); err != nil || st.Platform != "deb-amd64" {
		t.Errorf("status without a release: %+v %v", st, err)
	}
	if _, err := c.AddKey(ctx, "s1", "kingres-verify-release:abc", nil); err != nil {
		t.Error(err)
	}
	if _, err := c.RetireKey(ctx, "s1", strings.Repeat("b", 64), []byte("s")); err != nil {
		t.Error(err)
	}
	want := []string{"POST /upgrade/verify", "POST /upgrade/verify", "POST /upgrade/verify", "POST /upgrade/install",
		"GET /upgrade/status?key=k-1&version=0.3.0&major=18", "GET /upgrade/status", "POST /upgrade/keys", "POST /upgrade/keys"}
	if strings.Join(l.seen, "|") != strings.Join(want, "|") {
		t.Errorf("the calls were %v", l.seen)
	}
}

// A stored file with another hash is a conflict, unless the leader orders its replacement after the helper found it damaged; a release in use is not touched.
func TestAFileWithAnotherHashIsReplacedOnlyOnOrder(t *testing.T) {
	a, _ := newAgent(t)
	ctx := context.Background()
	put(t, a, pkg, "damaged")
	good := []byte("the signed bytes")
	f := frame(pkg, good)
	if _, err := a.Receive(ctx, f, bytes.NewReader(good)); err == nil {
		t.Fatal("replaced without the order")
	} else if _, c := code(err); c != "file_differs" {
		t.Errorf("%v", err)
	}
	f.Replace = true
	release := a.Store.Hold("0.3.0", 18)
	if _, err := a.Receive(ctx, f, bytes.NewReader(good)); err == nil {
		t.Error("a file of a release in use was replaced")
	} else if _, c := code(err); c != "release_in_use" {
		t.Errorf("%v", err)
	}
	release()
	if res, err := a.Receive(ctx, f, bytes.NewReader(good)); err != nil || res.(ReceiveResult).Skipped {
		t.Fatalf("%v %v", res, err)
	}
	if err := a.Store.Verify("0.3.0", 18, pkg, sha256.Sum256(good)); err != nil {
		t.Errorf("the stored file is not the signed one: %v", err)
	}
}

// A verify with the check goes to the helper as a check (the dependency check and the dry run), a plain verify does not, and an install takes no check.
func TestAVerifyWithTheCheckIsACheck(t *testing.T) {
	a, h := newAgent(t)
	for _, n := range []string{SumsName, NoteName, upgradestore.ManifestName("0.3.0"), pkg} {
		put(t, a, n, "x")
	}
	ctx := context.Background()
	body := func(check bool, key string) []byte {
		b, _ := json.Marshal(SetRequest{ReleaseRef: ReleaseRef{"0.3.0", 18}, Names: []string{pkg}, Check: check, RequestKey: key})
		return b
	}
	if _, err := a.Handle(ctx, CallVerify, body(false, "")); err != nil || h.checked != 0 {
		t.Fatalf("a plain verify: %v, %d checks", err, h.checked)
	}
	if _, err := a.Handle(ctx, CallVerify, body(true, "")); err != nil || h.checked != 1 {
		t.Fatalf("a verify with the check: %v, %d checks", err, h.checked)
	}
	if _, err := a.Handle(ctx, CallInstall, body(true, "upgrade-1-s0-x")); err == nil {
		t.Error("an install with a check was accepted")
	}
}

// A release of 0.5.0 has its checksums in parts: the helper gets the part that lists the packages as its sums and the part that lists the manifest as a further sums file, and no part
// that lists none of the files of the call.
func TestTheHelperGetsThePartsThatListTheFilesOfTheCall(t *testing.T) {
	a, h := newAgent(t)
	line := func(name string) string { return sumHex([]byte(name)) + "  " + name + "\n" }
	parts := map[string]string{
		"kingres-SHA256SUMS-pg18-deb": line(pkg),
		"kingres-SHA256SUMS-pg18-rpm": line("kingres-pg18-0.3.0-1.el9.x86_64.rpm"),
		"kingres-SHA256SUMS-manifest": line(upgradestore.ManifestName("0.3.0")),
	}
	for n, s := range parts {
		put(t, a, n, s)
		put(t, a, n+".note", "note of "+n)
	}
	put(t, a, upgradestore.ManifestName("0.3.0"), "{manifest}")
	put(t, a, pkg, "main")
	// a verify carries the manifest: two parts
	if _, err := a.Handle(context.Background(), CallVerify, setBody(pkg)); err != nil {
		t.Fatal(err)
	}
	if h.sums != parts["kingres-SHA256SUMS-pg18-deb"] || h.note != "note of kingres-SHA256SUMS-pg18-deb" || len(h.more) != 1 || string(h.more[0].Sums) != parts["kingres-SHA256SUMS-manifest"] {
		t.Errorf("sums %q note %q more %d", h.sums, h.note, len(h.more))
	}
	// an install carries no manifest: one part, and the rpm part is never sent
	body, _ := json.Marshal(SetRequest{ReleaseRef: ReleaseRef{"0.3.0", 18}, Names: []string{pkg}, RequestKey: "k1"})
	if _, err := a.Handle(context.Background(), CallInstall, body); err != nil {
		t.Fatal(err)
	}
	if len(h.more) != 0 || h.sums != parts["kingres-SHA256SUMS-pg18-deb"] {
		t.Errorf("install: sums %q more %d", h.sums, len(h.more))
	}
	// a file that no part lists is refused before the helper is called
	put(t, a, "kingres-jit_0.3.0+pg18-1_amd64.deb", "jit")
	if _, err := a.Handle(context.Background(), CallVerify, setBody(pkg, "kingres-jit_0.3.0+pg18-1_amd64.deb")); err == nil {
		t.Error("a file that no part lists")
	} else if st, c := code(err); st != http.StatusConflict || c != "not_listed" {
		t.Errorf("%d %s", st, c)
	}
}
