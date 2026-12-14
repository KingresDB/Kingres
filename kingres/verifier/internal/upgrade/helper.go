// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/release"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
)

// The operations of a request, and the only ones.
const (
	OpVerify    = "verify"     // the checks of an install, without installing: what the console shows as "verified on this server"
	OpInstall   = "install"    // the checks, then the one install action
	OpStatus    = "status"     // read only: the installed packages, the key set, the state of a request
	OpKeyAdd    = "key-add"    // add a key that a trusted key endorsed
	OpKeyRetire = "key-retire" // retire a key on the strength of a retirement statement of the project
)

// MaxSetFiles is the most files in one request: the main package and the optional packages (kingres-plpython, -plperl, -jit, -dev: four).
const MaxSetFiles = 8

// MaxRequestFiles is the most descriptors of one request: the files of the set and, for a verify only, the upgrade manifest of the release (ADR 0039).
const MaxRequestFiles = MaxSetFiles + 1

// Request is what the unprivileged service sends. Every field is checked; there is no field that names a path, a program or an argument of a package
// manager. The package files themselves are not in the request: they are file descriptors that come with it, one for each name of Files, in the
// same order (wire_linux.go).
type Request struct {
	Op         string   `json:"op"`
	RequestKey string   `json:"request_key,omitempty"` // install: the caller's name for this request; the same key is the same request
	Files      []string `json:"files,omitempty"`       // verify, install: the plain names of the packages of the set, as the sums file lists them
	Sums       []byte   `json:"sums,omitempty"`        // verify, install: the sums file
	Note       []byte   `json:"note,omitempty"`        // verify, install: its signed note
	// More, on a verify or an install: further signed sums files, each with its own note. From 0.5.0 the checksums of a release are several files (a signed note holds at most 32 lines), so
	// the packages of a set are in one and the manifest in another. Every part is verified with the trusted keys on its own, and a file name that two parts list is refused.
	More        []SignedSums `json:"more,omitempty"`
	Key         string       `json:"key,omitempty"`         // key-add: the key string of the key
	Endorsement []byte       `json:"endorsement,omitempty"` // key-add: the signed endorsement
	Statement   []byte       `json:"statement,omitempty"`   // key-retire: the signed retirement statement
	Fingerprint string       `json:"fingerprint,omitempty"` // key-retire
	// Check, on a verify only: also copy the set to the private directory and have the package manager check it (the dependency check and the dry run), under the lock, as an
	// install does before it changes anything; nothing is recorded and nothing is installed. Without it a verify reads the descriptors and the sums only.
	Check bool `json:"check,omitempty"`
}

// SignedSums is a sums file and its signed note.
type SignedSums struct {
	Sums []byte `json:"sums"`
	Note []byte `json:"note"`
}

// MaxMoreSums is the most further signed sums files of one request (a set needs the part of its packages and the part of the manifest).
const MaxMoreSums = 4

// Response is the answer. Message is a fixed text of the helper; names that were checked may be in it, text of a request is not.
type Response struct {
	OK        bool      `json:"ok"`
	Code      string    `json:"code"`
	Message   string    `json:"message"`
	Helper    string    `json:"helper,omitempty"`
	Installed string    `json:"installed,omitempty"`
	Candidate string    `json:"candidate,omitempty"`
	State     string    `json:"state,omitempty"`
	Keys      []KeyInfo `json:"keys,omitempty"`
	Strays    []string  `json:"strays,omitempty"` // names in the key directories that are not key files; they are ignored
	Output    string    `json:"output,omitempty"`
	SignedBy  []string  `json:"signed_by,omitempty"` // verify, install: the fingerprints of the trusted keys that signed the note
}

// The codes. A refusal never changes the system.
const (
	CodeOK               = "ok"
	CodePeer             = "E_PEER"    // the caller is not the service user
	CodeRequest          = "E_REQUEST" // the request is not well formed
	CodeName             = "E_NAME"    // a file name is not the name of a package of this system
	CodeSet              = "E_SET"     // the files are not one set: two main packages, a name twice, another version, major, revision or platform
	CodeSetMissing       = "E_SET_MISSING"
	CodeSetExtra         = "E_SET_EXTRA"
	CodeKeys             = "E_KEYS" // the key set cannot be read or is empty
	CodeNoteMalformed    = "E_NOTE_MALFORMED"
	CodeNoteSignature    = "E_NOTE_SIGNATURE" // no trusted, not retired key signed the note, or a signature does not verify
	CodeNoteText         = "E_NOTE_TEXT"      // the note signs other text than the sums
	CodeSums             = "E_SUMS"
	CodeNotListed        = "E_NOT_LISTED"
	CodeNotInstalled     = "E_NOT_INSTALLED"
	CodeHalfInstalled    = "E_HALF_INSTALLED"    // a package is unpacked, half configured, held or installed twice; the operator completes or undoes it
	CodeUnknownInstalled = "E_UNKNOWN_INSTALLED" // an installed package of the family that this program does not upgrade
	CodeMajor            = "E_MAJOR"
	CodePlatform         = "E_PLATFORM"
	CodeNotNewer         = "E_NOT_NEWER"
	CodeFile             = "E_FILE"
	CodeTooLarge         = "E_TOO_LARGE"
	CodeSpace            = "E_SPACE"
	CodeBusy             = "E_BUSY"
	CodeTimeout          = "E_TIMEOUT" // the copy of a file took longer than its deadline
	CodeHash             = "E_HASH"
	CodeMetadata         = "E_METADATA"
	CodeDependencies     = "E_DEPENDENCIES" // the package manager's dry run refused the set
	CodeRequestKey       = "E_REQUEST_KEY"
	CodeInterrupted      = "E_INTERRUPTED"
	CodeInstall          = "E_INSTALL"
	CodePostcheck        = "E_POSTCHECK"
	CodeKeyInvalid       = "E_KEY_INVALID"
	CodeKeyNoEndorse     = "E_KEY_NOT_ENDORSED"
	CodeKeyWithdrawn     = "E_KEY_WITHDRAWN"
	CodeKeyExists        = "E_KEY_EXISTS"
	CodeKeyUnknown       = "E_KEY_UNKNOWN"
	CodeLastKey          = "E_LAST_KEY"
	CodeStatement        = "E_STATEMENT" // a retirement statement that is not valid
	CodeInternal         = "E_INTERNAL"
)

