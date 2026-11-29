// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/release"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
)

// The operations of a request, and the only ones.
const (
	OpVerify    = "verify"     // the checks of an install, without installing: what the console shows as "verified on this server"
	OpInstall   = "install"    // the checks, then the one install action
	OpStatus    = "status"     // read only: the installed package, the key set, the state of a request
	OpKeyAdd    = "key-add"    // add a key that a trusted key endorsed
	OpKeyRetire = "key-retire" // retire a key
)

// Request is what the unprivileged service sends. Every field is checked; there is no field that names a path, a program or an argument of the
// package manager. The package file itself is not in the request: it is a file descriptor that comes with it (wire_linux.go).
type Request struct {
	Op          string `json:"op"`
	RequestKey  string `json:"request_key,omitempty"` // install: the caller's name for this request; the same key is the same request
	FileName    string `json:"file_name,omitempty"`   // verify, install: the plain name of the package, as the sums file lists it
	Sums        []byte `json:"sums,omitempty"`        // verify, install: the sums file
	Note        []byte `json:"note,omitempty"`        // verify, install: its signed note
	Key         string `json:"key,omitempty"`         // key-add: the key string of the key
	Endorsement []byte `json:"endorsement,omitempty"` // key-add: the signed endorsement
	Fingerprint string `json:"fingerprint,omitempty"` // key-retire
}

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
	Output    string    `json:"output,omitempty"`
	SignedBy  []string  `json:"signed_by,omitempty"` // verify, install: the fingerprints of the trusted keys that signed the note
}

// The codes. A refusal never changes the system.
const (
	CodeOK            = "ok"
	CodePeer          = "E_PEER"    // the caller is not the service user
	CodeRequest       = "E_REQUEST" // the request is not well formed
	CodeName          = "E_NAME"    // the file name is not a package name of this system
	CodeKeys          = "E_KEYS"    // the key set cannot be read or is empty
	CodeNoteMalformed = "E_NOTE_MALFORMED"
	CodeNoteSignature = "E_NOTE_SIGNATURE" // no trusted, not retired key signed the note, or a signature does not verify
	CodeNoteText      = "E_NOTE_TEXT"      // the note signs other text than the sums
	CodeSums          = "E_SUMS"
	CodeNotListed     = "E_NOT_LISTED"
	CodeNotInstalled  = "E_NOT_INSTALLED"
	CodeMajor         = "E_MAJOR"
	CodePlatform      = "E_PLATFORM"
	CodeNotNewer      = "E_NOT_NEWER"
	CodeFile          = "E_FILE"
	CodeTooLarge      = "E_TOO_LARGE"
	CodeSpace         = "E_SPACE"
	CodeBusy          = "E_BUSY"
	CodeHash          = "E_HASH"
	CodeMetadata      = "E_METADATA"
	CodeRequestKey    = "E_REQUEST_KEY"
	CodeInterrupted   = "E_INTERRUPTED"
	CodeInstall       = "E_INSTALL"
	CodePostcheck     = "E_POSTCHECK"
	CodeKeyInvalid    = "E_KEY_INVALID"
	CodeKeyNoEndorse  = "E_KEY_NOT_ENDORSED"
	CodeKeyExists     = "E_KEY_EXISTS"
	CodeKeyUnknown    = "E_KEY_UNKNOWN"
	CodeLastKey       = "E_LAST_KEY"
	CodeInternal      = "E_INTERNAL"
)

// Peer is who is on the other end of the socket, as the kernel says it (SO_PEERCRED).
type Peer struct{ UID, PID int }

// ErrBusy is what Config.Lock returns when another request holds the lock.
var ErrBusy = errors.New("another request is running")

