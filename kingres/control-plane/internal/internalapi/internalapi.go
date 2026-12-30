// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package internalapi is the server-to-server API of kingresd (design
// control-plane-3.md, D2), specified in kingres/control-plane/internal-api.md.
//
// It authenticates by client certificate only: the peer must present a
// certificate signed by the cluster CA that is valid and not revoked, and
// every call is authorized by a fixed table (Policy) of which peers may make
// it. It never accepts a session or a setup token, never executes a path or
// program name from a request, and logs every statement-execution call with
// its length and hash, never its text.
package internalapi

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fwdproof"
)

// Version is the version of the internal protocol; it is bumped with every
// incompatible change and is independent of the public contract revision.
const Version = "1"

// HeaderVersion carries the caller's internal protocol version.
const HeaderVersion = "X-Kingres-Internal-Version"

// Prefix is the path prefix of the internal API.
const Prefix = "/internal/v1"

// Policy says who may make a call.
type Policy int

const (
	// AnyPeer: every server of the cluster.
	AnyPeer Policy = iota
	// LeaderOnly: only the server that is the manager leader.
	LeaderOnly
	// ToLeader: any peer may call, but only the manager leader answers; a
	// server that is not the leader refuses with not_leader.
	ToLeader
	// LeaderOrJoining: the leader, and also any peer of the cluster while this
	// server is not part of the cluster yet (its catalog does not exist, so it
	// cannot know the leader). Every such call needs a valid cluster
	// certificate and is refused once the server is clustered unless the
	// caller is the leader.
	LeaderOrJoining
	// LeaderOrHeldBack: the leader, and also, while this server's instance is held back (so that it cannot read its
	// catalog and does not know the leader), the server that the other members name as the leader. The old primary of a
	// failover is in that state when it is rebuilt: its instance is stopped and may not start before it is a standby, and
	// the leader has to be able to tell it so; the end of the freeze, the end of the hold and the state of a failover
	// are made to it in that state too. The call proves what it needs itself (the rebuild of an old
	// primary does, and the removal of a standby, which goes before that rebuild when an earlier release made one next to it: only a
	// directory that is proved to be a standby, and never the first instance, is deleted).
	LeaderOrHeldBack
	// LeaderOrRestoreExecutor: the leader, and also the server that this server's journal of a restore names as the executor of the restore. While a cluster restore has the
	// system database stopped nobody can read the catalog, so no server knows the leader, and the executor that was started again in the middle of the restore (it goes on from
	// its journal) is the only server that can make the calls of the restore.
	LeaderOrRestoreExecutor
	// LeaderOrClusterRestoreExecutor: as LeaderOrRestoreExecutor, for a restore of the cluster only. These are the calls that the restore makes to every server after
	// it has started the managers again, when the first instance of a server can still be a standby that the restore holds until it rebuilds the standbys: that server
	// cannot read its catalog and answers every other leader call "not yet".
	LeaderOrClusterRestoreExecutor
	// Bootstrap: no client certificate. The first contact of a join, before
	// the two sides share a CA: authenticated by the new server's setup token
	// or by administrator credentials, over TLS whose certificate the caller
	// pins or records (trust on first use).
	Bootstrap
)

