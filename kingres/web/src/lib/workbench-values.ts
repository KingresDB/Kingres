// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// How the workbench shows what the server sends: the name of a column type the server could not name (`oid:2278`) and a date
// or timestamp in the form the rest of the console uses ("12 Dec 2026, 12:24:34 UTC"), with the exact value in the title.
import { formatDateTime } from '@/lib/format'

/** The built-in types that a type map without them (a pseudo-type, an old oid) leaves as `oid:<number>`. */
const BUILTIN_TYPES: Record<number, string> = {
  16: 'bool',
  17: 'bytea',
  18: 'char',
  19: 'name',
  20: 'int8',
  21: 'int2',
  23: 'int4',
  25: 'text',
  26: 'oid',
  114: 'json',
  142: 'xml',
  700: 'float4',
  701: 'float8',
  705: 'unknown',
  790: 'money',
  1042: 'bpchar',
  1043: 'varchar',
  1082: 'date',
  1083: 'time',
  1114: 'timestamp',
  1184: 'timestamptz',
  1186: 'interval',
  1266: 'timetz',
  1700: 'numeric',
  2249: 'record',
  2278: 'void',
  2950: 'uuid',
  3802: 'jsonb',
}

/** `oid:2278` becomes `void`; a type with a name, and an oid that is not known, stay as they are. */
export function columnTypeName(type: string): string {
  const m = /^oid:(\d+)$/.exec(type)
  if (!m) return type
  return BUILTIN_TYPES[Number(m[1])] ?? type
}

const ISO = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?$/

/** A timestamp as the console writes dates; any other value, and a text that is not an ISO time, is returned as it is. */
export function formatCellDate(type: string, value: string): { text: string; raw: string | null } {
  const name = columnTypeName(type)
  if ((name === 'timestamp' || name === 'timestamptz' || name === 'date') && ISO.test(value)) {
    const text = formatDateTime(value)
    if (text !== value)
      return { text: name === 'date' ? text.replace(/, 00:00:00 UTC$/, '') : text, raw: value }
  }
  return { text: value, raw: null }
}