// Config is everything the helper depends on. The operating system parts are fields, so that a test can replace them; NewHelper fills the
// production values.
type Config struct {
	StateDir string // requests, incoming files, the audit log, the added keys
	Keys     *KeyStore
	Mgr      Manager
	// MaxFile is the size limit of a package: release.MaxFile.
	MaxFile int64
	// ExpectedUID is the uid of the service user. A request from any other uid is refused.
	ExpectedUID func() (int, error)
	// Lock takes the one lock that serialises installs and key changes; ErrBusy when it is held.
	Lock func(dir string) (unlock func(), err error)
	// FreeBytes is the free space of the file system of dir.
	FreeBytes func(dir string) (uint64, error)
	// Audit receives one JSON object per line; nil discards.
	Audit io.Writer
	Now   func() time.Time
	// Version is the version of the helper, shown by status.
	Version string
}

// Helper handles requests. It holds no state between them; the state is in StateDir.
type Helper struct {
	c  Config
	mu sync.Mutex // serialises the audit writes of one process (the production helper handles one connection per process)
}

// New returns a Helper. MaxFile defaults to release.MaxFile.
func New(c Config) *Helper {
	if c.MaxFile == 0 {
		c.MaxFile = release.MaxFile
	}
	if c.Now == nil {
		c.Now = time.Now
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
)

// Handle checks one request and does what it says. file is the descriptor that came with the request, or nil; the caller closes it.
func (h *Helper) Handle(ctx context.Context, peer Peer, req *Request, file *os.File) *Response {
	started := h.c.Now()
	a := auditLine{Time: started.UTC().Format(time.RFC3339), PeerUID: peer.UID, PeerPID: peer.PID}
	var resp *Response
	if req == nil {
		resp = refuse(CodeRequest, "there is no request")
	} else {
		a.Op, a.RequestKey, a.File = cleanLine(req.Op), cleanLine(req.RequestKey), cleanLine(req.FileName)
		resp = h.handle(ctx, peer, req, file, &a)
	}
	a.Code = resp.Code
	a.Message = resp.Message
	a.Millis = h.c.Now().Sub(started).Milliseconds()
	h.audit(a)
	return resp
}

func refuse(code, msg string) *Response { return &Response{Code: code, Message: msg} }

func (h *Helper) handle(ctx context.Context, peer Peer, req *Request, file *os.File, a *auditLine) *Response {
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
	switch req.Op {
	case OpStatus:
		if file != nil {
			return refuse(CodeRequest, "status takes no file")
		}
		return h.status(ctx, req)
	case OpKeyAdd:
		if file != nil || req.Key == "" || len(req.Key) > 256 || len(req.Endorsement) == 0 || len(req.Endorsement) > signednote.MaxNoteSize {
			return refuse(CodeRequest, "key-add takes a key and an endorsement, and no file")
		}
		return h.keyAdd(req, a)
	case OpKeyRetire:
		if file != nil || !fingerprintRE.MatchString(req.Fingerprint) {
			return refuse(CodeRequest, "key-retire takes a fingerprint, and no file")
		}
		return h.keyRetire(req, a)
	case OpVerify, OpInstall:
		return h.pkg(ctx, req, file, a)
	}
	return refuse(CodeRequest, "the operation is not one of verify, install, status, key-add and key-retire")
}

func pkgText(p Pkg) string {
	if p.Name == "" {
		return ""
	}
	s := fmt.Sprintf("%s %s-%d pg%d", p.Name, p.Version, p.Revision, p.Major)
	if p.Dist != "" {
		s += " " + p.Dist
	}
	return s
}

// ---- verify and install ----

func (h *Helper) pkg(ctx context.Context, req *Request, file *os.File, a *auditLine) *Response {
	install := req.Op == OpInstall
	if file == nil || req.FileName == "" || len(req.FileName) > 255 || len(req.Sums) == 0 || len(req.Sums) > release.MaxSums ||
		len(req.Note) == 0 || len(req.Note) > signednote.MaxNoteSize || req.Key != "" || len(req.Endorsement) != 0 || req.Fingerprint != "" {
		return refuse(CodeRequest, "verify and install take a file, its name, the sums and the note, and nothing else")
	}
	if install && !requestKeyRE.MatchString(req.RequestKey) || !install && req.RequestKey != "" {
		return refuse(CodeRequest, "an install takes a request key of 8 to 96 characters (a to z, 0 to 9, dot, dash, underscore, plus); verify takes none")
	}
	// 1. what the file is called: a plain name of a package of this system
	cand, err := h.c.Mgr.ParseFileName(req.FileName)
	if err != nil {
		return refuse(CodeName, "the file name is not the name of a KingresDB package for this system")
	}
	// 2. the signed note, with the keys that are trusted now, and the sums
	keys, err := h.c.Keys.Trusted()
	if err != nil {
		return refuse(CodeKeys, "the set of release keys cannot be read or is empty")
	}
	entries, signers, err := VerifySums(req.Sums, req.Note, keys)
	switch {
	case errors.Is(err, release.ErrNoteMalformed):
		return refuse(CodeNoteMalformed, "the note is not a well formed signed note")
	case errors.Is(err, release.ErrNoteSignature):
		return refuse(CodeNoteSignature, "no trusted release key signed the note")
	case errors.Is(err, release.ErrNoteText):
		return refuse(CodeNoteText, "the note does not sign the sums")
	case err != nil:
		return refuse(CodeSums, "the sums file is not well formed")
	}
	entry, ok := release.Find(entries, req.FileName)
	if !ok {
		return refuse(CodeNotListed, "the file is not listed in the signed sums")
	}
	a.SHA256 = hex.EncodeToString(entry.Hash[:])
	var signedBy []string
	for _, k := range signers {
		signedBy = append(signedBy, Fingerprint(k))
	}
	sort.Strings(signedBy)
	a.SignedBy = signedBy
	// 3. a request that is done already is answered from its record, whatever the installed version is now
	if install {
		if rec, ok := h.readRecord(req.RequestKey); ok && rec.State == "done" {
			if rec.File != req.FileName || rec.SHA256 != a.SHA256 {
				return refuse(CodeRequestKey, "the request key was used for another file")
			}
			return &Response{OK: true, Code: CodeOK, Message: "this request was done before", State: rec.State, Installed: rec.To}
		}
	}
	// 4. what is installed: the same major, the same platform, an older version
	inst, err := h.c.Mgr.Installed(ctx)
	if errors.Is(err, ErrNotInstalled) {
		return refuse(CodeNotInstalled, "no KingresDB package is installed: a first installation is not done by this program")
	}
	if err != nil {
		return refuse(CodeInternal, "the installed package could not be read")
	}
	a.From, a.To = pkgText(inst), pkgText(cand)
	if cand.Major != inst.Major {
		return refuse(CodeMajor, "the package is for another PostgreSQL major than the installed one")
	}
	if cand.Dist != inst.Dist {
		return refuse(CodePlatform, "the package is for another distribution release than the installed one")
	}
	if !Newer(inst, cand) {
		return refuse(CodeNotNewer, "the package is not newer than the installed one")
	}
	// 5. the file that came with the request: a regular file, not empty, not too large
	fi, err := file.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return refuse(CodeFile, "the file is not a regular file")
	}
	if fi.Size() == 0 {
		return refuse(CodeFile, "the file is empty")
	}
	if fi.Size() > h.c.MaxFile {
		return refuse(CodeTooLarge, "the file is larger than 1 GiB")
	}
	resp := &Response{Installed: pkgText(inst), Candidate: pkgText(cand), SignedBy: signedBy}
	if !install {
		sum, _, err := CopyHash(io.Discard, file, h.c.MaxFile)
		if err != nil {
			return h.copyFailure(err)
		}
		if sum != entry.Hash {
			return refuse(CodeHash, "the SHA-256 of the file is not the one in the signed sums")
		}
		resp.OK, resp.Code, resp.Message = true, CodeOK, "the file is the one the signed sums list; nothing was installed"
		return resp
	}
	return h.install(ctx, req, file, fi.Size(), entry, cand, resp, a)
}

