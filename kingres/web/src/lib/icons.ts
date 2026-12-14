// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Path data of the line icons (24 x 24 grid, drawn with a 2 px round stroke). Drawn for this console;
// no icon font and no third-party set is bundled.

export const ICONS = {
  dashboard: ['M3 3h7v9H3z', 'M14 3h7v5h-7z', 'M14 12h7v9h-7z', 'M3 16h7v5H3z'],
  servers: ['M3 4h18v6H3z', 'M3 14h18v6H3z', 'M7 7h.01', 'M7 17h.01'],
  databases: [
    'M4 6c0-1.7 3.6-3 8-3s8 1.3 8 3-3.6 3-8 3-8-1.3-8-3z',
    'M4 6v12c0 1.7 3.6 3 8 3s8-1.3 8-3V6',
    'M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3',
  ],
  mirrors: ['M12 3v18', 'M7 7 3 12l4 5', 'M17 7l4 5-4 5'],
  shards: ['M3 3h8v8H3z', 'M13 3h8v8h-8z', 'M3 13h8v8H3z', 'M13 13h8v8h-8z'],
  replication: [
    'M17 2l4 4-4 4',
    'M3 11V9a3 3 0 0 1 3-3h15',
    'M7 22l-4-4 4-4',
    'M21 13v2a3 3 0 0 1-3 3H3',
  ],
  rebalance: ['M12 3v18', 'M5 7h14', 'M5 7l-3 7a3 3 0 0 0 6 0z', 'M19 7l-3 7a3 3 0 0 0 6 0z'],
  security: ['M12 3 4 6v6c0 5 3.4 8 8 9 4.6-1 8-4 8-9V6z', 'M9 12l2 2 4-4'],
  ledger: ['M5 3h11a3 3 0 0 1 3 3v15H8a3 3 0 0 1-3-3z', 'M5 18a3 3 0 0 1 3-3h11', 'M9 8h6'],
  backup: ['M21 8v13H3V8', 'M1 3h22v5H1z', 'M10 12h4'],
  workbench: ['M4 17l6-6-6-6', 'M12 19h8'],
  tasks: ['M9 6h12', 'M9 12h12', 'M9 18h12', 'M3 6l1 1 2-2', 'M3 12l1 1 2-2', 'M3 18l1 1 2-2'],
  alerts: ['M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9', 'M13.7 21a2 2 0 0 1-3.4 0'],
  logs: [
    'M14 3H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V9z',
    'M14 3v6h6',
    'M8 13h8',
    'M8 17h8',
  ],
  settings: [
    'M4 6h10',
    'M18 6h2',
    'M4 12h2',
    'M10 12h10',
    'M4 18h12',
    'M20 18h0',
    'M16 4v4',
    'M8 10v4',
    'M18 16v4',
  ],
  config: [
    'M12 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6z',
    'M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z',
  ],
  extensions: [
    'M10 4a2 2 0 1 1 4 0v2h4a1 1 0 0 1 1 1v4h-2a2 2 0 1 0 0 4h2v4a1 1 0 0 1-1 1h-4v-2a2 2 0 1 0-4 0v2H6a1 1 0 0 1-1-1v-4h2a2 2 0 1 0 0-4H5V7a1 1 0 0 1 1-1h4z',
  ],
  upgrade: ['M12 19V5', 'M5 12l7-7 7 7', 'M5 21h14'],
  warmup: ['M12 2c1 4 5 5 5 10a5 5 0 0 1-10 0c0-2 1-3 2-4 0 2 1 3 2 3 0-3-1-5 1-9z'],
  thisServer: ['M4 4h16v12H4z', 'M8 20h8', 'M12 16v4'],
  search: ['M11 19a8 8 0 1 0 0-16 8 8 0 0 0 0 16z', 'M21 21l-4.3-4.3'],
  copy: ['M9 9h11v11H9z', 'M5 15H4V4h11v1'],
  check: ['M5 12.5l4.5 4.5L19 7.5'],
  warn: ['M12 3 2 20h20z', 'M12 10v4', 'M12 17.5h.01'],
  x: ['M6 6l12 12', 'M18 6 6 18'],
  info: ['M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18z', 'M12 11v5', 'M12 8h.01'],
  circle: ['M12 20a8 8 0 1 0 0-16 8 8 0 0 0 0 16z'],
  dot: ['M12 16a4 4 0 1 0 0-8 4 4 0 0 0 0 8z'],
  half: ['M12 20a8 8 0 1 0 0-16 8 8 0 0 0 0 16z', 'M12 4v16'],
  clock: ['M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18z', 'M12 7v5l3 2'],
  question: [
    'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18z',
    'M9.5 9.5a2.5 2.5 0 1 1 3.5 2.3c-.7.3-1 .9-1 1.7',
    'M12 17h.01',
  ],
  sun: [
    'M12 16a4 4 0 1 0 0-8 4 4 0 0 0 0 8z',
    'M12 2v2',
    'M12 20v2',
    'M4.9 4.9l1.4 1.4',
    'M17.7 17.7l1.4 1.4',
    'M2 12h2',
    'M20 12h2',
    'M4.9 19.1l1.4-1.4',
    'M17.7 6.3l1.4-1.4',
  ],
  moon: ['M21 12.8A9 9 0 1 1 11.2 3a7 7 0 0 0 9.8 9.8z'],
  system: ['M3 4h18v12H3z', 'M8 20h8', 'M12 16v4'],
  menu: ['M3 6h18', 'M3 12h18', 'M3 18h18'],
  chevronRight: ['M9 6l6 6-6 6'],
  plus: ['M12 5v14', 'M5 12h14'],
  arrowRight: ['M5 12h14', 'M13 6l6 6-6 6'],
  signOut: ['M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4', 'M16 17l5-5-5-5', 'M21 12H9'],
  keyboard: ['M3 6h18v12H3z', 'M7 10h.01', 'M11 10h.01', 'M15 10h.01', 'M7 14h10'],
  inbox: [
    'M22 12h-6l-2 3h-4l-2-3H2',
    'M5.5 5.1 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.5-6.9A2 2 0 0 0 16.7 4H7.3a2 2 0 0 0-1.8 1.1z',
  ],
  health: ['M3 12h4l3-8 4 16 3-8h4'],
  more: [
    'M4.5 12a1.5 1.5 0 1 0 3 0 1.5 1.5 0 1 0-3 0z',
    'M10.5 12a1.5 1.5 0 1 0 3 0 1.5 1.5 0 1 0-3 0z',
    'M16.5 12a1.5 1.5 0 1 0 3 0 1.5 1.5 0 1 0-3 0z',
  ],
  chevronDown: ['M6 9l6 6 6-6'],
  calendar: ['M4 5h16v16H4z', 'M4 10h16', 'M8 3v4', 'M16 3v4'],
  restore: ['M3 12a9 9 0 1 0 3-6.7', 'M3 4v5h5', 'M12 7v5l3 2'],
  table: ['M3 4h18v16H3z', 'M3 10h18', 'M3 15h18', 'M10 4v16'],
  key: ['M15 9a4 4 0 1 0-3.9 4L3 21h4v-2h2v-2h2l2.2-2.2A4 4 0 0 0 15 9z', 'M16 8h.01'],
} as const satisfies Record<string, readonly string[]>

export type IconName = keyof typeof ICONS

/** The status glyphs of lib/status.ts and the icon drawn in their place. */
export const GLYPH_ICON: Record<string, IconName> = {
  '✓': 'check',
  '▲': 'warn',
  '✖': 'x',
  'ⓘ': 'info',
  '●': 'dot',
  '○': 'circle',
  '◐': 'half',
  '⏳': 'clock',
  '?': 'question',
}
