<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0091: A held primary is confirmed by the other servers before its lease is asked for

- Status: Proposed
- Date: 2026-12-27
- Source: GitHub issue 120 and the review of its first fix; builds on [ha-phase5-part2.md](../design/ha-phase5-part2.md) (6.1) and [ADR 0021](0021-failover-in-kingresd.md).

## Context

A server that was failed over and comes back could start its old primary writable. Two causes: a rebuild that was interrupted left a standby by its role file without `standby.signal`, which was started; and a grantor grants any caller once the lease of the current holder has run out, so an old primary that returned while the new one was down won a majority.

## Decision

1. A directory with the mark of an unfinished copy, or a standby by its role file without `standby.signal` or `recovery.signal`, is never started.
2. A primary that is held back by the fence or the wait marker asks for its lease only after a confirmation, made before the first request. Every member is asked once, at the same time, with its own deadline (`GET /lease/state`: grant records, claims with the term of the role file, cached catalog, member list). Servers that an answer or a record names are asked too. The confirmation fails when
   - fewer than a majority of all members that anyone names answer;
   - a catalog newer than the one the server ran under names another primary for the group;
   - an answering server claims the primary, unless the claim is provably older: a lower term, or the same term while a majority of the grant records name the asking server;
   - a majority of the records do not name the asking server and some member or named holder does not answer, or answers without its claims.
3. A promotion writes into the role file two terms: `term`, the catalog term it started from, as before (the rebuild of a former primary needs it to be older than the catalog, also when the promotion was given up and another server was promoted), and `primaryTerm`, one above, the term the primary has, which the claim of this server carries.
4. A server can be declared lost for one hold: by the operator (`kingresd -declare-lost`, or `-release-map-hold`), or by the resume of a switchover that was rolled back before the promotion call. It is left out only while it does not answer. The declaration ends with the next round that wins the lease, with any new hold or hand-over, and with a newer catalog term.
5. When in doubt the server stays held. The reason is in the log of `kingresd`, and `/readyz` of a server whose first instance is held says that a primary is held back.

## Safety argument

Let B have promoted group g after A was its primary. B wrote its role file (primary, a higher term) and obtained the grants of a majority before it promoted. A starts only if a majority answers and either (a) a majority of the records name A, or (b) every member and named holder answered.

- (a): the two majorities share a server R. R granted B. R names A again only if A asked and was granted after that, which needs an earlier confirmation; by induction on the first such request there is none. A release can remove R's record but cannot make it name A. So (a) does not hold when the member count is right. The member list is the union of what A and the answering servers list, and a newer catalog or a higher claim refuses A even when the count is wrong.
- (b): B answered and either claims the primary with a higher term, or it no longer runs as a primary, or it was removed from the cluster after its groups were moved.

Of two old holders that come back together only the newer one can pass, because the older one sees a higher claim, and the newer one ignores a lower one.

The argument does not cover: a server declared lost that is not lost (the operator's word); a promotion made by hand outside `kingresd`; data directories restored or copied by hand.

## Rolling upgrade from 0.5.6 to 0.6.0

- A 0.6.0 server asking 0.5.x servers gets records but no claims. It passes only when a majority of the records name it, which is the case for an ordinary restart. After a failover it may stay held until the other servers run 0.6.0.
- A 0.5.x server asks nobody. **A 0.5.x server that returns can still start a stale primary** exactly as before; a 0.6.0 grantor does not refuse it. The protection is complete for a returning server only once that server runs 0.6.0.
- A role file written by 0.5.x has no `primaryTerm`; its claim has `term`, one lower than the term of its primary. A later promotion still has a strictly higher catalog term to start from, so it is never provably older than the earlier one. Two claims can then be equal: the one a majority of the records names passes.
- Downgrade: the new fields and files are ignored by 0.5.x.

## Consequences

- A normal restart of a primary, of all servers, and a single server behave as before.
- A held primary whose records are not current waits for every server. A server that is gone for good then needs the operator's declaration, or a failover to another standby.
- A role file that still says primary on a server that is not rebuilt yet can hold another server back until the rebuild, when the records do not decide.
- The manager leader raises the alert `primaryHeldBack` from the `held` list that every server answers in `GET /lease/state` (a held server often cannot write to the system database). A server that does not answer keeps its alert. While the held primary is the one of the map group there is nowhere to store it: the log and `/readyz` say it.

## Alternatives considered

- Trusting a majority of grants alone: the fault of issue 120.
- A check by the 0.6.0 grantor, refusing an ordinary lease request when its cached catalog names another primary at a newer term than the requester can show. It would protect against a returning 0.5.x server, but it is not clean. `POST /lease/grant` carries no term and no mark of a failover, so a stale 0.5.x primary cannot be told from the plain requests of a fence holder or of a new holder in a failover driven by 0.5.x, and refusing those breaks failovers during a rolling upgrade. The cached catalog follows only while the instances of the grantor replicate, and can be long behind or ahead after a failover of the map group or a switchover that was rolled back; a grantor that is wrong would refuse, and so fence, a correct primary. A 0.6.0 requester already checks itself.
- A term or ballot in the grant protocol: stronger, but it changes the lease protocol and does not work with 0.5.x grantors.
