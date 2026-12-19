// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Help for the cluster pages: dashboard, servers, replication, rebalance, shards, this server, tasks, alerts, logs.
import type { HelpDoc, HelpMap } from './types'

const OPERATOR: HelpDoc = { label: 'Operator guide', file: 'operator-guide.md' }
const OP_SERVERS: HelpDoc = {
  label: 'Adding and removing servers',
  file: 'operator-guide.md',
  anchor: '3-adding-and-removing-servers',
}
const OP_REBALANCE: HelpDoc = {
  label: 'Rebalance',
  file: 'operator-guide.md',
  anchor: '4-rebalance',
}
const OP_FAILOVER: HelpDoc = {
  label: 'Failover and switchover',
  file: 'operator-guide.md',
  anchor: '6-failover-and-switchover',
}
const OP_WATCH: HelpDoc = {
  label: 'Keeping watch',
  file: 'operator-guide.md',
  anchor: '10-keeping-watch',
}

const help: HelpMap = {
  dashboard: {
    purpose: [
      'The Dashboard shows the health of the whole cluster at a glance: how many servers and databases there are, which alerts are open, which tasks run, and the load of the last hour.',
      'It is a starting point: every card links to the page where the matter is handled.',
    ],
    before: [
      'The charts need the cluster role kingres_stats or higher. Cards that need a higher role are left out for a lower one.',
    ],
    tasks: [
      {
        title: 'Find out why the cluster is not healthy',
        steps: [
          'Read the Cluster health card first; it names what is wrong.',
          'Open the Open alerts card and choose "View alerts" to see each condition.',
          'Check Under-replicated buckets, Unavailable buckets and Manager leader below the cards.',
        ],
        links: [{ label: 'Alerts', to: { name: 'alerts' } }],
      },
      {
        title: 'Create your first database',
        steps: ['Choose "Create database" at the top right.', 'Fill in the form and confirm.'],
        links: [{ label: 'Databases', to: { name: 'databases' } }],
      },
      {
        title: 'Look at a running task',
        steps: [
          'Find it under Recent tasks, or choose "View tasks" on the Running tasks card.',
          'Open it with "Details" on the Tasks page.',
        ],
        links: [{ label: 'Tasks', to: { name: 'tasks' } }],
      },
      {
        title: 'Run a query',
        steps: [
          'Choose "Query workbench" at the top right (shown only to a role that may run queries).',
        ],
        links: [{ label: 'Query workbench', to: { name: 'workbench' } }],
      },
    ],
    terms: [
      {
        term: 'Bucket',
        meaning: 'One hash slice of a sharded table. Buckets are spread over the servers.',
      },
      {
        term: 'Under-replicated',
        meaning: 'A bucket that has fewer standby copies than the cluster is set to keep.',
      },
      { term: 'Manager leader', meaning: 'The server that currently runs the cluster metadata.' },
      {
        term: 'Auto-failover',
        meaning:
          'The cluster promotes a standby by itself when a primary is lost, when it is switched on in Settings.',
      },
    ],
    learnMore: [OP_WATCH, OPERATOR],
  },

  servers: {
    purpose: [
      'Servers lists every server in the cluster with its status, instances, buckets, load, version and certificate date.',
      'Here you add a new server, move work off a server, fail over, change a weight, or remove a server. Server groups are managed at the bottom of the page.',
    ],
    before: [
      'Add server needs the kingres_admin role. Fail over, Drain, Weight, Remove and Restore preferred primaries need kingres_ops. Without the role the button is disabled and says which role it needs.',
      'A new server must already run KingresDB and have a setup token. Remove works only for a server that holds no bucket copy: drain it first.',
    ],
    tasks: [
      {
        title: 'Add a server',
        steps: [
          'Choose "Add server".',
          'Under "Where it is" enter "Server address" (host:port of the new server\'s panel port) and "Setup token of the new server".',
          "Check the fingerprint step against the one shown on the new server's own page, This server.",
          'Under "Where it belongs" choose its group and choose "Add server".',
          'Run a rebalance afterwards so the new server receives buckets: adding and rebalancing are two steps.',
        ],
        links: [{ label: 'Rebalance', to: { name: 'rebalance' } }],
      },
      {
        title: 'Take a server out of service',
        steps: [
          'Open the actions menu of the server row (the label reads "Actions for server ...").',
          'Choose "Drain" and confirm with "Drain server": its buckets move to other servers.',
          'When the Tasks page shows the drain as done, choose "Remove" and confirm with "Remove server".',
        ],
        links: [{ label: 'Tasks', to: { name: 'tasks' } }],
      },
      {
        title: 'Fail over a server',
        steps: [
          'Choose "Fail over" in the row (or in its menu).',
          'Read the plan the dialog shows, choose graceful or hard, and confirm.',
          'Afterwards "Restore preferred primaries" at the top gives each group back to its preferred server.',
        ],
      },
      {
        title: 'Change how much a server gets',
        steps: [
          'Open the row menu and choose "Weight".',
          'Enter the new weight and save; the next rebalance uses it.',
        ],
      },
      {
        title: 'Group servers (racks, zones)',
        steps: [
          'Scroll to Server groups and choose "Create server group".',
          'Open the server and choose the group under "Server group", then save.',
        ],
        links: [{ label: 'Server groups', to: { name: 'servers', hash: '#server-groups' } }],
      },
    ],
    terms: [
      {
        term: 'Instance',
        meaning: 'One PostgreSQL process on a server. A server can run several.',
      },
      {
        term: 'Drain',
        meaning: 'Move all buckets and primaries off a server so it can be removed or serviced.',
      },
      {
        term: 'Weight',
        meaning: 'A server with a higher weight receives a larger share of buckets.',
      },
      {
        term: 'Fingerprint',
        meaning: "The SHA-256 of a server's certificate; you pin it when you add the server.",
      },
    ],
    learnMore: [OP_SERVERS, OP_FAILOVER],
  },

  server: {
    purpose: [
      'One server in detail: status, buckets, certificate, the leases of its primaries, its instances and its resources.',
      'It is also where the server is failed over, drained, removed, given a group or its certificates renewed.',
    ],
    before: [
      'Fail over, Drain, Weight and Remove need kingres_ops. Renew now and Revoke certificates need kingres_admin.',
      'Revoke certificates cuts the server off from every other server; the only way back is described in the dialog. Use it only for a lost or stolen server.',
    ],
    tasks: [
      {
        title: 'Put the server in a group',
        steps: ['Under "Server group" choose the group in the "Group" list.', 'Save.'],
      },
      {
        title: 'Move work off this server',
        steps: [
          'Choose "Drain" at the top (or "Drain this server..." under Placement).',
          'Confirm with "Drain server".',
          'Follow the task on the Tasks page.',
        ],
        links: [{ label: 'Tasks', to: { name: 'tasks' } }],
      },
      {
        title: 'Renew a certificate that is about to expire',
        steps: [
          'Look at "Certificate valid until" under Certificate and first contact.',
          'Choose "Renew now" and confirm.',
        ],
      },
      {
        title: 'See what this server holds',
        steps: [
          'Read "Buckets by database" for the primary and replica buckets per database.',
          'Choose "Show in Shards" to see them on the bucket map.',
        ],
        links: [{ label: 'Shards', to: { name: 'shards' } }],
      },
    ],
    terms: [
      {
        term: 'Lease',
        meaning: 'The time-limited right of a primary to accept writes for its group.',
      },
      {
        term: 'Primary / replica',
        meaning: 'A primary bucket takes writes; a replica bucket is a copy kept on a standby.',
      },
    ],
    learnMore: [OP_SERVERS, OP_FAILOVER],
  },

  replication: {
    purpose: [
      'Replication shows, for every shard group, which server is the primary, which standbys follow it, how far behind they are, and whether a commit waits for a standby.',
      'You change the number of standbys here and run a planned switchover of one group.',
    ],
    before: [
      '"Change replica count" needs kingres_admin. "Switch over..." and "Restore preferred primaries" need kingres_ops.',
      'A standby needs at least two servers. With one server the page shows groups without standbys.',
    ],
    tasks: [
      {
        title: 'Change the number of standbys',
        steps: [
          'Under "Standbys per shard group" choose "Change replica count".',
          'Enter the new number under "Standbys per shard group" and confirm.',
          'Watch "Standby task running" until it ends.',
        ],
      },
      {
        title: 'Switch a group over to a standby (planned)',
        steps: [
          'On the card of the group choose "Switch over...".',
          'Choose the standby to promote and confirm with "Switch over".',
        ],
      },
      {
        title: 'Give primaries back to their preferred servers',
        steps: [
          'The top of the page says how many groups are away from the preferred server.',
          'Choose "Restore preferred primaries", read the plan, then "Restore primaries".',
        ],
      },
      {
        title: 'Read the last failover',
        steps: [
          'Under "Last failover" choose its report button to see what happened step by step.',
        ],
      },
    ],
    terms: [
      { term: 'Shard group', meaning: 'One primary with its standbys; it owns a set of buckets.' },
      { term: 'Standby', meaning: 'A copy of a primary that follows it and can take over.' },
      {
        term: 'Sync state',
        meaning: 'Whether a standby is synchronous (a commit waits for it) or asynchronous.',
      },
      { term: 'Lag', meaning: 'How far a standby is behind its primary.' },
      {
        term: 'Switchover',
        meaning: 'A planned, graceful change of the primary. A failover answers a lost primary.',
      },
    ],
    learnMore: [OP_FAILOVER],
  },

  rebalance: {
    purpose: [
      'Rebalance moves buckets between servers so that every server carries a fair share. A new server gets no data until you run a rebalance.',
      'You can preview the plan, start a run, stop it and set an automatic rebalance.',
    ],
    before: [
      'Preview plan needs kingres_readonly; Start rebalance, Stop rebalance and End this run need kingres_ops. The automatic rebalance is changed by kingres_admin only.',
      'There must be at least two servers and at least one sharded database; otherwise the page says so and nothing can be moved.',
    ],
    tasks: [
      {
        title: 'Rebalance after adding a server',
        steps: [
          'Under Options leave the databases empty (none selected means all) or tick some.',
          'Choose "Preview plan" and read Plan preview: the buckets per server before and after.',
          'Choose "Start rebalance". Progress shows under Status.',
        ],
      },
      {
        title: 'Stop and continue',
        steps: [
          'Choose "Stop rebalance". Buckets already moved stay where they are.',
          'Choose "Start again" to go on, or "End this run" to close the run for good.',
        ],
      },
      {
        title: 'Set the automatic rebalance',
        steps: [
          'In the Automatic rebalance card choose "Turn on".',
          'Set Strategy, Threshold, Settle time, the least time between runs and, if you want, a time window.',
          'Choose "Save settings".',
        ],
      },
    ],
    terms: [
      {
        term: 'Strategy',
        meaning:
          '"By bucket count" evens out the number of buckets; "By disk size" evens out the data size.',
      },
      {
        term: 'Threshold',
        meaning: 'How uneven the servers may be before a run is worth doing (0.15 is 15 percent).',
      },
      {
        term: 'Moves per server',
        meaning: 'The most buckets one server takes part in at the same time.',
      },
    ],
    learnMore: [OP_REBALANCE],
  },

  shards: {
    purpose: [
      'Shards shows which shard group owns each bucket of a sharded database. One cell of the bucket map is one bucket.',
      'Use it to see how data is spread, to find the bucket of a value, and to split a bucket that has grown too large.',
    ],
    before: [
      'A database must be sharded first; otherwise the page offers a link to create or distribute one.',
      '"Split bucket" needs kingres_admin.',
    ],
    tasks: [
      {
        title: 'See where the buckets of a database are',
        steps: [
          'Choose the "Database" (and the "Colocation group").',
          'Read the Bucket map and Buckets per server.',
        ],
      },
      {
        title: 'Highlight one server',
        steps: [
          'Choose a server in "Highlight server"; its cells are marked.',
          'Use "State" to show only Moving or Orphan buckets.',
        ],
      },
      {
        title: 'Find a bucket by number',
        steps: [
          'Enter the number in "Find bucket number" and choose "Find".',
          'Its detail shows under the map.',
        ],
      },
      {
        title: 'Split a bucket',
        steps: [
          'Select the bucket on the map.',
          'Choose "Split bucket", enter "Number of new buckets" and confirm.',
        ],
      },
    ],
    terms: [
      {
        term: 'Bucket',
        meaning: 'A hash slice of a distributed table; the unit that moves between servers.',
      },
      {
        term: 'Colocation group',
        meaning: 'Tables whose rows with the same key live in the same bucket.',
      },
      { term: 'Moving', meaning: 'A bucket being copied to another group right now.' },
      { term: 'Orphan', meaning: 'A bucket copy that no group owns any more.' },
    ],
    learnMore: [OP_REBALANCE, OPERATOR],
  },

  'this-server': {
    purpose: [
      'This server is about the server whose console you are looking at, not the whole cluster: its node state, services, instances, resources and local settings.',
      'Use it to start, stop or restart an instance, change local settings, read the fingerprint, or leave the cluster.',
    ],
    before: [
      'Start, Stop and Restart need kingres_ops. "Save local settings" and "Leave cluster" need kingres_admin.',
      'If the system database is stopped, the rest of the console is switched off and this server is where you start the instance again.',
    ],
    tasks: [
      {
        title: 'Start, stop or restart an instance',
        steps: [
          'Find the instance under Instances.',
          'Choose "Start", "Restart" or "Stop" and confirm.',
        ],
      },
      {
        title: 'Give a new server the fingerprint of this one',
        steps: [
          'Read the value under "Fingerprint of this server".',
          'Give it to the administrator by a way other than the network between servers.',
        ],
      },
      {
        title: 'Change local settings',
        steps: [
          'Under Local settings change "Memory quota (MB)", "Memory profile", "Log level" or "Log directory".',
          'Choose "Save local settings"; an instance that must restart is named.',
        ],
      },
      {
        title: "Read this server's log",
        steps: ['Choose "Local logs" at the top right.'],
        links: [{ label: 'Local logs', to: { name: 'this-server-logs' } }],
      },
      {
        title: 'Take this server out of the cluster',
        steps: [
          'Drain it first from the Servers page.',
          'Choose "Leave cluster", type the confirmation and confirm.',
        ],
        links: [{ label: 'Servers', to: { name: 'servers' } }],
      },
    ],
    terms: [
      {
        term: 'Node state',
        meaning: 'Whether this server is part of a cluster, and its server id.',
      },
      {
        term: 'Service',
        meaning:
          'A part of the control plane on this server (for example the panel and the internal API).',
      },
    ],
    learnMore: [OPERATOR],
  },

  'this-server-logs': {
    purpose: [
      'The log lines of this server only, newest first. Use it when something is wrong on this server and you need the detail.',
      'The Logs page shows the lines of all servers together.',
    ],
    before: ['Reading logs needs the kingres_ops role.'],
    tasks: [
      {
        title: 'Find the line you need',
        steps: [
          'Set "Minimum level" to show only that level and above.',
          'Choose a "Component" if you know which part wrote it.',
          'Type words in "Contains text".',
          'Use "Load more" at the bottom for older lines.',
        ],
      },
    ],
    terms: [
      {
        term: 'Component',
        meaning:
          'The part of KingresDB that wrote the line (for example the control plane or a scheduler).',
      },
    ],
    learnMore: [OP_WATCH],
  },

  tasks: {
    purpose: [
      'Tasks lists long-running operations (a rebalance, a drain, a restore, a transfer). They continue on the servers even if you close the page.',
      'Open one to see its steps, or cancel or resume it.',
    ],
    before: ['Reading tasks needs kingres_readonly. "Cancel" and "Resume" need kingres_ops.'],
    tasks: [
      {
        title: 'Follow a task',
        steps: [
          'Use the "State" filter to show Running or Failed tasks.',
          'Choose "Details" on the row to see its steps and result.',
        ],
      },
      {
        title: 'Cancel a task',
        steps: [
          'Choose "Cancel" on the row (shown only when it can be cancelled).',
          'Confirm with "Cancel the task". Work already done may stay.',
        ],
      },
      {
        title: 'Resume a stopped task',
        steps: [
          'Choose "Resume" on the row, or the fix link beside it when the task names a missing step.',
        ],
      },
    ],
    terms: [
      {
        term: 'Task',
        meaning: 'A record of one long operation with its state, progress and steps.',
      },
      {
        term: 'Cancellable',
        meaning: 'Only some tasks can be cancelled safely; the others have no Cancel button.',
      },
    ],
    learnMore: [OP_WATCH],
  },

  alerts: {
    purpose: [
      'Alerts lists the conditions that need attention, such as a certificate that is about to expire or a standby that fell behind.',
      'Acknowledge an alert to say you have seen it; it resolves itself when the condition is gone.',
    ],
    before: ['Reading needs kingres_readonly; "Acknowledge" needs kingres_ops.'],
    tasks: [
      {
        title: 'Work through open alerts',
        steps: [
          'Set "State" to Open and "Severity" to Critical first.',
          'Read the alert and follow its link to the page that fixes it.',
        ],
      },
      {
        title: 'Acknowledge an alert',
        steps: [
          'Choose "Acknowledge" on its row.',
          'It moves to Acknowledged until the condition ends.',
        ],
      },
      {
        title: 'See older alerts',
        steps: ['Set "State" to Resolved, or choose "Load more" at the bottom.'],
      },
    ],
    terms: [
      {
        term: 'Severity',
        meaning: 'Critical needs action now, Warning soon, Info is for your knowledge.',
      },
      { term: 'Acknowledged', meaning: 'Seen by a person; it stays listed until it resolves.' },
    ],
    learnMore: [OP_WATCH],
  },

  logs: {
    purpose: [
      'Logs shows the log lines of all servers together, newest first.',
      'Filter by level, component, server or text to find what happened.',
    ],
    before: ['Reading logs needs the kingres_ops role. The Local logs page shows one server only.'],
    tasks: [
      {
        title: 'Find an error',
        steps: [
          'Set "Minimum level" to the level you want.',
          'Narrow with "Component", "Server id" and "Contains text".',
          'Choose "Load more" for older lines.',
        ],
      },
    ],
    terms: [{ term: 'Component', meaning: 'The part of KingresDB that wrote the line.' }],
    learnMore: [OP_WATCH],
  },
}

export default help