func (h *Helper) copyFailure(err error) *Response {
	if errors.Is(err, ErrFileTooLarge) {
		return refuse(CodeTooLarge, "the file is larger than 1 GiB")
	}
	return refuse(CodeFile, "the file could not be read")
}

func (h *Helper) install(ctx context.Context, req *Request, file *os.File, size int64, entry release.Entry, cand Pkg, resp *Response, a *auditLine) *Response {
	unlock, err := h.c.Lock(h.c.StateDir)
	if errors.Is(err, ErrBusy) {
		return refuse(CodeBusy, "another request is running")
	}
	if err != nil {
		return refuse(CodeInternal, "the lock could not be taken")
	}
	defer unlock()

	// a record of this request that is not finished means an earlier run died in the middle: nothing is repeated on top of it
	if rec, ok := h.readRecord(req.RequestKey); ok && (rec.State == "running" || rec.State == "interrupted") {
		rec.State = "interrupted"
		h.writeRecord(rec)
		return refuse(CodeInterrupted, "an earlier run of this request stopped in the middle; look at the package manager before another request")
	}
	free, err := h.c.FreeBytes(h.c.StateDir)
	if err != nil || free < uint64(size)+reserve {
		return refuse(CodeSpace, "there is not enough free space for the package")
	}
	// the private copy: a directory of root, a file in it with the plain name; what is hashed is what is installed
	dir := filepath.Join(h.c.StateDir, "incoming")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return refuse(CodeInternal, "the directory for the package cannot be made")
	}
	work, err := os.MkdirTemp(dir, "r-")
	if err != nil {
		return refuse(CodeInternal, "the directory for the package cannot be made")
	}
	defer os.RemoveAll(work)
	path := filepath.Join(work, req.FileName)
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return refuse(CodeInternal, "the copy of the package cannot be made")
	}
	sum, _, err := CopyHash(out, file, h.c.MaxFile)
	if cerr := out.Sync(); err == nil {
		err = cerr
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return h.copyFailure(err)
	}
	if sum != entry.Hash {
		return refuse(CodeHash, "the SHA-256 of the file is not the one in the signed sums")
	}
	// the package says the same as its name
	desc, err := h.c.Mgr.Describe(ctx, path)
	if err != nil || desc != cand {
		return refuse(CodeMetadata, "the package says another name, version, architecture or release than its file name")
	}
	rec := Record{Key: req.RequestKey, File: req.FileName, SHA256: a.SHA256, State: "running", From: a.From, To: a.To, Started: h.c.Now().UTC().Format(time.RFC3339)}
	if err := h.writeRecord(rec); err != nil {
		return refuse(CodeInternal, "the record of the request cannot be written")
	}
	h.audit(auditLine{Time: rec.Started, Op: "install-start", RequestKey: cleanLine(req.RequestKey), File: cleanLine(req.FileName), SHA256: a.SHA256, From: a.From, To: a.To, Code: "started"})
	// the one action that changes the system
	output, err := h.c.Mgr.Install(ctx, path)
	rec.Ended = h.c.Now().UTC().Format(time.RFC3339)
	if err != nil {
		rec.State, rec.Code = "failed", CodeInstall
		h.writeRecord(rec)
		r := refuse(CodeInstall, "the package manager failed")
		r.State, r.Output = rec.State, excerpt(output)
		return r
	}
	now, err := h.c.Mgr.Installed(ctx)
	if err != nil || now != cand {
		rec.State, rec.Code = "failed", CodePostcheck
		h.writeRecord(rec)
		r := refuse(CodePostcheck, "the package manager reported success, but the installed package is not the one that was installed")
		r.State = rec.State
		return r
	}
	rec.State, rec.Code, rec.To = "done", CodeOK, pkgText(now)
	h.writeRecord(rec)
	h.prune()
	resp.OK, resp.Code, resp.Message, resp.State, resp.Installed = true, CodeOK, "the package is installed", rec.State, pkgText(now)
	return resp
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