// Calls is the authorization table. A path that is not in it does not exist.
var Calls = map[string]Policy{
	"GET /state":     AnyPeer,
	"GET /resources": LeaderOnly,
	"GET /logs":      LeaderOnly,
	"GET /metrics":   LeaderOnly,
	"POST /exec":     LeaderOnly,
	"GET /revoked":   AnyPeer,
	"GET /leader":    AnyPeer,
	"POST /forward":  ToLeader,
	// The streaming relay of the data transfer (contract 0.19.0): a frame and then raw bytes each way, with no size limit on the body.
	"POST /forward-stream": ToLeader,
	// Cluster-wide reads: a server asks the others for their part of the logs, alerts or
	// metrics (and an acknowledgement that belongs to one server); every server answers
	// after it has checked the identity the leader's assertion vouches for.
	"POST /gather": AnyPeer,
	// The leader signs an assertion for a gather call: the asking server proves its session
	// to the leader only (the proof reveals the ClientKey), the members that answer the
	// gather call accept the leader's assertion and never see a proof.
	"POST /gather-authorize": ToLeader,

	// Joining and adding a server (D4), removing it (D5), and the calls the
	// leader needs on another server. Nothing in them takes a path, a program
	// name or SQL text.
	"POST /bootstrap/prepare": Bootstrap,
	"POST /bootstrap/install": Bootstrap,
	"POST /bootstrap/join":    Bootstrap,
	"POST /add-server":        ToLeader,
	"GET /instance/status":    LeaderOrJoining,
	"POST /instance/create":   LeaderOrJoining,
	"POST /instance/start":    LeaderOnly,
	"POST /instance/stop":     LeaderOnly,
	"POST /instance/remove":   LeaderOnly,
	"POST /instance/trust":    LeaderOrJoining,
	"POST /pki/install":       LeaderOrJoining,
	"POST /peers":             LeaderOrJoining,
	// A server that started asks the others to look up its address again (K21-C3, only used on Kubernetes).
	"POST /peers/refresh":     AnyPeer,
	"POST /globals/apply":     LeaderOrJoining,
	"POST /node/finish":       LeaderOrJoining,
	"POST /node/reset":        LeaderOrJoining,
	"POST /apply":             LeaderOnly,
	"POST /preload/instances": LeaderOnly,
	// The read of one server for the adoption of a database (issue 59): the database, its extensions, the ledger, the roles; it changes nothing.
	"POST /database/inspect": LeaderOnly,
	// The storage report of the instances of a server for a clone or a snapshot (phase 23, design section 16.1).
	"POST /storage/report": LeaderOnly,
	// One operation of the quiet state of a database on one named instance (phase 23, design section 18); the kinds that change something need the fence header of a task run.
	"POST /clone/step": LeaderOnly,
	// The package state of this server (phase 16): build options, optional packages, keytab, PAM service file, LDAP TLS setting; the leader reads every server.
	"POST /host/facts": LeaderOnly,
	"POST /host/cdc":   LeaderOnly,
	// The longest authentication_timeout of the instances of a server, for a private database that is being shut (incoming transfer).
	"POST /door/logins": LeaderOnly,
	// The sealed store of the stored LDAP bind password (phase 16, design 4.3a A.3): the leader stages, promotes and deletes on every server; any server reads the
	// generations of another and fetches a slot from a holder (a server that joins or comes back brings itself up to date by generation). The body of a call that
	// carries a slot holds the password and is never logged.
	// state and fetch need a member (memberRequired), not only a certificate.
	"POST /secret/state": AnyPeer,
	"POST /secret/fetch": AnyPeer,
	// A server that does not lead asks the leader whether a caller is a member (the list of members is in the system database, which only the leader holds); the answer is
	// {"member": true|false}. The asker is itself judged as a member by the leader (ToLeader).
	"POST /member/check":   ToLeader,
	"POST /secret/install": LeaderOnly,
	"POST /secret/promote": LeaderOnly,
	"POST /secret/delete":  LeaderOnly,

	// The shared credential store of 0.4.0 (credential-store-040.md 7.2, ADR 0067): the manager leader PUSHES a secret to the servers of its audience; there is no
	// call that reads a secret from a server (R-H5). Every call is LeaderOnly: the server accepts it only from the server that its catalog names as the manager
	// leader, and every call that writes carries a fence (fenceRequired): the task run of the owner's step, or, for the reconcile loop of the leader, the term of the
	// scheduler under the number CredReconcileFenceTask; a call of a leader whose term or run was overtaken is refused (409 fenced). On top of that a receiver
	// compares the binding of a pushed slot with the record and refuses a push or a promotion when it cannot read the record, and only a generation above its own is
	// accepted. The body of a call that carries a slot holds the value and is never logged. V-S1 of the design is settled by this paragraph (design 17.3).
	"POST /secrets/put":     LeaderOnly,
	"POST /secrets/promote": LeaderOnly,
	"POST /secrets/discard": LeaderOnly,
	"POST /secrets/delete":  LeaderOnly,
	"POST /secrets/forget":  LeaderOnly,
	"POST /secrets/wipe":    LeaderOnly,
	"POST /secrets/report":  LeaderOnly,
	"POST /secrets/rekey":   LeaderOnly,

	// Warm-up (phase 20, internal-api.md, "Warm-up"): all from the leader, each acting on the callee's own instances only.
	"POST /warmup/inspect":          LeaderOnly,
	"POST /warmup/slice":            LeaderOnly,
	"POST /warmup/stop":             LeaderOnly,
	"POST /warmup/install":          LeaderOnly,
	"POST /memory/stage":            LeaderOnly,
	"POST /warmup/autoprewarm/stop": LeaderOnly,
	"POST /wal/check":               LeaderOnly,
	"POST /wal/prepare":             LeaderOnly,
	"POST /wal/move":                LeaderOnly,
	"POST /wal/state":               LeaderOnly,
	"POST /standby/move-sync":       LeaderOnly,
	"POST /host/report":             LeaderOnly,

	// Certificate renewal: a server asks the manager leader, which holds the CA, for a
	// new certificate for itself; the leader asks a server for a certificate
	// request when an administrator renews its certificates.
	"POST /pki/renew": ToLeader,
	"GET /pki/csr":    LeaderOnly,

	// Escrow of the CA key: the leader asks a server for its escrow public key, sends it its sealed copy and takes the copy away.
	"POST /pki/escrow/offer": LeaderOnly,
	"POST /pki/escrow/store": LeaderOnly,
	"POST /pki/escrow/drop":  LeaderOnly,

	// Leaving the cluster (D5, mirror of removing a server): the leaving server
	// asks the leader, which answers only for the caller named by the certificate.
	"POST /leave-cluster": ToLeader,
	"POST /leave-status":  ToLeader,

	// Recording the task of an instance start or stop of the calling server (the
	// system database is held by the leader).
	"POST /task/record":  ToLeader,
	"POST /task/settle":  ToLeader,
	"POST /task/reserve": ToLeader,

	// High availability, part 1 (internal-api.md, "Heartbeats", "Leases", "Standbys"). Heartbeats
	// and leases are between any two servers; the standby calls come from the leader.
	"POST /heartbeat":   AnyPeer,
	"POST /lease/grant": AnyPeer,
	// The leader gives the epochs of the shard groups to every server of a new set of the members (ADR 0091).
	"POST /lease/learn":     LeaderOrJoining,
	"GET /lease/state":      AnyPeer,
	"POST /standby/plan":    LeaderOrHeldBack,
	"POST /standby/create":  LeaderOrHeldBack,
	"POST /standby/remove":  LeaderOrHeldBack,
	"POST /standby/rebuild": LeaderOrHeldBack,
	"GET /standby/status":   LeaderOrHeldBack,

	// The read calls and the freeze of the failover (internal-api.md, "Failover groundwork").
	"GET /failover/position": AnyPeer,
	// What a held-back primary asks the owner of a newer epoch before it claims the group again (ADR 0091): a read.
	"GET /failover/unpromoted": AnyPeer,
	"GET /liveness":            AnyPeer,
	// The calls that a switchover or a failover makes to the old primary's server after the promotion (the check that its primary does not run, the
	// end of the hold, the end of the freeze) are "leader or held back": that server's instance is stopped and may not start before it is a
	// standby, so once the leader it last verified is forgotten it cannot read the catalog, and the end of the freeze, which the rebuild waits for,
	// must not wait for an instance that waits for the rebuild.
	"GET /failover/state": LeaderOrHeldBack,
	"GET /catalog/nodes":  AnyPeer,
	// The bootstrap of the map group runs while the manager leader is gone: any member may ask a candidate, and the candidate proves what it needs itself.
	"POST /failover/map/start":     AnyPeer,
	"POST /failover/map/continue":  AnyPeer,
	"POST /failover/map/abandon":   AnyPeer,
	"POST /failover/map/proof":     AnyPeer,
	"POST /failover/map/refused":   AnyPeer,
	"POST /failover/map/attempt":   AnyPeer,
	"GET /failover/map/checkpoint": AnyPeer,
	"GET /failover/map/bootstrap":  AnyPeer,
	"GET /failover/map/held":       AnyPeer,
	"GET /failover/map/status":     AnyPeer,
	"POST /failover/map/resume":    AnyPeer,
	"POST /failover/freeze":        LeaderOnly,
	"POST /failover/unfreeze":      LeaderOrHeldBack,
	"POST /failover/standbys-gone": LeaderOnly,

	// The calls of the failover task (internal-api.md, "Failover"): all from the leader, each acting on the
	// callee's own instances only.
	"POST /failover/lease":    LeaderOnly,
	"POST /failover/demote":   LeaderOnly,
	"POST /failover/promote":  LeaderOnly,
	"POST /failover/prepared": LeaderOnly,
	// The calls of the planned switchover (design 5.2): stop the writes of a group, mark the position, ask a standby for the proof, undo.
	"POST /failover/quiesce":   LeaderOnly,
	"POST /failover/unquiesce": LeaderOrHeldBack,
	"POST /failover/mark":      LeaderOnly,
	"POST /failover/verify":    LeaderOnly,
	"POST /failover/resume":    LeaderOnly,
	// The leader tells a primary that is held back for an epoch to look whether that promotion happened. Its server cannot read its catalog, so
	// the call is "leader or held back"; it only claims, after asking the owner of the epoch itself, and starts nothing.
	"POST /failover/retake": LeaderOrHeldBack,
	"POST /standby/repoint": LeaderOnly,

	// Configuration from the console (phase 13): the leader reads and sets the parameters of every
	// server; any server answers the clock probe.
	// The signing keys of the ledger (internal-api.md, "The ledger keys"): the leader gives a holder the key file, takes
	// it away, and asks which files a server has. The body of an install carries the file as the leader holds it.
	"POST /ledger/key/install": LeaderOnly,
	"POST /ledger/key/remove":  LeaderOnly,
	"POST /ledger/key/list":    LeaderOnly,

	// The credentials of anchor targets (internal-api.md, "The credentials of anchor targets"): the leader gives a holder the file, takes it away.
	"POST /ledger/anchor/credentials/install": LeaderOnly,
	"POST /ledger/anchor/credentials/remove":  LeaderOnly,
	"POST /ledger/anchor/credentials/list":    LeaderOnly,
	"POST /ledger/anchor/credentials/fetch":   LeaderOnly,

	// The record of what was published (internal-api.md, "The record of what was published"): the leader merges its state into a holder's, and a server that
	// is about to lead and has none asks the others for theirs.
	"POST /ledger/state/get":   LeaderOnly,
	"POST /ledger/state/merge": LeaderOnly,

	// The collector of the publication (internal-api.md, "The ledger read and publication calls"): the leader asks the server that runs the
	// primary of a shard group for the head, a digest or the blocks of a ledger; a follower asks the leader for one file of the publication.
	"POST /ledger/read":            LeaderOnly,
	"POST /ledger/publication/get": ToLeader,

	// The backup tasks (internal-api.md, "Backup and restore"): the leader asks the server that runs a primary to probe a repository, to back it up and to say how the
	// backup goes.
	"POST /backup/probe":              LeaderOnly,
	"POST /backup/instance/run":       LeaderOnly,
	"POST /backup/instance/status":    LeaderOnly,
	"POST /backup/control/run":        LeaderOnly,
	"POST /backup/instance/switchwal": LeaderOnly,
	// The switch-on and the switch-off of the feature: the leader asks every server to check what it needs, to stage the archive on its instances or to switch it off.
	"POST /backup/instance/enable-check": LeaderOnly,
	"POST /backup/instance/enable":       LeaderOnly,
	"POST /backup/instance/disable":      LeaderOnly,
	// The restore of an instance: the marker and the mirror of the journal, and the steps that act on the instances of a group. Both carry the fence header of the task run.
	"POST /backup/restore/fence":    LeaderOrRestoreExecutor,
	"POST /backup/restore/instance": LeaderOrRestoreExecutor,
	// The file of the archive of the cluster for a server that joins after the switch-on (internal-api.md).
	"POST /backup/state/put": LeaderOrJoining,
	// The keys of a repository: the leader gives each server the sealed file of the access keys and of the key of an encrypted repository, and asks which generation it holds.
	// The restore of a cluster: the sequences of a primary, and the exit of a kingresd (step 10). Both carry the fence header of the task run.
	"POST /backup/restore/sequences":      LeaderOrClusterRestoreExecutor,
	"POST /backup/restore/exit":           LeaderOrClusterRestoreExecutor,
	"POST /backup/credentials/put":        LeaderOnly,
	"POST /backup/credentials/generation": LeaderOnly,
	// What the archive monitor of a server found, to the leader, which alone can write the alerts and the readings of the system database.
	"POST /backup/report": ToLeader,
	// Atomic visibility (phase 8, not released; internal-api.md, "The atomic visibility call"): the leader runs one operation of a closed set on a node that this server runs
	// (the status, the metrics, the prepared transactions, the mode, the action, the kill switch, the readiness, the cluster state).
	"POST /atomicvis/call": LeaderOnly,

	"POST /config/state":   LeaderOnly,
	"POST /config/apply":   LeaderOnly,
	"POST /config/check":   LeaderOnly,
	"POST /config/restart": LeaderOnly,
	"GET /time":            AnyPeer,

	// The distribution and installation of a release on the servers (phase 19, internal-api.md, "The upgrade calls"): the leader sends a server the files of its set, has its
	// helper verify them, reads the helper's status, installs, and gives or retires a key. None takes a path or a program name: a file is named by the release version, the
	// PostgreSQL major and a plain file name that the store checks.
	"POST /upgrade/receive": LeaderOnly,
	"POST /upgrade/verify":  LeaderOnly,
	"GET /upgrade/status":   LeaderOnly,
	"POST /upgrade/install": LeaderOnly,
	"POST /upgrade/keys":    LeaderOnly,
	"POST /upgrade/clean":   LeaderOnly,
}

