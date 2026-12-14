// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package upgradepeer is the internal API of the upgrade between two servers (phase 19, design section 6, internal-api.md "The upgrade calls"). The manager leader holds the
// files of a release; it sends each server the files of that server's set (POST /upgrade/receive), has the server's own root helper verify them (POST /upgrade/verify), reads
// the helper's state (GET /upgrade/status), installs (POST /upgrade/install) and gives or retires a release key (POST /upgrade/keys).
//
// Agent answers the calls on a server and Client makes them from the leader. Both reach everything outside through small interfaces (the helper, the store, the disk, the peer
// transport), so that the logic is tested with fakes. None of the calls takes a path, a program name or an argument: a file is named by the version, the PostgreSQL major and a
// plain name that the store checks, and the helper gets descriptors of files that the store opened.
package upgradepeer

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

// The keys of the calls (the table internalapi.Calls holds their policy: every one is LeaderOnly).
const (
	CallReceive = "POST /upgrade/receive"
	CallVerify  = "POST /upgrade/verify"
	CallStatus  = "GET /upgrade/status"
	CallInstall = "POST /upgrade/install"
	CallKeys    = "POST /upgrade/keys"
	CallClean   = "POST /upgrade/clean"
)

// Calls are the calls that Agent.Handle answers with a JSON body; CallReceive has a body of its own (a frame and raw bytes) and is answered by Agent.Receive.
var Calls = []string{CallVerify, CallStatus, CallInstall, CallKeys, CallClean}

// The names of the two signed files that every verify and install carries, with the manifest (the helper checks them against each other).
const (
	SumsName = "kingres-SHA256SUMS"
	NoteName = "kingres-SHA256SUMS.note"
)

// MaxNames is the most files of a set (the helper's limit is eight; the manifest is added by the agent).
const MaxNames = 8

// ReleaseRef names a release in the store of a server.
type ReleaseRef struct {
	Version string `json:"version"`
	Major   int    `json:"major"`
}

// SetRequest is the body of verify and install: the release and the file names of the server's set, as the manifest lists them for its platform. RequestKey is the key of an
// install (the helper answers a repeated key from its record).
type SetRequest struct {
	ReleaseRef
	Names      []string `json:"names"`
	RequestKey string   `json:"requestKey,omitempty"`
	// Check, on a verify: the package manager's dependency check and dry run as well (what the preflight and the verify of a run ask).
	Check bool `json:"check,omitempty"`
}

// HelperAnswer is what the helper said, as the leader reads it.
type HelperAnswer struct {
	Installed string   `json:"installed,omitempty"`
	Candidate string   `json:"candidate,omitempty"`
	SignedBy  []string `json:"signedBy,omitempty"`
	Output    string   `json:"output,omitempty"`
}

// ReceiveResult is the answer of receive: Skipped says that the file was in the store already with the hash it was sent with.
type ReceiveResult struct {
	Skipped bool `json:"skipped"`
}

// CleanRequest is the body of clean: the releases of the store that stay; every other release directory is removed.
type CleanRequest struct {
	Keep []ReleaseRef `json:"keep"`
}

// CleanResult says how many release directories were removed.
type CleanResult struct {
	Removed int `json:"removed"`
}