// Peer is who is on the other end of the socket, as the kernel says it (SO_PEERCRED).
type Peer struct{ UID, PID int }

// ErrBusy is what Config.Lock returns when another request holds the lock.
var ErrBusy = errors.New("another request is running")

// Config is everything the helper depends on. The operating system parts are fields, so that a test can replace them; the command fills the
// production values.
type Config struct {
	StateDir string // requests, incoming files, the audit log, the added keys
	Keys     *KeyStore
	Mgr      Manager
	// MaxFile is the size limit of one package: release.MaxFile. MaxSet is the limit of all the files of a request. MaxIncoming is the most that the
	// private copies of all running requests may hold together.
	MaxFile, MaxSet, MaxIncoming int64
	// ExpectedUID is the uid of the service user. A request from any other uid is refused.
	ExpectedUID func() (int, error)
	// Lock takes the one lock that serialises installs and key changes; ErrBusy when it is held.
	Lock func(dir string) (unlock func(), err error)
	// FreeBytes is the free space of the file system of dir.
	FreeBytes func(dir string) (uint64, error)
	// LockFile takes the exclusive lock dir/name without waiting (ErrBusy when held): the lock of the copy phase, and the lock that a run holds on its directory of copies.
	LockFile func(dir, name string) (unlock func(), err error)
	// CopyWait is how long a request waits for its turn to copy before it answers E_BUSY.
	CopyWait time.Duration
	// Alive says whether the process with this id and this start time exists; it tells a running install from one that died (a process that reuses the id has
	// another start time). ProcStart reads the start time of a process (an opaque text, empty when unknown).
	Alive     func(pid int, start string) bool
	ProcStart func(pid int) string
	// InstallAudit receives the lines of installs and key changes (and nothing else), a file that refused requests never rotate; nil discards.
	InstallAudit io.Writer
	// Stat is the status of an open file; os.File.Stat when nil.
	Stat func(*os.File) (fs.FileInfo, error)
	// CopyTimeout is how long reading and copying total bytes may take, a floor on the rate. The default is a minute and two MiB a second.
	CopyTimeout func(total int64) time.Duration
	// LogInterval is the least time between two audit lines of refused or unreadable requests of one kind; install lines are never dropped.
	LogInterval time.Duration
	// Audit receives one JSON object per line; nil discards.
	Audit io.Writer
	Now   func() time.Time
	// Version is the version of the helper, shown by status.
	Version string
	// LogError receives the error of a write to a log (a full disk): it is written to the standard error, which is the journal, and never dropped (review Q7).
	LogError func(error)
}

// Helper handles requests. It holds no state between them; the state is in StateDir.
type Helper struct {
	c  Config
	mu sync.Mutex // serialises the audit writes of one process (the production helper handles one connection per process)
}

