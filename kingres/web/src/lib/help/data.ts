// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Help for the pages about data: databases, tables, the query workbench, warm-up and mirrors.
import type { HelpMap } from './types'

const help: HelpMap = {
  databases: {
    purpose: [
      'Every database of the cluster, with its owner, sharding, replication, ledger, size and load.',
      'Create, import or adopt a database here; open a row to see and change its settings.',
    ],
    before: [
      'Create database, Import database and Adopt need the role kingres_admin. A lower role can read the list only.',
      'Import database waits while data transfer is off. Turn it on in Settings, Data transfer.',
      'A database that SQL made is listed under "Databases not managed by the control plane" until you adopt it.',
    ],
    tasks: [
      {
        title: 'Create a database',
        steps: [
          'Select Create database.',
          'Fill in the name and the settings you want (sharding, replication, ledger).',
          'Confirm. The new database appears in the list.',
        ],
      },
      {
        title: 'Import a database from an archive',
        steps: [
          'Select Import database.',
          'Choose the archive file and follow the steps of the dialog.',
          'Follow the work on the Tasks page.',
        ],
        links: [
          {
            label: 'Turn on data transfer',
            to: { name: 'settings', hash: '#settings-data-transfer' },
          },
          { label: 'Tasks', to: { name: 'tasks' } },
        ],
      },
      {
        title: 'Adopt a database made with SQL',
        steps: [
          'Find the database in "Databases not managed by the control plane".',
          'Select Adopt on its row and confirm.',
          'After that its settings can be changed from the console.',
        ],
      },
      {
        title: 'See and change one database',
        steps: [
          'Select the database name in the Name column.',
          'Use the tabs Overview, Extensions, Clone and Snapshots.',
        ],
      },
    ],
    terms: [
      {
        term: 'Sharding',
        meaning:
          'Tables of the database can be split into buckets that live on several shard groups.',
      },
      {
        term: 'Ledger',
        meaning: 'A tamper-evident history of chosen tables, kept as a hash chain.',
      },
      { term: 'Adopt', meaning: 'Put a database that was made with SQL under the control plane.' },
    ],
    learnMore: [
      {
        label: 'Operator guide: table lifecycle',
        file: 'operator-guide.md',
        anchor: '5-table-lifecycle',
      },
      { label: 'Operator guide: adopting a database', file: 'operator-guide.md' },
    ],
  },

  database: {
    purpose: [
      'One database: its general settings, sharding and replication, ledger, and its tables.',
      'The tabs hold extensions, clone and snapshots. Export and import of the whole database start from the page head.',
    ],
    before: [
      'Edit settings, Drop database, Turn on sharding, Turn on the ledger, clone and snapshots need the role kingres_admin.',
      'A database that is not managed by the control plane cannot be changed here; adopt it from the Databases page first.',
      'Clone, snapshots and data transfer each have a switch in Settings. When one is off, its tab or button says so and links to the setting.',
    ],
    defaultTab: 'overview',
    tasks: [
      {
        title: 'Change the settings of the database',
        steps: ['Select Edit settings.', 'Change the field you need and save.'],
      },
      {
        title: 'Turn on sharding',
        steps: [
          'Open the Overview tab and find "Sharding and replication".',
          'Select Turn on sharding. Tables can be distributed afterwards.',
          'Use Show bucket map to see where the buckets are.',
        ],
        links: [{ label: 'Shards', to: { name: 'shards' } }],
      },
      {
        title: 'Turn on the ledger',
        steps: [
          'In the Ledger card select Turn on the ledger.',
          'Use Open ledger to see the digests and the checks.',
        ],
        links: [{ label: 'Ledger', to: { name: 'ledger' } }],
      },
      {
        title: 'Open a table',
        steps: [
          'In the Tables list use the Storage filter if you need to.',
          'Select the table name.',
        ],
      },
      {
        title: 'Export the database or check an archive',
        steps: ['Use Export database or Validate an archive in the page head.'],
        links: [
          {
            label: 'Turn on data transfer',
            to: { name: 'settings', hash: '#settings-data-transfer' },
          },
        ],
      },
      {
        title: 'Drop the database',
        steps: [
          'Select Drop database.',
          'Read what is removed and confirm. This cannot be undone.',
        ],
      },
    ],
    tabs: {
      overview: {
        title: 'Overview',
        purpose: 'The settings of the database and the list of its tables.',
        tasks: [
          {
            title: 'Read the page',
            steps: [
              'General: encoding, collation and connection limit.',
              'Sharding and replication: bucket count, durability, replica count.',
              'Ledger: digest interval and verification.',
              'Tables: class, storage, distribution column, rows and size.',
            ],
          },
          {
            title: 'Atomic visibility',
            steps: ['Select Atomic visibility in the page head to open its page.'],
          },
        ],
      },
      extensions: {
        title: 'Extensions',
        purpose: 'The extensions installed in this database, and which can be added or updated.',
        before: [
          'Installing or updating needs kingres_admin. The list of extensions the cluster offers is on the Extensions page.',
        ],
        tasks: [
          {
            title: 'Add or update an extension',
            steps: ['Use the action beside the extension in the list and confirm.'],
            links: [{ label: 'Extensions page', to: { name: 'extensions' } }],
          },
        ],
      },
      clone: {
        title: 'Clone',
        purpose: 'Makes a new database from this one.',
        before: [
          'Clone must be turned on in Settings, Clone and snapshots. Until then the tab says it is off and links there.',
          'The source is closed to every client for a short time while it is copied; the tab shows how long.',
        ],
        tasks: [
          {
            title: 'Clone the database',
            steps: [
              'Choose "What the clone has": Structure and data, or Structure only.',
              'Choose the Strategy: Automatic, File copy or WAL log.',
              'Type the "Name of the new database".',
              'Read what the clone would do on each instance, then select "Close the database on every server and clone".',
            ],
            links: [
              {
                label: 'Clone and snapshot settings',
                to: { name: 'settings', hash: '#settings-clone-snapshot' },
              },
            ],
          },
          {
            title: 'A database that stays closed',
            steps: [
              'If a clone or snapshot task ended and the database is still closed, select "Reopen the database".',
            ],
          },
        ],
      },
      snapshots: {
        title: 'Snapshots',
        purpose: 'Points in time of the database that you can go back to or clone from.',
        before: ['Snapshots must be turned on in Settings, Clone and snapshots.'],
        tasks: [
          {
            title: 'Use a snapshot',
            steps: [
              'Find the snapshot in the list.',
              'Details shows what it holds. "Clone from this" makes a new database from it.',
              '"Go back to this" turns the database into the snapshot; type the database name to confirm.',
              'Change edits the label, the note and the expiry date. Delete removes it.',
            ],
            links: [
              {
                label: 'Clone and snapshot settings',
                to: { name: 'settings', hash: '#settings-clone-snapshot' },
              },
            ],
          },
        ],
      },
    },
    terms: [
      {
        term: 'Bucket',
        meaning: 'A hash slice of a distributed table. Buckets are spread over shard groups.',
      },
      { term: 'Snapshot', meaning: 'A saved point in time of a database.' },
      { term: 'Clone', meaning: 'A new database made from a database or a snapshot.' },
    ],
    learnMore: [
      {
        label: 'Operator guide: clone and snapshots',
        file: 'operator-guide.md',
        anchor: '19-clone-and-snapshots',
      },
      {
        label: 'Operator guide: export and import of a database',
        file: 'operator-guide.md',
        anchor: '13-export-and-import-of-a-database',
      },
    ],
  },

  table: {
    purpose: [
      'One table: its class, storage, distribution, columns and partitions.',
      'Use the buttons in the page head to distribute it, change how it is spread, or convert its storage.',
    ],
    before: [
      'Distribute table, Undistribute table, Change the distribution and Convert storage need the role kingres_admin.',
      'Sharding must be on for the database. If it is off the page says so and offers Turn on sharding.',
    ],
    tasks: [
      {
        title: 'Distribute a table',
        steps: [
          'Select Distribute table.',
          'Choose the distribution column (the columns table marks which can be used).',
          'Confirm. The rows move to their buckets as a task.',
        ],
        links: [{ label: 'Tasks', to: { name: 'tasks' } }],
      },
      {
        title: 'Change or remove the distribution',
        steps: [
          'Select Change the distribution to use another column, or Undistribute table to bring it back to one place.',
        ],
      },
      {
        title: 'Convert the storage format',
        steps: ['Select Convert storage.', 'Choose the format (row or columnar) and confirm.'],
      },
      {
        title: 'Work with partitions',
        steps: [
          'In Partitions select Create partition or Attach a table.',
          'In a row use Convert storage or Detach.',
          'Use the Format filter to show only row, columnar or mixed partitions.',
        ],
      },
    ],
    terms: [
      {
        term: 'Distribution column',
        meaning: 'The column whose hash decides which bucket a row goes to.',
      },
      {
        term: 'Home group',
        meaning: 'The shard group that holds a table that is not distributed.',
      },
      { term: 'Replicated table', meaning: 'A table with a full copy on every shard group.' },
    ],
    learnMore: [
      {
        label: 'Operator guide: table lifecycle',
        file: 'operator-guide.md',
        anchor: '5-table-lifecycle',
      },
    ],
  },

  atomicVisibility: {
    purpose: [
      'Keeps one statement from seeing a distributed transaction on one shard group and not on another.',
      'It is off by default and is raised one stage at a time. The page shows the stage, whether every node is ready, and what blocks reads.',
    ],
    before: [
      'Change the stage, Kill switch and Take the kill switch off need the role kingres_admin; kingres_readonly can look.',
      'The next stage is allowed only when the cluster is ready. The page lists the nodes that are not.',
    ],
    tasks: [
      {
        title: 'Raise the stage',
        steps: [
          'Read "Cluster ready" and the Nodes table.',
          'Read "Next stage" to see what the next stage does.',
          'Select Change the stage and confirm.',
        ],
      },
      {
        title: 'Stop it at once',
        steps: [
          'Select Kill switch to turn the feature off without waiting.',
          'When the cause is solved select Take the kill switch off.',
        ],
      },
    ],
    terms: [
      {
        term: 'Stage',
        meaning: 'How far the feature is on, from off up to Enforce, the last stage.',
      },
      {
        term: 'Kill switch',
        meaning: 'An emergency switch that turns the feature off for the whole cluster.',
      },
    ],
    learnMore: [
      {
        label: 'Operator guide: atomic visibility',
        file: 'operator-guide.md',
        anchor: '20-atomic-visibility-of-distributed-transactions-phase-8-released-in-040',
      },
    ],
  },

  workbench: {
    purpose: [
      'Runs one SQL statement on a database as your own PostgreSQL role, so your privileges apply.',
      'It is for checks and small jobs. A statement that changes data really changes it, and is recorded in the audit log.',
    ],
    before: [
      'Run needs the role kingres_readonly. Cancel statement is offered only to a role that may cancel statements.',
      'You need at least one database to choose from. Create one on the Databases page.',
    ],
    tasks: [
      {
        title: 'Run a statement',
        steps: [
          'Choose the Database.',
          'Set the Row limit and the Timeout (seconds) if the defaults do not suit; an empty timeout uses the server default.',
          'Type the statement in the editor.',
          'Select Run. The Result appears below.',
        ],
        links: [{ label: 'Databases', to: { name: 'databases' } }],
      },
      {
        title: 'Stop a long statement',
        steps: [
          'Select Cancel statement to ask the server to end it; it is rolled back.',
          'Stop waiting only stops this page from waiting: the statement keeps running on the server.',
        ],
      },
    ],
    terms: [
      {
        term: 'Row limit',
        meaning:
          'Only the rows the statement returns are cut at the limit. The statement itself is not cut.',
      },
    ],
    learnMore: [{ label: 'Operator guide', file: 'operator-guide.md' }],
  },

  warmup: {
    purpose: [
      'Keeps chosen tables in memory after a start, a promotion or a move, so the first queries are not slow.',
      'It also shows the automatic prewarm, and helps to size the memory of the servers.',
    ],
    before: [
      'Switching parts on or off, adding tables and changing settings need kingres_admin; pausing and running need kingres_ops; kingres_readonly can look.',
      'The master switch "Warm-up" is off by default. While it is off nothing runs and every part waits. Switch it on first, on the Overview tab.',
      'Every part also has its own switch. A tab whose part is off says so.',
    ],
    defaultTab: 'overview',
    tasks: [
      {
        title: 'Start using warm-up',
        steps: [
          'On the Overview tab select Switch on for Warm-up.',
          'Switch on the parts you want, for example Manual warm-up and Warm tables.',
          'On the Tables tab select Add a table.',
        ],
      },
    ],
    tabs: {
      overview: {
        title: 'Overview',
        purpose:
          'The master switch, the switch of each part, a pause for all warming, and anything not finished.',
        tasks: [
          {
            title: 'Switch warm-up on',
            steps: [
              'Under Switches select Switch on beside Warm-up and confirm.',
              'Switch on each part you need (Manual warm-up, Automatic prewarm, Warm tables, Memory advice, Memory profiles, Moving the WAL).',
            ],
          },
          {
            title: 'Pause all warming',
            steps: [
              'Under "Pause all warming" type the Minutes (1 to 1440).',
              'Select Pause. Select Resume now to end it early. The settings and tables stay.',
            ],
          },
        ],
      },
      tables: {
        title: 'Tables',
        purpose: 'The tables that are kept warm, with a priority and a target.',
        before: [
          'The part "Warm tables" must be on to keep tables warm after a start; "Manual warm-up" must be on for Warm now.',
        ],
        tasks: [
          {
            title: 'Add a table',
            steps: [
              'Select Add a table.',
              'Fill in Database, Schema and Table.',
              'Set Priority (1 to 1000; higher is warmed first) and Target (percent, 50 to 100).',
              'Select Preview to see what it costs on each instance. A table that does not fit cannot be saved.',
            ],
          },
          {
            title: 'Warm a table now or remove it',
            steps: [
              'Select Warm now in its row, or Remove to end the policy. Remove does not evict anything.',
            ],
          },
        ],
      },
      servers: {
        title: 'Servers',
        purpose: 'The memory of every server, the staged memory change and the WAL directory.',
        before: [
          'The parts Memory advice, Memory profiles and Moving the WAL must be on for their buttons.',
        ],
        tasks: [
          {
            title: 'Get memory advice',
            steps: [
              'Select Read the servers now.',
              'Select Advise to see the proposed memory of each server.',
              'Select "Apply to the servers that fit..." and confirm Stage. Nothing restarts; the values apply at the next restart.',
              'Select "Revert the staged change" to undo it.',
            ],
          },
          {
            title: 'Try numbers first',
            steps: [
              'Select Calculator..., choose Server, Quota (MiB) and Profile, then Calculate. Nothing is changed.',
            ],
            links: [{ label: 'Configuration', to: { name: 'configuration' } }],
          },
        ],
      },
      runs: {
        title: 'Runs',
        purpose: 'Each run that read tables into memory, with its state and blocks read.',
        tasks: [
          {
            title: 'Start or resume a run',
            steps: ['Select "Warm all warm tables", or Resume in the row of a paused run.'],
          },
        ],
      },
      nextpass: {
        title: 'Next pass',
        purpose: 'What the next automatic pass would do, by table and instance.',
      },
      autoprewarm: {
        title: 'Automatic prewarm',
        purpose: 'Shows the pg_prewarm library and its load on each server.',
        tasks: [
          {
            title: 'End a load that runs',
            steps: [
              'Select "Stop the automatic prewarm...".',
              'Give a Reason, tick that you understand, and select "Stop the load". It never starts a load.',
            ],
          },
        ],
      },
      databases: {
        title: 'Databases',
        purpose: 'Warm-up per database.',
        tasks: [
          {
            title: 'Switch warm-up on or off for a database',
            steps: ['In the database row select Switch on or Switch off and confirm.'],
          },
        ],
      },
      settings: {
        title: 'Settings',
        purpose:
          'The limits of warm-up (budgets, read limits). A change takes effect at the next slice.',
        before: [
          'Values marked "starting value" are not measured yet; values "outside the tested range" are allowed but untested.',
        ],
      },
    },
    terms: [
      { term: 'Warm-up', meaning: 'Reading tables into memory ahead of use.' },
      { term: 'Warm table', meaning: 'A table with a policy that keeps it in memory.' },
      {
        term: 'Prewarm',
        meaning: 'The PostgreSQL pg_prewarm library that reloads buffers after a start.',
      },
      { term: 'Budget', meaning: 'How much memory an instance may give to warm tables.' },
    ],
    learnMore: [
      {
        label: 'Operator guide: warm tables and manual runs',
        file: 'operator-guide.md',
        anchor: 'warm-tables-and-manual-runs',
      },
      { label: 'Limitations: warm-up and memory', file: 'limitations.md' },
    ],
  },

  mirrors: {
    purpose: [
      'A mirror keeps a read-only copy of a database of another server up to date from its log, until you cut over to it.',
      'The sources can be PostgreSQL, MySQL, MariaDB, SQL Server, Oracle or Db2. This page lists the mirrors, the saved sources and the servers that run mirrors.',
    ],
    before: [
      'Mirroring is off by default. The page says "Mirroring is off"; select Turn on mirroring (needs kingres_admin), or use the setting in Settings.',
      'Set up a mirror and every action need kingres_admin; kingres_ops can look.',
      'Not available on a cluster formed by the chart or the operator: a mirror needs a runner that those clusters do not have.',
      'The source needs its own preparation (log access, a user with rights). The check in step 1 of the setup tells what is missing.',
    ],
    tasks: [
      {
        title: 'Set up a mirror',
        steps: [
          'Select Set up a mirror.',
          'Step 1: choose a Source or select Add a source, then Test the source.',
          'Step 2: name the mirror, choose the Target database of this cluster, and list the Tables to mirror (use Add a table).',
          'Step 3: choose how the first copy is made and what to do when a table is blocked or truncated.',
          'Finish the dialog, then open the mirror and select "Check and start".',
        ],
        links: [{ label: 'Mirroring setting', to: { name: 'settings', hash: '#settings-cdc' } }],
      },
      {
        title: 'Open a mirror',
        steps: ['Select its name in the list to see its state, tables, actions and journal.'],
      },
    ],
    terms: [
      {
        term: 'Mirror',
        meaning: 'A read-only copy of a database of another server, kept up to date from its log.',
      },
      { term: 'Source', meaning: 'The saved connection to the database that is mirrored.' },
      {
        term: 'Cutover',
        meaning: 'Turning the copy into an ordinary database and ending the mirror.',
      },
    ],
    learnMore: [
      { label: 'Mirrors and migrating', file: 'change-data-capture.md' },
      { label: 'The write guard and refused operations', file: 'mirrors.md' },
    ],
  },

  mirror: {
    purpose: [
      'One mirror: its state, position, the guard that keeps its tables read-only, the servers that run it, and its tables.',
      'Pause, resume, stop, copy again and the cutover are started here.',
    ],
    before: [
      'The actions need kingres_admin; kingres_ops can look.',
      'A mirror that was saved and has not started shows "Check and start" first. The check reads the source and tells what is missing.',
      'Edit settings changes a mirror that is not running.',
    ],
    tasks: [
      {
        title: 'Start a new mirror',
        steps: [
          'Under Actions select "Check and start". Fix what the check lists, then start again.',
        ],
      },
      {
        title: 'Pause and resume',
        steps: [
          'Select Pause. The mirror keeps its place; the source keeps the log it needs.',
          'Select Resume to go on.',
        ],
      },
      {
        title: 'Fix a table',
        steps: [
          'In Tables use Retry, "Copy again" or "Leave out" on the table row.',
          'When the source truncated a table, choose "Apply the truncate now", "Copy the table again" or "Stop mirroring the table".',
        ],
      },
      {
        title: 'Cut over',
        steps: [
          'Select "Cut over" (or "Open the cutover" when it is not streaming). The cutover page opens.',
        ],
        links: [{ label: 'All mirrors', to: { name: 'mirrors' } }],
      },
      {
        title: 'End the mirror',
        steps: [
          'Select Stop and say what to do with the tables, or Delete the mirror (only a mirror that never started, or has ended).',
          'Use Repair the guard or Release tables when the guard of a table is damaged or left behind.',
        ],
      },
    ],
    terms: [
      {
        term: 'Guard',
        meaning: 'Makes the tables of the mirror read-only for everyone except the applier.',
      },
      {
        term: 'Runner',
        meaning: 'The process on a server that reads the source log and applies it.',
      },
      { term: 'Position', meaning: 'The place in the source log the mirror has reached.' },
    ],
    learnMore: [
      {
        label: 'Mirrors: when the source truncates a table',
        file: 'mirrors.md',
        anchor: 'when-the-source-truncates-a-table',
      },
    ],
  },

  'mirror-cutover': {
    purpose: [
      'Turns the mirror into an ordinary database in five saved steps: plan, stop the writers, reach the level, verify, finish.',
      'The steps are saved, so you can leave the page and come back.',
    ],
    before: [
      'Needs kingres_admin to act; kingres_ops can look.',
      'The mirror must be streaming. Plan the cutover when you can stop every application that writes to the source.',
      'From the moment you stop the writers they stay stopped until the cutover finishes or you cancel it.',
    ],
    tasks: [
      {
        title: 'Run the cutover',
        steps: [
          '1. Select "Make the plan" and read the tables, foreign keys, sequences and what is not carried. Choose the Verification level, the role that will own the tables and the margin for sequences, and tick what you must acknowledge.',
          '2. Stop every application that writes to the source, then select "Next: stop the writers".',
          '3. Select "The writers are stopped: start the cutover". The page waits for the level (the mirror reaches the position of the source).',
          '4. Read the verification: rows at the source and in the copy, per table.',
          '5. Select "Finish the mirror". This cannot be undone.',
        ],
        links: [{ label: 'All mirrors', to: { name: 'mirrors' } }],
      },
      {
        title: 'Go back',
        steps: [
          'Select "Cancel the cutover". What it made on the target is removed and the mirror goes back to streaming.',
        ],
      },
    ],
    terms: [
      {
        term: 'Verification level',
        meaning: 'How the copy is compared with the source: counts, keys or checksums.',
      },
      { term: 'Writers', meaning: 'The applications that write to the source database.' },
      { term: 'Level', meaning: 'The point where the copy has everything the source has.' },
    ],
    learnMore: [
      {
        label: 'Cutover: a mirror becomes a migration',
        file: 'change-data-capture.md',
        anchor: 'cutover-a-mirror-becomes-a-migration',
      },
    ],
  },
}

export default help
