<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Phase 8, part 2: a multi-node ledger with consensus (design)

Status: Proposed design, 2026-11-28, revised the same day after an independent review (section 17). Layer 1 (witnesses) is built, see section 19; layer 2 (the notary) is not. Where this document says "exists" it
describes `kingres-18` at d1344c1aa9 and names the file.

Builds on [ledger-phase7.md](ledger-phase7.md) (chains per shard group, the aggregate digest,
publication, anchoring, the verifier), [ledger-mvp.md](ledger-mvp.md), [ledger-0.2.md](ledger-0.2.md),
[ADR 0013](../adr/0013-ledger-tables-and-anchoring-first.md), [ADR 0021](../adr/0021-failover-in-kingresd.md),
[ADR 0028](../adr/0028-ledger-tables-are-carried-as-data-and-restart-their-chain.md) and
[phase8-atomic-visibility.md](phase8-atomic-visibility.md). The decisions are ADRs 0033
and 0034. **This part ships in the same release as atomic visibility (owner, 2026-11-28), both layers
including the BFT notary, run by the project's own test witnesses and test validators.** Statement kinds as in architecture.md: **[Fact]**, **[Recommendation]**,
**[Needs verification]**; a source marked "background" was not re-fetched on 2026-11-28.

## 1. What exists, and what "multi-node ledger with consensus" can mean

### 1.1 Facts

1. **[Fact]** Each shard group has its own chain per database (`kingres.ledger_blocks`,
   `chain_id`), built by the extension's block workers; physical standbys share the chain of
   their primary; a failover keeps the chain (ledger-phase7.md, 5.5). Order inside a block is by
   transaction id, not commit order (`contrib/kingres_ledger/README.md`).
2. **[Fact]** A ledger table cannot be distributed or a reference table (`KS016`), cannot be
   partitioned; it lives on one group. A distributed schema that holds one is pinned
   ([../guide/limitations.md](../guide/limitations.md), "The ledger").
3. **[Fact]** The manager leader (one per cluster, the server of the map group primary, ADR 0018)
   runs the aggregation round: it reads each group's head through `ledger/read`
   (`kingres/control-plane/internal/ledgerround`), builds the aggregate log (tag `0x23`,
   ledger-phase7.md 5.2), signs the checkpoints with a key held in `kingresd`'s files, publishes
   tiles (`internal/ledgerpub`), and anchors the aggregate checkpoint to WORM, RFC 3161 and
   OpenTimestamps targets (`internal/ledgeranchor`).
4. **[Fact]** The verifier (`kingres/verifier`, `kingres-verify`) checks a bundle against a trust
   file, offline, with the standard library only; `monitor` keeps the last checkpoint it saw and
   reports a rollback.
5. **[Fact]** Phase 7 states what it does not give: no split-view defence beyond monitors, mirrors
   and anchors; no consistent cut across groups; no protection against an operator who controls the
   cluster, every anchor target, every mirror and the auditor's trust file (ledger-phase7.md 2.2,
   5.6).
6. **[Fact]** Control-plane dependencies are the standard library plus pgx and `x/*`
   (`kingres/control-plane/DEPENDENCIES.md`, policy: MIT, BSD and Apache-2.0 accepted); a consensus
   library would be the first large dependency.

### 1.2 Three meanings, three threats

architecture.md separates three things people mean by "a multi-node ledger":