// handled lists the calls dispatched to Backend.Handle (the rest have their
// own code in ServeHTTP).
var handled = map[string]bool{
	"POST /task/record": true, "POST /task/settle": true, "POST /task/reserve": true,
	"POST /leave-cluster": true, "POST /leave-status": true,
	"POST /add-server": true, "GET /instance/status": true, "POST /instance/create": true, "POST /instance/start": true,
	"POST /instance/stop": true, "POST /instance/remove": true, "POST /instance/trust": true, "POST /pki/install": true,
	"POST /peers/refresh": true, "POST /peers": true, "POST /globals/apply": true, "POST /node/finish": true, "POST /node/reset": true, "POST /apply": true, "POST /door/logins": true, "POST /preload/instances": true, "POST /warmup/inspect": true, "POST /warmup/slice": true, "POST /warmup/stop": true, "POST /warmup/install": true, "POST /memory/stage": true, "POST /warmup/autoprewarm/stop": true, "POST /wal/check": true, "POST /wal/prepare": true, "POST /wal/move": true, "POST /wal/state": true, "POST /standby/move-sync": true, "POST /host/report": true, "POST /host/facts": true, "POST /host/cdc": true,
	"POST /database/inspect": true, "POST /member/check": true, "POST /secret/state": true, "POST /secret/fetch": true, "POST /secret/install": true, "POST /secret/promote": true, "POST /secret/delete": true,
	"POST /secrets/put": true, "POST /secrets/promote": true, "POST /secrets/discard": true, "POST /secrets/delete": true, "POST /secrets/forget": true, "POST /secrets/wipe": true, "POST /secrets/report": true, "POST /secrets/rekey": true,
	"POST /storage/report": true, "POST /clone/step": true,
	"POST /pki/renew": true, "GET /pki/csr": true,
	"POST /pki/escrow/offer": true, "POST /pki/escrow/store": true, "POST /pki/escrow/drop": true,
	"POST /heartbeat": true, "POST /lease/grant": true, "POST /lease/learn": true, "GET /lease/state": true, "POST /standby/plan": true,
	"POST /standby/create": true, "POST /standby/remove": true, "POST /standby/rebuild": true, "GET /standby/status": true,
	"GET /failover/position": true, "GET /failover/unpromoted": true, "GET /liveness": true, "GET /catalog/nodes": true, "POST /failover/map/start": true, "POST /failover/map/continue": true, "POST /failover/map/abandon": true, "POST /failover/map/proof": true, "POST /failover/map/refused": true, "POST /failover/map/attempt": true, "GET /failover/map/checkpoint": true, "GET /failover/map/bootstrap": true, "GET /failover/map/held": true, "GET /failover/map/status": true, "POST /failover/map/resume": true, "GET /failover/state": true, "POST /failover/freeze": true,
	"POST /failover/unfreeze": true, "POST /failover/standbys-gone": true,
	"POST /failover/lease": true, "POST /failover/demote": true, "POST /failover/promote": true, "POST /failover/prepared": true, "POST /standby/repoint": true,
	"POST /failover/quiesce": true, "POST /failover/unquiesce": true, "POST /failover/mark": true, "POST /failover/verify": true, "POST /failover/resume": true, "POST /failover/retake": true,
	"POST /ledger/key/install": true, "POST /ledger/key/remove": true, "POST /ledger/key/list": true,
	"POST /ledger/anchor/credentials/install": true, "POST /ledger/anchor/credentials/remove": true, "POST /ledger/anchor/credentials/list": true, "POST /ledger/anchor/credentials/fetch": true,
	"POST /ledger/state/get": true, "POST /ledger/state/merge": true,
	"POST /ledger/read": true, "POST /ledger/publication/get": true,
	"POST /config/state": true, "POST /config/apply": true, "POST /config/check": true, "POST /config/restart": true, "GET /time": true,
	"POST /backup/probe": true, "POST /backup/instance/run": true, "POST /backup/instance/status": true, "POST /backup/control/run": true, "POST /backup/instance/switchwal": true, "POST /backup/report": true, "POST /backup/instance/enable-check": true, "POST /backup/instance/enable": true, "POST /backup/instance/disable": true, "POST /backup/restore/fence": true, "POST /backup/restore/instance": true, "POST /backup/state/put": true, "POST /backup/credentials/put": true, "POST /backup/credentials/generation": true, "POST /backup/restore/sequences": true, "POST /backup/restore/exit": true,
	"POST /upgrade/verify": true, "GET /upgrade/status": true, "POST /upgrade/install": true, "POST /upgrade/keys": true, "POST /upgrade/clean": true,
	"POST /atomicvis/call": true,
}

