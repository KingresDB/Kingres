<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Phase 18, task 2: a recorded run against the public OpenTimestamps calendars

Status: designed and built 2026-12-06 (branch `p18-task2`, for 0.4.0). The first recorded run was submitted on 2026-12-06; its status is in "The run of 2026-12-06" below.

Sources: [../architecture.md](../architecture.md) phase 18 (the gap "anchoring to RFC 3161 authorities and to OpenTimestamps was tested against local fakes only", decision L1), [ledger-phase7.md](ledger-phase7.md) (step 10, 6.5, 6.7, 7.1), [../adr/0059-the-server-checks-its-own-anchors-and-audits-its-own-publication-and-says-what-that-does-not-prove.md](../adr/0059-the-server-checks-its-own-anchors-and-audits-its-own-publication-and-says-what-that-does-not-prove.md) (task 1), and the documentation of package `ots` (`control-plane/internal/anchor/ots/doc.go`).

## 1. What the task is and what it is not

Phase 7 built anchoring: the OpenTimestamps target submits the digest of an aggregate checkpoint to public calendars, upgrades the proof later, and keeps the evidence; the standalone verifier checks a Bitcoin attestation offline against a block header the auditor supplies. All of it was tested against fakes written by the same people from the same description of the format. Task 1 (0.2.1) made the server check its own anchors. Task 2 closes the gap that remains: **does the library talk to the real calendars, do the real calendars answer what the library expects, does a real proof reach Bitcoin, and does the independent verifier accept it.**

Decision L1 (owner, 2026-11-29): the real-authority run uses **only the public OpenTimestamps calendars**. No RFC 3161 authority is used for now; RFC 3161 stays tested against the local fake only, and the documents keep saying so.

Not in this task: running the real calendars in CI (there is no CI: GitHub Actions are not used; see section 6), an RFC 3161 run, WORM against a real store, a new anchor kind.

The task has two parts that share one tool:

1. a **recorded run**: random test digests are submitted through the product's own target to the public calendars, upgraded after Bitcoin confirmation, and verified offline; the proofs, the evidence and the times are saved in the repository;
2. the **refresh of the table of real block headers** of package `ots`, which the daemon has warned about since 0.3.0 ("older than a year: extend it at the next release"), done from at least two independent public sources and recorded.

## 2. What a recorded run is

A run is a directory with a manifest and the files below. It is made by `kingres-ots-run` (section 3) and lives in the repository under `kingres/docs/evidence/ots-run-<date>/`.

```
run.json                  the manifest: tool, creation time, calendars, header sources, one entry per digest with its state and a history of events (time, what, state, note)
notes/<id>.txt            the signed note whose digest is stamped (a synthetic checkpoint)
receipts/<id>.json        the receipt of the target: state (submitted, claimed or anchored) and the evidence object, in the form the control plane stores
proofs/<id>.ots           the detached .ots file (OpenTimestamps format) built from the evidence; pending until confirmation, then with the Bitcoin attestation
headers.txt               the block headers the run used, cross-checked (section 4), one line "height id header" each
header-sources.json       for each of those heights, what every source answered and when
```

How a run goes:

1. **Submit.** For each of N digests (default 2, at most 16) the tool builds a note of the shape of a checkpoint of a log (origin `kingres.invalid/ots-run/<run>-<id>`, a size, a random 32-byte root, a signature of a key made for that note only) and passes it to `ots.Target.Submit` with the four public calendars (`alice.btc.calendar.opentimestamps.org`, `bob.btc.calendar.opentimestamps.org`, `finney.calendar.eternitywall.com`, `ots.btc.catallaxy.com`). The digest is the SHA-256 of the three-line checkpoint text, exactly as the product forms it, so the whole path of the product is run (payload checks, the calendar client, fragment parsing and limits, the evidence encoding). **Only random bytes leave the machine**: the root and the key are random, nothing of the project is in the note. The proof is saved at once as a pending file and the receipt as `submitted`.
2. **Wait.** A calendar aggregates digests and commits them in a Bitcoin transaction; the confirmation is normally some hours after the submission (the calendars batch, then a block must be mined and the calendar must see it). The product waits the same way: its first upgrade attempt is after 10 minutes and it keeps trying for up to 7 days.
3. **Upgrade.** `kingres-ots-run upgrade` calls `ots.Target.Upgrade` for every entry that is not anchored. The target asks each calendar for the pending commitment, merges what it gets, and checks each Bitcoin claim against the block header from the header source. The header source of the tool is the cross-check of section 4: a claim is called `anchored` only when two independent sources returned the same header and it matches. Each upgrade is an event of the entry; the proof file is rewritten every time (a pending proof is a valid file for the reference client's `ots upgrade`).
4. **Verify offline.** `kingres-ots-run verify` and `kingres-verify ots` (section 5) read only files of the run and a table of headers, and fetch nothing.
5. **Commit.** The directory is committed as it is. The evidence is the files, not a report about them: anyone can run the verification again on the committed files.

What a run proves, and what it does not: it shows that the library's requests are accepted by the real calendars, that their answers parse under our limits, that a real proof tree (with the calendars' real operations) is computed identically by the product's code and by the verifier's independent code, and that the merkle root at the end of the tree is the merkle root of a real Bitcoin block header that two public explorers agree on. It does not show that the header is on the best chain (a work check only, as the verifier says) and it says nothing about the calendars' behaviour beyond the days of the run; a calendar that is down or changes its API will be seen by the next run, not by this one.