| Meaning | Threat it answers | Parties |
|---|---|---|
| **M1. Agreement on one history of checkpoints** (no split view, no silent rollback) | One operator (or a compromised leader with the signing key) shows different histories to different verifiers, or restores an old state and signs it | One cluster, many observers |
| **M2. A shared notary among organisations**: several clusters of different organisations agree on every member's checkpoint history | Any one organisation rewriting its own history after the others relied on it | Several organisations, none trusts another's operator |
| **M3. A replicated ledger database**: nodes of several organisations execute the same transactions in the same order and keep the same ledger tables (IBM's blockchain relational database, Kwil) | Mutually distrusting parties writing to shared rows | Several organisations, shared data |

architecture.md's own statement of when consensus is needed ("only when several mutually
distrusting parties write shared data without a trusted operator", Wuest and Gervais) is about M3.
M1 and M2 do not need consensus on SQL execution. The owner's decision of 2026-11-28 is to build
"a multi-node ledger with consensus"; this design builds M1 with a quorum of witnesses and M2 with
consensus on checkpoints, and does **not** build M3 now (section 4).

## 2. Goals and non-goals

Goals:

1. A verifier can require that **k of n independent parties** have seen and agreed on a
   checkpoint, so that no single operator, including the cluster's own administrators, can
   present a history different from the one the others have seen.
2. Several organisations can run clusters (or single servers) that **agree on each member's
   checkpoint history** by Byzantine-fault-tolerant consensus, with membership and keys managed
   by the members.
3. No change to the chain format (phase 7, principle 1), no slowdown of the commit path
   (principle 2): consensus is over **closed checkpoints**, never in a transaction's commit.
4. Offline-first verification stays: a bundle verifies with the trust file alone.
5. One extension source for PG18 and PG19 (ADR 0023): this part adds no extension code; it is `kingresd`, the verifier and two new binaries.

Non-goals:

1. **Replicated SQL execution** (M3, order-then-execute). Section 4 gives the reasons and the
   conditions under which it would be reopened.
2. **Preventing** a change. The ledger still detects.
3. **Consensus inside a cluster for availability.** The chain is already replicated by physical
   replication and failover (ADR 0021); a second replication layer for the same data adds nothing
   (option R, section 3).
4. Public blockchains as a consensus engine (anchoring to them stays as in phase 7).
5. Confidentiality between members. A notary stores hashes, never rows.

## 3. The options

### 3.1 Raft (etcd/raft, hashicorp/raft)

Raft is a crash-fault-tolerant protocol: `2f+1` nodes tolerate `f` crashes, and it assumes nodes
that are not malicious ([Ongaro and Ousterhout, "In Search of an Understandable Consensus
Algorithm", 2014](https://raft.github.io/raft.pdf), background). Libraries: etcd's `etcd-io/raft`
(Go, Apache-2.0) and `hashicorp/raft` (Go, MPL-2.0) (background; licences to be checked).
**What it answers beyond phase 7:** availability of a single sequencer. **What it does not
answer:** a malicious node or operator, which is the threat. All members of one Raft group are
in the same trust domain; one operator controlling a majority controls the log. Inside one
cluster KingresDB already has leader election with leases and fencing in `kingresd` (ADR 0021).
Raft would be a second, independent mechanism for the same job. **Rejected** as the ledger
consensus. It remains the right tool if the project later needs a replicated sequencer inside one
trust domain (for a single global chain, an alternative named in architecture.md, "Interaction with
sharding"), which is not planned.

### 3.2 CometBFT (BFT, Tendermint family)

CometBFT is a Byzantine-fault-tolerant state machine replication engine: `3f+1` validators tolerate
`f` Byzantine ones; the application connects through ABCI (ABCI++ and 2.0 since v0.38)
([CometBFT repository](https://github.com/cometbft/cometbft); Apache-2.0; the application
requirements are quoted in architecture.md: the post-block state must be a function of the previous
state and the block, and if validators holding more than one third of the voting power disagree on
the app hash, consensus halts). **Threat model:** up to one third of the voting power may be
malicious or faulty and safety and liveness hold; above one third liveness can be lost; above two
thirds the history can be rewritten. Live PostgreSQL-adjacent users: Kwil (application chains next
to PostgreSQL) and Chromia (architecture.md, "Phase 3"). **Cost:** a large dependency tree (Go),
validator key management, upgrade coordination, and the cost of running a separate process.
**Chosen** for M2, with the application restricted to a deterministic state machine that does
not execute SQL (section 5).

### 3.3 A signed quorum of witnesses over the existing chains

The transparency-log ecosystem (the same tile format phase 7 uses) has a protocol for exactly this:
independent **witnesses** that keep the latest checkpoint of each log they follow, accept a new
checkpoint only with a valid consistency proof from the one they hold, and then cosign it. A
verifier requires cosignatures from k of n witnesses; this defends against split views (C2SP
`tlog-cosignature`: "a signature added to a checkpoint ... confirms it checked that the log's new
state is consistent with what it had seen before. Clients can require a quorum of these";
[spec](https://www.github.com/C2SP/C2SP/blob/main/tlog-cosignature.md); the witness HTTP API is
C2SP `tlog-witness`, and `transparency-dev/witness` implements it,
[pkg.go.dev](https://pkg.go.dev/github.com/transparency-dev/witness)). **Threat model:** the log
operator (and the cluster) may be wholly malicious. Each witness acts alone, so there is no
consensus protocol, no leader and no membership agreement, and **therefore quorums must intersect**:
with `n` witnesses and a threshold `k`, an operator can show fork A to one set of `k` witnesses and
fork B to another set of `k`; the two sets share at least `2k - n` witnesses, and an honest one of
them refuses the second fork. A split view therefore needs at least `2k - n` colluding witnesses.
The policy rule is **`2k - n > f`**, where `f >= 1` is the number of colluding witnesses the auditor
assumes; `k <= n/2` is **rejected** by the verifier (two disjoint quorums exist), and `k >= floor(2n/3) + 1`
is recommended. "Fewer than k collude" is not the condition. For liveness `k` witnesses must be
reachable. **Freshness is separate:** a validly cosigned old checkpoint stays valid for ever, so a
verifier that is shown only an old bundle cannot tell. A cosignature carries a timestamp
(C2SP `tlog-cosignature`); the trust file has `max_cosignature_age` and the verifier fails a
checkpoint whose newest cosignature is older (`--max-age` overrides), and `kingres-witness` answers
anyone's request for the latest checkpoint it holds so that an auditor or a monitor can compare
witnesses (a gossip by pull). An offline verification then proves "agreed by `k` witnesses as of the
cosignature time", and no more. **Chosen** for M1, as the first and cheapest increment, because it adds the
property phase 7 lacks (a third party that will notice, and prove, a split view or a rollback)
with the formats phase 7 already publishes.

### 3.4 Replicated SQL (M3): order-then-execute with BFT ordering

IBM Research's blockchain relational database modified PostgreSQL (about 4 000 lines of C) with
order-then-execute and execute-order-in-parallel, snapshot isolation by block height and a
block store; reported 1 800 to 2 700 TPS against about 800 TPS serial, and a BFT orderer that drops
from about 3 000 to 650 TPS as orderers grow ([arXiv 1903.01919](https://ar5iv.labs.arxiv.org/html/1903.01919),
quoted in architecture.md). Its determinism restrictions (no time, random or sequence functions,
an `ORDER BY` primary key on `LIMIT`, no `xmin` or `SELECT *`) and the sources of nondeterminism
architecture.md lists (collation, floating point, parallel query, VACUUM-dependent visibility,
extension versions) would apply to every statement of a replicated ledger table. It also conflicts
with the present design: a ledger table is local to one group and cannot be distributed (limitations.md);
the replicated rows would exist in several clusters, so ledger tables of several organisations
would have to be identical in every cluster, which no part of KingresDB supports; bucket moves and
the row router would need a deterministic mode. **Not built.** See section 4.

### 3.5 Summary

| Option | Threat model | Trust assumption | Adds beyond phase 7 | Cost | Decision |
|---|---|---|---|---|---|
| Phase 7 aggregate + anchors + monitors (exists) | Rewrite is detected if an anchor or monitor copy exists elsewhere | Auditor keeps trust file and a monitor | n/a | exists | keep |
| Witness quorum (C2SP cosignatures) | Malicious operator; split view; rollback | Quorums intersect (`2k - n > f`) and fewer than `2k - n` witnesses collude; freshness is checked separately | k-of-n proof that others saw the same history, checked offline | Small to medium | **build first (M1)** |
| Raft | Crash faults only | Same trust domain | Availability of a sequencer (already have failover) | Medium | reject |
| CometBFT notary of checkpoints | Up to f of 3f+1 Byzantine members | Fewer than a third of voting power malicious | Agreement among organisations on each other's histories; one global order of checkpoints; members cannot equivocate | Large | **build second (M2)** |
| Replicated SQL (M3) | Mutually distrusting writers of shared rows | Same as BFT | Shared data | Very large; determinism contract | not built; open question 1 |

## 4. Why not M3 now

1. The cost is the one architecture.md and ADR 0013 already gave (determinism contract, no
   maintained public implementation, throughput drops with orderers). Nothing in the owner's
   decision names a consortium of writers.
2. M3 is a different product: a deterministic SQL subset, all nodes on identical binaries and
   settings and a pinned collation. The notary of M2 gives such a consortium its first
   deliverable (agreement on who published which checkpoint) without a deterministic SQL contract.
3. M3 can be added on top of M2: the notary's membership, keys and ABCI application are the base
   on which an execution layer would be built. The design below keeps the application's state
   machine open for that (section 5.2, "application version").

**Reopen M3 when:** the owner names a consortium use case, with the parties, the shared tables and the
SQL they need. Then a new design and ADR decide the deterministic subset.

## 5. The design

### 5.1 Layer 1: witnesses (M1)

**Roles.**

- The cluster's leader (exists, `ledgerround`/`ledgerpub`) publishes the checkpoints of the chain
  logs and of the aggregate log, signed with the server key (phase 7, 3).
- A **witness** is a service that follows the aggregate log (and optionally every chain log) of
  one or more clusters. It is a small program, `kingres-witness` (Go, standard library plus the
  Ed25519 of the standard library), packaged separately and runnable by anyone: an independent
  organisation, the auditor, or another KingresDB cluster. It implements the `tlog-witness` API
  (add-checkpoint with the old size and a consistency proof) and signs with the `cosignature/v1`
  format of C2SP `tlog-cosignature`. **[Needs verification]** the exact current text of
  `tlog-witness` and `tlog-cosignature` (the search of 2026-11-28 found the cosignature page and the
  Go witness's description of the API, not the `tlog-witness` page itself) and whether the
  cosignature timestamp field matches how phase 7's notes are laid out.

**Protocol.**

1. After an aggregation round signs a new aggregate checkpoint, the publisher sends it to each
   configured witness with the consistency proof from the size that witness last cosigned (the
   witness tells the publisher its size: the API replies with its current size when asked).
2. The witness checks the origin line and the server signature against the public key pinned in its
   own configuration, checks the consistency proof against its stored `(size, root)`, stores the
   new pair and returns a cosignature. A checkpoint that is not an extension of the stored one is
   refused with the stored size, and the witness records the refusal: the operator or the cluster
   attempted a rollback or a fork. This is the detection.
3. The publisher stores the cosignatures with the checkpoint (new files in the publication layout,
   section 4.6 of phase 7; the format is the note format with extra signature lines, which the
   verifier already parses) and `kingresd` shows them on the Ledger page.
4. The verifier's trust file gains a **witness policy**: the witnesses' names and public keys and a
   threshold `k`. `kingres-verify` accepts a checkpoint as "witnessed" when it carries valid
   cosignatures from at least `k` of the listed witnesses. The anchors of phase 7 are unchanged and
   independent.

**Failure handling.** A witness that is unreachable delays only that cosignature (the publisher
retries with backoff; the checkpoint is published without it and shown "k-1 of n"). A witness that
refuses a checkpoint raises an alert `ledgerWitnessRefused` (critical): the operator's own
cluster is shown a state it cannot extend, which is exactly the signal of a restored old backup
(phase 7, 9.4 describes the operator procedure after a restore; the witness now makes it
visible to third parties until the new epoch is accepted: a new epoch is a new log origin, so
witnesses and verifiers start it as a new log and record the old one as closed by an event).
A restored system database that forks the aggregate log (limitations.md, "The ledger") is thus
detected, where today only anchors and monitors would notice.

**Epochs (H7).** "A new epoch is a new log origin" would be a hole: an operator could rewrite
everything and publish under a fresh origin. The rule is: a new epoch is accepted by a witness for a
known cluster key **only** together with a **closing statement of the old log**, a note signed by the
cluster key that names the old origin and the `(size, root)` that the witness itself holds (the
largest it cosigned), and the new log's first checkpoint embeds that `(size, root)` and a count of
epochs. The tail between the restored state and the witnessed size is declared lost in the statement
(the statement is how the loss becomes visible). A witness refuses a new origin without it, rate-limits
epoch changes, and publishes each as an event. **One successor per closed log (N8):** the witness
records "closed, successor = X" for the old origin and refuses any other successor, and the first
checkpoint of the new log must name the closing statement; otherwise an operator could close O1 and
open O2 at witnesses {1,2} and O2' at {3,4}, a split view across epochs that the `2k - n` rule does
not cover (each epoch is a different log); the console and `kingres-verify` show "epoch changed
N times, last on ...". The old epoch stays verifiable against its cosigned head, so proofs under the old
epoch cannot be replaced by anything the new epoch says. This **makes an epoch change visible and
countable; it does not prevent one**: an operator can still start a new epoch and lose history, and
the auditor sees it.

**Age and archived bundles (N9).** `max_cosignature_age` applies to verification of the **current
state** (the question "is this the latest agreed state"). An archived bundle is verified **"as of
the time of the bundle"**: `kingres-verify --as-of <time>` (or the bundle's own recorded time, when
it carries one that a witness cosigned) checks the age against that time, and the output says
"verified as of ...; not checked for freshness". Offline-first does not turn into a time bomb: a bundle
kept for a year still verifies as an archive.

**Policy and downgrade (H7).** When the trust file lists a witness policy, a checkpoint with
fewer than `k` valid cosignatures, with none (stripped), or older than `max_cosignature_age`, is a
**failure** of `kingres-verify`, exactly as a bad signature is: the policy is the auditor's own file. Only
when the trust file has **no** witness policy does the verifier warn that witnesses are not checked.
The flag `--require-witnesses` is not needed for this; it remains as a way to fail a trust file that has
no policy.

**What it adds, precisely.** If an attacker with the cluster and its signing key rewrites history
and publishes it, a verifier that requires k cosignatures rejects the rewritten checkpoints unless
the attacker also controls k witnesses, and at least one honest witness holds proof of the fork.
It does not prove the data is right, does not prevent an attacker from signing and publishing a
different history to a verifier who has no witness policy, and does not defend against the
witnesses themselves colluding with the operator.

**Operational shape.** Witnesses run outside the cluster, in other administrative domains; the
console's Ledger page has a "Witnesses" tab (name, public key, last cosigned size, lag, last error)
and the trust file download includes the witness policy. A cluster can also run a witness for
another cluster (two clusters of two organisations witness each other).

### 5.2 Layer 2: the notary (M2) with CometBFT

**Idea.** A network of validators, each run by a member organisation, agrees on a single ordered
log of **checkpoint submissions** from the members' clusters. The state machine verifies and
records; it executes no SQL and no member data.

**Components.**

- `kingres-notary`: a Go binary (package `kingres-notary`, separate from `kingresd`) that embeds the
  CometBFT node and the ABCI application. Reason for a separate binary: the dependency tree and
  the upgrade cadence of CometBFT must not enter `kingresd`, whose dependency policy is the standard
  library first (DEPENDENCIES.md); an exception would need its own ADR.
  **[Needs verification]** whether to embed CometBFT as a library or run it as a child process with
  ABCI over a socket; the second keeps the licence and the dependency out of the application's
  address space and is the default recommendation, and the first is simpler to package.
- A **submitter** in `kingresd` (the manager leader, as the anchoring agent is): after each
  signed aggregate checkpoint it sends a submission to its member's notary node.
- The verifier gains a notary verification: a **notary proof** is the inclusion of the submission in
  a notary block plus the block's commit signatures from validators holding more than two thirds of
  the voting power under the validator set pinned in the trust file (the light client check of
  CometBFT/Tendermint, **[Needs verification]** whether to implement it from the specification in
  the verifier with the standard library only, as the verifier's policy requires, or to define
  the proof format simpler: the application hash chain plus a list of validator signatures over it).

**The application (deterministic state machine).**

State: the validator set and the member registry (member id, public key of the member's cluster
signing key, the origin prefix of its logs); for each member and log: `(size, root, last_height)`.
Transaction kinds:

1. `submit(member, log_origin, checkpoint_note, consistency_proof)`: valid only if the note's
   signature verifies under the member's registered key, `size` is greater than the stored size
   (or equal with the same root: idempotent), and the consistency proof from the stored `(size, root)`
   verifies (the same RFC 9162 verification the verifier and `kingres_ledger` already have). On success the
   stored pair is replaced. On failure the transaction is rejected in `CheckTx` and `FinalizeBlock`
   with no state change. **Evidence of equivocation is a separate, successful transaction**
   `report_equivocation(note1, note2)` (two notes signed by the member's key for the same size and
   different roots): when it verifies, the member is marked equivocating in the state and both notes
   are stored. Any member can send it, including after a rejected `submit` (a rejected transaction
   leaves no record by itself).
2. `register`, `rotate_key`, `retire`: membership and key changes of members, authorised by the
   members' own keys and by a vote rule (a member change needs signatures from a majority of
   members, a validator-set change needs the CometBFT validator update rules; **[Needs verification]**
   exact rule; the default recommendation is "a change is accepted when signed by more than two
   thirds of the registered members' keys").
3. `set_params`: protocol version.

The app hash is the Merkle root of the state (members and their latest checkpoints); a block
contains submissions only. No clock reads (block time of CometBFT is the BFT time, used only for
display), no randomness, no map iteration order (the state is a sorted structure): the
determinism requirement of CometBFT's ABCI application rules is met by construction because the
transition function is a pure verification of hashes and signatures. **Application version**: the
state carries a version so that M3 or a new transaction kind can be added by a coordinated upgrade
(ABCI's handshake and CometBFT's `app_version`; **[Needs verification]**).

**Who runs validators.** The members. A member that is a single KingresDB cluster runs one validator
(`kingres-notary`) on a server of that cluster, which `kingresd` can start, stop and monitor as
it does `postgres` (the CLI and console show its state). A cluster of one organisation alone does
not need a notary and uses only layer 1.

**Guarantees.** With `n >= 4` validators and fewer than a third of the voting power malicious or
faulty: every member's published checkpoint history is a single history that every correct
validator agrees on; a member cannot present two histories (equivocation is recorded with both
signed notes as evidence); a restored old state cannot be submitted; the order of the
members' checkpoints relative to one another is the notary's block order (not real time).
With a third or more faulty the notary can halt (no new checkpoints are recorded; clusters keep
working, the ledger keeps building, the aggregate waits and the alert `ledgerNotaryStalled` shows); with more than two
thirds malicious, history can be rewritten. A cluster in a notary with `n = 1` or `2` has
no fault tolerance and the console says so.

**What the notary does not do:** order or validate the members' SQL transactions; hide data (it holds
roots, sizes and public keys); make a member's ledger correct; decide membership by itself.

### 5.3 The consistent cut: dropped

The first draft let the aggregate round read all heads at one timestamp of a global snapshot. That needs
a global order of commits, which the planned atomic visibility does not give (the owner declined the
core patches it would need, [ADR 0032](../adr/0032-phase-8-makes-no-core-patch.md)). **The aggregate
keeps the statement of phase 7 (5.6): the heads are read one group after another.** The leaf format
stays 1; there is no `head_at`, no `kingres_ledger` 0.4 for this, and no format 2 leaf. If causal
order is ever built (the upstream proposal, atomic-visibility design section 15), the cut can be
reopened by a new ADR.

### 5.4 Interaction with the rest

- **Anchoring** (phase 7) is unchanged and stays independent: witnesses and the notary add
  signatures to the same checkpoints; a verifier policy can require any combination (an anchor, k
  witnesses, a notary proof).
- **Failover of the manager leader:** the submitter and the witness client are duties of the leader
  like the anchoring agent: they pick up after a leader change from stored state
  (`ledger_log` and the cosignature table), idempotently (a submission and a witness request that are
  repeated give the same answer).
- **Restore of the system database** (ADR 0025) forks the aggregate log; the witnesses and the
  notary refuse the forked checkpoint, and the operator procedure of phase 7, 9.4 starts a new
  epoch, which is a new origin for them.
- **Ledger tables carried by import** (ADR 0028) start a new chain and appear in the aggregate as a
  new member: nothing special.
- **Keys:** the server signing key is the one of phase 7; the notary uses a separate validator key
  per validator (CometBFT's `priv_validator_key.json`), kept outside PostgreSQL in the files of
  `kingres-notary` (phase 7, principle 4), backed up as phase 7 9.2 describes, **except `priv_validator_state.json`, which must never be restored from a backup** (an old state makes the validator double-sign, the same rule as for a witness). Witness keys belong
  to the witness.

## 6. Guarantees, in precise words

| Statement | Phase 7 (exists) | + witnesses (layer 1) | + notary (layer 2) |
|---|---|---|---|
| A rewritten history is detectable by a third party | Yes, if an anchor or a monitor copy exists elsewhere | Yes, and offline, if k witnesses saw the older checkpoint | Yes, by every member, and recorded as equivocation |
| A split view (two histories to two verifiers) is detectable | Only by a monitor that saw both | Yes, if `k > n/2 + f` and the verifier checks freshness: two forks each need `k` cosignatures, and the quorums share `2k - n` witnesses, an honest one of which refuses the second | Yes: one history by consensus |
| Collusion needed to rewrite undetected | The operator, every anchor target, every mirror and the trust file | The operator and at least `2k - n` witnesses (to hide a fork), or `k` (to forge one history) | The operator and a third (to halt) or two thirds (to rewrite) of the voting power |
| Agreement among organisations on each other's checkpoints | No | No (each witness is independent) | Yes, **only with real independent members** (18) |
| Total order of checkpoints of different members | No | No | Yes (block order; not real time) |
| Consistent cut across shard groups | No | No | No (dropped, 5.3) |
| Data correct, authorised writes, prevention | No | No | No |
| Availability: ledger keeps working if witnesses or the notary are down | n/a | Yes (cosigning is delayed) | Yes (submissions are queued) |

## 7. Failure handling

| Event | Behaviour |
|---|---|
| Witness unreachable | Retry with backoff; checkpoint shown with fewer cosignatures; alert after the publication interval; the verifier's policy decides |
| Witness refuses (stored size larger, or not a consistent extension) | Critical alert; the publisher stops extending the log it cannot extend (as for divergence, phase 7 4.7) and the operator uses the restore procedure; the refusal is kept as evidence |
| Two witnesses disagree | Each is independent; the verifier needs k, so a lie by one is not enough; the console shows the divergent sizes |
| Notary below quorum (fewer than 2n/3 reachable) | `ledgerNotaryStalled`; submissions wait in `kingresd`'s queue (bounded, oldest first); the aggregate, anchors and witnesses continue |
| A member submits a checkpoint that does not extend its stored one | Rejected and recorded; the member's cluster is told through the submitter's alert |
| A member's cluster lost (all servers) | Its stored checkpoint stays in the notary; a replacement cluster restored from a backup older than the stored checkpoint is refused until a new epoch is registered by the member's key and countersigned by the members' rule |
| Validator key compromise | `rotate_key` by the member's rule; the compromised key is removed from the validator set; history before stays valid (as phase 7 key revocation) |
| Leader failover during a submission | Idempotent repeat |
| Clock skew | Not used by the notary or witnesses for correctness; the cosignature timestamp is informational |

## 8. Upgrade and compatibility

- Layer 1 changes no extension, no chain, no leaf format. A cluster of 0.1.0 with phase 7
  publication gets witnesses by upgrading `kingresd` (new publication files, new REST) and the
  verifier (witness policy in `trust.json`: **[Needs verification]** whether the trust file gets a
  new optional field with version 1 staying valid for old verifiers; the recommended rule is
  an optional field that an old verifier ignores with a warning that it cannot check witnesses).
- Layer 2 adds `kingres-notary` as a new package or a part of the main package (open question 3)
  and nothing to the extension. A cluster that does not use it is untouched.
- One source for PG18 and PG19: `kingres_ledger` 0.4 change goes through its `pg_compat.h`;
  `kingres-notary`, the witness and the verifier do not depend on the major.

## 9. Interfaces

| REST operation (new, one contract revision per increment, number taken at implementation time) | `kingres-cli` command |
|---|---|
| `listLedgerWitnesses`, `addLedgerWitness`, `removeLedgerWitness`, `getLedgerWitnessStatus` | `kingres-cli ledger witness list/add/remove/status` |
| Digest and aggregate views gain `witnessCosignatures[]`, `cutTimestamp`, `notaryProof` (null when absent) | `kingres-cli ledger digest --verbose` |
| `getLedgerNotary` (members, validators, height, state), `setLedgerNotary`, `submitLedgerNotaryMember` | `kingres-cli ledger notary status/join/leave` |
| Trust file download includes the witness and notary policy | `kingres-cli ledger trust-file` |
| Alerts `ledgerWitnessRefused`, `ledgerWitnessLag`, `ledgerNotaryStalled`, `ledgerNotaryEquivocation` | `kingres-cli alerts` |

Console: tabs "Witnesses" and "Notary" on the Ledger page, the new statements in the "what this proves" text. `kingres-verify`: `verify` accepts a witness and
notary policy; `monitor` can run as a witness-like observer; a new `notary` subcommand checks a notary
proof. Rule since 2026-11-28: the CLI command comes with the REST change.

## 10. Security review points

1. **A witness is a trust root** of the verifier: its key is pinned in the trust file; a stolen
   witness key lets an attacker forge one of k signatures. Policy: choose independent
   operators; k above n/2 and recommended at least floor(2n/3) + 1 (the verifier rejects a policy with k <= n/2); the key rotation event of phase 7, 3.3, applies.
2. **The witness API is a network service** that parses a checkpoint and a proof: input size
   limits (the phase 7 limits for proofs), no state change before verification, constant-time
   signature checks (standard library), rate limits per cluster key; it never writes anything but
   its own `(size, root)` per log.
3. **Replay and rollback of the witness's own storage:** a witness that is restored from an old backup
   forgets a larger checkpoint it cosigned and could cosign a fork. The witness stores its state with
   an fsync before it answers, and documents that it must not be restored from backup (it can be
   replaced by a new witness with a new key).
4. **Notary:** validator keys in files, permissions as phase 7 secrets; the p2p port is a new
   listening port (documented in the package, off by default, TLS from CometBFT's secret
   connection, plus the cluster's firewall guidance); the RPC port of CometBFT bound to localhost only.
   A member that is a validator can see all submissions, which are hashes only.
5. **Equivocation evidence** is two signed notes; both are kept and published (not a secret).
6. **Dependency review:** CometBFT's Go module tree enters `kingres-notary` only; licence check of
   every module (Apache-2.0 and MIT accepted; DEPENDENCIES.md); a pinned version, digest recorded,
   SBOM entry (the extension packaging line's rules for third-party sources apply).
7. **Denial of service by a member:** a member that floods submissions is limited by a per member rate
   in `CheckTx` and by size limits on notes and proofs.
8. **Time:** nothing depends on wall time; BFT time is display only.
9. **A compromised leader** can still refuse to send (no submission), which the alerts show, and can
   sign a wrong aggregate; witnesses and the notary record it. It cannot make an honest witness or
   validator accept a fork.

## 11. Test plan

1. **Unit and vectors:** consistency proof verification shared with the verifier; cosignature
   encoding with the vectors from the C2SP specification where the spec has them (**[Needs
   verification]**) and cross-checks against `transparency-dev/witness`; notary state machine
   transitions (accept, idempotent, reject, equivocation); determinism (the same blocks give the
   same app hash on 5 runs, with shuffled input maps).
2. **Witness protocol tests:** a fake publisher that tries to fork (two different checkpoints of one
   size, a rollback, an inconsistent proof): every honest witness refuses; k of n honest witnesses
   needed; witness crash and restart keeps its state; a witness restored from an old state (negative
   test of the documented hazard).
3. **Notary tests:** four validators in a test network (processes in the cluster tests) with
   one crashed, one partitioned, one Byzantine (signs two checkpoints for a member; sends invalid
   transactions; double-votes): safety (no two histories) and liveness (with 3f+1) hold; with f+1
   faulty the network halts and the alert fires; the member change rule.
4. **End to end:** cluster tests: a three-group cluster with aggregation, two witnesses and a
   four-validator notary; restore of the system database (fork) is refused; leader failover at
   every step of a round; clock-step, node-kill and network-cut nemeses of the shared harness (the
   harness of the atomic visibility part is reused).
5. **Verifier tests:** a bundle with k, k-1 and zero cosignatures under a policy; with a wrong key; with
   a notary proof of a validator set that is not the pinned one; with a forged proof (mutants: break
   the quorum count, the signature check, the set pin, and see the tests fail).
6. **Performance:** consensus is off the commit path; measure the delay from a closed aggregate to
   the notary block (target: a few seconds, **[Needs verification]** by measurement) and that commit
   throughput of a ledger workload is unchanged with the layers on.
7. **Upgrade:** a cluster with phase 7 publication enables witnesses without a restart of the data
   path; an old verifier on a bundle with witness files ignores them and says so.

## 12. Increments and order

Sizes are relative (S, M, L).

| # | Increment | Size | Depends on | Touches |
|---|---|---|---|---|
| L-1 | Witness protocol library: checkpoint note cosignature encode and verify, consistency proof check shared with the verifier | S | none | `kingres/verifier`, a shared Go package |
| L-2 | `kingres-witness` service (binary, packaging, tests, README) | M | L-1 | new directory |
| L-3 | Publisher side in `kingresd`: witness list, send after an aggregate checkpoint, cosignature store (migration), alerts, REST, console tab, `kingres-cli` | M | L-1; the CLI line | `kingres/control-plane` (`ledgerpub`, `ledgerround`), contract, console |
| L-4 | Verifier: witness policy in the trust file, `verify` with a threshold, `monitor` as observer, bundle layout | S | L-1 | `kingres/verifier` |
| L-5 | Notary application (state machine, proof format, tests with a fake consensus engine) | M | L-1 | new directory |
| L-6 | `kingres-notary` with CometBFT, packaging, key handling, `kingresd` supervision and submitter, REST, console, CLI | L | L-5, L-3 | new directory, `kingresd` |
| L-7 | Notary proof in the verifier | M | L-5 | `kingres/verifier` |
| L-9 | Network tests, faulty-member and partition tests, reviews, documentation (operator guide chapter, limitations) | L | L-6, L-7 | tests, docs |

Order: L-1 to L-4 (witnesses) can start now; none touches `kingres_shard` or needs the atomic
visibility part. L-5 starts in parallel. L-6 and L-7 follow. **All of L-1 to L-7 and L-9 ship in the
same release as atomic visibility** (the owner's decision of 2026-11-28); L-8 is dropped (5.3). Every
increment passes the harness and an independent review before it merges (atomic visibility design 9.1).
All of it can run beside work in `kingres_shard` (none of it touches that extension).

## 13. Open questions only the owner can decide

1. **Is M3 (replicated SQL tables among organisations) wanted?** Default: no; reopen with a named use
   case (section 4).
2. **Answered on 2026-11-28:** no outside organisation yet; the project runs its own test witnesses
   (two or more, on separate hosts) and test validators (four or more) for the tests and the release.
3. **Packaging of `kingres-notary` and `kingres-witness`:** inside the main package, or separate
   packages. Default: `kingres-witness` separate (it is meant to run elsewhere), `kingres-notary`
   in its own package, both versioned with the release.
4. **Validator model:** one validator per member organisation (default), or one per server.
5. **Dependency exception:** accept CometBFT as a pinned third-party dependency of `kingres-notary`
   (Apache-2.0, large). Default: yes, limited to that binary. Decided: layer 2 on CometBFT is ADR 0033 (point 2) and the limit to `kingres-notary` is ADR 0034 (point 8); the pin and the audit of the dependency are in `notary/DEPENDENCIES.md`. (The earlier text cited ADR 0034 as a separate exception ADR; no separate one exists.)
6. **Name of the policy in the trust file.** Decided by the review (H7): a trust file with a witness policy makes a checkpoint below the threshold, stripped of cosignatures, or older than `max_cosignature_age` a failure; a warning only when there is no policy. No open decision remains here except the field names.

## 14. Sources

Fetched or searched on 2026-11-28: the C2SP tlog-cosignature specification (via search results),
the `transparency-dev/witness` package description, CometBFT's repository page and release notes
(ABCI 2.0, Apache-2.0). Quoted in architecture.md and not re-fetched: IBM Research's blockchain
relational database (arXiv 1903.01919), Wuest and Gervais (ePrint 2017/375), CometBFT's ABCI
application requirements. Background, to check before the ADRs are accepted: the Raft paper and the
licences of `etcd-io/raft` and `hashicorp/raft`; the exact text of C2SP `tlog-witness`; the CometBFT
light client specification and `app_version` handling.

## 15. The notary after the review (M8)

1. **Validator state.** The validator's signing state file must not be restored from a backup (an old
   state makes the validator double-sign, which the notary itself would record as equivocation by that
   validator). The backup rule for the key does not cover the state file.
2. **Validator-set updates and long-range attacks.** A verifier that pins a validator set must verify
   validator-set changes the way a light client does, with a **trust period**: a pinned set older than
   the period is not trusted until the auditor refreshes it from another channel. Old keys that are
   no longer validators could otherwise sign a rewritten history later (weak subjectivity). The trust
   file has `notary_trust_period`.
3. **Evidence** is a successful `report_equivocation` transaction (5.2), not a rejected one.
4. **Freshness** of a notary proof is the same problem as for cosignatures (3.3): a proof shows that a
   checkpoint was recorded at a block height, not that it is the latest. The verifier takes the
   newest block it can reach (online) or fails a proof older than `max_notary_age` from the trust file.
5. **Value, stated plainly.** Over witnesses the notary adds a **total order** of the members'
   checkpoints and a **single recorded equivocation**; agreement among organisations on each other's
   histories can also be had by cross-witnessing. The owner decided on 2026-11-28 to build it in the
   same release anyway, with the project's own test validators; a deployment can use layer 1 alone.

## 16. Open questions, revised

The questions of section 13 stand with these changes: 2. is answered (no outside organisation; own
test witnesses and validators); 5. the CometBFT decision is taken now: a pinned dependency of
`kingres-notary` only, run as a child process over the ABCI socket unless the spike of L-6 shows the
library is simpler to package; 6. is decided (above). The consistent cut is dropped (5.3).

## 17. Review of 2026-11-28 and where each finding is answered

Findings H6 to H7, M8 and L4 of the independent review concern this document; the others are in
[phase8-timestamp-snapshot-rejected.md](phase8-timestamp-snapshot-rejected.md) section 16 (the rejected design; its findings do not apply to the planned one).

| Finding | Answer | Where |
|---|---|---|
| H6 quorum intersection, freshness | Rule `2k - n > f`, `k <= n/2` rejected, `k >= floor(2n/3) + 1` recommended; `max_cosignature_age`, a pull-based "latest checkpoint" answer for monitors; table rows corrected | 3.3, 6 |
| H7 epochs and stripped cosignatures | Epoch change needs a closing statement at the witness's stored head and is visible and counted, not prevented; a policy in the trust file makes below-threshold a failure; warning only without a policy | 5.1 |
| M8 (a) validator state backup | Never restore the state file | 5.4 (keys), 15 |
| M8 (b) validator-set updates, long range | Light-client verification with a trust period | 15 |
| M8 (c) equivocation record vs rejection | `report_equivocation` is its own successful transaction | 5.2 |
| M8 (d) notary proof freshness | `max_notary_age`, newest block | 15 |
| M8 (e) value over witnesses | Stated; layer 2 deferred until a counterparty | 15, 16 |
| L4 block builder under a rewritten snapshot; format 2 | Void: the consistent cut is dropped, no format 2 leaf | 5.3 |
| Open question 6, 2, 5 | Revised | 16 |
| N8 epoch successor uniqueness (second review) | A witness records "closed, successor = X" and refuses any other successor | 5.1 |
| N9 `max_cosignature_age` vs archived bundles (second review) | Age applies to current-state checks; archives verify "as of" a time | 5.1 |

## 18. What project-run witnesses and validators prove (M9) and further review points

**Trust domain.** In this release every witness and every validator is run by the project (or by the
cluster's own operator): the owner decided on 2026-11-28 that no outside organisation exists yet. Such
witnesses are **one trust domain** with the party they are meant to constrain, and a four-validator BFT
network under one administrator tolerates crashes and bugs, not that administrator. The condition
`2k - n > f` is satisfied formally with f = 0 assumed colluders and means nothing against the project.
So:

1. **What project-run layers prove:** that the formats, the quorum and freshness rules, the epoch rules,
   the notary's state machine and the failure handling work, under the harness's faulty and partitioned
   members. They are a **test deployment** of the mechanism.
2. **What they do not prove:** independence. They do **not** protect against the operator of the cluster
   that publishes the checkpoints when that operator also runs the witnesses and the validators.
3. **The guarantee table (section 6)** states the "agreement among organisations" row as **valid only with
   real independent members**; a deployment with none must not claim it.
4. **The trust file.** The release's default policy **does not list the project's test witnesses as
   production trust**: the shipped default trust file has an empty witness policy; the test witnesses are
   in a separate, clearly named `test-policy.json`. Each witness entry in a trust file has a field
   `operator` (a free text naming who runs it) and `independent_of_log_operator` (a boolean the
   auditor sets); the verifier prints how many witnesses of the policy are independent and the
   **console shows "witnesses: N, independent: M"**; with M = 0 the verifier's output says "no
   independent witness".
5. A real consortium use (outside members) needs the owner's counterparties; until then the layers are
   shipped as a tested mechanism.

**Further points of the second review.**

- **Witness clock.** The cosignature timestamp is the witness's wall clock and is the only freshness
  signal; the verifier cannot detect a witness with a wrong clock except by comparing several; the
  verifier compares the cosignature times of the witnesses and warns when they differ by more than
  `max_cosignature_skew` (trust file, default 5 minutes).
- **`--as-of`.** The time is chosen by the user, so an archive proves "agreed by k witnesses at or before
  that time" only if the cosignature timestamps are **checked against it**, not only the flag; the output
  prints the newest cosignature time found and fails if it is later than the `--as-of` time.
- **Validator-set change between a notary proof and the trust file:** the verifier **rejects** the proof
  (a different set is not the pinned one) and prints how to refresh the pinned set from another channel
  (the light-client rule with the trust period of section 15).

## 19. Layer 1 as built (increments L-1 to L-4), 2026-11-29

What was built, and where it differs from the text above. The specifications were read at commit
`d35150e795e178b7ad26cdff0ec1877bcc9e9723` of github.com/C2SP/C2SP (`tlog-cosignature.md`, `tlog-witness.md`,
`signed-note.md`, `tlog-checkpoint.md`); this answers the **[Needs verification]** items of 5.1.

1. **Cosignature format.** Ed25519 only, signed-note signature type `0x04`; the line value is the key id, an eight
   byte big-endian POSIX time and the 64 byte signature; the key id is `SHA-256(name || 0x0A || 0x04 || key)[:4]`;
   the signed message is `cosignature/v1`, `time <decimal>` and then the checkpoint text including its extension
   lines. The spec's own example gives the message bytes (a test pins them); it has no Ed25519 test vector, so the
   cross-check against another implementation is still open. The spec now recommends ML-DSA-44 (type `0x06`) for new
   deployments; the Go standard library of the release in `go.mod` has `crypto/mldsa`, so it can be added without a
   dependency (not done; a key of another type is refused with its type named). The timestamp matches the way phase 7's
   notes are laid out: cosignature lines are ordinary signature lines of the same note, and a verifier that knows no
   witness ignores them.
2. **Where the code is.** `kingres/verifier/witness` (public package, standard library plus the verifier's internal
   packages) is shared by `kingres/witness` (the service) and by `kingresd` (the publisher). `kingresd` therefore
   depends on the verifier module by a `replace` to the same repository; the packaging builds inside the full tree.
   The reading of the formats is thus one piece of code, which is a loss of independence between the publisher and the
   verifier for the witness formats only; the log and signing code of phase 7 stays separate.
3. **Policy.** `k <= n/2` is refused; an optional `assumed_colluding` f makes `2k - n > f` a requirement; `k` below
   `floor(2n/3) + 1` is a warning. A cosignature counts if its time is not later than the reference time plus ten
   minutes and not older than `max_cosignature_age`; each counted cosignature must be fresh, not only the newest.
   With `--as-of T` the age is judged at `T` and a cosignature dated after `T` fails; `--as-of cosigned` judges no age.
   Each witness entry has `operator` and `independent_of_log_operator`; the output states how many counted witnesses
   are independent and says "no independent witness" when none is (section 18). The shipped trust file has no policy.
4. **Epochs.** The closing statement is a note signed under the old origin, text `kingres-epoch-closed/v1`, old origin,
   size, root, new origin, epoch number. A witness accepts it (a project call `POST <submission>/kingres-close-log`)
   only if the log is configured with epochs, the statement names exactly the head the witness cosigned, and the
   epoch number is one more; it records "closed, successor = X", refuses any other successor and any growth of the
   closed log, creates the successor with the inherited keys, and cosigns the successor's first checkpoint only if it
   carries the extension lines `epoch N` and `closes <old> <size> <root>`. A new origin that was never announced by a
   statement is not followed (404), and a closing statement may name only an origin that the operator of the witness
   declared (`successors` of the log in its configuration), never another configured log. **The publisher starts the
   new epoch of the aggregate log** (`startLedgerAggregateEpoch`, after an accepted restore of the system database,
   ADR 0025): the new log has a new origin under the same prefix (`AggregateIDEpoch`, so the lock of the prefix does
   not stand in the way), the head is chosen from what the witnesses hold (the one held by most, at least k), the
   statement is signed under the old origin and recorded by the witnesses that hold that head, and only then the old
   log is closed here and the new one created; every checkpoint of the new log carries `epoch N` and `closes ...`.
   The record of what the new log closes is kept in the detail of its row (no table of its own). No event is
   published: the verifier reads events of kind epoch-closed for chains only. The tail of the old log above the head
   the witnesses hold is declared lost. `kingres-verify bundle verify` under a policy accepts a closed aggregate log
   that does not meet the policy at its head only when a witnessed aggregate log of the same bundle names it in its
   `closes` line. Epoch rate limits are in the service (per source per hour, per log per day).
   rate limits are in the service (per source per hour, per log per day).
5. **Publisher (L-3).** Aggregate logs only. Cosignatures are stored in `ledger_cosignature` and added to the served
   checkpoint object and to bundles as extra lines; the stored note stays as signed (anchors and state files are
   unchanged), and `ledgerlog.ParseNote` still reads only 64 byte signatures, so it must be applied to stored notes,
   never to served ones. The log is not stopped when a witness refuses (7, table): the alert is raised and the
   operator decides (after an accepted restore: the new epoch above). The trust-file download can include the policy (choice I-1, section 26); `getLedgerWitnessPolicy` also gives the
   member to paste.
6. **The verifier judges aggregate logs only** (chain logs are covered through the aggregate).
7. **Tests.** Reference-tree unit tests, adversarial tests (a forked log shown to disjoint witness sets, rollback,
   stripped, stale, future and forged cosignatures, a second successor), fuzz of the parsers, three real witness
   processes against a fake publisher, and an end-to-end test with a real kingresd publication that is written and
   has not been run yet (the phase 15 gate was running).

## 20. Changes after the review of the layer 1 branch (2026-11-29)

1. **Chain logs (H1).** A chain log judged on its own under a witness policy fails with "not witnessed" (status 1); inside `aggregate`, `proof --log-leg aggregate` and `bundle verify` it is covered by the aggregate of the run, and a bundle under a policy needs an aggregate that names every chain log of the bundle. `monitor` covers its chain polls only when it polls an aggregate in the same run.
2. **Rate limits (M1).** The signature of the log key is checked before anything shared is charged; the bucket of the log is spent only by a request that moves the log forward, the daily count of epoch changes only by a statement that would be recorded. Behind a reverse proxy the source address is read from `X-Forwarded-For` only for a configured trusted proxy. A full bucket table evicts the least recently used key.
3. **Successors (M2).** A closing statement may name only an origin that the operator of the witness declared in `successors` of that log, and never an origin that is a configured log; the successor is locked and created only if it has no state (L1). The successor's checkpoints must keep the recorded `epoch N` line (M5); a log without a recorded predecessor may not carry `epoch` above 1 or `closes` lines.
4. **Evidence (M3).** A request with an old size above the checkpoint size is the replay of a public checkpoint and leaves no evidence; fork, closing-mismatch and second-successor evidence goes to `evidence-fork.log`, which is never rotated away.
5. **Epoch after a restore (M4)** is built: section 19 item 4 and the operator guide, section 7.
6. **The verifier says what it did not check (M5):** `epoch N claimed by this checkpoint (UNVERIFIED ...)`.
7. **Publisher (L2-L4, L8):** private address ranges refused for witness URLs unless `KINGRES_LEDGER_WITNESS_ALLOW_PRIVATE=1`, the text of a witness answer kept out of the console, a witness that went back to a smaller size is shown, at most 28 witnesses.

## 21. Changes after the second review (2026-11-29)

1. **The closed old aggregate log (N1).** Under a policy, a bundle accepts an aggregate log that does not meet it only if a policy-meeting aggregate log of the same bundle names its origin in `closes` AND the old log's checkpoint is exactly the size and root of that line (the head the witnesses recorded). A fork, a rewrite, a shorter log and a longer one fail at step `witnesses`. A shorter old log with a consistency proof to the closed head is not accepted yet (the bundle has no place for the proof).
2. **Closing needs k acceptances (N2)**, a resend of the same statement while the new log has no checkpoint, with threshold 0 an explicit `confirmHead` and agreement of all witnesses (N4), fresh heads only; the signed closing statement is served as `epoch-closing` of the closed log and put in bundles (N5). A declared successor is a standing permission (N3).
3. **Witness (N6, N7, N8).** No lock is made for the name of a successor in an unsigned statement; the head again inside five minutes writes nothing and is answered with the stored cosignature, and the stored note keeps only the log's and the witness's lines; the same refused fork is recorded once; the publisher backs off 1 minute, 10 minutes, 1 hour after a refusal; one successor belongs to one log.
4. **Chain coverage in a bundle** counts only the members that `aggregate` checked against the signed chain log.

## 22. Changes after the third review (2026-11-29)

1. **A failed epoch start can no longer deadlock the witnesses (N9).** The witness protocol gets a dry run of the closing statement, `POST <submission>/kingres-close-log-check`: the same decision as `kingres-close-log` (head, successor declared, epoch, one successor), answered 200 `would-record` or `already-recorded`, or with the refusal the real call would give; it writes nothing, keeps no evidence and spends neither the close-log limits nor the daily count. An epoch start now (a) chooses the head H, (b) asks every witness that holds H in the dry run and refuses, before anything is sent and with nothing frozen, when fewer than `need` (k, or all with no threshold) would record it (n = 5, k = 4, successor declared at 3: refused), (c) freezes the old aggregate log at H (the marker `epoch-closing <size>:<root>` in the detail of its row; no new leaf or checkpoint is made, and the witness job submits nothing of it, so no witness can be taken past H), (d) sends the statement. If fewer than k accept after all, the log stays frozen and a repeat start reuses H. `AbandonAggregateEpochStart` ends the freeze only when no enabled witness has recorded the statement (each is asked in the dry run; one that cannot be asked blocks it); once one recorded it, the only way forward is to complete with the same head. A witness older than this change answers the dry run 404, which fails closed (the start is refused).
2. **N5.** `bundle verify` checks the file `epoch-closing` of a closed aggregate log when the bundle holds it: signed under the old origin by a key of the trust file for that log, and naming exactly the head, the successor and the epoch of the cosigned `closes` line of the witnessed successor; a statement that does not check fails at step `witnesses`; none in the bundle is a note.
3. **N8.** `monitor` counts a chain log as covered only when a polled aggregate log that meets the policy has the chain as a checked member of its last leaf (the member is checked against the signed chain log, as `aggregate` does); polling some aggregate in the run is not enough.
4. **N10 to N12.** The publisher asks for a refresh of an unchanged head no sooner than the witness's reuse interval (5 minutes) plus its own interval; a maximum age below about 20 minutes cannot be kept fresh and should not be set. `ResendAggregateEpochClosing` sends the closing statement again to the witnesses that hold the head at any time, including after the first checkpoint of the new log (the witness job then catches the witness up from size 0 with trivial proofs, because every checkpoint of the new log carries the closing lines). The refusal backoff is 1, 5, then 15 minutes, and a change of the witness's row clears it. REST and `kingres-cli` for the abandon and resend calls are not built yet (collector methods only).

## 23. Layer 2 as built (increments L-5 to L-7), 2026-11-29

What was built, and where it differs from sections 5.2 and 15. The code is in `kingres/notary` (module `kingres-notary`, [README](../../notary/README.md), [DEPENDENCIES.md](../../notary/DEPENDENCIES.md)) and `kingres/verifier/notaryproof`.

**Trust domain, first.** The only validators that exist are the project's own. A BFT network under one administrator tolerates crashes and bugs, not that administrator, so everything below proves that the mechanism works under faulty and conflicting participants, not independence (section 18). The README of the notary and the output of `kingres-verify` say so; the trust file's `independent_of_log_operator` is the auditor's own statement, and "no independent validator" is printed when it is false.

1. **L-5, the registry (`notary/registry`, no consensus import).** A deterministic state machine: per log origin the configuration (keys, epochs, declared successors), the witness state (size, root, epoch, closing records), the registered signed note, the block height of the last change, the equivocation record and a bounded list of refusals. A `submit` is decided by `witness.AddCheckpoint` and a `close` by `witness.CloseLog`, the code of the witness, so the notary and a witness cannot disagree about an extension, a fork, a successor or the epoch lines; the clock is not read (the rules get a fixed time). Transactions: `submit`, `close`, `report` (`equivocation`, `refusal`) and `register_log` (more than two thirds of the members signed the configuration); `rotate_key` and `retire` of 5.2 are **not built**. A refused transaction changes nothing (a test and the fuzzer check it for every input). **Evidence is a successful transaction:** `report` with two signed checkpoints of one size and different roots (or one that conflicts with the registered head) stores both notes and freezes the log; a refused submission leaves no record by itself. A failed consistency proof at a larger size cannot be proven to be a fork (a careless submitter produces one, and anyone holding a public later checkpoint could forge it), so the `refusal` report records it as an unproven claim, at most 16 per log, without freezing; a rollback (an old size above the checkpoint size) is the replay of a public checkpoint and is never evidence. The state hash is the RFC 9162 root over the members leaf and one leaf per origin in order; it is the application hash, and every entry has an audit path. Tests: units for every rule, a model with random interleavings of honest and malicious submissions (40 seeds of 300 steps, with replay at the same heights), determinism through snapshots, mutants (the frozen check, the two-thirds boundary, the equivocation conditions, the refusal rules and cap were each broken and the tests failed), and capped fuzzing of the decision and the decoder.
2. **L-6, `kingres-notary`.** The ABCI application around the registry on **CometBFT v0.38.26** (chosen in DEPENDENCIES.md: the newest patch of the maintained 0.38 line, above every fix version of the project's advisories, Apache-2.0; embedded as a library, not run as a child over a socket: one binary is simpler to package and the dependency still stays out of `kingresd`). The application state is a file written to a temporary file, synced and renamed whenever the registry changes (and every 32 blocks otherwise; CometBFT replays an empty block after a crash), checked against its application hash at start; the last 256 heights are kept for proofs; state-sync snapshots (1 MiB chunks, the last three) are verified against the application hash that CometBFT's light client trusts. Key files must be mode 0600 and are never logged or printed; the validator state file is never part of a backup (`backup` leaves it out, `restore` refuses a non-empty home and starts with an empty signing state); `statesync.trust_height` and `trust_hash` are checked against the block store at start (weak subjectivity). A loopback API gives status, logs, the state hash of a height, proofs and transaction submission; the RPC is on the loopback interface with unsafe methods off; the network is closed (peer exchange off). **A registration proof** (`kingres-notary-proof/v1`) carries the entry, its audit path, the header and commit of the block after the state and the validator set; it exists one block after a registration. The 4-validator test starts **separate processes**: all four, one killed and returned (it catches up to the same state), one with a wrong application hash (the other three go on and agree; with a second fault, a crash, the network halts and applies nothing), and one member sending a second history at the registered size (refused, then reported as a successful transaction, then every validator shows the log frozen). It runs on Windows and in WSL. Not built: the supervision of the process by `kingresd`, the submitter in `kingresd`, REST, console and CLI for the notary (listed in the report of the increment), packaging, a validator-set change by transaction (the set is the genesis; a change is a coordinated restart and verifiers refresh their pin), a per-member rate limit in `CheckTx`, and double-signing validators in the test (CometBFT's own evidence handling applies; the test injects a wrong application hash and conflicting members instead).
3. **L-7, the verifier.** `kingres/verifier/notaryproof` (standard library only; a test keeps the module free of any requirement) checks a proof against the pinned set: chain id, trust period, the set equal to the pinned one (otherwise `ErrValidatorSetChanged` with the instruction to refresh the pin from another channel: the rule of section 18), the validators hash of the header, the header hash against the block id of the commit, Ed25519 precommits of more than two thirds of the voting power (nil, absent, repeated and unknown signers count for nothing), the audit path to the application hash, and `max_notary_age` against the block time. The encodings are CometBFT's (header hash, canonical precommit, validator hash), written by hand and checked against CometBFT's own output in the network test and against four real proofs in `verifier/testdata/notary`. The trust file has an optional `notary_policy`; with it every aggregate log a command judges needs a proof of exactly its checkpoint (`--notary-proof` or `notary-proof.json` beside the checkpoint), failing at the step `notary`, status 1; `--require-notary`; `--as-of` as for witnesses; `kingres-verify notary check`. A proof of an older head than the registered one is not available (the notary keeps the head only), and `bundle fetch` does not copy the proof file yet.
4. **Consistency with layer 1.** The epoch and closing rules are the ones of the layer 1 branch after its third review (one successor per closed log; the closing statement must name exactly the registered head; the successor's first checkpoint carries `epoch N` and `closes ...`). The publisher freezes the old aggregate log at the chosen head before it sends a closing statement; a frozen log submits nothing, and the statement it signs is the object to submit with `close` (the notary has no dry-run endpoint: `Check` is the same decision without a change, used by the API before a transaction is broadcast).
5. **Tests that exist, and what is not tested:** 16 + 7 + 5 + 4 Go tests in the notary module besides 4 network tests; 14 in `notaryproof` and 6 in the CLI for the notary. Not tested: a network of more than four validators, a partition between running validators (a crash and a halting second fault are), a validator that double-signs, and state sync of a new validator over the network (the snapshot code is tested directly).

## 24. Changes after the review of the notary (2026-11-29)

1. **Signing state (H1).** `kingres-notary` never replaces a missing validator signing state with an empty one: a key without its state file is refused at start, `init` creates both, `show-*` only read, and `restore` writes a state at an operator-supplied height (required, never zero) above which the validator may sign again.
2. **Spam and exposure (M1, M2).** One accepted spelling of a transaction; no idempotent repeats in the mempool; a per-log token bucket in `CheckTx`; a closed p2p network by default; loopback-only RPC, gRPC, pprof and API enforced; the unsafe RPC refused; bounded concurrency of the local API.
3. **Panics and rule drift (M3, M4).** A panic in a decision is a fixed refusal. The consensus rules are named (`registry.RulesVersion`, in the genesis, the state hash, every state file and the application version) and tied to the code of the witness library by golden vectors; a change of a decision is a new rule set and an upgrade of every validator together.
4. **Weak subjectivity (M5).** A trust point is required (or `-no-trust-point`: the genesis alone) and checked again when the block store reaches the trusted height while the node runs.
5. **Dependencies (M6).** The Go modules named by `govulncheck` were moved to fixed versions; the open finding is the Go standard library (go1.27.4). The text about BFT time was wrong: the verifier's freshness rule rests on the block time, which is why the Tachyon fix level matters (DEPENDENCIES.md).
6. **Smaller points (L1 to L9).** The MPL-2.0 licence texts ship (`notary/licenses`, a test); refusal claims and entries are bounded below the verifier's leaf limit (512 KiB); small-order and non-canonical keys, duplicate member keys; the chain id in the votes; snapshot offers bounded to 64 chunks; the verifier refuses block times and pin times more than 10 minutes in the future; a backup goes to a new directory; temporary files are removed at start; the proof builder answers "not yet" until one block passes after a restart; the first block must be height 1. A permanent differential test (`notary/difftest`) ties the verifier's header, precommit and validator-set encodings to CometBFT v0.38.26.

## 25. Changes after the fourth review (2026-11-29)

1. **A frozen log has exits the operator can use (N13).** Contract 0.80.0 (the ledger line's version, renumbered when it merges) gains `abandonLedgerAggregateEpochStart` (`POST /databases/{db}/ledger/aggregate-epoch/abandon`) and `resendLedgerAggregateEpochClosing` (`POST .../aggregate-epoch/resend`), both `kingres_admin`; `LedgerAggregateEpoch` gains `frozen` and `frozenHead`; the alert `ledgerEpochStartFrozen` (warning) is raised when a freeze lasts more than five minutes and says what to do; the Witnesses tab of the Ledger page shows the epoch of the chosen database, whether it is frozen, and the buttons "Send the closing statement again" and "Give up the start". `kingres-cli` needs: `ledger epoch show <db>`, `ledger epoch resend <db>` and `ledger epoch abandon <db> --reason TEXT --confirm <db>` (and `ledger epoch start` if it is not there yet).
2. **A frozen start does not wedge when its heads get old (N14).** Chosen: accept the frozen head whatever the age of the cosignatures that report it, for the completion of the same start. The age rule stops an old head from being *chosen*; a freeze has already chosen it, and the witnesses that recorded the statement hold exactly that head and cannot move. A witness that holds more refuses the statement itself (the dry run and the real call decide at the witness), so a stale or lying report cannot make a closing that a witness did not accept. The alternative, refreshing cosignatures of a frozen log, would send requests about a log that closed witnesses answer with refusals and would keep the log in the witnesses' monitoring as live. An unfrozen start still ignores heads older than the maximum age.
3. **Abandon cannot unfreeze behind a witness that recorded the statement (N15).** The freeze records the witnesses the statement is sent to (`sent=` in the marker). Abandon is refused while any of them is disabled or removed (not asked), cannot be asked, or answers 403 or 404 to the dry run (its configuration may have changed after it recorded the statement); a witness never sent the statement and answering 403 or 404 does not block.
4. **The closing statement is verified with the keys valid when it was made (N16).** `bundle verify` uses the trust-file keys valid at the oldest counted cosignature of the witnessed successor; a key that expired or was retired since still verifies a good statement, a key the trust file revokes never does.
5. **Monitor coverage is verified once per aggregate (N17)**, not once per aggregate and chain; only when the whole check does not pass are the chains judged one by one.

## 26. Choices of the integration line (2026-12-02)

Questions the text above left open, answered by the recommendation of the design, in the order they came up. Each is a numbered choice; an item that is changed later gets a new number and says which one it replaces.

- **I-1. The trust file with the policy (contract 0.80.0).** `getLedgerTrustFile` gains the optional query parameter `witnessPolicy` (default false). With `true` the server adds the member `witness_policy` (the value of `getLedgerWitnessPolicy`) after the last member the signer wrote, so the bytes the signer produced are kept in front of it. Why a parameter and not a new default: the default file is what auditors pin and compare; it must not change under them, and a cluster that lists witnesses must not hand every auditor a policy that names the cluster operator's own witnesses by default. The member is the operator's statement (`independent_of_log_operator` included); the note of `getLedgerWitnessPolicy` says so, and the download is not a source of first trust either. A threshold of 0 or an invalid policy answers 422 `ledger_witness_policy_invalid` instead of a file without the policy: the caller asked for it and must not save a file that looks complete. A server without the witnesses answers 422 `unsupported_operation`. `kingres-cli ledger trust-file --with-witness-policy` and a button in the policy dialog of the Witnesses tab use it. The member for the notary (`notary_policy`) follows the same rule with its own parameter when it is built (choice I-7).
- **I-2. Packaging of `kingres-witness`.** The witness is a package of its own (a `.deb` and an RPM; the binary built by `witness/scripts/build-one.sh` with the flags of `kingres-verify`), not part of the `kingres` package and not in the product image. A witness protects an auditor only when another organisation runs it; shipping it inside every cluster's package would invite the one setup that proves nothing. The project's own test witnesses use the same package or the plain binary. The package does not make or ship the key, does not enable or start the service, and neither an uninstall nor a purge removes the key, the state or the user (losing either means a new witness). The unit gets `LimitCORE=0`, as the `kingres` unit has. The package of `kingres-notary` follows the same rules (choice I-6). The deb is tested without Docker (`packaging/test/test-witness-package.sh`); the RPM build and the install on a real systemd are owed.
- **I-3. The per-member rate limit in `CheckTx`.** The registry has no owner of a log: members only vote on the registration of a log, and a submission is judged by the key of its log. A limit "per member" can therefore only apply to the governance transactions, and it does: the votes of a member in `register_log` are limited (a burst of 6, then one each ten seconds, in the local mempool only), a registration charges every voting member or none (a refused registration, a recheck and an idempotent repeat cost nothing). The per-log bucket for submissions stays. A limit per owner of a log would need an owner in the registry, a change of the consensus rules (a new `RulesVersion`, every validator together); that is not done in this release.
- **I-4. The notary parts of `kingresd`, as built (increment L-8).** What section 23 lists as not built is built, except what the last item names. (a) `internal/ledgernotary`: the supervisor of the `kingres-notary` process (started with `-home` and `-api`, restarted after 1 s doubling to 1 minute, the wait starts again after two minutes of running, interrupted and then killed after 20 s at a stop, its output logged line by line and never a key), the client of the local API, and the submitter, which is a job on the manager leader (every 30 s, the term guard as for the witnesses). (b) The submitter reads `/v1/logs` and for each active aggregate log that no epoch start froze compares the registered size and root with the newest checkpoint: the notary behind gets the checkpoint with the consistency proof from the registered head; a log the notary does not know (`notRegistered`), a larger tree (`ahead`), another root (`diverged`), a frozen log (`equivocating`) or a closed one is **shown and never submitted or overwritten**. (c) The registration proof is fetched after a submission and again every ten minutes, because a verifier judges the age of the block of the proof; it is stored in `kingres_cp.ledger_notary_proof` (migration 0981, a placeholder next to 0980), the newest for each log. The publication serves it as the file `notary-proof.json` beside the checkpoint of an aggregate log and a bundle carries it, **only for exactly the size of the newest checkpoint**, so a proof of an older head is never served beside a newer checkpoint; `kingres-verify bundle fetch` copies it and removes a copy that has no counterpart now. (d) The configuration of the notary node is in the configuration file of `kingresd` (`ledger-notary-api`, `ledger-notary-binary`, `ledger-notary-home`, `ledger-notary-no-trust-point`), not in the API and not in the system database: the node holds keys that belong in a file on one server, and the address is that server's. The manager leader submits to the node of its own configuration, so every server that can become leader has the address of a node (the same file everywhere is the simple way). The switch is the only setting in the database (`updateLedgerNotarySettings`, off by default). (e) REST (`getLedgerNotary`, `updateLedgerNotarySettings`), alerts `ledgerNotaryStalled`, `ledgerNotaryEquivocation` and `ledgerNotaryRefused`, `kingres-cli ledger notary status|on|off`, and the Notary tab of the console, which says first what the notary does not prove. (f) The transaction is built in `kingresd` without any import of the notary module (CometBFT stays out of `kingresd`); a test of each side pins the same bytes.
- **I-5. No validator-set change by a transaction in this release.** The text of 5.2 allows `rotate_key`, `retire` and a validator-set change; section 23 built none of them and the design recommends a coordinated restart for a change of the set. That stays: the set is the genesis, a change is a restart of every validator with a new genesis, and every verifier refreshes its pin from a channel it trusts (the weak-subjectivity rule of 15 and 24). Reason: a transaction-driven change is the part of a BFT network where a mistake costs the most (a set that halts or that an attacker can reshape), the project's own validators are four, and nothing needs it before the first independent member exists. Not built is therefore stated, not forgotten: the item is "after this release".
- **I-6. Packaging of `kingres-notary` follows I-2** (built: deb, RPM recipe, reproducible build script, test in WSL; the RPM build and a real systemd install are owed) (a package of its own, no key shipped, no start, nothing removed by an uninstall, a hardened unit with `LimitCORE=0`, the licence texts of the third-party modules in `/usr/share/doc`, the upgrade rule that all validators run one rule set); it installs the install of the third-party licence texts of the notary module (`licenses/`) that the witness has not.
- **I-7. What is still owed in layer 2.** (a) The epoch of a log in the notary: after a restore the old log is closed by a `close` transaction with the closing statement the publisher signed, and the successor is registered by the members; the publisher does not send either yet (the closing statement goes to the witnesses only). (b) The `notary_policy` of the trust file as a download (the pin of the validator set needs the node's validator set, which the proof carries, and the decision who may pin it). (c) The network tests with more than four validators, a partition, a validator that double-signs and state sync over a real network, and the cluster test with a real `kingresd` that submits (they need a cluster lane and the project's validators). (d) The independent review of the whole ledger part.
- **I-8. The `notary_policy` of the trust file as a download (replaces I-7 (b); decided by recommendation, to be confirmed by the owner).** `getLedgerTrustFile` gains the optional query parameter `notaryPolicy` (default false), as I-1 did for the witnesses: a parameter and not a new default, so the file auditors pin does not change under them. With `true` the server adds the member `notary_policy` after the members before it (the witness policy comes first when both are asked for). **Where the set comes from:** the validator set and the chain id of the newest stored registration proof of an active aggregate log (`kingres_cp.ledger_notary_proof`), read from the system database, so any server can answer and the notary is not asked. The proofs of all active aggregate logs must name the same chain and the same set (the order is free); otherwise the answer is 409 `conflict`, as it is when no usable proof is stored yet (a proof whose set the verifier would refuse to pin, such as a zero power, a repeated or small-order key, is not used). 422 `unsupported_operation` on a server without the notary. **Values:** `pinned_at` is the time of the download, `trust_period` 720 hours, `max_notary_age` 24 hours, `independent_of_log_operator` false, no `operator` and no validator names (the notary does not know them); an operator who wants other values edits the file, as the verifier README says for the witness policy. **Who may pin, the open question of I-7 (b), answered:** the download is the operator's statement and never a source of first trust, the same rule as the trust file itself and the witness policy. A set taken from a proof that the cluster's own notary produced says nothing about whether those validators are independent of the operator; an auditor who needs protection from the operator takes the validator set from a channel of his own (the weak-subjectivity rule of 15 and 24) and uses this file only as a convenience for a cluster he already trusts. The note of the operation and the CLI help say so. Not built with it: a console button (the Notary tab shows the status; the download of the file with the member is the API and `kingres-cli ledger trust-file --with-notary-policy`). Built in `internal/ledgernotary/policy.go`, tests in `policy_test.go`, `httpapi/ledger_trustfile_policy_test.go` and a verifier test that the member written this way is read.
- **I-9. The epoch of a log at the notary (replaces I-7 (a); decided by recommendation, to be confirmed by the owner).** I-7 (a) said the successor is registered by the members. The registry says otherwise (`decideClose`, `checkConfig`): a `close` transaction creates the successor itself, from the successor **declared in the configuration of the old log when the members registered it**, and it refuses a successor that is already a log of the registry; a registered configuration is never changed (`the origin is already registered`). So the work of `kingresd` is two transactions, built in `internal/ledgernotary/close.go`: (1) for an aggregate log that the epoch start closed (its row holds the signed closing statement) and that the notary knows and has not closed, bring the registered head to the head the statement names (the checkpoint at that size, with the consistency proof from the registered head, the same submission as for any log, since a frozen log submits nothing while the start is under way); (2) send the statement as `{"v":1,"kind":"close","note":...}` (the spelling is pinned in `kingresd` and in the registry's own test). Before the closing, a notary head that is larger than the closing head, or another root at that size, is shown (`ahead`, `diverged`, the alert `ledgerNotaryEquivocation`) and nothing is sent. The closing runs before the active logs are read in the same pass, so the successor is known when its first checkpoint is submitted. **What is shown:** a closed log shows in the status only while its closing is under way or refused (phase `behind` with the refusal text; after ten minutes `ledgerNotaryRefused`); once the notary has closed it, it shows nothing; a closed log the notary never knew is ignored; no contract change (the phases are the existing ones). **The consequence for the operator, recorded in the operator guide:** the members must declare the next origin as a successor when they register a log (`nextOrigin` is known in advance from `getLedgerAggregateEpoch`); a log registered without it cannot be closed at the notary and its successor must be registered as a new log. Why not more: kingresd holds no member key, so it never registers a log, and a registry without a declared successor stays a decision of the members. Not built: a console hint for the 403 refusal beyond the text, the cluster test of a restore with a real notary (owed, needs the cluster lane).