// fenceRequired are the destructive calls of the failover: they are accepted from the leader only with the fence
// header of a task run (F3-13).
var fenceRequired = map[string]bool{"POST /failover/demote": true, "POST /failover/promote": true,
	// The forward calls of a planned switchover (F4-09): they end sessions, replace access rules, stop writes and prove a replay, so a leader that
	// is not a live run of the task cannot make them. The undo calls (unquiesce, resume) are not fenced: the repair of a switchover that a task left
	// behind has no run to show.
	"POST /failover/quiesce": true, "POST /failover/mark": true, "POST /failover/verify": true,
	// The marker and the steps of a restore stop, swap and promote an instance: only a live run of the restore task may make them.
	"POST /backup/restore/fence": true, "POST /backup/restore/instance": true, "POST /backup/restore/sequences": true, "POST /backup/restore/exit": true,
	// The freeze blocks every commit of a group that has a dead synchronous standby: a leader whose run was superseded must not set it (phase 5 review L5).
	// Every caller is a step of a task run; the lifting of a freeze is an undo call and stays unfenced.
	"POST /failover/freeze": true,
	// The WAL root (phase 20, design section 8): the preparation of the root and every phase of a move change files, so they come from a live run of the task only.
	"POST /wal/prepare": true, "POST /wal/move": true, "POST /standby/move-sync": true,
	// The sealed store of the stored LDAP bind password (phase 16, security review of increment 11, L1): stage, promote and delete are steps of a task run.
	"POST /secret/install": true, "POST /secret/promote": true, "POST /secret/delete": true,
	// The shared credential store (0.4.0): every call that writes carries the fence of a live task run, or of the term of the leader's reconcile loop; a call of a leader whose
	// term was overtaken is refused. The reads (report) are not fenced.
	"POST /secrets/put": true, "POST /secrets/promote": true, "POST /secrets/discard": true, "POST /secrets/delete": true, "POST /secrets/forget": true,
	"POST /secrets/wipe": true, "POST /secrets/rekey": true}

// memberRequired are the calls of policy AnyPeer that give out or reveal a secret: a valid certificate is not enough, the caller must also be a current member of
// the cluster (security review of increment 11, M2). A removed server whose revocation has not arrived, or a server in the middle of its join, holds a valid
// certificate and is not a member.
var memberRequired = map[string]bool{"POST /secret/state": true, "POST /secret/fetch": true}

// heldBackFenced are the calls of policy LeaderOrHeldBack that a held-back server accepts only with the fence header of a task run: the
// server cannot read its catalog term, so the live run (task and epoch) is what proves that the caller is not a superseded leader.
var heldBackFenced = map[string]bool{"GET /failover/state": true, "POST /failover/unquiesce": true, "POST /failover/unfreeze": true}

// CallError is an error with the status and code the internal API answers.
type CallError struct {
	Status  int
	Code    string
	Message string
	// SQLState is the five-character state that classifies the failure (a PostgreSQL SQLSTATE, or a KE code of the extension steps), when there is one. It is the carrier of
	// the state between servers; the Message is for people and does not repeat it. A server before 0.5.1 sent the state at the end of the Message as "(SQLSTATE xxxxx)" and
	// the receivers still read that form (see ops.SplitSQLState).
	SQLState string
}

func (e *CallError) Error() string { return e.Code + ": " + e.Message }

