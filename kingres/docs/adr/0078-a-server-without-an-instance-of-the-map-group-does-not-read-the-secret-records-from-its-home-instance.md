<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0078: A server without an instance of the map group does not read the secret records from its home instance

- Status: Accepted (decided on the recommendation of the implementer, as the owner allowed for 0.4.0)
- Date: 2026-12-08
- Source: ADR 0067 (the shared credential store), design 7.2 (d); the cluster test `TestAPublicKeyRepositoryRefusesTheOperationsThatReadItsBackups`.

## Context

The receiver of a pushed secret checks the record in `kingres_cp.secret_ref` of the system database. Only the primary of the map group (group 0) writes that table; a standby of group 0 has the rows by replication. In a three-server cluster with one group per server, the third server runs the primary of its own group and a standby of another group, and nothing of group 0. Its home instance has the database `kingres_system` and the table, but empty. The reader fell back to the home instance, found no row and refused every push with `422 no_record`, for ever (a push of a public-key backup repository, kind `backup.repokey`, audience all servers). The existing answer for a server that cannot read the records by design, `ErrRecordsNotHosted`, was only given for a missing database or table, which this server does have.

## Decision

`cluster.Service.MapGroupCopyConn` answers `ErrNoMapGroupInstance` when the server runs no instance that is, or may be, of group 0 (no primary, no standby of it, no unfinished copy, no instance of unknown group or unreadable role). `ops.asSystemCopy` turns it into `credsvc.ErrRecordsNotHosted`, and the receiver then lets "the other checks stand": the leader's fence (term), the audience, the kind, the binding form and the generation. Every other case keeps the old route (primary: its own database; finished standby of group 0: that copy; uncertain: the home instance, so that a server whose roles are not clear yet still refuses with `no_record` and is retried).

## Alternatives

- Read the record from the map group primary over the network: a new internal call, a new trust path and a dependency of every push on the leader's database; the receiver already trusts the fenced leader that sends the push. Not chosen for this fix; it can be added later behind the same sentinel.
- Skip the check in the leader: weaker for the servers that can read the record.

## Consequences

A server without the map group accepts a push without checking the record binding digest; the binding is still checked against the kind's canonical form and the generation against the store. Servers that hold a copy of group 0 keep the full check.
