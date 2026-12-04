<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# K21-C3: the refresh of peer addresses (design note)

Status: design note, 2026-12-01. Not built. Part of phase 21 and of release 0.3.0 (K-b); it is built in a round that has cluster tests, because its failure mode is a cluster whose servers refuse each other. It adds to [kubernetes-phase21.md](kubernetes-phase21.md), rule K3 and failure 9, and does not replace them.

## The problem, from the code

`ApplyTrust` resolves the server id of every peer with the system resolver (`resolveCIDRs`, `internal/cluster/member.go`) and writes `hostssl all all <cidr> cert map=kingres_nodes` and the same for `replication` into `pg_hba.conf` (`internal/instance/trust.go`). It runs only inside the membership tasks (`server.add`, `server.remove`, the instance creation of a new server) and on the receiving side of the leader's `trust` call. Nothing re-resolves later. A pod that is rebuilt gets a new IP address, so every other server's `pg_hba.conf` lists an address that now belongs to nobody, and the new address is refused: standby replication and the node connections of `kingres_shard` to and from that server fail until an unrelated membership change happens. `resolveCIDRs` also returns one error for the whole request when one name does not resolve, which a pod that is being rescheduled makes normal.

## The change

A loop, off unless the setting `orchestrator` (already in `kingresd`) is `kubernetes`; then every `peer-address-refresh` (default 5 s when `orchestrator` is `kubernetes`, 0 = off otherwise; 5 s to 1 h). On any other deployment nothing runs and nothing changes: a loop that widens a `hostssl ... cert` list as DNS changes is a change of behaviour for clusters whose names resolve to several or changing addresses.

1. **What it resolves.** The names already in the recorded trust of the local instance, plus the server's own id. Not the list of active servers: a server that is pending in a `server.add` keeps the addresses the task wrote.
2. **Per peer.** Each name is resolved on its own. A name that does not resolve keeps the addresses recorded for it; it is neither dropped nor does it stop the others. A name that resolves to no address is the same as one that does not resolve.
3. **Sets, not lists.** Addresses are compared as sets after sorting; a different order of records changes nothing and writes nothing.
4. **Under the lock of `ApplyTrust`,** so that it cannot interleave with the leader's `server.add` or `server.remove`. When a membership task holds the lock, the refresh waits for the next tick.
5. **Reload, never restart.** The `pg_hba.conf` of each instance is rewritten and reloaded; no instance is restarted and no connection is dropped by the refresh.
6. **Once before the instances start,** so that a server that restarted with a new address of a peer does not start with stale rules.
7. **A notification.** A starting server tells its peers to refresh at once (`POST /peers/refresh` on the internal API, no payload, mutual TLS, peers only). The window in which a rebuilt pod is refused everywhere is then one lookup, not one interval plus the cluster DNS cache. A peer that answers 404 (an older version) is ignored; the route is additive and does not change `internalVersion`, because a bump would make the release not rolling (phase 19, Q18). A lost notification costs the interval plus the DNS cache, about a minute; `StandbySyncGrace` is 30 s, after which a group commits without its standby, which the guide says (a pod restart can end a standby's synchrony, as a package restart does).
8. **Logging.** A change is logged at info level with the server id and the number of addresses, no addresses.

## What must not happen

- A resolver answer that an attacker controls widens the trust. The rule is `cert`: an address is only a filter and the peer must still present a certificate signed by the cluster CA (Th4, Th14, Th15 of the design). The refresh adds no trust that the certificate does not already require.
- A transient empty answer must not remove a peer (rule 2).
- The loop must not run while the node is uninitialized or has no recorded trust.
- A slow resolver must not block the lock for long: each lookup has a timeout of one tick, done before the lock is taken; only the comparison and the write are under the lock.

## Tests (the round with cluster tests)

Unit, no cluster: a resolver that changes its answer; a name that stops resolving; the same set in another order writes nothing; a pending server keeps its addresses; the lock is taken for the write only; the setting at 0 and `orchestrator` `none` run nothing; the notification handler ignores a caller that is not a peer. Multi-process (`clustertest`, both majors): replace the address of one server (a second loopback address with the name re-pointed) and see replication and the node connections recover within the interval; the same with the notification dropped; one name that does not resolve; a `server.add` running at the same time. On kind: T1, T2 of the design. Spike S1 first, on the unchanged image, to record the failure.

## Where it touches other lines

`cmd/kingresd/main.go`, `internal/cluster/member.go`, `internal/instance/trust.go`, `internal/config` (one setting) and the internal API route table: the same files that phases 19 and 20 edit. It is merged early as a small independent change, off outside Kubernetes.

## Notes from the re-check (2026-11-30)

- **Crash safety.** Before a rewrite of `pg_hba.conf` the manager writes a marker (`hba-reload-pending`, next to the recorded trust); the marker is removed only after a reload went through. A failure of a later instance, a failed reload or a kill of kingresd between the write and the reload therefore leaves the marker, and the next pass reloads even when no address changed. The node rules of `pg_hba.conf` are written between two marker lines (`# kingres-nodes-begin ...` and `# kingres-nodes-end`) and the refresh replaces whatever lies between them with the block for the current addresses; it never matches on an old address. Any state of the file therefore converges in one pass: a kill between the write of the file and the write of the record, a peer that moved twice meanwhile, foreign text between the markers. A begin marker without exactly one end marker after it (missing, repeated or reversed) is refused with an error and nothing is written to any file, so a rule that a person wrote after the begin marker is never swallowed. A file of an older kingresd has no markers: its managed lines (`hostssl all|replication all <net> cert map=kingres_nodes`) are replaced by one marked block at the place of the first, with a warning in the log (no addresses in it); a file with neither the markers nor such a line is refused as one this code does not know.
- **Triggers.** Any member may send `POST /internal/v1/peers/refresh`; passes start at least one second apart, and triggers that arrive meanwhile are one (none is lost, a peer that restarted is always looked at).
- **Standby instances** are not rewritten here: the standby agent copies the access rules from the primary instance to each running standby (`SyncAccess`) at every round (`Agent.Tick`), so a standby follows within one round after the primary instance was reloaded.
- **Lookups before the lock.** The names are resolved before `trustMu` is taken; a membership task that applies a trust meanwhile can be overwritten by this pass's older answer until the next pass (5 seconds). It heals itself and is not guarded.
- The loopback-only guard of the setup judges the TCP peer; a forwarded address (K21-C10) is never used for it.