// PeerVerifier accepts or refuses a peer certificate and returns the server
// id in it (*pki.CA and *pki.Verifier implement it).
type PeerVerifier interface {
	VerifyPeer(cert *x509.Certificate, now time.Time) (string, error)
}

// State is the answer of GET /state.
type State struct {
	// ServerID is this server's id; NodeState its node state.
	ServerID        string `json:"serverId"`
	NodeState       string `json:"nodeState"`
	Version         string `json:"version"`
	InternalVersion string `json:"internalVersion"`
	UptimeSeconds   int64  `json:"uptimeSeconds"`
	// PostgreSQL and Extensions are the versions of the instance of this server and
	// of the KingresDB extensions its binaries offer (the manager leader compares
	// them between the servers); empty when they could not be read.
	PostgreSQL string            `json:"postgresql,omitempty"`
	Extensions map[string]string `json:"extensions,omitempty"`
}

// VersionInfo is what a server knows of the versions of its instance.
type VersionInfo struct {
	PostgreSQL string
	Extensions map[string]string
}

// ExecRequest is the body of POST /exec: one statement on a local database.
type ExecRequest struct {
	Database string `json:"database"`
	SQL      string `json:"sql"`
	// RowLimit bounds the rows returned (default 1000, at most 10000).
	RowLimit int `json:"rowLimit,omitempty"`
}

// ExecResult is the answer of POST /exec.
type ExecResult struct {
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
	Tag     string   `json:"commandTag"`
}

// ForwardIdentity is the authenticated identity of the user whose request is
// forwarded: the role that signed in and the cluster roles it had.
type ForwardIdentity struct {
	Username     string   `json:"username"`
	ClusterRoles []string `json:"clusterRoles"`
	// ProofKey is the key of the session that makes the Proof of the request. It
	// is only ever used by the sending side and is never serialized.
	ProofKey []byte `json:"-"`
}

// ForwardRequest is the body of POST /forward: one operation of the public
// contract, by operation id and path parameters (never a path), with its query
// string and body and the identity the forwarding server verified.
type ForwardRequest struct {
	OperationID   string            `json:"operationId"`
	PathParams    map[string]string `json:"pathParams,omitempty"`
	Query         string            `json:"query,omitempty"`
	ContentType   string            `json:"contentType,omitempty"`
	Body          []byte            `json:"body,omitempty"`
	Identity      ForwardIdentity   `json:"identity"`
	RequestID     string            `json:"requestId,omitempty"`
	SourceAddress string            `json:"sourceAddress,omitempty"`
	// Source is "panel" or "cli".
	Source string `json:"source,omitempty"`
	// Ordinal is, in a gather call, the ordinal of the server that answers (its
	// alert ids are made from it).
	Ordinal int `json:"ordinal,omitempty"`
	// Pin is the fingerprint the administrator pinned (addServer only).
	Pin string `json:"pin,omitempty"`
	// Prefer is the Prefer header of the request (updateClusterSettings: respond-async).
	Prefer string `json:"prefer,omitempty"`
	// Header holds the request headers a streaming call carries (POST /forward-stream only): Range, Upload-Offset, Content-Length, Content-Type.
	Header map[string]string `json:"header,omitempty"`
	// Proof shows that the sending server holds a session of Identity.Username
	// (package fwdproof). Forward and gather-authorize calls are refused without
	// it; a gather call never carries one (it would reveal the user's ClientKey
	// to a member) and is refused if it does.
	Proof *fwdproof.Proof `json:"proof,omitempty"`
	// Assertion is what a gather call carries instead: the leader's signed
	// statement that the sending server holds that session.
	Assertion *fwdproof.Assertion `json:"assertion,omitempty"`
}

// ProofMessage is what the Proof of a request is bound to; from and to are the
// sending and the receiving server.
func (r ForwardRequest) ProofMessage(kind fwdproof.Kind, from, to string) fwdproof.Message {
	return fwdproof.Message{
		Kind: kind, From: from, To: to, Username: r.Identity.Username, Roles: r.Identity.ClusterRoles,
		Operation: r.OperationID, PathParams: r.PathParams, Query: r.Query, ContentType: r.ContentType, Body: r.Body,
		RequestID: r.RequestID, Source: r.Source, SourceAddress: r.SourceAddress, Pin: r.Pin, Ordinal: r.Ordinal, Headers: r.Header,
	}
}

// ForwardResponse is the answer of the leader to a forwarded operation, to be
// relayed unchanged.
type ForwardResponse struct {
	Status int               `json:"status"`
	Header map[string]string `json:"header,omitempty"`
	Body   []byte            `json:"body,omitempty"`
}

