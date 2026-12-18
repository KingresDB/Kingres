// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Remedies of the area: Servers, shard groups, replication, failover, rebalance, shards and the dashboard.
import type { Remedy, RemedyMap } from './types'

/** Stop the run first: nothing about servers, groups or failover can change while a rebalance runs. */
export const stopRebalance: Remedy = {
  label: 'Stop the rebalance',
  to: { name: 'rebalance' },
  op: 'stopRebalance',
}
/** Empty the server first (its buckets move away), which also removes it when asked. */
export const drainServerFirst: Remedy = {
  label: 'Drain the server first',
  to: { name: 'servers' },
  op: 'drainServer',
}
export const returnServerToService: Remedy = {
  label: 'Return a server to service',
  to: { name: 'servers' },
  op: 'updateServer',
}
export const addServerRemedy: Remedy = {
  label: 'Add a server',
  to: { name: 'servers' },
  op: 'addServer',
}
export const lowerReplicaCount: Remedy = {
  label: 'Lower the replica count',
  to: { name: 'replication', hash: '#rc-h' },
  op: 'updateClusterSettings',
}
export const seeGroups: Remedy = {
  label: 'See the standbys of the groups',
  to: { name: 'replication' },
  op: 'getReplicationTopology',
}
export const followFailover: Remedy = {
  label: 'Follow the failover',
  to: { name: 'replication', hash: '#failover-top' },
  op: 'getFailoverStatus',
}
export const moveServersOfGroup: Remedy = {
  label: 'Move its servers to another group',
  to: { name: 'servers', hash: '#server-groups' },
  op: 'updateServer',
}
export const startRebalanceRemedy: Remedy = {
  label: 'Start a rebalance',
  to: { name: 'rebalance' },
  op: 'startRebalance',
}

/** The lease duration and margin are parameters of the configuration; an administrator makes them equal. */
export const equalLeaseSettings: Remedy = {
  label: 'Make the lease settings equal',
  to: { name: 'configuration' },
  op: 'applyConfigChange',
}

/** A failover (and a rebalance) waits until every server runs the same version. */
export const finishUpgrade: Remedy = {
  label: 'Finish the upgrade',
  to: { name: 'upgrade' },
  op: 'getUpgradeStatus',
}

export const clusterRemedies: RemedyMap = {
  rebalance_in_progress: stopRebalance,
  server_owns_buckets: drainServerFirst,
  no_receiving_server: returnServerToService,
  replicas_cannot_be_kept: lowerReplicaCount,
  group_degraded: seeGroups,
  no_replica_available: seeGroups,
  failover_in_progress: followFailover,
  server_group_not_empty: moveServersOfGroup,
  lease_settings_differ: equalLeaseSettings,
  version_mismatch: finishUpgrade,
}