## 3. The tool

`kingres/control-plane/cmd/kingres-ots-run` (Go, the module of the control plane; the library is `internal/otsrun`). Four commands:

| Command | What it does |
|---|---|
| `submit -dir DIR [-n 2] [-calendar URL ...] [-source URL ...]` | starts a run: N random digests through the product's target to the calendars; writes the manifest, the notes, the receipts and the pending proofs |
| `upgrade -dir DIR` | upgrades every entry that is not anchored (one pass; run it again later); records each pass as an event; writes `headers.txt` and `header-sources.json` for the heights it checked |
| `verify -dir DIR -table FILE [-table FILE ...]` | offline check of every proof against the tables (the run's own `headers.txt` is read by the check, see below); exit 0 all verified, 1 a failure, 3 some entry is still pending; the run's own `headers.txt` is read by the check itself and a row counts only when `header-sources.json` holds at least two answers from distinct hosts with the same id and header, none that differ, and the header passes the work rule of its height (`CheckHeaderAt`); an entry is verified only when every Bitcoin attestation it holds matched, and a submission that failed is reported as failed |
| `headers -table FILE [-go claims.go] [-record FILE] [-depth 144] [-height N ...]` | the refresh of the table of real headers (section 4) |

The run needs nothing but the Go toolchain and network access to the calendars and to the explorers. No credentials are used or stored. `submit` and `upgrade` are the manual step of a release: the tests of the repository never touch the network.

## 4. The table of real block headers, and how it is refreshed

**What the table is.** `control-plane/internal/anchor/ots/testdata/headers.txt` holds lines `<height> <block id> <80-byte header, hex>` of real blocks of the main chain; `var checkpoints` in `claims.go` holds, for the same heights, the time field and the bits field. The package takes from it (a) the earliest and latest height a digest can be attested at (`HeightBounds`) and (b) the work floor of a claimed header (`MaxTargetAt`: the target of the nearest earlier row times a slack of 16). Both depend on the **newest** row: the floor is the difficulty of that block divided by the slack, whatever the difficulty is when the claim is checked, so a table that is not extended gets weaker every year. The daemon warns when the newest row is older than a year.

**The rule.** No header enters the table from one source. A header is accepted only when **at least two independent public explorers return the same 80 bytes for the same height**, and in addition:

- the header hashes (double SHA-256, reversed) to the block id the source named;
- a source that answers something different from another is not outvoted: **the refresh stops with an error** (somebody is wrong, a person must look);
- every row already in the table is cross-checked again by the same rule and a row a source contradicts stops the refresh; the table is never silently changed, only extended;
- the record of every question and every answer is saved.

**The sources.** Three public Esplora-compatible APIs run by different operators: `https://blockstream.info/api`, `https://mempool.space/api` and `https://mempool.emzy.de/api`. A source that is down is recorded and ignored; fewer than two answers is an error. They are options (`-source`), so a fourth source of another kind can be added by an adapter without changing the rule.

**The procedure** (a duty of every release; it takes a minute):

```
cd kingres/control-plane
go run ./cmd/kingres-ots-run headers \
    -table internal/anchor/ots/testdata/headers.txt \
    -go    internal/anchor/ots/claims.go \
    -record ../docs/evidence/ots-headers-<date>.json
go test ./internal/anchor/ots
```

The command asks every source for the best height, takes the lowest, adds the block **144 blocks below it** (a day: deep enough that no source shows another block there), cross-checks all rows, rewrites `headers.txt`, rewrites the table `var checkpoints` in `claims.go` from the headers (so the Go table and the file cannot differ; a test compares them), and writes the record. Then the three statements that carry the date (`doc.go`, `testdata/SOURCES.txt`, the CHANGELOG) are updated by hand, and the tests that pin the newest row are derived from the table, not from a number (the two that did were changed in this task).

**The refresh of 2026-12-06.** Added the row at height 978834 (block time 2026-12-05); the six older rows were cross-checked again and are unchanged. The record is [../evidence/ots-headers-2026-12-06.json](../evidence/ots-headers-2026-12-06.json): the three sources, their best height at the time, and the answer of each for each of the seven heights. The warning of the daemon no longer fires; the release duty stays: refresh at every release.

**The refresh of 2026-12-11 (release 0.4.0).** Added the row at height 979550 (block time 2026-12-10); all three sources answered and agreed, and the seven older rows are unchanged. The record is [../evidence/ots-headers-2026-12-11.json](../evidence/ots-headers-2026-12-11.json). The daemon warns again after 2027-12-10. One test had pinned the checkpoint below the newest to block 912095; it now takes it from the table.

**The refresh of 2026-12-14 (release 0.5.0).** Added the row at height 979992 (block time 2026-12-13); all three sources answered and agreed, and the eight older rows are unchanged. The record is [../evidence/ots-headers-2026-12-14.json](../evidence/ots-headers-2026-12-14.json). The daemon warns again after 2027-12-13.

**What the refresh does not do.** It does not say the header is on the best chain, only that independent sources agree and the work is real; the table is a set of facts of the public chain, as the package already documents.

## 5. Verification offline, by two implementations

- `kingres-ots-run verify` uses the **product's** code (package `ots`: `ParseFile`, `CheckAgainstHeader`).
- `kingres-verify ots --proof F.ots (--digest HEX | --file F) --headers TABLE [--btc-header H:HEX]` is a new command of the **verifier**, which shares no code with the product (it uses `otsproof`, written from the description of the format). It reads a detached `.ots` file, recomputes every operation from the digest, and checks each Bitcoin attestation against the header the auditor supplies (a table of lines like `headers.txt`, each line checked for its work and its id, or `--btc-header`). Exit 0 verified; 1 the digest, the merkle root or a header is wrong; 3 nothing proved yet (only pending attestations, or no header for the height). The command also checks what the reference client writes, so a proof of the run can be checked with `ots verify` of the reference client as a third opinion, which the evidence notes if it was done.

A run is complete when both implementations accept every proof and agree on the heights and the merkle roots.

## 6. Reproduction without CI

GitHub Actions are not used (project rule), so nothing here runs on a schedule. The run is reproduced by hand, and the committed directory makes the **verification** repeatable by anyone without a network:

```
cd kingres/control-plane
go run ./cmd/kingres-ots-run verify -dir ../docs/evidence/ots-run-2026-12-06 -table internal/anchor/ots/testdata/headers.txt
cd ../verifier
go run ./cmd/kingres-verify ots --proof ../docs/evidence/ots-run-2026-12-06/proofs/e01.ots \
    --digest <the digest of e01 in run.json> --headers ../docs/evidence/ots-run-2026-12-06/headers.txt
```

(The note is in `notes/`; the digest is the SHA-256 of its three-line text, which `kingres-ots-run verify` recomputes.) A test of the repository, `TestRecordedRunStillVerifies`, runs the verification of the committed run in every build, so the evidence cannot rot unnoticed; the live run is never part of a test.

To repeat the **live** run (a release duty only when the library's calendar code changed, and once a year otherwise): `submit`, wait some hours, `upgrade` (repeat until all entries are anchored), `verify`, commit the directory under a new date. The record keeps old runs; a run is never edited after its commit except by `upgrade`, whose events are appended.

## 7. Tests

- Unit tests with fixtures and fakes (`internal/otsrun`): the table parser and its refusal of a changed or repeated row; the cross-check (two agree, one down, two down, one lying, a header whose hash is not the id named); the refresh (a row added, a contradicted row stops it, one source is not enough, no best height); the rewrite of the Go table; a run against a local fake calendar (the manifest, the notes, the digest equal to the SHA-256 of the note, the pending proofs, a second run refused in the same directory, a proof of another note failing).
- `kingres-verify ots` (`verifier/internal/cli`): the real proof of the recorded run (when it is confirmed), a changed digest, a wrong merkle root, a header that is not mined, a pending file (status 3), a missing header (status 3), the usage errors.
- The recorded run itself (`TestRecordedRunStillVerifies`): the committed files verify by both implementations.
- The live run is a manual step, as above.

## 8. The run of 2026-12-06

Submitted 2026-12-06 05:59 UTC: three digests (`e01` to `e03`), each accepted by all four calendars (state `submitted`, four fragments each). Upgrade passes every 15 minutes for the first hours (until 06:45 UTC) got 404 (not yet) from every calendar, as expected; a calendar commits to Bitcoin in batches, so the confirmation takes some hours (sometimes more than half a day).

**Status: confirmed.** The run was submitted on 2026-12-06 at 05:59 UTC and all three digests (e01 to e03) are anchored in block 978980 (id 0000000000000000000147e81c1158768af0ae8acfb3a2c2df2b4c32bc231316, block time 2026-12-06T06:08:29Z). The committed proofs verify offline: `kingres-ots-run verify` says verified for each entry (exit 0), and the independent `kingres-verify ots` says VERIFIED for each proof against the run's own `headers.txt` (blockstream.info, mempool.space and mempool.emzy.de returned the same header; their answers are in `header-sources.json`). `TestRecordedRunStillVerifies` demands `verified`. The passes of the run are events in `run.json` of the evidence directory.

## 9. Open points

None for the owner. Noted: (1) a fourth header source of another kind (a node's RPC, a different API) would make the cross-check stronger than "two explorers"; (2) the reference client's `ots verify` was not part of the run, because it is not part of the project's toolchain; the proofs are in its format and can be given to it.