// Backend is what the server provides to the internal API.
type Backend struct {
	// Self is the server id of this server.
	Self string
	// Forward runs a forwarded operation as the identity in the request; peer is
	// the verified server id of the caller. It is only called on the leader.
	Forward func(ctx context.Context, peer string, req ForwardRequest) (ForwardResponse, error)
	// ForwardStream runs a streaming operation as the identity in the request: body is the raw body that followed the frame, and the answer is
	// written to w (a writer whose first WriteHeader sends the frame of the answer). It is only called on the leader, after the proof was checked.
	ForwardStream func(ctx context.Context, peer string, req ForwardRequest, body io.Reader, w http.ResponseWriter) error
	// State reports this server.
	State func(ctx context.Context) State
	// Leader returns the server id of the manager leader, "" when unknown (then
	// no leader-only call is accepted).
	Leader func() string
	// Revoked returns the revoked serial numbers (hex).
	Revoked func() []string
	// CRLNumber is the number of the revocation list this server holds (0 when none): a leader that distributes learns from it the number its
	// next list must exceed. Nil answers 0.
	CRLNumber func() int64
	// Resources, Logs, Metrics return JSON-encodable values.
	Resources func(ctx context.Context) (any, error)
	Logs      func(ctx context.Context, query map[string]string) (any, error)
	Metrics   func(ctx context.Context) (any, error)
	// Exec runs a statement on a local instance through the local socket.
	Exec func(ctx context.Context, req ExecRequest) (ExecResult, error)
	// Gather answers one cluster-wide read for the server peer (nil: not
	// available). The answer is relayed as it is.
	Gather func(ctx context.Context, peer string, req ForwardRequest) (ForwardResponse, error)
	// UpgradeReceive stores one release file that the leader sends (POST /upgrade/receive): f is the frame, body the raw bytes that follow it, which are as many as f.Size
	// says and are not buffered. The answer is JSON. nil: this server cannot receive.
	UpgradeReceive func(ctx context.Context, peer string, f UpgradeFrame, body io.Reader) (any, error)
	// Handle runs one of the membership calls (the keys of Calls that are not
	// handled by the server itself) with the raw JSON body; peer is the
	// verified server id of the caller. It returns the answer or a *CallError.
	Handle func(ctx context.Context, key, peer string, body []byte) (any, error)
	// Bootstrap runs a Bootstrap call. r gives the headers (the setup token)
	// and the address of the caller.
	Bootstrap func(ctx context.Context, key string, r *http.Request, body []byte) (any, error)
	// VerifyIdentity checks the proof that comes with a forwarded or gathered
	// request against the verifier of the user it names (nil: not checked, for
	// tests of the table only). The server never acts for an identity it did
	// not verify.
	VerifyIdentity func(ctx context.Context, kind fwdproof.Kind, peer string, req ForwardRequest) error
	// Authorize makes the leader's assertion for a gather call whose proof was
	// verified (only called on the leader).
	Authorize func(ctx context.Context, peer string, req ForwardRequest) (fwdproof.Assertion, error)
	// VerifyAssertion checks the assertion of a gather call (nil: not checked, for
	// tests of the table only).
	VerifyAssertion func(ctx context.Context, peer string, req ForwardRequest) error
	// Member tells whether a server is a member of the cluster: active, or
	// being removed. A server whose certificate was issued but which has not
	// been admitted yet (pending) is not one, and may make only the calls of
	// its own join (nil: every peer is one, for tests of the table only). It is
	// checked for every call answered by the leader except POST /forward, whose
	// Forward function checks it itself.
	Member func(ctx context.Context, peer string) (bool, error)
	// Joining reports whether this server is not part of a cluster yet but
	// holds a certificate of one (a join is under way).
	Joining func() bool
	// Unavailable reports that this server cannot serve for a reason that ends by itself: its
	// instance is held back until its group lease is won, so it cannot read the catalog and does not
	// know the leader (nil: never). Such a server answers 503 service_unavailable with Retry-After,
	// not 403 not_leader, and task steps wait for it.
	Unavailable func() bool
	// CatalogLeader is the leader as this server's own catalog (or its memory of it) names it, without what other servers or the
	// leases say (nil: Leader). Whether this server is held back is judged by it: a held-back server stays one, with the rules for
	// it, whatever leader is known from elsewhere.
	CatalogLeader func() string
	// PeerLeader asks the other members of the cluster who the manager leader is, for a server that cannot read its own
	// catalog (nil: it cannot); "" when they do not agree or do not answer. Only the calls of policy LeaderOrHeldBack
	// use it, and only while the server is held back.
	PeerLeader func(ctx context.Context) string
	// RestoreExecutor is the server that the journal of a restore on this server names as its executor, "" without a restore (nil: no restore). Only the calls of policy
	// LeaderOrRestoreExecutor use it.
	RestoreExecutor func() string
	// ClusterRestoreExecutor is RestoreExecutor for a restore of the cluster only (LeaderOrClusterRestoreExecutor).
	ClusterRestoreExecutor func() string
	// Diagnose describes, for the log line of a not_leader refusal, what this server knows about the leader and about its instance
	// (the leader remembered, how old it is, whether the instance is down or waits for its lease); nil: nothing is added. It must be cheap.
	Diagnose func() string
	// Fault is the fault-injection hook of the tests (nil in production): a call from
	// a blocked peer is dropped without an answer.
	Fault *fault.Hook
	// Fence remembers the highest epoch seen per task and refuses calls of a superseded
	// run (nil: calls are not fenced).
	Fence *fence.Registry
}

// Server is the HTTP handler of the internal API.
type Server struct {
	verifier PeerVerifier
	be       Backend
	log      *slog.Logger
	now      func() time.Time
	// leaderRetry is the pause between asks for an unknown leader.
	leaderRetry time.Duration
}

// New builds the server. now may be nil.
func New(v PeerVerifier, be Backend, log *slog.Logger, now func() time.Time) *Server {
	if now == nil {
		now = time.Now
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Server{verifier: v, be: be, log: log, now: now, leaderRetry: 200 * time.Millisecond}
}

// TLSConfig returns the server TLS configuration of the internal listener: TLS
// 1.3, the server's own certificate, and a client certificate required (it is
// verified by the handler against the CA and the revocation list, so that the
// refusal names the reason).
func TLSConfig(cert tls.Certificate) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequestClientCert}
}