// ---- the record of a request ----

// Record is what is kept of an install request, in StateDir/requests/<key>.json. A request with the same key and the same file is the same request.
type Record struct {
	Key     string `json:"key"`
	File    string `json:"file"`
	SHA256  string `json:"sha256"`
	State   string `json:"state"` // running, done, failed, interrupted
	Code    string `json:"code,omitempty"`
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	Started string `json:"started"`
	Ended   string `json:"ended,omitempty"`
}

func (h *Helper) recordPath(key string) string {
	return filepath.Join(h.c.StateDir, "requests", key+".json")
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

// prune keeps the newest keepRecords records and never removes one that is not finished.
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
	for i := keepRecords; i < len(items); i++ {
		key := items[i].name[:len(items[i].name)-len(".json")]
		if rec, ok := h.readRecord(key); ok && (rec.State == "running" || rec.State == "interrupted") {
			continue
		}
		os.Remove(filepath.Join(dir, items[i].name))
	}
}

// ---- status and the keys ----

func (h *Helper) status(ctx context.Context, req *Request) *Response {
	if req.FileName != "" || len(req.Sums) != 0 || len(req.Note) != 0 || req.Key != "" || len(req.Endorsement) != 0 || req.Fingerprint != "" ||
		(req.RequestKey != "" && !requestKeyRE.MatchString(req.RequestKey)) {
		return refuse(CodeRequest, "status takes at most a request key")
	}
	resp := &Response{OK: true, Code: CodeOK, Message: "status", Helper: h.c.Version}
	inst, err := h.c.Mgr.Installed(ctx)
	switch {
	case err == nil:
		resp.Installed = pkgText(inst)
	case errors.Is(err, ErrNotInstalled):
	default:
		return refuse(CodeInternal, "the installed package could not be read")
	}
	keys, err := h.c.Keys.Load()
	if err != nil {
		return refuse(CodeKeys, "the set of release keys cannot be read")
	}
	resp.Keys = keys
	if req.RequestKey != "" {
		if rec, ok := h.readRecord(req.RequestKey); ok {
			resp.State = rec.State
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
	info, err := h.c.Keys.AddEndorsed(req.Key, req.Endorsement)
	a.File = ""
	if info.Fingerprint != "" {
		a.SHA256 = info.Fingerprint
	}
	switch {
	case err == nil:
		return &Response{OK: true, Code: CodeOK, Message: "the key is added", Keys: []KeyInfo{info}}
	case errors.Is(err, ErrKeyInvalid):
		return refuse(CodeKeyInvalid, "the key is not a release key")
	case errors.Is(err, ErrNoEndorsement), errors.Is(err, ErrEndorsementFor):
		return refuse(CodeKeyNoEndorse, "the key is not endorsed by a trusted key that is not retired; a key without an endorsement is added on the server by root")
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
	err = h.c.Keys.Retire(req.Fingerprint, "service")
	switch {
	case err == nil:
		return &Response{OK: true, Code: CodeOK, Message: "the key is retired"}
	case errors.Is(err, ErrKeyUnknown):
		return refuse(CodeKeyUnknown, "there is no such key")
	case errors.Is(err, ErrLastKey):
		return refuse(CodeLastKey, "this would leave no trusted key")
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
	File       string   `json:"file,omitempty"`
	SHA256     string   `json:"sha256,omitempty"`
	SignedBy   []string `json:"signed_by,omitempty"`
	From       string   `json:"from,omitempty"`
	To         string   `json:"to,omitempty"`
	Code       string   `json:"code"`
	Message    string   `json:"message,omitempty"`
	Millis     int64    `json:"millis,omitempty"`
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
	_, _ = h.c.Audit.Write(append(b, '\n'))
}
