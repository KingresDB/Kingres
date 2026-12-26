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
3. A promotion writes into the role file the term it leads to, one above the catalog term it started from.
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
- A promotion made by 0.5.x wrote the old term. Two holders can then have the same term: the one a majority of the records names passes.
- Downgrade: the new fields and files are ignored by 0.5.x.

## Consequences

- A normal restart of a primary, of all servers, and a single server behave as before.
- A held primary whose records are not current waits for every server. A server that is gone for good then needs the operator's declaration, or a failover to another standby.
- A role file that still says primary on a server that is not rebuilt yet can hold another server back until the rebuild, when the records do not decide.
- No alert is raised for a held primary: a new alert kind is a change of the REST contract.

## Alternatives considered

- Trusting a majority of grants alone: the fault of issue 120.
- A term or ballot in the grant protocol: stronger, but it changes the lease protocol and does not work with 0.5.x grantors.