type problem struct {
	Error    string `json:"error"`
	Message  string `json:"message"`
	SQLState string `json:"sqlState,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, problem{Error: code, Message: msg})
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 1. Version and known call. The version check comes first for every
	// call, certificate or not, so that a refusal names both versions.
	rest := r.URL.Path
	key := ""
	if len(rest) >= len(Prefix) && rest[:len(Prefix)] == Prefix {
		key = r.Method + " " + rest[len(Prefix):]
	}
	policy, known := Calls[key]
	if !known {
		fail(w, http.StatusNotFound, "not_found", "No such call.")
		return
	}
	if v := r.Header.Get(HeaderVersion); v != Version {
		fail(w, http.StatusConflict, "version_mismatch",
			fmt.Sprintf("This server speaks internal API version %s, the caller %q.", Version, v))
		return
	}
	if policy == Bootstrap {
		s.bootstrap(w, r, key)
		return
	}
	// 2. Certificate.
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		fail(w, http.StatusUnauthorized, "no_certificate", "A client certificate signed by the cluster CA is required.")
		return
	}
	peer, err := s.verifier.VerifyPeer(r.TLS.PeerCertificates[0], s.now())
	if err != nil {
		s.log.Warn("internal call refused", "reason", "certificate", "error", err, "remote", r.RemoteAddr)
		fail(w, http.StatusUnauthorized, "certificate_refused", "The client certificate was not accepted.")
		return
	}
	if s.be.Fault.InboundBlocked(peer) {
		dropConnection(w)
		return
	}
	// 3. Authorization.
	if policy == ToLeader {
		if s.notReady(r.Context()) {
			failNotReady(w)
			return
		}
		if l := s.leader(r.Context()); l == "" || l != s.be.Self || ((key == "POST /forward" && s.be.Forward == nil) || (key == "POST /forward-stream" && s.be.ForwardStream == nil)) {
			fail(w, http.StatusConflict, "not_leader", "This server is not the manager leader.")
			return
		}
	}
	var executor func() string
	switch policy {
	case LeaderOrRestoreExecutor:
		executor = s.be.RestoreExecutor
	case LeaderOrClusterRestoreExecutor:
		executor = s.be.ClusterRestoreExecutor
	}
	executorCalls := executor != nil && peer != "" && executor() == peer
	// The fence of the run is not compared for the executor (it goes on from its journal under a new run), but a call that needs a run still has to name one.
	if executorCalls && r.Header.Get(fence.Header) == "" && fenceRequired[key] && s.be.Fence != nil && policy == LeaderOrClusterRestoreExecutor {
		fail(w, http.StatusBadRequest, "bad_request", "The call must carry the fence header of the task run it is made for.")
		return
	}
	if (policy == LeaderOnly || policy == LeaderOrJoining || policy == LeaderOrHeldBack || policy == LeaderOrRestoreExecutor || policy == LeaderOrClusterRestoreExecutor) && !executorCalls {
		joining := policy == LeaderOrJoining && s.be.Joining != nil && s.be.Joining()
		heldBack := policy == LeaderOrHeldBack && s.be.PeerLeader != nil && s.notReady(r.Context())
		// A joining server has no catalog and knows no leader: it is not asked (and not waited for).
		if !joining {
			if heldBack {
				// This server cannot read its catalog: the other members tell who the leader is. Without an answer it is
				// "not yet", as for every other leader call.
				if l := s.be.PeerLeader(r.Context()); l == "" || l != peer {
					failNotReady(w)
					return
				}
			} else if s.notReady(r.Context()) {
				failNotReady(w)
				return
			}
			if !heldBack {
				if l := s.leader(r.Context()); l == "" || l != peer {
					s.log.Warn("internal call refused", "reason", "not the leader", "call", key, "peer", peer, "known_leader", l, "view", s.diagnose())
					fail(w, http.StatusForbidden, "not_leader", "Only the manager leader may make this call.")
					return
				}
			}
			// A held-back server judges these calls by the run that makes them alone: without the header they are refused.
			if heldBack && r.Header.Get(fence.Header) == "" && heldBackFenced[key] {
				fail(w, http.StatusConflict, "fenced", "A held-back server accepts this call only with the fence header of a task run.")
				return
			}
			// F3-13: a call that stops or promotes an instance names the run it is made for; one without the header is
			// refused (a caller that holds the leader's certificate, or a defect, must not stop a primary without a run).
			if r.Header.Get(fence.Header) == "" && fenceRequired[key] && s.be.Fence != nil {
				fail(w, http.StatusBadRequest, "bad_request", "The call must carry the fence header of the task run it is made for.")
				return
			}
			// The caller is the leader: the task run it makes the call for is fenced.
			if hdr := r.Header.Get(fence.Header); hdr != "" && s.be.Fence != nil {
				tok, err := fence.Parse(hdr)
				if err != nil {
					fail(w, http.StatusBadRequest, "bad_request", "The fence header is malformed.")
					return
				}
				if err := s.be.Fence.Check(tok); err != nil {
					s.log.Warn("internal call refused", "reason", "fenced", "call", key, "peer", peer, "task", tok.Task, "epoch", tok.Epoch)
					fail(w, http.StatusConflict, "fenced", "The task run that made this call was superseded by a newer run.")
					return
				}
			}
		}
	}
	// A forwarded operation is gated by the backend's Forward (it must answer the stopped
	// instance of the leader in the documented way, see cmd/kingresd forwardGate).
	if (policy == ToLeader && key != "POST /forward" && key != "POST /forward-stream" || memberRequired[key]) && s.be.Member != nil {
		member, err := s.isMember(r.Context(), peer)
		switch {
		case err != nil:
			s.log.Error("internal call refused", "reason", "membership unknown", "call", key, "peer", peer, "error", err)
			fail(w, http.StatusServiceUnavailable, "unavailable", "Whether the caller is a member cannot be checked now.")
			return
		case !member:
			s.log.Warn("internal call refused", "reason", "not a member", "call", key, "peer", peer)
			fail(w, http.StatusForbidden, "not_member", "The calling server is not a member of the cluster.")
			return
		}
	}
	limit := int64(1 << 20)
	if policy == ToLeader || key == "POST /globals/apply" || key == "POST /apply" || key == "POST /pki/install" {
		limit = 16 << 20
	}
	if key != "POST /forward-stream" && key != "POST /upgrade/receive" {
		// The body of a streaming call is the frame and then the raw bytes of a chunk (up to 256 MiB) and has no limit here: its size is
		// the operation's to check, and the connection's idle deadline is moved by the reads (package relay).
		r.Body = http.MaxBytesReader(w, r.Body, limit)
	}
	ctx := r.Context()
	switch key {
	case "GET /state":
		writeJSON(w, http.StatusOK, s.be.State(ctx))
	case "GET /leader":
		// heldBack tells a caller that asks the members because it cannot read its own catalog to ignore this answer: this server cannot read
		// its catalog either, and what it names is only what it remembers.
		held := s.be.Unavailable != nil && s.be.Unavailable()
		writeJSON(w, http.StatusOK, map[string]any{"leader": s.be.Leader(), "heldBack": held})
	case "GET /revoked":
		out := map[string]any{"serials": s.be.Revoked()}
		if s.be.CRLNumber != nil {
			out["crlNumber"] = s.be.CRLNumber()
		}
		writeJSON(w, http.StatusOK, out)
	case "GET /resources":
		s.answer(w, func() (any, error) { return s.be.Resources(ctx) })
	case "GET /metrics":
		s.answer(w, func() (any, error) { return s.be.Metrics(ctx) })
	case "GET /logs":
		q := map[string]string{}
		for _, k := range []string{"level", "from", "to", "limit", "cursor"} {
			if v := r.URL.Query().Get(k); v != "" {
				q[k] = v
			}
		}
		s.answer(w, func() (any, error) { return s.be.Logs(ctx, q) })
	case "POST /exec":
		s.exec(w, r, peer)
	case "POST /forward":
		s.forward(w, r, peer)
	case "POST /forward-stream":
		s.forwardStream(w, r, peer)
	case "POST /upgrade/receive":
		s.upgradeReceive(w, r, peer)
	case "POST /gather":
		s.gather(w, r, peer)
	case "POST /gather-authorize":
		s.gatherAuthorize(w, r, peer)
	default:
		if handled[key] {
			s.handle(w, r, key, peer)
			return
		}
		// a call of the table that nothing answers must not end in an empty 200
		fail(w, http.StatusNotImplemented, "not_available", "This server cannot do that.")
	}
}

func (s *Server) answer(w http.ResponseWriter, f func() (any, error)) {
	v, err := f()
	if err != nil {
		s.log.Error("internal call failed", "error", err)
		fail(w, http.StatusInternalServerError, "failed", "The call failed.")
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) exec(w http.ResponseWriter, r *http.Request, peer string) {
	var req ExecRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.More() {
		if err == io.EOF {
			fail(w, http.StatusBadRequest, "bad_request", "The body is empty.")
			return
		}
		fail(w, http.StatusBadRequest, "bad_request", "The body is not a valid exec request.")
		return
	}
	if req.Database == "" || req.SQL == "" || len(req.SQL) > 1_000_000 || req.RowLimit < 0 || req.RowLimit > 10000 {
		fail(w, http.StatusBadRequest, "bad_request", "database and sql are required; sql is at most 1000000 bytes; rowLimit at most 10000.")
		return
	}
	sum := sha256.Sum256([]byte(req.SQL))
	// The statement text is not logged, only its length and a hash.
	s.log.Info("internal exec", "peer", peer, "database", req.Database, "sql_length", len(req.SQL), "sql_hash", hex.EncodeToString(sum[:8]))
	if s.be.Exec == nil {
		fail(w, http.StatusNotImplemented, "not_available", "This server cannot run statements.")
		return
	}
	res, err := s.be.Exec(r.Context(), req)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, "statement_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// readBody reads at most limit bytes of the request body.
func readBody(r *http.Request) ([]byte, error) {
	return io.ReadAll(r.Body)
}

// answerError writes the answer for an error of a membership call.
func (s *Server) answerError(w http.ResponseWriter, key string, err error) {
	var ce *CallError
	if errors.As(err, &ce) {
		writeJSON(w, ce.Status, problem{Error: ce.Code, Message: ce.Message, SQLState: ce.SQLState})
		return
	}
	s.log.Error("internal call failed", "call", key, "error", err)
	fail(w, http.StatusInternalServerError, "failed", "The call failed.")
}

// handle runs one membership call through the backend.
func (s *Server) handle(w http.ResponseWriter, r *http.Request, key, peer string) {
	body, err := readBody(r)
	if err != nil {
		fail(w, http.StatusBadRequest, "bad_request", "The body could not be read.")
		return
	}
	if r.Method == http.MethodGet && len(body) == 0 {
		body = []byte(r.URL.RawQuery) // a GET carries its parameters in the query; the handler reads them from here
	}
	// POST /clone/step: a kind that changes something (the door, the quiet, the end of sessions, the opening, the copy) is made only for a live task run; a read does not need one.
	if key == clonesnap.CallCloneStep && s.be.Fence != nil && r.Header.Get(fence.Header) == "" {
		var peek struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(body, &peek) != nil || !clonesnap.ReadOnlyStep(peek.Kind) {
			fail(w, http.StatusBadRequest, "bad_request", "A step that changes a database must carry the fence header of the task run it is made for.")
			return
		}
	}
	if s.be.Handle == nil {
		fail(w, http.StatusNotImplemented, "not_available", "This server cannot do that.")
		return
	}
	res, err := s.be.Handle(r.Context(), key, peer, body)
	if err != nil {
		s.answerError(w, key, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// bootstrap answers the calls without a client certificate. The backend
// authenticates them (setup token or administrator credentials) and rate
// limits failures per remote address; the body is size-limited here.
func (s *Server) bootstrap(w http.ResponseWriter, r *http.Request, key string) {
	if s.be.Bootstrap == nil {
		fail(w, http.StatusNotImplemented, "not_available", "This server cannot do that.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	body, err := readBody(r)
	if err != nil {
		fail(w, http.StatusBadRequest, "bad_request", "The body could not be read.")
		return
	}
	res, err := s.be.Bootstrap(r.Context(), key, r, body)
	if err != nil {
		s.answerError(w, key, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// TLSConfigFunc is TLSConfig with the certificate chosen at every handshake:
// the server's cluster certificate once it has one, before that a bootstrap
// certificate (see package pki).
func TLSConfigFunc(get func(*tls.ClientHelloInfo) (*tls.Certificate, error)) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, GetCertificate: get, ClientAuth: tls.RequestClientCert}
}

// dropConnection closes the connection without an answer, as a network that
// loses the packets would look to the caller (the fault hook of the tests).
func dropConnection(w http.ResponseWriter) {
	if c, _, err := http.NewResponseController(w).Hijack(); err == nil {
		_ = c.Close()
		return
	}
	panic(http.ErrAbortHandler)
}

// leader returns the manager leader this server knows. "" means the catalog could not
// be read or names none, which on a loaded machine or right after a server joined is
// momentary: the answer is asked again a few times (about 0.6 s in all) before a call is
// refused with not_leader. A leader that is known is never second-guessed here.
func (s *Server) leader(ctx context.Context) string {
	l := s.be.Leader()
	for i := 0; l == "" && i < 3; i++ {
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(s.leaderRetry):
		}
		l = s.be.Leader()
	}
	return l
}

// notReady tells whether the server cannot know the leader because it is held back (see
// Backend.Unavailable): only then is an unknown leader "not yet" instead of "not you".
func (s *Server) notReady(ctx context.Context) bool {
	known := s.be.Leader
	if s.be.CatalogLeader != nil {
		known = s.be.CatalogLeader
	}
	if s.be.Unavailable == nil || known() != "" {
		return false
	}
	return s.be.Unavailable()
}

// diagnose is the Backend.Diagnose text, "" without one.
func (s *Server) diagnose() string {
	if s.be.Diagnose == nil {
		return ""
	}
	return s.be.Diagnose()
}

func failNotReady(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "2")
	fail(w, http.StatusServiceUnavailable, "service_unavailable", "This server cannot serve yet: its instance waits for its group lease.")
}

// memberWait bounds how long a call waits for the catalog when it cannot say
// whether the caller is a member: the leader's own instance may be restarting for a
// moment (fenced and started again by the lease manager), which a caller should not
// see as a refusal. After the bound the call is refused (fail closed).
const memberWait = 5 * time.Second

// isMember asks Backend.Member again, with short pauses, while it fails.
func (s *Server) isMember(ctx context.Context, peer string) (bool, error) {
	deadline := time.Now().Add(memberWait)
	for {
		ok, err := s.be.Member(ctx, peer)
		if err == nil || time.Now().Add(s.leaderRetry).After(deadline) {
			return ok, err
		}
		select {
		case <-ctx.Done():
			return ok, err
		case <-time.After(s.leaderRetry):
		}
	}
}

// Handled reports whether a call is dispatched to Backend.Handle (the tests of other packages check their calls with it).
func Handled(key string) bool { return handled[key] }