// New returns a Helper with the defaults filled in.
func New(c Config) *Helper {
	if c.MaxFile == 0 {
		c.MaxFile = release.MaxFile
	}
	if c.MaxSet == 0 {
		c.MaxSet = 4 << 30
	}
	if c.MaxIncoming == 0 {
		c.MaxIncoming = 6 << 30
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.LogError == nil {
		c.LogError = func(err error) { fmt.Fprintln(os.Stderr, "kingres-upgrade-helper: a log cannot be written:", err) }
	}
	if c.LockFile == nil {
		c.LockFile = func(string, string) (func(), error) { return func() {}, nil }
	}
	if c.CopyWait == 0 {
		c.CopyWait = 2 * time.Minute
	}
	if c.Alive == nil {
		c.Alive = func(int, string) bool { return false }
	}
	if c.ProcStart == nil {
		c.ProcStart = func(int) string { return "" }
	}
	if c.Stat == nil {
		c.Stat = func(f *os.File) (fs.FileInfo, error) { return f.Stat() }
	}
	if c.CopyTimeout == nil {
		c.CopyTimeout = func(total int64) time.Duration { return 30*time.Second + time.Duration(total/(8<<20))*time.Second }
	}
	if c.LogInterval == 0 {
		c.LogInterval = 10 * time.Second
	}
	return &Helper{c: c}
}

var (
	requestKeyRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._+-]{7,95}$`)
	// reserve is what must stay free after the helper's private copy of the package.
	reserve = uint64(256 << 20)
	// maxExcerpt is how much of the output of a failed install goes in the answer.
	maxExcerpt = 2048
	// keepRecords is how many finished request records stay.
	keepRecords = 64
	// staleIncoming is the age after which a directory of incoming/ is a leftover of a run that died.
	staleIncoming = time.Hour
)

// Handle checks one request and does what it says. files are the descriptors that came with the request, in the order of req.Files; the caller closes
// them.
func (h *Helper) Handle(ctx context.Context, peer Peer, req *Request, files []*os.File) *Response {
	started := h.c.Now()
	a := auditLine{Time: started.UTC().Format(time.RFC3339), PeerUID: peer.UID, PeerPID: peer.PID}
	var resp *Response
	if req == nil {
		resp = refuse(CodeRequest, "there is no request")
	} else {
		a.Op, a.RequestKey = cleanLine(req.Op), cleanLine(req.RequestKey)
		var names []string
		for _, f := range req.Files {
			names = append(names, cleanLine(f))
		}
		a.File = strings.Join(names, ",")
		resp = h.handle(ctx, peer, req, files, &a)
	}
	a.Code = resp.Code
	a.Message = resp.Message
	a.Millis = h.c.Now().Sub(started).Milliseconds()
	// every refusal is limited in rate, one line in LogInterval for each code (and the peer's uid for a foreign caller), so that a peer cannot fill the log or push the
	// lines of an install out of it; the failure of an install that began is never limited (review N2)
	kind := ""
	switch {
	case a.replay:
		// a replay of a request that is done is limited too, one line in the interval for each request key, and it is never an install line (review P1)
		kind = "replay-" + a.RequestKey
	case !resp.OK && resp.Code != CodeInstall && resp.Code != CodePostcheck:
		kind = "refused-" + resp.Code
		if resp.Code == CodePeer {
			kind += "-" + itoa(peer.UID)
		}
	}
	if kind != "" {
		skip, n := h.limited(kind)
		if skip {
			return resp
		}
		a.Suppressed = n
	}
	if !a.replay && installRelated(a.Op, resp) {
		h.auditInstall(a)
	} else {
		h.audit(a)
	}
	return resp
}

func refuse(code, msg string) *Response { return &Response{Code: code, Message: msg} }

func (h *Helper) handle(ctx context.Context, peer Peer, req *Request, files []*os.File, a *auditLine) *Response {
	if h.c.ExpectedUID == nil {
		return refuse(CodeInternal, "the service user is not configured")
	}
	uid, err := h.c.ExpectedUID()
	if err != nil {
		return refuse(CodeInternal, "the service user cannot be found")
	}
	if peer.UID != uid {
		return refuse(CodePeer, "the caller is not the service user")
	}
	// the keys that the installed package ships are remembered once the caller is known to be the service (review P9); a package script can also run
	// "kingres-upgrade-helper keys record-shipped" (review P7)
	_ = h.c.Keys.RecordShipped()
	switch req.Op {
	case OpStatus:
		if len(files) != 0 {
			return refuse(CodeRequest, "status takes no file")
		}
		return h.status(ctx, req)
	case OpKeyAdd:
		if len(files) != 0 || len(req.Files) != 0 || req.Key == "" || len(req.Key) > 256 || len(req.Endorsement) == 0 || len(req.Endorsement) > signednote.MaxNoteSize ||
			len(req.Statement) != 0 || req.Fingerprint != "" || len(req.Sums) != 0 || len(req.Note) != 0 || len(req.More) != 0 || req.RequestKey != "" {
			return refuse(CodeRequest, "key-add takes a key and an endorsement, and no file")
		}
		return h.keyAdd(req, a)
	case OpKeyRetire:
		if len(files) != 0 || len(req.Files) != 0 || !fingerprintRE.MatchString(req.Fingerprint) || len(req.Statement) == 0 || len(req.Statement) > signednote.MaxNoteSize ||
			req.Key != "" || len(req.Endorsement) != 0 || len(req.Sums) != 0 || len(req.Note) != 0 || len(req.More) != 0 || req.RequestKey != "" {
			return refuse(CodeRequest, "key-retire takes a fingerprint and the retirement statement of the project, and no file")
		}
		return h.keyRetire(req, a)
	case OpVerify, OpInstall:
		return h.pkg(ctx, req, files, a)
	}
	return refuse(CodeRequest, "the operation is not one of verify, install, status, key-add and key-retire")
}

func pkgText(p Pkg) string {
	if p.Name == "" {
		return ""
	}
	s := p.Name + " " + p.Version.String() + "-" + itoa(p.Revision) + " pg" + itoa(p.Major)
	if p.Dist != "" {
		s += " " + p.Dist
	}
	return s
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// ---- verify and install ----

// plan is what the checks that do not need the files decided: the set, the signed sums, the installed packages.
type plan struct {
	cands    []Pkg           // in the order of the request
	entries  []release.Entry // the signed line of each file
	main     Pkg
	inv      Inventory
	sums     []release.Entry // every line of the signed sums (the manifest of a verify is looked up here)
	signedBy []string
}

func (h *Helper) inventoryCode(err error) *Response {
	switch {
	case errors.Is(err, ErrNotInstalled):
		return refuse(CodeNotInstalled, "no KingresDB package is installed: a first installation is not done by this program")
	case errors.Is(err, ErrHalfInstalled):
		return refuse(CodeHalfInstalled, "a KingresDB package is not completely installed (unpacked, half configured, held or installed twice): finish or undo that with the system's package tools first (dpkg --configure -a, or complete the rpm transaction), then ask again")
	case errors.Is(err, ErrUnknownInstalled):
		return refuse(CodeUnknownInstalled, "a KingresDB package is installed that this program does not upgrade: install the upgrade by hand")
	}
	return refuse(CodeInternal, "the installed packages could not be read")
}

// prepare runs the checks that need the request and the system but not the files. It is run twice for an install: before the copy, and again under
// the lock, when the set of keys and the installed packages are read afresh (review L2).
func (h *Helper) prepare(ctx context.Context, req *Request, afterSums func(*plan) *Response) (*plan, *Response) {
	if len(req.Files) == 0 || len(req.Files) > MaxSetFiles {
		return nil, refuse(CodeRequest, "a request names one to eight files")
	}
	p := &plan{}
	seenName, seenPart := map[string]bool{}, map[string]bool{}
	mains := 0
	for _, n := range req.Files {
		if len(n) > 255 {
			return nil, refuse(CodeName, "a file name is not the name of a KingresDB package for this system")
		}
		c, err := h.c.Mgr.ParseFileName(n)
		if err != nil {
			return nil, refuse(CodeName, "a file name is not the name of a KingresDB package for this system")
		}
		if seenName[n] || seenPart[c.Part] {
			return nil, refuse(CodeSet, "a package is named twice in the set")
		}
		seenName[n], seenPart[c.Part] = true, true
		if c.Part == "" {
			mains++
			p.main = c
		}
		p.cands = append(p.cands, c)
	}
	if mains != 1 {
		return nil, refuse(CodeSet, "a set has exactly one main package")
	}
	for _, c := range p.cands {
		m := p.main
		if c.Major != m.Major || c.Version != m.Version || c.Revision != m.Revision || c.Dist != m.Dist {
			return nil, refuse(CodeSet, "the packages of a set differ in version, revision, PostgreSQL major or platform")
		}
	}
	if len(req.More) > MaxMoreSums {
		return nil, refuse(CodeRequest, "too many sums files")
	}
	if len(req.Sums) == 0 || len(req.Sums) > release.MaxSums || len(req.Note) == 0 || len(req.Note) > signednote.MaxNoteSize {
		return nil, refuse(CodeRequest, "verify and install take the sums and the note")
	}
	keys, err := h.c.Keys.Trusted()
	if err != nil {
		return nil, refuse(CodeKeys, "the set of release keys cannot be read or is empty")
	}
	entries, signers, err := VerifySums(req.Sums, req.Note, keys)
	switch {
	case errors.Is(err, release.ErrNoteMalformed):
		return nil, refuse(CodeNoteMalformed, "the note is not a well formed signed note")
	case errors.Is(err, release.ErrNoteSignature):
		return nil, refuse(CodeNoteSignature, "no trusted release key signed the note")
	case errors.Is(err, release.ErrNoteText):
		return nil, refuse(CodeNoteText, "the note does not sign the sums")
	case err != nil:
		return nil, refuse(CodeSums, "the sums file is not well formed")
	}
	for _, m := range req.More {
		if len(m.Sums) == 0 || len(m.Sums) > release.MaxSums || len(m.Note) == 0 || len(m.Note) > signednote.MaxNoteSize {
			return nil, refuse(CodeRequest, "a further sums file needs its sums and its note")
		}
		more, msigners, merr := VerifySums(m.Sums, m.Note, keys)
		switch {
		case errors.Is(merr, release.ErrNoteMalformed):
			return nil, refuse(CodeNoteMalformed, "the note is not a well formed signed note")
		case errors.Is(merr, release.ErrNoteSignature):
			return nil, refuse(CodeNoteSignature, "no trusted release key signed the note")
		case errors.Is(merr, release.ErrNoteText):
			return nil, refuse(CodeNoteText, "the note does not sign the sums")
		case merr != nil:
			return nil, refuse(CodeSums, "the sums file is not well formed")
		}
		for _, e := range more {
			if _, dup := release.Find(entries, e.Name); dup {
				return nil, refuse(CodeSums, "a file is listed in two sums files")
			}
		}
		entries = append(entries, more...)
		signers = append(signers, msigners...)
	}
	p.sums = entries
	seenSigner := map[string]bool{}
	for _, k := range signers {
		if fp := Fingerprint(k); !seenSigner[fp] {
			seenSigner[fp] = true
			p.signedBy = append(p.signedBy, fp)
		}
	}
	sort.Strings(p.signedBy)
	for _, n := range req.Files {
		e, ok := release.Find(entries, n)
		if !ok {
			return nil, refuse(CodeNotListed, "a file is not listed in the signed sums")
		}
		p.entries = append(p.entries, e)
	}
	if afterSums != nil {
		if r := afterSums(p); r != nil {
			return nil, r
		}
	}
	inv, err := h.c.Mgr.Installed(ctx)
	if err != nil {
		return nil, h.inventoryCode(err)
	}
	p.inv = inv
	if p.main.Major != inv.Main.Major {
		return nil, refuse(CodeMajor, "the package is for another PostgreSQL major than the installed one")
	}
	if p.main.Dist != inv.Main.Dist {
		return nil, refuse(CodePlatform, "the package is for another distribution release than the installed one")
	}
	if !Newer(inv.Main, p.main) {
		return nil, refuse(CodeNotNewer, "the package is not newer than the installed one")
	}
	// an upgrade replaces what is installed and adds and removes nothing: the optional packages of the set are exactly the installed ones
	for part := range inv.Parts {
		if !seenPart[part] {
			return nil, refuse(CodeSetMissing, "an installed optional package is not in the set: it would be left behind or removed")
		}
	}
	for _, c := range p.cands {
		if c.Part == "" {
			continue
		}
		if _, ok := inv.Parts[c.Part]; !ok {
			return nil, refuse(CodeSetExtra, "the set adds an optional package that is not installed: an optional package is installed by the administrator")
		}
	}
	return p, nil
}

func (p *plan) hashes() string {
	var s []string
	for _, e := range p.entries {
		s = append(s, hex.EncodeToString(e.Hash[:]))
	}
	return strings.Join(s, ",")
}

func (h *Helper) pkg(ctx context.Context, req *Request, files []*os.File, a *auditLine) *Response {
	install := req.Op == OpInstall
	checkOnly := !install && req.Check
	// A verify may carry the upgrade manifest of the release as its last file: it is checked against the signed sums and read as the control plane will read it, and it is
	// never installed. The names of the packages go through the checks of a set as before.
	var manName string
	var manFile *os.File
	if !install && len(req.Files) > 1 && len(files) == len(req.Files) && manifestNameRE.MatchString(req.Files[len(req.Files)-1]) {
		manName, manFile = req.Files[len(req.Files)-1], files[len(files)-1]
		r2 := *req
		r2.Files = req.Files[:len(req.Files)-1]
		req = &r2
		files = files[:len(files)-1]
	}
	if len(req.Files) == 0 || len(files) != len(req.Files) || req.Key != "" || len(req.Endorsement) != 0 || len(req.Statement) != 0 || req.Fingerprint != "" {
		return refuse(CodeRequest, "verify and install take one file descriptor for each name of the set, the sums and the note, and nothing else")
	}
	if install && !requestKeyRE.MatchString(req.RequestKey) || !install && req.RequestKey != "" {
		return refuse(CodeRequest, "an install takes a request key of 8 to 96 characters (a to z, 0 to 9, dot, dash, underscore, plus); verify takes none")
	}
	// a request that is done is answered from its record, whatever is installed now: the sums are checked first, the installed packages are not
	p, resp := h.prepare(ctx, req, func(p *plan) *Response {
		a.SHA256 = p.hashes()
		a.SignedBy = p.signedBy
		a.To = setText(p.cands)
		if !install {
			return nil
		}
		rec, ok := h.readRecord(req.RequestKey)
		if !ok {
			return nil
		}
		switch rec.State {
		case "done":
			if rec.File != strings.Join(req.Files, ",") || rec.SHA256 != a.SHA256 {
				return refuse(CodeRequestKey, "the request key was used for another set of files")
			}
			a.replay = true
			return &Response{OK: true, Code: CodeOK, Message: "this request was done before", State: rec.State, Installed: rec.To}
		case "running":
			if h.stillRunning(req.RequestKey) {
				return refuse(CodeBusy, "this request is running: wait and ask for its status")
			}
		}
		return nil
	})
	if resp != nil {
		return resp
	}
	a.From = p.inv.Text()
	// the files that came with the request: regular, not empty, not too large, and a lawful total
	var sizes []int64
	var total int64
	for _, f := range files {
		fi, err := h.c.Stat(f)
		if err != nil || !fi.Mode().IsRegular() {
			return refuse(CodeFile, "a file is not a regular file")
		}
		if fi.Size() == 0 {
			return refuse(CodeFile, "a file is empty")
		}
		if fi.Size() > h.c.MaxFile {
			return refuse(CodeTooLarge, "a file is larger than 1 GiB")
		}
		sizes = append(sizes, fi.Size())
		total += fi.Size()
	}
	if total > h.c.MaxSet {
		return refuse(CodeTooLarge, "the files of the set are together larger than the limit")
	}
	resp = &Response{Installed: p.inv.Text(), Candidate: setText(p.cands), SignedBy: p.signedBy}
	if !install {
		if manFile != nil {
			if r := h.checkManifest(manName, manFile, p); r != nil {
				return r
			}
		}
	}
	if !install && !checkOnly {
		err := withDeadline(h.c.CopyTimeout(total), func() error {
			for i, f := range files {
				sum, _, err := CopyHash(io.Discard, f, sizes[i])
				if err != nil {
					return err
				}
				if sum != p.entries[i].Hash {
					return errHash
				}
			}
			return nil
		}, func() {
			for _, f := range files {
				f.Close()
			}
		})
		if r := h.copyFailure(err); r != nil {
			return r
		}
		resp.OK, resp.Code, resp.Message = true, CodeOK, "the files are the ones the signed sums list; nothing was installed"
		return resp
	}
	return h.install(ctx, req, files, sizes, total, p, resp, a, checkOnly)
}

func setText(c []Pkg) string {
	var s []string
	for _, p := range c {
		s = append(s, pkgText(p))
	}
	return strings.Join(s, "; ")
}

var (
	errHash    = errors.New("the hash of a file is not the listed one")
	errTimeout = errors.New("the copy took too long")
	errSpace   = errors.New("not enough free space")
)

// withDeadline runs f and gives up after d: onTimeout closes what f reads, and the answer is errTimeout. A regular file ignores deadlines, so a read
// that is stuck can only be abandoned; the helper process exits after the answer, which ends it.
func withDeadline(d time.Duration, f func() error, onTimeout func()) error {
	done := make(chan error, 1)
	go func() { done <- f() }()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case err := <-done:
		return err
	case <-t.C:
		onTimeout()
		return errTimeout
	}
}

// copyFailure turns the error of a copy into a refusal; nil for nil.
func (h *Helper) copyFailure(err error) *Response {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errHash):
		return refuse(CodeHash, "the SHA-256 of a file is not the one in the signed sums")
	case errors.Is(err, errSpace):
		return refuse(CodeSpace, "there is not enough free space for the files")
	case errors.Is(err, errTimeout):
		return refuse(CodeTimeout, "reading a file took longer than its deadline")
	case errors.Is(err, ErrFileTooLarge):
		return refuse(CodeTooLarge, "a file is larger than 1 GiB")
	}
	return refuse(CodeFile, "a file could not be read")
}

// checkState refuses a state directory that somebody other than root could have changed, and makes the directories of the run (review L7).
func (h *Helper) checkState() error {
	if err := os.MkdirAll(h.c.StateDir, 0o755); err != nil {
		return err
	}
	for _, d := range []string{"incoming", "requests"} {
		if err := os.MkdirAll(filepath.Join(h.c.StateDir, d), 0o700); err != nil {
			return err
		}
	}
	_, err := h.c.Keys.checkChain(h.c.StateDir)
	return err
}

// dirSize is the number of bytes of the regular files under dir.
func dirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, e := d.Info(); e == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// cleanIncoming removes the directories of runs that died long ago (review L6). A directory that is young may belong to a run that is copying now.
func (h *Helper) cleanIncoming() {
	dir := filepath.Join(h.c.StateDir, "incoming")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		fi, err := e.Info()
		if err != nil || !strings.HasPrefix(e.Name(), "r-") || h.c.Now().Sub(fi.ModTime()) <= staleIncoming {
			continue
		}
		// a run that is alive holds the lock of its directory, whatever its age (an install can take hours); a run that died does not
		p := filepath.Join(dir, e.Name())
		unlock, err := h.c.LockFile(p, ".run")
		if err != nil {
			continue
		}
		os.RemoveAll(p)
		unlock()
	}
}

func (h *Helper) install(ctx context.Context, req *Request, files []*os.File, sizes []int64, total int64, p *plan, resp *Response, a *auditLine, checkOnly bool) *Response {
	if err := h.checkState(); err != nil {
		return refuse(CodeInternal, "the state directory of the helper is not safe")
	}
	// One request copies at a time (a lock of its own, not the one that covers the install): the checks of the space below are made inside it, so that
	// several connections cannot each pass them and then each write gigabytes (review N1). The slot is given up as soon as the copies are made,
	// and a stalled source is cut at its deadline, so the slot is never held without one.
	releaseCopy, r := h.copySlot()
	if r != nil {
		return r
	}
	defer releaseCopy()
	h.cleanIncoming()
	incoming := filepath.Join(h.c.StateDir, "incoming")
	if dirSize(incoming)+total > h.c.MaxIncoming {
		return refuse(CodeSpace, "the copies of other requests already use the space the helper allows")
	}
	if free, err := h.c.FreeBytes(h.c.StateDir); err != nil || free < uint64(total)+reserve {
		return refuse(CodeSpace, "there is not enough free space for the files")
	}
	// the private copy, made before the lock is taken so that a slow or stuck source cannot hold the lock: a directory of root, a file in it with each
	// plain name; what is hashed is what is installed
	work, err := os.MkdirTemp(incoming, "r-")
	if err != nil {
		return refuse(CodeInternal, "the directory for the files cannot be made")
	}
	defer os.RemoveAll(work)
	// a lock that this run holds on its directory for as long as it lives: the cleaner of leftovers skips a directory whose lock is held, whatever its age
	runUnlock, lerr := h.c.LockFile(work, ".run")
	if lerr != nil {
		return refuse(CodeInternal, "the directory of the run cannot be locked")
	}
	defer runUnlock()
	var paths []string
	var copied atomic.Int64 // written by the copy, which can still run after its deadline
	if r := h.copyBudget(); r != nil {
		return r
	}
	err = withDeadline(h.c.CopyTimeout(total), func() error {
		for i, f := range files {
			if free, err := h.c.FreeBytes(h.c.StateDir); err != nil || free < uint64(sizes[i])+reserve {
				return errSpace
			}
			path := filepath.Join(work, req.Files[i])
			out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return err
			}
			// the bound is the size that Stat showed: a file that grows is cut there (review P10), not at the largest size a file may have
			cw := &countWriter{w: out, n: &copied}
			sum, _, err := CopyHash(cw, f, sizes[i])
			if cerr := out.Sync(); err == nil {
				err = cerr
			}
			if cerr := out.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
			if sum != p.entries[i].Hash {
				return errHash
			}
			paths = append(paths, path)
		}
		return nil
	}, func() {
		for _, f := range files {
			f.Close()
		}
	})
	if !errors.Is(err, errSpace) { // a full disk is not the peer's doing and does not count against it (review Q2)
		h.copyOutcome(err == nil, copied.Load())
	}
	if r := h.copyFailure(err); r != nil {
		return r
	}
	for i, path := range paths {
		desc, err := h.c.Mgr.Describe(ctx, path)
		if err != nil || desc != p.cands[i] {
			return refuse(CodeMetadata, "a package says another name, version, architecture or release than its file name")
		}
	}
	releaseCopy()
	// the lock covers what changes the system; the keys and the installed packages are read again under it
	unlock, err := h.c.Lock(h.c.StateDir)
	if errors.Is(err, ErrBusy) {
		return refuse(CodeBusy, "another request is running")
	}
	if err != nil {
		return refuse(CodeInternal, "the lock could not be taken")
	}
	defer unlock()
	if err := h.c.Keys.RecordShipped(); err != nil {
		return refuse(CodeKeys, "the set of release keys cannot be read")
	}
	p2, r := h.prepare(ctx, req, nil)
	if r != nil {
		return r
	}
	if p2.hashes() != p.hashes() {
		return refuse(CodeInternal, "the sums changed between two readings")
	}
	if _, err := os.Lstat(h.markerPath()); err == nil {
		return refuse(CodeInterrupted, "an earlier install did not finish: look at the package manager, then root runs \"kingres-upgrade-helper recover\"")
	}
	if out, err := h.c.Mgr.Check(ctx, paths); err != nil {
		r := refuse(CodeDependencies, "the package manager would not install the set (a dependency that is not met, or a conflict); nothing was changed")
		r.Output = excerpt(out)
		return r
	}
	if checkOnly {
		// a verify with the package manager's check: it passed, nothing was recorded, no marker was written and nothing was installed
		resp.OK, resp.Code, resp.Message = true, CodeOK, "the package manager would install the set; nothing was changed"
		return resp
	}
	rec := Record{Key: req.RequestKey, File: strings.Join(req.Files, ","), SHA256: p.hashes(), State: "running", From: a.From, To: a.To, Started: h.c.Now().UTC().Format(time.RFC3339)}
	if err := h.writeRecord(rec); err != nil {
		return refuse(CodeInternal, "the record of the request cannot be written")
	}
	if err := os.WriteFile(h.markerPath(), []byte(req.RequestKey+" "+itoa(os.Getpid())+" "+safeKind(h.c.ProcStart(os.Getpid()))+"\n"), 0o600); err != nil {
		return refuse(CodeInternal, "the marker of the install cannot be written")
	}
	h.auditInstall(auditLine{Time: rec.Started, Op: "install-start", RequestKey: cleanLine(req.RequestKey), File: a.File, SHA256: a.SHA256, SignedBy: a.SignedBy, From: a.From, To: a.To, Code: "started"})
	// the one action that changes the system
	output, err := h.c.Mgr.Install(ctx, paths)
	rec.Ended = h.c.Now().UTC().Format(time.RFC3339)
	os.Remove(h.markerPath()) // the run ended; only a run that died leaves the marker
	inv, ierr := h.c.Mgr.Installed(ctx)
	if err != nil {
		rec.State, rec.Code = "failed", CodeInstall
		h.writeRecord(rec)
		r := refuse(CodeInstall, "the package manager failed")
		if errors.Is(ierr, ErrHalfInstalled) {
			r.Message = "the package manager failed and left a package not completely installed: finish or undo that with the system's package tools (dpkg --configure -a, or complete the rpm transaction)"
		}
		r.State, r.Output = rec.State, excerpt(output)
		return r
	}
	if ierr != nil || !sameSet(inv, p.cands) {
		rec.State, rec.Code = "failed", CodePostcheck
		h.writeRecord(rec)
		r := refuse(CodePostcheck, "the package manager reported success, but what is installed is not exactly the set that was installed")
		r.State = rec.State
		return r
	}
	rec.State, rec.Code, rec.To = "done", CodeOK, inv.Text()
	h.writeRecord(rec)
	h.prune()
	resp.OK, resp.Code, resp.Message, resp.State, resp.Installed = true, CodeOK, "the packages are installed", rec.State, inv.Text()
	return resp
}

// sameSet reports whether the installed packages are exactly the candidates: the same main package and the same optional packages, nothing more.
func sameSet(inv Inventory, cands []Pkg) bool {
	if len(inv.Parts)+1 != len(cands) {
		return false
	}
	for _, c := range cands {
		if c.Part == "" {
			if inv.Main != c {
				return false
			}
		} else if inv.Parts[c.Part] != c {
			return false
		}
	}
	return true
}

// excerpt is the end of the output of a failed install as printable ASCII, for the answer to the operator.
func excerpt(b []byte) string {
	if len(b) > maxExcerpt {
		b = b[len(b)-maxExcerpt:]
	}
	out := make([]byte, len(b))
	for i, c := range b {
		if c == '\n' || (c >= 0x20 && c <= 0x7e) {
			out[i] = c
		} else {
			out[i] = '?'
		}
	}
	return string(out)
}

// ---- the record of a request, and the marker of an install in progress ----

// Record is what is kept of an install request, in StateDir/requests/<key>.json. A request with the same key and the same files is the same request.
type Record struct {
	Key     string `json:"key"`
	File    string `json:"file"`
	SHA256  string `json:"sha256"`
	State   string `json:"state"` // running, done, failed
	Code    string `json:"code,omitempty"`
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	Started string `json:"started"`
	Ended   string `json:"ended,omitempty"`
}

func (h *Helper) recordPath(key string) string {
	return filepath.Join(h.c.StateDir, "requests", key+".json")
}

// markerPath is the file that exists while an install runs and is left by an install that died. It does not depend on a key that the peer chooses: a
// new request key does not clear it (review L9).
func (h *Helper) markerPath() string { return filepath.Join(h.c.StateDir, "install.marker") }

// stillRunning says that an install is running now: the marker names a process that is alive. It does not take the lock, so a question about a request never
// makes a real install fail with E_BUSY (review N10).
func (h *Helper) stillRunning(key string) bool {
	b, err := os.ReadFile(h.markerPath())
	if err != nil {
		return false
	}
	f := strings.Fields(string(b))
	// the marker is of the request that is asked about; and it names the process by its id and its start time: without the start time (a /proc that could
	// not be read) a live process with that id could be another one, so the marker is taken as stale, which is the safe side (review Q4)
	if len(f) != 3 || f[0] != key {
		return false
	}
	pid, err := strconv.Atoi(f[1])
	return err == nil && h.c.Alive(pid, f[2])
}

// copySlot waits for the turn to copy (a lock of its own, polled for CopyWait) and returns its release.
func (h *Helper) copySlot() (func(), *Response) {
	deadline := time.Now().Add(h.c.CopyWait)
	for {
		unlock, err := h.c.LockFile(h.c.StateDir, "copy.lock")
		if err == nil {
			var once sync.Once
			return func() { once.Do(unlock) }, nil
		}
		if !errors.Is(err, ErrBusy) {
			return nil, refuse(CodeInternal, "the lock of the copy cannot be taken")
		}
		if time.Now().After(deadline) {
			return nil, refuse(CodeBusy, "other requests are copying files: ask again later")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// ClearMarker removes the marker of an install that died. It is the root command "recover"; the operator has looked at the package manager first.
func ClearMarker(stateDir string) error {
	err := os.Remove(filepath.Join(stateDir, "install.marker"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (h *Helper) readRecord(key string) (Record, bool) {
	if !requestKeyRE.MatchString(key) {
		return Record{}, false
	}
	b, err := os.ReadFile(h.recordPath(key))
	if err != nil || len(b) > 4096 {
		return Record{}, false
	}
	var r Record
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil || r.Key != key {
		return Record{}, false
	}
	return r, true
}

func (h *Helper) writeRecord(r Record) error {
	dir := filepath.Join(h.c.StateDir, "requests")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(r)
	tmp := h.recordPath(r.Key) + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, h.recordPath(r.Key))
}

// prune keeps the newest keepRecords records. A record that is "running" is kept only when it belongs to the install in progress (the marker); an
// old one of a run that died is removed with the rest by age (review L9).
func (h *Helper) prune() {
	dir := filepath.Join(h.c.StateDir, "requests")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type item struct {
		name string
		mod  time.Time
	}
	var items []item
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() && filepath.Ext(e.Name()) == ".json" {
			items = append(items, item{e.Name(), fi.ModTime()})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].mod.After(items[j].mod) })
	marked := ""
	if b, err := os.ReadFile(h.markerPath()); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			marked = f[0]
		}
	}
	for i := keepRecords; i < len(items); i++ {
		key := items[i].name[:len(items[i].name)-len(".json")]
		if key == marked {
			continue
		}
		os.Remove(filepath.Join(dir, items[i].name))
	}
}

// ---- status and the keys ----

func (h *Helper) status(ctx context.Context, req *Request) *Response {
	if len(req.Files) != 0 || len(req.Sums) != 0 || len(req.Note) != 0 || len(req.More) != 0 || req.Key != "" || len(req.Endorsement) != 0 || len(req.Statement) != 0 || req.Fingerprint != "" ||
		(req.RequestKey != "" && !requestKeyRE.MatchString(req.RequestKey)) {
		return refuse(CodeRequest, "status takes at most a request key")
	}
	resp := &Response{OK: true, Code: CodeOK, Message: "status", Helper: h.c.Version}
	if keys, strays, err := h.c.Keys.loadAll(); err == nil {
		resp.Keys, resp.Strays = keys, strays
	}
	inv, err := h.c.Mgr.Installed(ctx)
	switch {
	case err == nil:
		resp.Installed = inv.Text()
	case errors.Is(err, ErrNotInstalled):
	default:
		r := h.inventoryCode(err)
		r.Helper, r.Keys, r.Strays = resp.Helper, resp.Keys, resp.Strays
		return r
	}
	if _, err := os.Lstat(h.markerPath()); err == nil {
		resp.State = "install-interrupted"
		resp.Message = "an earlier install did not finish; after the package manager was looked at, root runs \"kingres-upgrade-helper recover\""
	}
	if req.RequestKey != "" {
		if rec, ok := h.readRecord(req.RequestKey); ok {
			resp.State = rec.State
			if rec.State == "running" && !h.stillRunning(req.RequestKey) {
				resp.State = "interrupted"
			}
			resp.Candidate = rec.To
		} else {
			resp.State = "unknown"
		}
	}
	return resp
}

func (h *Helper) keyAdd(req *Request, a *auditLine) *Response {
	unlock, err := h.c.Lock(h.c.StateDir)
	if errors.Is(err, ErrBusy) {
		return refuse(CodeBusy, "another request is running")
	}
	if err != nil {
		return refuse(CodeInternal, "the lock could not be taken")
	}
	defer unlock()
	if err := h.c.Keys.RecordShipped(); err != nil {
		return refuse(CodeKeys, "the set of release keys cannot be read")
	}
	info, err := h.c.Keys.AddEndorsed(req.Key, req.Endorsement)
	if info.Fingerprint != "" {
		a.SHA256 = info.Fingerprint
	}
	switch {
	case err == nil:
		return &Response{OK: true, Code: CodeOK, Message: "the key is added", Keys: []KeyInfo{info}}
	case errors.Is(err, ErrKeyInvalid):
		return refuse(CodeKeyInvalid, "the key is not a release key")
	case errors.Is(err, ErrNoStatement), errors.Is(err, ErrStatementFor), errors.Is(err, ErrStatementExpired):
		return refuse(CodeKeyNoEndorse, "the key is not endorsed by a trusted key that is not retired, or the endorsement is not valid today; a key without an endorsement is added on the server by root")
	case errors.Is(err, ErrKeyWithdrawn):
		return refuse(CodeKeyWithdrawn, "the key was retired or was shipped by a package once; root adds it on the server if that is meant")
	case errors.Is(err, ErrKeyExists):
		return refuse(CodeKeyExists, "the key is in the set already")
	case errors.Is(err, ErrKeyCollision):
		return refuse(CodeKeyInvalid, "another key of the set has the same key id")
	}
	return refuse(CodeInternal, "the key could not be added")
}

func (h *Helper) keyRetire(req *Request, a *auditLine) *Response {
	unlock, err := h.c.Lock(h.c.StateDir)
	if errors.Is(err, ErrBusy) {
		return refuse(CodeBusy, "another request is running")
	}
	if err != nil {
		return refuse(CodeInternal, "the lock could not be taken")
	}
	defer unlock()
	a.SHA256 = req.Fingerprint
	err = h.c.Keys.RetireSigned(req.Fingerprint, req.Statement)
	switch {
	case err == nil:
		return &Response{OK: true, Code: CodeOK, Message: "the key is retired"}
	case errors.Is(err, ErrKeyUnknown):
		return refuse(CodeKeyUnknown, "there is no such key")
	case errors.Is(err, ErrLastKey):
		return refuse(CodeLastKey, "this would leave no trusted key")
	case errors.Is(err, ErrNoStatement), errors.Is(err, ErrStatementFor), errors.Is(err, ErrStatementExpired):
		return refuse(CodeStatement, "the retirement statement is not signed by another trusted key, or is not about this key, or is not valid today; root retires a key on the server without one")
	}
	return refuse(CodeInternal, "the key could not be retired")
}

// ---- the audit line ----

// auditLine is one line of the audit log. Fields are in this order; text of a request is made printable and short before it gets here, and a line holds
// no key, no package content and no output of the package manager.
type auditLine struct {
	Time       string   `json:"time"`
	Op         string   `json:"op"`
	RequestKey string   `json:"request_key,omitempty"`
	PeerUID    int      `json:"peer_uid"`
	PeerPID    int      `json:"peer_pid"`
	File       string   `json:"files,omitempty"`
	SHA256     string   `json:"sha256,omitempty"`
	SignedBy   []string `json:"signed_by,omitempty"`
	From       string   `json:"from,omitempty"`
	To         string   `json:"to,omitempty"`
	Code       string   `json:"code"`
	Message    string   `json:"message,omitempty"`
	Millis     int64    `json:"millis,omitempty"`
	Suppressed int      `json:"suppressed,omitempty"` // lines of this kind that were left out since the last one
	replay     bool     // the answer of a request that was done before: it goes to the audit log, never to the install log
}

// installRelated says that a line belongs to the install log: the lines of the operations that change the system and that did or began to.
func installRelated(op string, r *Response) bool {
	switch op {
	case OpInstall, OpKeyAdd, OpKeyRetire:
		return r.OK || r.Code == CodeInstall || r.Code == CodePostcheck
	}
	return false
}

// auditInstall writes a line to the audit log and to the install log, a file that only these lines go to and that no refusal can rotate.
func (h *Helper) auditInstall(a auditLine) {
	h.audit(a)
	if h.c.InstallAudit == nil {
		return
	}
	if b, err := json.Marshal(a); err == nil {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, err := h.c.InstallAudit.Write(append(b, '\n')); err != nil {
			h.c.LogError(err)
		}
	}
}

func (h *Helper) audit(a auditLine) {
	if h.c.Audit == nil {
		return
	}
	b, err := json.Marshal(a)
	if err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, err := h.c.Audit.Write(append(b, '\n')); err != nil {
		h.c.LogError(err)
	}
}

// limited reports whether a line of this kind was written less than LogInterval ago, and if it was not, notes that one is written now. The helper is
// one process per connection, so the time is kept in the mtime of a file of the state directory. Only the lines of refused and unreadable requests
// are limited; the line of an install never is (review M5).
func (h *Helper) limited(kind string) (bool, int) {
	kind = safeKind(kind)
	p := filepath.Join(h.c.StateDir, ".rate-"+kind)
	counter := p + ".n"
	now := h.c.Now()
	if fi, err := os.Stat(p); err == nil && now.Sub(fi.ModTime()) < h.c.LogInterval && now.Sub(fi.ModTime()) >= 0 {
		n := readCount(counter) + 1
		_ = os.WriteFile(counter, []byte(itoa(n)), 0o600)
		return true, 0
	}
	suppressed := readCount(counter)
	if err := os.MkdirAll(h.c.StateDir, 0o755); err == nil {
		if os.WriteFile(p, nil, 0o600) == nil {
			_ = os.Chtimes(p, now, now)
		}
		os.Remove(counter)
	}
	return false, suppressed
}

// safeKind makes a request key or a code usable as a part of a file name.
func safeKind(s string) string {
	b := []byte(s)
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			b[i] = '_'
		}
	}
	if len(b) > 120 {
		b = b[:120]
	}
	return string(b)
}

func readCount(p string) int {
	b, err := os.ReadFile(p)
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// Hash is a helper of the tests and the command: the SHA-256 of b in hex.
func Hash(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// manifestNameRE is the name of the upgrade manifest of a release: kingres-upgrade-<version>.json.
var manifestNameRE = regexp.MustCompile(`^kingres-upgrade-(?:0|[1-9][0-9]{0,3})\.(?:0|[1-9][0-9]{0,3})\.(?:0|[1-9][0-9]{0,3})\.json$`)

// checkManifest checks the upgrade manifest that came with a verify: the signed sums list its name, its bytes are the listed ones, it reads as a manifest of format 1, and
// its version is the version of the packages of the set and of its own name. It installs nothing and keeps nothing.
func (h *Helper) checkManifest(name string, f *os.File, p *plan) *Response {
	e, ok := release.Find(p.sums, name)
	if !ok {
		return refuse(CodeNotListed, "the manifest is not listed in the signed sums")
	}
	fi, err := h.c.Stat(f)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return refuse(CodeFile, "the manifest is not a regular file, or it is empty")
	}
	if fi.Size() > MaxManifest {
		return refuse(CodeTooLarge, "the manifest is larger than the limit")
	}
	var data []byte
	err = withDeadline(h.c.CopyTimeout(fi.Size()), func() error {
		var rerr error
		data, rerr = io.ReadAll(io.LimitReader(f, MaxManifest+1))
		return rerr
	}, func() { f.Close() })
	if r := h.copyFailure(err); r != nil {
		return r
	}
	if int64(len(data)) != fi.Size() || sha256.Sum256(data) != e.Hash {
		return refuse(CodeHash, "the SHA-256 of the manifest is not the one in the signed sums")
	}
	m, err := ParseManifest(data)
	if err != nil {
		return refuse(CodeMetadata, "the manifest does not read: "+cleanLine(err.Error()))
	}
	if name != ManifestName(m.Version) || m.Version != p.main.Version.String() {
		return refuse(CodeMetadata, "the version of the manifest is not the version of its name and of the packages")
	}
	return nil
}