// KeysRequest is the body of keys: op is "add" or "retire".
type KeysRequest struct {
	Op          string `json:"op"`
	Key         string `json:"key,omitempty"`
	Endorsement []byte `json:"endorsement,omitempty"`
	Statement   []byte `json:"statement,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

// Space is the free space and the size of the data on a server, for the preflight (P8).
type Space struct {
	FreeStore int64 `json:"freeStore"`
	FreeOpt   int64 `json:"freeOpt"`
	FreeData  int64 `json:"freeData"`
	DataBytes int64 `json:"dataBytes"`
}

// StatusResult is the answer of status. HelperPresent false says that the socket of the helper does not answer (none installed, or its socket unit is off): the other helper fields are
// then empty. State is the state of RequestKey when one was asked for.
type StatusResult struct {
	Platform  string `json:"platform"`
	FromImage bool   `json:"fromImage"`
	// Orchestrator is the setting of the same name of this server (none or kubernetes). ImageRun says that this kingresd has the image run (the kind cluster.upgrade.image): a
	// server of an older version does not report it, which reads as false.
	Orchestrator  string                 `json:"orchestrator,omitempty"`
	ImageRun      bool                   `json:"imageRun,omitempty"`
	HelperPresent bool                   `json:"helperPresent"`
	HelperVersion string                 `json:"helperVersion,omitempty"`
	Installed     string                 `json:"installed,omitempty"`
	Candidate     string                 `json:"candidate,omitempty"`
	State         string                 `json:"state,omitempty"`
	Keys          []helperclient.KeyInfo `json:"keys,omitempty"`
	Strays        []string               `json:"strays,omitempty"`
	Files         []string               `json:"files,omitempty"`
	// ConfigKeys are the keys of the kingresd.json of the server (the preflight compares them with the changes of the release).
	ConfigKeys []string `json:"configKeys,omitempty"`
	Space      Space    `json:"space"`
}

// Helper is the root helper of this server (helperclient.Client).
type Helper interface {
	Status(ctx context.Context, requestKey string) (*helperclient.Response, error)
	Verify(ctx context.Context, names []string, files []*os.File, sums, note []byte, more ...helperclient.SignedSums) (*helperclient.Response, error)
	Check(ctx context.Context, names []string, files []*os.File, sums, note []byte, more ...helperclient.SignedSums) (*helperclient.Response, error)
	Install(ctx context.Context, requestKey string, names []string, files []*os.File, sums, note []byte, more ...helperclient.SignedSums) (*helperclient.Response, error)
	Do(ctx context.Context, req helperclient.Request, files []*os.File) (*helperclient.Response, error)
}

// Agent answers the calls on one server.
type Agent struct {
	// Helper is nil when no helper is installed: every call that needs it answers 503 helper_absent, and status says so.
	Helper Helper
	// Store is the store of this server (a quota and a janitor of its own).
	Store *upgradestore.Store
	// Platform is the key of the manifest for this server ("deb-amd64" on Ubuntu, "deb12-amd64" and "deb13-amd64" on Debian 12 and 13, "el9-amd64", "fc45-amd64"); FromImage says that the server runs from the container image and has no helper.
	Platform  string
	FromImage bool
	// Orchestrator is none or kubernetes (the setting of this server).
	Orchestrator string
	// ConfigKeys reads the keys of the configuration file of this server; nil leaves them out.
	ConfigKeys func() []string
	// Space reads the free space; nil leaves the numbers zero.
	Space func() Space
	// ShippedKeys reads the release keys that the image ships (ADR 0080). A server that runs from an image has no helper; when none answers, status gives these keys as the
	// shipped part of the key set, so that the cluster can find a key that every server holds. nil leaves them out.
	ShippedKeys func() []helperclient.KeyInfo
}

func refuse(status int, code, msg string) error {
	return &internalapi.CallError{Status: status, Code: code, Message: msg}
}

var (
	requestKeyRE = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
	hexRE        = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func (r ReleaseRef) check() error {
	if _, err := (&upgradestore.Store{}).Dir(r.Version, r.Major); err != nil {
		return refuse(http.StatusBadRequest, "bad_request", "The release is not a version of the store.")
	}
	return nil
}

// helperError turns a refusal of the helper into the answer of the call: the code of the helper is the code of the answer, so that the leader reads it back as the same refusal.
func helperError(err error) error {
	var he *helperclient.Error
	if errors.As(err, &he) {
		return refuse(http.StatusUnprocessableEntity, he.Code, he.Message)
	}
	if errors.Is(err, helperclient.ErrUnsupported) {
		return refuse(http.StatusServiceUnavailable, "helper_absent", "This platform has no upgrade helper.")
	}
	return refuse(http.StatusServiceUnavailable, "helper_unreachable", "The helper of this server did not answer.")
}

// Receive stores the file of a frame. The bytes are read from body (at most f.Size+1 of them), hashed while they are written, and kept only when they are the size and the SHA-256 of
// the frame. A file that is in the store with that hash is left alone (the call is repeatable); one with another hash is a conflict that the store never overwrites.
func (a *Agent) Receive(_ context.Context, f internalapi.UpgradeFrame, body io.Reader) (any, error) {
	if err := (ReleaseRef{f.Version, f.Major}).check(); err != nil {
		return nil, err
	}
	if !upgradestore.ValidName(f.Name) || f.Size < 0 || f.Size > upgradestore.MaxFile || !hexRE.MatchString(f.SHA256) {
		return nil, refuse(http.StatusBadRequest, "bad_request", "The frame names a file that cannot be stored.")
	}
	var want [sha256.Size]byte
	b, _ := hex.DecodeString(f.SHA256)
	copy(want[:], b)
	switch err := a.Store.Verify(f.Version, f.Major, f.Name, want); {
	case err == nil:
		return ReceiveResult{Skipped: true}, nil
	case errors.Is(err, upgradestore.ErrHash):
		if !f.Replace {
			return nil, refuse(http.StatusConflict, "file_differs", "A file of this name with another hash is in the store already.")
		}
		if a.Store.Held(f.Version, f.Major) {
			return nil, refuse(http.StatusConflict, "release_in_use", "The release is in use on this server: the file cannot be replaced now.")
		}
		if err := a.Store.Remove(f.Version, f.Major, f.Name); err != nil {
			return nil, refuse(http.StatusInternalServerError, "failed", "The damaged file could not be removed.")
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, refuse(http.StatusInternalServerError, "failed", "The store could not be read.")
	}
	_, err := a.Store.PutChecked(f.Version, f.Major, f.Name, body, f.Size, want)
	switch {
	case err == nil:
		return ReceiveResult{}, nil
	case errors.Is(err, upgradestore.ErrExists):
		// a repeated call that raced with itself: the winner wrote a file of the hash that was asked for or the next call finds the conflict
		return ReceiveResult{Skipped: true}, nil
	case errors.Is(err, upgradestore.ErrHash):
		return nil, refuse(http.StatusUnprocessableEntity, "hash_mismatch", "The bytes are not the file that the signed sums list.")
	case errors.Is(err, upgradestore.ErrQuota):
		return nil, refuse(http.StatusInsufficientStorage, "store_full", "The upgrade store of this server is full.")
	default:
		return nil, refuse(http.StatusUnprocessableEntity, "bad_file", "The file was not stored: "+shortErr(err))
	}
}

func shortErr(err error) string {
	s := err.Error()
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// open opens the signed files and the set of a release, in the order the helper takes them: the set, then the manifest. The caller closes them.
// open opens the signed files and the set. The manifest goes last for a verify and never for an install (the helper refuses an install that carries it: E_NAME); found by the real helper in the test binary.
func (a *Agent) open(r SetRequest, withManifest bool) (names []string, files []*os.File, sums, note []byte, more []helperclient.SignedSums, err error) {
	if err = r.check(); err != nil {
		return
	}
	if len(r.Names) == 0 || len(r.Names) > MaxNames {
		err = refuse(http.StatusBadRequest, "bad_request", "A set has between one and eight files.")
		return
	}
	seen := map[string]bool{}
	for _, n := range r.Names {
		if !upgradestore.ValidName(n) || seen[n] || upgradestore.IsSumsName(n) || upgradestore.IsNoteName(n) || n == upgradestore.ManifestName(r.Version) {
			err = refuse(http.StatusBadRequest, "bad_request", "A name of the set is not a package file.")
			return
		}
		seen[n] = true
	}
	closeAll := func() {
		for _, f := range files {
			_ = f.Close()
		}
		files = nil
	}
	names = append([]string{}, r.Names...)
	if withManifest {
		names = append(names, upgradestore.ManifestName(r.Version))
	}
	// the signed sums of the release as this server holds them: the single file of a release up to 0.4.1, or its parts. The helper gets the parts that list the files of this call, and
	// nothing else; it verifies each with its own key set.
	signed, e := a.Store.ReadSigned(r.Version, r.Major)
	if e != nil {
		err = notStored(upgradestore.SumsBase)
		return
	}
	needed := signed
	if len(signed) > 1 {
		// several parts: the helper gets the ones that list the files of this call (a single file lists them all, and the helper itself refuses a file it does not list)
		needed, e = (upgradestore.SumsSet{Parts: signed}).PartsFor(names...)
	}
	if e != nil {
		err = refuse(http.StatusConflict, "not_listed", "A file of the set is not in the signed sums that this server holds: "+shortErr(e))
		return
	}
	sums, note = needed[0].Sums, needed[0].Note
	for _, p := range needed[1:] {
		more = append(more, helperclient.SignedSums{Sums: p.Sums, Note: p.Note})
	}
	for _, n := range names {
		f, e := a.Store.Open(r.Version, r.Major, n)
		if e != nil {
			closeAll()
			err = notStored(n)
			return
		}
		files = append(files, f)
	}
	return names, files, sums, note, more, nil
}

func notStored(name string) error {
	return refuse(http.StatusConflict, "file_missing", "The file "+name+" is not in the store of this server: send it first.")
}

func answerOf(r *helperclient.Response) HelperAnswer {
	if r == nil {
		return HelperAnswer{}
	}
	return HelperAnswer{Installed: r.Installed, Candidate: r.Candidate, SignedBy: r.SignedBy, Output: r.Output}
}

// Handle answers the calls of Calls; body is the JSON of a POST and the raw query of a GET.
func (a *Agent) Handle(ctx context.Context, key string, body []byte) (any, error) {
	switch key {
	case CallVerify, CallInstall:
		var r SetRequest
		if err := strictJSON(body, &r); err != nil {
			return nil, refuse(http.StatusBadRequest, "bad_request", "The body is not valid.")
		}
		if key == CallInstall && !requestKeyRE.MatchString(r.RequestKey) {
			return nil, refuse(http.StatusBadRequest, "bad_request", "An install needs a request key of letters, digits and . _ : -.")
		}
		if key == CallInstall && r.Check {
			return nil, refuse(http.StatusBadRequest, "bad_request", "A check is for a verify.")
		}
		if key == CallVerify && r.RequestKey != "" {
			return nil, refuse(http.StatusBadRequest, "bad_request", "A verify takes no request key.")
		}
		if a.Helper == nil {
			return nil, refuse(http.StatusServiceUnavailable, "helper_absent", "This server has no upgrade helper.")
		}
		names, files, sums, note, more, err := a.open(r, key == CallVerify)
		if err != nil {
			return nil, err
		}
		defer func() {
			for _, f := range files {
				_ = f.Close()
			}
		}()
		var resp *helperclient.Response
		if key == CallVerify {
			if r.Check {
				resp, err = a.Helper.Check(ctx, names, files, sums, note, more...)
			} else {
				resp, err = a.Helper.Verify(ctx, names, files, sums, note, more...)
			}
		} else {
			resp, err = a.Helper.Install(ctx, r.RequestKey, names, files, sums, note, more...)
		}
		if err != nil {
			return nil, helperError(err)
		}
		return answerOf(resp), nil
	case CallStatus:
		return a.status(ctx, string(body))
	case CallClean:
		var r CleanRequest
		if err := strictJSON(body, &r); err != nil || len(r.Keep) > 4096 {
			return nil, refuse(http.StatusBadRequest, "bad_request", "The body is not valid.")
		}
		keep := map[ReleaseRef]bool{}
		for _, k := range r.Keep {
			if err := k.check(); err != nil {
				return nil, err
			}
			keep[k] = true
		}
		removed, err := a.Store.Janitor(func(v string, m int) bool { return keep[ReleaseRef{v, m}] })
		if err != nil {
			return nil, refuse(http.StatusInternalServerError, "failed", "The store could not be cleaned.")
		}
		return CleanResult{Removed: len(removed)}, nil
	case CallKeys:
		var r KeysRequest
		if err := strictJSON(body, &r); err != nil {
			return nil, refuse(http.StatusBadRequest, "bad_request", "The body is not valid.")
		}
		if a.Helper == nil {
			return nil, refuse(http.StatusServiceUnavailable, "helper_absent", "This server has no upgrade helper.")
		}
		var req helperclient.Request
		switch r.Op {
		case "add":
			if r.Key == "" || len(r.Key) > 512 || r.Fingerprint != "" || r.Statement != nil {
				return nil, refuse(http.StatusBadRequest, "bad_request", "An add takes a key and an optional endorsement.")
			}
			req = helperclient.Request{Op: helperclient.OpKeyAdd, Key: r.Key, Endorsement: r.Endorsement}
		case "retire":
			if !hexRE.MatchString(r.Fingerprint) || len(r.Statement) == 0 || r.Key != "" || r.Endorsement != nil {
				return nil, refuse(http.StatusBadRequest, "bad_request", "A retire takes a fingerprint and the statement.")
			}
			req = helperclient.Request{Op: helperclient.OpKeyRetire, Fingerprint: r.Fingerprint, Statement: r.Statement}
		default:
			return nil, refuse(http.StatusBadRequest, "bad_request", "The operation is add or retire.")
		}
		resp, err := a.Helper.Do(ctx, req, nil)
		if err != nil {
			return nil, helperError(err)
		}
		return answerOf(resp), nil
	}
	return nil, refuse(http.StatusNotFound, "not_found", "No such call.")
}

func (a *Agent) status(ctx context.Context, rawQuery string) (any, error) {
	res, err := a.statusOf(ctx, rawQuery)
	if err == nil && a.FromImage && a.ShippedKeys != nil {
		if out, ok := res.(StatusResult); ok && !out.HelperPresent {
			out.Keys = a.ShippedKeys()
			res = out
		}
	}
	return res, err
}

func (a *Agent) statusOf(ctx context.Context, rawQuery string) (any, error) {
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return nil, refuse(http.StatusBadRequest, "bad_request", "The query is not valid.")
	}
	for k := range q {
		if k != "key" && k != "version" && k != "major" {
			return nil, refuse(http.StatusBadRequest, "bad_request", "The query has a parameter that the call does not know.")
		}
	}
	key := q.Get("key")
	if key != "" && !requestKeyRE.MatchString(key) {
		return nil, refuse(http.StatusBadRequest, "bad_request", "The request key is not valid.")
	}
	out := StatusResult{Platform: a.Platform, FromImage: a.FromImage, Orchestrator: a.Orchestrator, ImageRun: true}
	if a.ConfigKeys != nil {
		out.ConfigKeys = a.ConfigKeys()
	}
	if a.Space != nil {
		out.Space = a.Space()
	}
	if v := q.Get("version"); v != "" {
		var major int
		if _, err := fmt.Sscanf(q.Get("major"), "%d", &major); err != nil {
			return nil, refuse(http.StatusBadRequest, "bad_request", "The major is not a number.")
		}
		if err := (ReleaseRef{v, major}).check(); err != nil {
			return nil, err
		}
		if names, err := a.Store.List(v, major); err == nil {
			out.Files = names
		}
	}
	if a.Helper == nil {
		return out, nil
	}
	resp, err := a.Helper.Status(ctx, key)
	var he *helperclient.Error
	switch {
	case err == nil:
	case errors.As(err, &he):
		// the helper answered and refused: it is there
		out.HelperPresent = true
		return out, nil
	default:
		return out, nil // no answer on the socket: not present
	}
	out.HelperPresent = true
	out.HelperVersion = resp.Helper
	out.Installed, out.Candidate, out.State = resp.Installed, resp.Candidate, resp.State
	out.Keys, out.Strays = resp.Keys, resp.Strays
	return out, nil
}

// strictJSON decodes one JSON value with no unknown member and nothing after it.
func strictJSON(body []byte, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("data after the value")
	}
	return nil
}

// PlatformFromOSRelease returns the manifest platform key of a server from the text of its os-release and its architecture: "deb12-amd64" and "deb13-amd64" for Debian itself (ADR 0076), "deb-amd64" for Ubuntu and the other Debian family systems,
// "el9-amd64" for the Red Hat family of major 9, "fc45-amd64" for Fedora 45. ok is false for anything else (the release has no package for it, and the preflight says so).
func PlatformFromOSRelease(text, goarch string) (string, bool) {
	if goarch != "amd64" {
		return "", false
	}
	kv := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if ok {
			kv[k] = strings.Trim(v, `"'`)
		}
	}
	ids := strings.Fields(kv["ID"] + " " + kv["ID_LIKE"])
	has := func(names ...string) bool {
		for _, i := range ids {
			for _, n := range names {
				if i == n {
					return true
				}
			}
		}
		return false
	}
	major, _, _ := strings.Cut(kv["VERSION_ID"], ".")
	switch {
	case kv["ID"] == "debian" && regexp.MustCompile(`^[1-9][0-9]{0,2}$`).MatchString(major):
		// Debian 12 and 13 have a package of their own (ADR 0076): deb12-amd64, deb13-amd64. Ubuntu and the other Debian family systems keep deb-amd64.
		return "deb" + major + "-amd64", true
	case has("debian", "ubuntu"):
		return "deb-amd64", true
	case has("fedora") && !has("rhel") && kv["ID"] == "fedora" && regexp.MustCompile(`^[0-9]{1,3}$`).MatchString(major):
		return "fc" + major + "-amd64", true
	case has("rhel", "centos", "rocky", "almalinux") && regexp.MustCompile(`^[0-9]{1,3}$`).MatchString(major):
		return "el" + major + "-amd64", true
	}
	return "", false
}
